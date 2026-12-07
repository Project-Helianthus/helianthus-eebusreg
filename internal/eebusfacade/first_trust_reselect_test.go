package eebusfacade

import (
	"context"
	"fmt"
	"testing"
	"time"

	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipmodel "github.com/Project-Helianthus/helianthus-ship-go/model"
)

func TestFirstTrustReselectAfterHandshakeFailure(t *testing.T) {
	ctx := context.Background()
	fixture := newMSP04CFixture(t)
	coordinator := fixture.newCoordinator()
	if got := coordinator.reopen(ctx); got != "pairing_closed" {
		t.Fatalf("reopen = %q", got)
	}
	scheduler := &msp04cr2Scheduler{now: fixture.clock.MonotonicNow}
	coordinator.outgoingAttemptSchedule = scheduler.afterFunc
	service := &issue124OperatorRealPathService{}
	facade, err := newFirstTrustFacade(service, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	coordinator.effects = facade
	outgoing := newFirstTrustOutgoingAttemptBridge(&runtimeFirstTrustResources{coordinator: coordinator})
	outgoing.bindLifecycle(issue75FacadeLifecycle{facade: facade})
	outgoing.bindTLSLifecycle(facade)
	bridge := newOperatorAdminV1Bridge(coordinator, service, &msp04cOrdinalReader{next: 16000})
	var permit shipapi.OutgoingAttemptPermit
	var connects int
	service.selectHook = func(_ string, _ string) error {
		var token [32]byte
		token[0] = byte(connects + 1)
		service.reservation = shipapi.NewPairingCandidateReservation(token)
		return nil
	}
	service.connectHook = func(_ shipapi.PairingCandidateReservation) error {
		connects++
		facade.ServicePairingDetailUpdate(issue56SKIA, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateQueued, nil))
		if got := coordinator.state(); got != "CANDIDATE_PENDING" {
			return fmt.Errorf("queued state = %s", got)
		}
		handle, err := outgoing.Prepare(issue75SHIPRequest(issue56SKIA, "peer.invalid"))
		if err != nil {
			return err
		}
		permit, err = outgoing.AuthorizeLaunch(handle)
		if err != nil {
			return err
		}
		if permit.Decision != shipapi.OutgoingAttemptDecisionPermit {
			return fmt.Errorf("launch decision = %v", permit.Decision)
		}
		facade.RemoteSKIConnected(nil, issue56SKIA)
		return nil
	}
	_, failure := bridge.openOperatorAdminV1(ctx, firstTrustMaximumWindow)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	facade.VisiblePairingCandidatesUpdated(nil, []shipapi.PairingCandidateRef{{CandidateRef: "announced-peer", SKI: issue56SKIA}})

	selectPeer := func(want string) string {
		t.Helper()
		snapshot, failure := bridge.snapshotOperatorAdminV1(ctx)
		requireOperatorAdminV1BridgeSuccess(t, failure)
		if snapshot.status != "OPEN_EMPTY" || len(snapshot.discovered) != 1 {
			t.Fatalf("status = %s, discovered = %d, want OPEN_EMPTY and the still-announced peer", snapshot.status, len(snapshot.discovered))
		}
		row := snapshot.discovered[0]
		selection, _, failure := bridge.selectOperatorAdminV1(ctx, row.reference, row.ski)
		if failure != want {
			t.Fatalf("select = %q, want %q", failure, want)
		}
		return selection
	}

	scope := firstTrustRuntimeRetryScope(issue56SKIA)
	for attempt := uint64(1); attempt <= fixture.policy.attemptMaximum; attempt++ {
		selection := selectPeer("")
		if uint64(connects) != attempt-1 {
			t.Fatalf("select started a connection, hub calls = %d", connects)
		}
		_, failure := bridge.connectOperatorAdminV1(ctx, selection)
		requireOperatorAdminV1BridgeSuccess(t, failure)
		if uint64(connects) != attempt {
			t.Fatalf("hub calls = %d, want %d", connects, attempt)
		}
		outgoing.OutgoingAttemptHandshakeStateUpdate(issue56SKIA, shipmodel.ShipState{State: shipmodel.SmeStateError}, permit.Metadata)
		if _, failure := bridge.connectOperatorAdminV1(ctx, selection); failure != "observation_stale" {
			t.Fatalf("old selection = %q, want observation_stale", failure)
		}
		if attempt == fixture.policy.attemptMaximum {
			selectPeer("terminal_quarantine")
			if _, armed := coordinator.retryArms[scope]; armed {
				t.Fatal("administrative hold has a retry deadline")
			}
			break
		}
		selectPeer("backoff_active")
		service.mu.Lock()
		cancels, disconnects := service.cancels, service.disconnects
		service.mu.Unlock()
		if cancels != 0 || disconnects != 0 {
			t.Fatalf("driver interfered with SHIP retirement: cancel/disconnect = %d/%d", cancels, disconnects)
		}
		_, delay, _ := firstTrustNextBackoff(fixture.policy, attempt-1)
		arm := coordinator.retryArms[scope]
		if want := fixture.clock.WallNow().Add(delay); !arm.wallDeadline.Equal(want) {
			t.Fatalf("backoff deadline = %s, want %s", arm.wallDeadline, want)
		}
		fixture.clock.advanceMonotonic(delay + time.Nanosecond)
		fixture.clock.changeWall(delay + time.Nanosecond)
		scheduler.runDue()
		if uint64(connects) != attempt {
			t.Fatalf("elapsed backoff started a connection, hub calls = %d", connects)
		}
	}
}

func TestFirstTrustCompletedPairingStaysOutOfDiscovery(t *testing.T) {
	path := newIssue124OperatorRealPath(t)
	coordinator := path.operator.coordinator
	remote, _, _ := decodeFirstTrustSKI(path.remoteSKI)
	path.outgoing.OutgoingAttemptHandshakeStateUpdate(path.remoteSKI, shipmodel.ShipState{State: shipmodel.CmiStateInitStart}, path.permit.Metadata)
	fingerprint, nonce, expiresAt, connection, generation, _, ok := coordinator.candidate()
	if !ok {
		t.Fatal("candidate is unavailable")
	}
	confirm := func() string {
		return coordinator.confirm(context.Background(), "confirm-zs106", fingerprint, nonce, expiresAt, connection, generation)
	}
	if got := confirm(); got != "transient_trusted" {
		t.Fatalf("confirm = %q, want transient_trusted", got)
	}
	path.facade.RemoteSKIConnected(nil, path.remoteSKI)
	path.facade.ServiceShipIDUpdate(path.remoteSKI, "completed-peer")
	path.outgoing.OutgoingAttemptHandshakeStateUpdate(path.remoteSKI, shipmodel.ShipState{State: shipmodel.SmeStateComplete}, path.permit.Metadata)
	if got := confirm(); got != "trusted" || !coordinator.trusted(remote) {
		t.Fatalf("completed confirmation = %q, want durable trust", got)
	}
	path.facade.VisiblePairingCandidatesUpdated(nil, []shipapi.PairingCandidateRef{{CandidateRef: "issue124-real-candidate", SKI: path.remoteSKI}})
	snapshot, failure := path.operator.snapshotOperatorAdminV1(context.Background())
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if len(snapshot.discovered) != 0 {
		t.Fatalf("completed partner reappeared in discovery: %v", snapshot.discovered)
	}
}

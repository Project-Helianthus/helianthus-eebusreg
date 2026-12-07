package eebusfacade

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipmodel "github.com/Project-Helianthus/helianthus-ship-go/model"
)

func TestFirstTrustReselectAfterQueuedReservationGoesStale(t *testing.T) {
	ctx := context.Background()
	fixture := newMSP04CFixture(t)
	coordinator := fixture.newCoordinator()
	if got := coordinator.reopen(ctx); got != "pairing_closed" {
		t.Fatalf("reopen = %q", got)
	}
	service := &issue124OperatorRealPathService{}
	facade, err := newFirstTrustFacade(service, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	coordinator.effects = facade
	bridge := newOperatorAdminV1Bridge(coordinator, service, &msp04cOrdinalReader{next: 16500})
	var selects, connects byte
	service.selectHook = func(_, ski string) error {
		selects++
		var token [32]byte
		token[0] = selects
		service.reservation = shipapi.NewPairingCandidateReservation(token)
		facade.ServicePairingDetailUpdate(ski, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateQueued, nil))
		return nil
	}
	service.connectHook = func(_ shipapi.PairingCandidateReservation) error {
		connects++
		if connects == 1 {
			return shipapi.ErrPairingCandidateReservationStale
		}
		facade.ServicePairingDetailUpdate(issue56SKIA, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateQueued, nil))
		return nil
	}
	_, failure := bridge.openOperatorAdminV1(ctx, time.Minute)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	facade.VisiblePairingCandidatesUpdated(nil, []shipapi.PairingCandidateRef{{CandidateRef: "announced-peer", SKI: issue56SKIA}})
	selectPeer := func() (string, string) {
		t.Helper()
		snapshot, failure := bridge.snapshotOperatorAdminV1(ctx)
		requireOperatorAdminV1BridgeSuccess(t, failure)
		if len(snapshot.discovered) != 1 {
			return "", "discovered peer absent"
		}
		row := snapshot.discovered[0]
		reference, _, failure := bridge.selectOperatorAdminV1(ctx, row.reference, row.ski)
		return reference, failure
	}
	first, failure := selectPeer()
	requireOperatorAdminV1BridgeSuccess(t, failure)
	selectedState := coordinator.state()
	if _, failure := bridge.connectOperatorAdminV1(ctx, first); failure != "observation_stale" {
		t.Fatalf("first connect = %q, want observation_stale", failure)
	}
	second, failure := selectPeer()
	if selectedState != "OPEN_EMPTY" || failure != "" {
		t.Fatalf("state after select = %q, reselect after refused connect = %q, want OPEN_EMPTY and success", selectedState, failure)
	}
	transition, failure := bridge.connectOperatorAdminV1(ctx, second)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if transition.outcome != "connection_started" || coordinator.state() != "CANDIDATE_PENDING" || selects != 2 || connects != 2 {
		t.Fatalf("second connect = %q, state = %q, selects/connects = %d/%d", transition.outcome, coordinator.state(), selects, connects)
	}
}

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

func TestPairingReselectsUnconnectedPartner(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		t.Run(map[bool]string{false: "discovery refresh", true: "window reopen"}[reopen], func(t *testing.T) {
			ctx := context.Background()
			fixture := newMSP04BFixture(t, "commit_durable")
			coordinator := fixture.coordinator.(*firstTrustCoordinator)
			service := newOperatorAdminV1BridgeServiceSpy()
			bridge := newOperatorAdminV1Bridge(coordinator, service, &msp04cOrdinalReader{next: 17000})
			attachOperatorAdminV1TestActionFacade(bridge)
			_, failure := bridge.openOperatorAdminV1(ctx, time.Minute)
			requireOperatorAdminV1BridgeSuccess(t, failure)
			announced := []shipapi.PairingCandidateRef{
				{CandidateRef: "target", SKI: operatorAdminV1BridgeTestSKI},
				{CandidateRef: "other", SKI: issue56SKIB, Name: "Other"},
			}
			selectTarget := func() string {
				t.Helper()
				snapshot, failure := bridge.snapshotOperatorAdminV1(ctx)
				requireOperatorAdminV1BridgeSuccess(t, failure)
				for _, row := range snapshot.discovered {
					if row.ski == operatorAdminV1BridgeTestSKI {
						selection, _, failure := bridge.selectOperatorAdminV1(ctx, row.reference, row.ski)
						requireOperatorAdminV1BridgeSuccess(t, failure)
						return selection
					}
				}
				t.Fatal("still-announced target missing from discovery")
				return ""
			}
			coordinator.visiblePairingCandidatesUpdated(announced)
			first := selectTarget()
			firstReservation := service.reservation
			if reopen {
				_, failure := bridge.closeOperatorAdminV1(ctx)
				requireOperatorAdminV1BridgeSuccess(t, failure)
				_, failure = bridge.openOperatorAdminV1(ctx, time.Minute)
				requireOperatorAdminV1BridgeSuccess(t, failure)
			}
			announced[1].Name = "Other updated"
			coordinator.visiblePairingCandidatesUpdated(announced)
			var token [32]byte
			token[0] = 77
			service.reservation = shipapi.NewPairingCandidateReservation(token)
			second := selectTarget()
			if first == second {
				t.Fatal("replacement reused the first reference")
			}
			if _, failure := bridge.connectOperatorAdminV1(ctx, first); failure != "observation_stale" {
				t.Fatalf("first selection = %q, want observation_stale", failure)
			}
			_, failure = bridge.connectOperatorAdminV1(ctx, second)
			requireOperatorAdminV1BridgeSuccess(t, failure)
			selects, connects, _, _, _, connected := service.snapshot()
			if selects != 2 || connects != 1 || connected.Matches(firstReservation) || !connected.Matches(service.reservation) {
				t.Fatalf("select/connect calls = %d/%d, used replacement = %t", selects, connects, connected.Matches(service.reservation))
			}
			snapshot, failure := bridge.snapshotOperatorAdminV1(ctx)
			requireOperatorAdminV1BridgeSuccess(t, failure)
			if len(snapshot.discovered) != 1 || snapshot.discovered[0].ski != issue56SKIB {
				t.Fatalf("discovery after connect = %#v, want only the other peer", snapshot.discovered)
			}
		})
	}
}

func TestPairingReselectRequiresExactIdentity(t *testing.T) {
	for _, test := range []struct {
		name        string
		replacement shipapi.PairingCandidateRef
	}{
		{name: "candidate reference", replacement: shipapi.PairingCandidateRef{CandidateRef: "replacement", SKI: operatorAdminV1BridgeTestSKI}},
		{name: "expected SKI", replacement: shipapi.PairingCandidateRef{CandidateRef: "original", SKI: issue56SKIB}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newMSP04BFixture(t, "commit_durable")
			coordinator := fixture.coordinator.(*firstTrustCoordinator)
			service := newOperatorAdminV1BridgeServiceSpy()
			bridge := newOperatorAdminV1Bridge(coordinator, service, &msp04cOrdinalReader{next: 18000})
			_, failure := bridge.openOperatorAdminV1(ctx, time.Minute)
			requireOperatorAdminV1BridgeSuccess(t, failure)
			selectObservation := func(candidate shipapi.PairingCandidateRef) string {
				t.Helper()
				coordinator.visiblePairingCandidatesUpdated([]shipapi.PairingCandidateRef{candidate})
				snapshot, failure := bridge.snapshotOperatorAdminV1(ctx)
				requireOperatorAdminV1BridgeSuccess(t, failure)
				if len(snapshot.discovered) != 1 {
					t.Fatalf("discovered rows = %d, want 1", len(snapshot.discovered))
				}
				_, _, failure = bridge.selectOperatorAdminV1(ctx, snapshot.discovered[0].reference, candidate.SKI)
				return failure
			}
			requireOperatorAdminV1BridgeSuccess(t, selectObservation(shipapi.PairingCandidateRef{CandidateRef: "original", SKI: operatorAdminV1BridgeTestSKI}))
			if failure := selectObservation(test.replacement); failure != "observation_stale" {
				t.Fatalf("select with changed %s = %q, want observation_stale", test.name, failure)
			}
			selects, connects, _, _, _, _ := service.snapshot()
			if selects != 1 || connects != 0 {
				t.Fatalf("service calls = %d/%d, want one select and zero connects", selects, connects)
			}
		})
	}
}

func TestPairingLogsTrustedRetryBusyConditions(t *testing.T) {
	for _, test := range []struct {
		err       error
		condition string
	}{
		{err: shipapi.ErrTrustedRemoteRetryConnected, condition: "already_connected"},
		{err: shipapi.ErrTrustedRemoteRetryBusy, condition: "transport_busy"},
	} {
		t.Run(test.condition, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(previous) })
			if got := mapOperatorAdminV1RetryError(fmt.Errorf("synthetic private identity: %w", test.err)); got != "candidate_busy" {
				t.Fatalf("busy category = %q", got)
			}
			var entry map[string]any
			if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			if len(entry) != 4 || entry["level"] != "DEBUG" || entry["msg"] != "eeBUS trusted retry refused" ||
				entry["condition"] != test.condition {
				t.Fatalf("unexpected busy log: %v", entry)
			}
		})
	}
}

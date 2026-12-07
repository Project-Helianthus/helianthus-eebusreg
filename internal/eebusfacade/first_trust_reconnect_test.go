package eebusfacade

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
)

func TestConfirmedPairingCloseKeepsRegisteredTrust(t *testing.T) {
	for _, test := range []struct {
		name       string
		registered bool
		transient  bool
	}{
		{name: "confirmed", registered: true},
		{name: "awaiting confirmation"},
		{name: "transient", registered: true, transient: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := newMSP04CRService()
			remote := msp04cSubject(912)
			ski := firstTrustNormalizedSKI(remote)
			service.expectedSKI = ski
			facade, err := newFirstTrustFacade(service, nil)
			if err != nil {
				t.Fatal(err)
			}
			connection := facade.newConnectionLocked(ski, true)
			connection.attemptClass = "pairing_authorized"
			connection.registered = test.registered
			connection.transient = test.transient
			facade.outgoingAttemptTerminated(remote, connection.generation)
			if test.registered && !test.transient {
				if !facade.connectionAlive(remote, connection.generation) {
					t.Fatal("terminal callback blocked a confirmed connection before its disconnect callback")
				}
				facade.RemoteSKIDisconnected(nil, ski)
				if got := service.eventsSnapshot(); len(got) != 0 || facade.connections[ski] != nil {
					t.Fatalf("ordinary disconnect left effects %v or a connection record", got)
				}
			} else if got := service.eventsSnapshot(); !slices.Equal(got, []string{"cancel_pairing", "disconnect"}) {
				t.Fatalf("unconfirmed pairing effects = %v", got)
			}
		})
	}
}

func TestTrustedReconnectFailureAndBackoffKeepHubTrust(t *testing.T) {
	fixture, coordinator, remote, scope := newMSP04CR2AttemptFixture(t)
	ski := firstTrustNormalizedSKI(remote)
	service := newMSP04CRService()
	service.expectedSKI = ski
	facade, err := newFirstTrustFacade(service, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	facade.ServicePairingDetailUpdate(ski, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateInitiated, nil))
	if facade.connections[ski] == nil {
		t.Fatal("trusted retry did not enter the handshake")
	}
	facade.ServicePairingDetailUpdate(ski, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateRemoteDeniedTrust, errors.New("peer refused retry")))
	state, count, delay, _ := coordinator.retryState(scope)
	if state != "BACKOFF_ACTIVE" || count != 1 || delay <= 0 {
		t.Fatalf("failed retry state = %s/%d/%s", state, count, delay)
	}
	if got := service.eventsSnapshot(); slices.Contains(got, "cancel_pairing") {
		t.Fatalf("failed reconnect withdrew trust: %v", got)
	}
	service.clearEvents()
	facade.ServicePairingDetailUpdate(ski, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateReceivedPairingRequest, nil))
	if got := service.eventsSnapshot(); len(got) == 0 || slices.ContainsFunc(got, func(event string) bool { return event != "disconnect" }) {
		t.Fatalf("inbound call during backoff did not close without withdrawing trust: %v", got)
	}
	if facade.connections[ski] != nil || !coordinator.trusted(remote) {
		t.Fatal("inbound call during backoff left a generation or changed durable trust")
	}

	fixture.clock.advanceMonotonic(delay)
	service.clearEvents()
	facade.ServicePairingDetailUpdate(ski, shipapi.NewConnectionStateDetail(shipapi.ConnectionStateReceivedPairingRequest, nil))
	if connection := facade.connections[ski]; connection == nil || !connection.retryAdmitted || connection.attemptClass != "reconnect_authorized" {
		t.Fatal("a trusted inbound retry was not admitted after backoff")
	}
	if got := service.eventsSnapshot(); len(got) != 0 {
		t.Fatalf("admitted inbound retry effects = %v", got)
	}
}

func TestPairingAdminBackoffKeepsWindowDeadlineAcrossCaptures(t *testing.T) {
	ctx := context.Background()
	fixture, coordinator, _, scope := newMSP04CR2AttemptFixture(t)
	if got := coordinator.admitRetry(ctx, scope); got != "retry_admitted" {
		t.Fatalf("retry admission = %q", got)
	}
	startedAt := fixture.clock.WallNow()
	if got := coordinator.recordRetryFailure(ctx, scope); got != "backoff_active" {
		t.Fatalf("retry failure = %q", got)
	}
	_, _, duration, _ := coordinator.retryState(scope)
	service := newOperatorAdminV1BridgeServiceSpy()
	bridge := newOperatorAdminV1Bridge(coordinator, service, &msp04cOrdinalReader{next: 1800})
	fixture.clock.changeWall(duration / 4)
	first, failure := bridge.snapshotOperatorAdminV1(ctx)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	fixture.clock.advanceMonotonic(duration / 2)
	if got := coordinator.checkpointRetry(ctx, scope); got != "checkpoint_durable" {
		t.Fatalf("checkpoint = %q", got)
	}
	fixture.clock.changeWall(duration / 2)
	second, failure := bridge.snapshotOperatorAdminV1(ctx)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if !second.capturedAt.After(first.capturedAt) {
		t.Fatal("test captures did not advance wall time")
	}
	first.capturedAt = second.capturedAt
	if !reflect.DeepEqual(first, second) {
		t.Fatal("capture changed the admin facts within the same backoff window")
	}
	want := startedAt.Add(duration)
	for _, snapshot := range []operatorAdminV1BridgeSnapshot{first, second} {
		partner := snapshot.trusted[0]
		if !partner.retryDeadline.Equal(want) || partner.retryState != "BACKOFF_ACTIVE" || partner.retryAdmitted {
			t.Fatalf("backoff = %v/%s/%t, want %v/BACKOFF_ACTIVE/false", partner.retryDeadline, partner.retryState, partner.retryAdmitted, want)
		}
	}
	_, failure = bridge.retryTrustedOperatorAdminV1(ctx, second.trusted[0].reference)
	if failure != "backoff_active" {
		t.Fatalf("mutation during backoff = %q", failure)
	}
	fixture.clock.advanceMonotonic(duration)
	third, failure := bridge.snapshotOperatorAdminV1(ctx)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	partner := third.trusted[0]
	if partner.retryState != "RETRY_READY" || !partner.retryDeadline.IsZero() || !partner.retryAdmitted {
		t.Fatalf("expired backoff = %s/%v/%t", partner.retryState, partner.retryDeadline, partner.retryAdmitted)
	}
	_, failure = bridge.retryTrustedOperatorAdminV1(ctx, partner.reference)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if _, _, calls, _, _, _ := service.snapshot(); calls != 1 {
		t.Fatalf("service retries = %d, want one after backoff", calls)
	}
}

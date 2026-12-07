package eebusfacade

import (
	"context"
	"testing"
	"time"

	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
)

func TestPairingBridgeReportsRecoveryDuringPendingConnect(t *testing.T) {
	ctx := context.Background()
	fixture := newMSP04BFixture(t, "commit_durable")
	coordinator := fixture.coordinator.(*firstTrustCoordinator)
	service := newOperatorAdminV1BridgeServiceSpy()
	bridge := newOperatorAdminV1Bridge(coordinator, service, &msp04cOrdinalReader{next: 700})
	attachOperatorAdminV1TestActionFacade(bridge)

	_, failure := bridge.openOperatorAdminV1(ctx, time.Minute)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	coordinator.visiblePairingCandidatesUpdated([]shipapi.PairingCandidateRef{{
		CandidateRef: "pending-connect", SKI: operatorAdminV1BridgeTestSKI,
	}})
	pending, failure := bridge.snapshotOperatorAdminV1(ctx)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if len(pending.discovered) != 1 {
		t.Fatal("expected one discovered peer")
	}
	ref, _, failure := bridge.selectOperatorAdminV1(ctx, pending.discovered[0].reference, operatorAdminV1BridgeTestSKI)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	started, failure := bridge.connectOperatorAdminV1(ctx, ref)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if started.outcome != "connection_started" || started.actionID == "" {
		t.Fatal("expected a pending connect action")
	}

	pending, failure = bridge.snapshotOperatorAdminV1(ctx)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if pending.status != "OPEN_EMPTY" || pending.window != "open" || pending.degraded != "" {
		t.Fatalf("pending status/window/reason = %s/%s/%s", pending.status, pending.window, pending.degraded)
	}
	if _, failure := bridge.confirmOperatorAdminV1(ctx, "", operatorAdminV1BridgeTestSKI); failure != "candidate_expired" {
		t.Fatalf("pending confirm = %q, want candidate_expired", failure)
	}

	coordinator.mu.Lock()
	coordinator.enterFirstTrustQuarantineLocked(nil)
	coordinator.mu.Unlock()

	disabled, failure := bridge.snapshotOperatorAdminV1(ctx)
	if failure != "" || disabled.status != "DISABLED" || disabled.window != "closed" || disabled.degraded != "persistence_failure" {
		t.Errorf("disabled snapshot = %s/%s/%s, failure=%q", disabled.status, disabled.window, disabled.degraded, failure)
	}
	if _, failure := bridge.confirmOperatorAdminV1(ctx, "", operatorAdminV1BridgeTestSKI); failure != "persistence_failure" {
		t.Errorf("disabled confirm = %q, want persistence_failure", failure)
	}

	bridge.closeOperatorAdminV1Bridge()
	if _, failure := bridge.snapshotOperatorAdminV1(ctx); failure != "admin_boundary_unavailable" {
		t.Errorf("closed bridge snapshot = %q, want admin_boundary_unavailable", failure)
	}
	if _, failure := bridge.confirmOperatorAdminV1(ctx, "", operatorAdminV1BridgeTestSKI); failure != "admin_boundary_unavailable" {
		t.Errorf("closed bridge confirm = %q, want admin_boundary_unavailable", failure)
	}
}

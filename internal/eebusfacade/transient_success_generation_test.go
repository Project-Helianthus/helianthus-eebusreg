package eebusfacade

import "testing"

func TestSuccessfulOutgoingRetirementPreservesTransientCandidateWithLateShipID(t *testing.T) {
	attempt := newIssue75CandidateAttempt(t)
	attempt.bindTLS()
	if got := attempt.confirm("confirm-before-complete"); got != "transient_trusted" {
		t.Fatalf("confirm = %q, want transient_trusted", got)
	}
	attempt.facade.RemoteSKIConnected(nil, attempt.remoteSKI)
	attempt.complete()
	issue75AssertSuccessfulRetirement(t, attempt.coordinator, attempt.scope, attempt.permit.Context)
	if attempt.coordinator.trusted(attempt.remote) {
		t.Fatal("candidate became durable before the peer reported its SHIP ID")
	}

	attempt.facade.ServiceShipIDUpdate(attempt.remoteSKI, "late-remote-ship-id")
	if !attempt.coordinator.trusted(attempt.remote) {
		t.Fatalf("late SHIP ID did not publish the exact durable association: %v", attempt.store.classesSnapshot())
	}
	if calls := attempt.store.classesFor("first_trust"); len(calls) != 1 {
		t.Fatalf("successful transient candidate published %d trust associations, want one", len(calls))
	}
	if got := attempt.service.unregisterCount(); got != 0 {
		t.Fatalf("durable success unregistered transient trust %d times", got)
	}
}

package eebusfacade

import (
	"testing"
	"time"
)

func TestDurableFirstTrustAdmitsTheAlreadyConnectedNativePeer(t *testing.T) {
	attempt := newIssue75CandidateAttempt(t)
	handler, err := newRuntimeServiceHandler(RuntimeConfig{Remotes: []RuntimeRemote{{SKI: attempt.remoteSKI}}},
		firstTrustNormalizedSKI(msp04cSubject(912)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	reader := newRuntimeServiceReader(handler)
	if err := reader.attachFirstTrust(attempt.facade); err != nil {
		t.Fatal(err)
	}
	if err := handler.bindTrustAdminProjection(attempt.coordinator); err != nil {
		t.Fatal(err)
	}
	var published RemoteSourceNotice
	handler.remoteUseCases = &remoteUseCases{session: handler.remoteMonitoringSession}
	handler.remoteSource = func(notice RemoteSourceNotice) { published = notice }

	attempt.bindTLS()
	if got := attempt.confirm("confirm-before-complete"); got != "transient_trusted" {
		t.Fatalf("confirm = %q, want transient_trusted", got)
	}
	reader.RemoteSKIConnected(nil, attempt.remoteSKI)
	if generation, connected := handler.remoteMonitoringSession(attempt.remoteSKI); connected || generation != 0 {
		t.Fatalf("transient candidate escaped the liveness fence: generation=%d connected=%v", generation, connected)
	}
	if published.PairingLineage != ([32]byte{}) {
		t.Fatal("transient candidate acquired publication lineage")
	}
	attempt.complete()
	reader.ServiceShipIDUpdate(attempt.remoteSKI, "completed-live-peer")
	if !attempt.coordinator.trusted(attempt.remote) {
		t.Fatal("fixture did not publish durable trust")
	}

	if generation, connected := handler.remoteMonitoringSession(attempt.remoteSKI); !connected || generation != 1 {
		t.Fatalf("durable peer did not inherit its authenticated connection: generation=%d connected=%v", generation, connected)
	}
	attempt.coordinator.mu.Lock()
	lineage := attempt.coordinator.controlView.control.associationLineage
	attempt.coordinator.mu.Unlock()
	if lineage == ([32]byte{}) || published.SKI != attempt.remoteSKI || published.Generation != 1 || published.PairingLineage != lineage {
		t.Fatalf("qualified notice did not carry the durable lineage for this peer and connection: %+v", published)
	}
	reader.RemoteSKIDisconnected(nil, attempt.remoteSKI)
	if _, connected := handler.remoteMonitoringSession(attempt.remoteSKI); connected {
		t.Fatal("disconnected peer retained admitted liveness")
	}
}

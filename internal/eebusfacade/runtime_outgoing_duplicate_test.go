package eebusfacade

import (
	"strings"
	"testing"
	"time"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
)

func TestOutgoingDialClosePreservesPartnerServedByAnotherLink(t *testing.T) {
	for _, test := range []struct {
		name             string
		reportConnection bool
		deferAdmission   bool
		differentPartner bool
		closeServingLink bool
	}{
		{name: "connected", reportConnection: true},
		{name: "before_admission", reportConnection: true, deferAdmission: true},
		{name: "no_link"},
		{name: "different_partner", reportConnection: true, differentPartner: true},
		{name: "link_already_closed", reportConnection: true, closeServingLink: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			attempt := newIssue75TrustedAttempt(t)
			service := &duplicateDialService{}
			acquisition := runtimeAcquisition{
				material:              runtimeMaterial{localSKI: strings.Repeat("12", 20)},
				outgoingAttemptBridge: attempt.bridge,
				dependencies: runtimeDependencies{
					now: time.Now,
					newService: func(RuntimeConfig, runtimeMaterial, eebusapi.ServiceReaderInterface) (runtimeService, error) {
						return service, nil
					},
				},
			}
			if err := acquisition.openService(nil); err != nil {
				t.Fatal(err)
			}
			if test.deferAdmission {
				acquisition.handler.projectionLivenessAllowed = func(string) bool { return false }
			}
			linkedSKI := attempt.remoteSKI
			if test.differentPartner {
				linkedSKI = strings.Repeat("34", 20)
			}
			if test.reportConnection {
				acquisition.reader.RemoteSKIConnected(nil, linkedSKI)
				if test.closeServingLink {
					acquisition.reader.RemoteSKIDisconnected(nil, linkedSKI)
				}
			}

			attempt.close(false)
			attempt.fixture.clock.advanceMonotonic(outgoingAttemptFallbackSettleDelay)
			attempt.scheduler.runDue()
			_, disconnects := service.counts()
			state, count, _, ok := attempt.coordinator.retryState(attempt.scope)
			served := test.reportConnection && !test.differentPartner && !test.closeServingLink
			if !served {
				if disconnects != 1 || !ok || state != "BACKOFF_ACTIVE" || count != 1 {
					t.Fatalf("unserved dial close: disconnects=%d retry=%s/%d/%t, want 1 and BACKOFF_ACTIVE/1/true", disconnects, state, count, ok)
				}
				return
			}
			if disconnects != 0 || !ok || state != "RETRY_READY" || count != 0 {
				t.Fatalf("duplicate dial close: disconnects=%d retry=%s/%d/%t, want 0 and RETRY_READY/0/true", disconnects, state, count, ok)
			}
			if _, ok := attempt.bridge.pendingFailure(attempt.remoteSKI); ok || attempt.permit.Context.Err() == nil {
				t.Fatal("duplicate dial retained a pending failure or a live attempt context")
			}
			acquisition.reader.RemoteSKIDisconnected(nil, linkedSKI)
			handle, err := attempt.bridge.Prepare(issue75SHIPRequest(attempt.remoteSKI, "peer.invalid"))
			if err != nil || handle == nil {
				t.Fatalf("prepare after serving link closes: handle=%v err=%v", handle, err)
			}
			permit, err := attempt.bridge.AuthorizeLaunch(handle)
			if err != nil || permit.Decision != shipapi.OutgoingAttemptDecisionPermit {
				t.Fatalf("authorize after serving link closes: decision=%v err=%v", permit.Decision, err)
			}
		})
	}
}

type duplicateDialService struct {
	fakeRuntimeService
	issue75LifecycleSpy
}

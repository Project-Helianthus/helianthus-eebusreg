package eebusruntime

import (
	"context"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestPowerLimitCallBoundUsesRegisteredOwners(t *testing.T) {
	evse := publishRouterEVSE(t, "1")
	pv := publishRouterPV(t, "asset:site:solar", "binding:solar:01", "source-epoch:solar:01", "1")
	capture := &routerCapture{cuts: map[string]semdriver.SemanticCut{
		evse.asset: routerCut(evse),
		pv.asset:   routerCut(pv),
	}}
	router, err := call.NewRouter(call.Config{
		Capture: capture, Owner: call.NewIntentOwner("runtime:power-limit"),
		Now: func() time.Time { return time.Unix(1_700_000_000, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		use             operations.UseCase
		plant           routerPlant
		addressed       string
		wireWatts       int64
		verifyActivated func(semdriver.Dispatch) bool
	}{
		{operations.UseCaseConsumption, evse, "resource:evse:01", 11000,
			func(d semdriver.Dispatch) bool { return routerAmperes(d, "15") }},
		{operations.UseCaseProduction, pv, pv.resource, -5000,
			func(d semdriver.Dispatch) bool { return routerWatts(d, 5000) }},
	} {
		t.Run(string(fixture.use), func(t *testing.T) {
			port := router.ScopeOf(call.Scope{
				Instance: "session:power-limit", Generation: 1, Producer: routerNode(fixture.plant.resource),
			})
			executor := &routerExec{}
			remove, err := port.RegisterExecutor(routerRoute(fixture.plant), executor)
			if err != nil {
				t.Fatal(err)
			}
			defer remove()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			relay := operations.NewRelay()
			cut := routerMeasure(fixture.plant.snapshot)
			activated, err := relay.CallBoundLimit(ctx, port, cut, fixture.addressed, fixture.use,
				operations.LimitWrite{Active: true, WireWatts: fixture.wireWatts})
			if err != nil || activated.Reply != operations.ReplyACK || executor.count() != 1 || !fixture.verifyActivated(executor.last()) {
				t.Fatalf("activation: %+v %v, dispatched %d", activated, err, executor.count())
			}
			if executor.last().Request.Timeout != 0 {
				t.Fatalf("owner received a manufactured timeout: %+v", executor.last())
			}
			released, err := relay.CallBoundLimit(ctx, port, cut, fixture.addressed, fixture.use, operations.LimitWrite{})
			if err != nil || released.Reply != operations.ReplyACK || executor.count() != 2 || !routerRelease(executor.last(), fixture.plant.argument) {
				t.Fatalf("release: %+v %v, dispatched %d", released, err, executor.count())
			}
			cancel()
			cancelled, err := relay.CallBoundLimit(ctx, port, cut, fixture.addressed, fixture.use, operations.LimitWrite{})
			if err != nil || !cancelled.Held || executor.count() != 2 {
				t.Fatalf("cancelled call reached owner: %+v %v, dispatched %d", cancelled, err, executor.count())
			}
		})
	}
}

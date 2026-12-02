package operations

import (
	"context"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestPowerLimitCallBoundAndPeerUseDistinctLifetimes(t *testing.T) {
	capture := measureCapture(publishPV(t, pvSpec{}), "1000")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ops := &ownerTransitionPort{}
	relay := NewRelay()
	active := LimitWrite{Active: true, WireWatts: -815}
	outcome, err := relay.CallBoundLimit(ctx, ops, capture, plantInverter, UseCaseProduction, active)
	if err != nil || outcome.Reply != ReplyACK || len(ops.local) != 1 || len(ops.peer) != 0 {
		t.Fatalf("local activation: %+v %v, local %d peer %d", outcome, err, len(ops.local), len(ops.peer))
	}
	if req := ops.local[0]; req.Timeout != 0 || req.Arguments[0].Value.Kind != semreg.ValueQuantity || ops.localCtx != ctx {
		t.Fatalf("call-bound request did not retain the caller lifetime: %+v", req)
	}
	approval := time.Now().Add(time.Minute)
	outcome, err = relay.PeerLimit(ctx, ops, capture, plantInverter, UseCaseProduction, active, approval)
	if err != nil || outcome.Reply != ReplyACK || len(ops.local) != 1 || len(ops.peer) != 1 || ops.peer[0].Timeout <= 0 {
		t.Fatalf("peer activation: %+v %v, local %d peer %d", outcome, err, len(ops.local), len(ops.peer))
	}
	outcome, err = relay.CallBoundLimit(ctx, ops, capture, plantInverter, UseCaseProduction, LimitWrite{})
	if err != nil || outcome.Reply != ReplyACK || len(ops.local) != 2 {
		t.Fatalf("local release: %+v %v", outcome, err)
	}
	release := ops.local[1].Arguments[0].Value
	if release.Kind != semreg.ValueBoolean || release.Boolean == nil || *release.Boolean {
		t.Fatalf("wrong release argument: %+v", release)
	}
}

func TestPowerLimitCallBoundRejectsUnownedLifetimes(t *testing.T) {
	capture := measureCapture(publishPV(t, pvSpec{}), "1000")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	timed, stop := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(stop)
	ops := &ownerTransitionPort{}
	for name, ctx := range map[string]context.Context{
		"uncancellable": context.Background(), "cancelled": cancelled, "deadline": timed,
	} {
		t.Run(name, func(t *testing.T) {
			outcome, err := NewRelay().CallBoundLimit(ctx, ops, capture, plantInverter, UseCaseProduction, LimitWrite{})
			if err != nil || !outcome.Held || len(ops.local) != 0 || len(ops.peer) != 0 {
				t.Fatalf("wrong lifetime reached the native owner: %+v %v", outcome, err)
			}
		})
	}
}

func TestPowerLimitNextTransitionTracksChronology(t *testing.T) {
	at := baseTime()
	service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseProduction, 815, "synthetic-inverter", at)
	assertNext := func(delta time.Duration) {
		t.Helper()
		next, ok := service.NextTransition()
		if !ok || !next.Equal(at.Add(delta)) {
			t.Fatalf("next transition %v %v, want %v", next, ok, at.Add(delta))
		}
	}
	assertNext(120 * time.Second)
	sendHeartbeat(t, service, at.Add(time.Second))
	acceptActive(t, service, at.Add(2*time.Second), activeWire(UseCaseProduction), time.Minute)
	assertNext(62 * time.Second)
	expired, err := service.Observe(at.Add(62 * time.Second))
	if err != nil || !expired.Release || expired.State != StateUnlimitedControlled {
		t.Fatalf("wrong expiry %+v %v", expired, err)
	}
	assertNext(121 * time.Second)
	failsafe, err := service.Observe(at.Add(121 * time.Second))
	if err != nil || failsafe.State != StateFailsafe || failsafe.Obligation.Watts != 815 {
		t.Fatalf("wrong heartbeat-loss obligation %+v %v", failsafe, err)
	}
	assertNext(121*time.Second + 2*time.Hour)
	sendHeartbeat(t, service, at.Add(122*time.Second))
	assertNext(242 * time.Second)
	if _, err := service.Observe(at.Add(242 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, ok := service.NextTransition(); ok {
		t.Fatal("an autonomous state requested another timer")
	}
}

type ownerTransitionPort struct {
	localCtx context.Context
	local    []semdriver.OperationRequest
	peer     []semdriver.OperationRequest
}

func (p *ownerTransitionPort) Invoke(_ context.Context, req semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.peer = append(p.peer, req)
	return semdriver.OperationResult{Status: "protocol_ack", Delivery: operation.DeliverySent}, nil
}

func (p *ownerTransitionPort) InvokeCallBound(ctx context.Context, req semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.localCtx = ctx
	p.local = append(p.local, req)
	return semdriver.OperationResult{Status: "protocol_ack", Delivery: operation.DeliverySent}, nil
}

func TestPowerLimitOwnerKeyFencesReplacement(t *testing.T) {
	original := measureCapture(publishPV(t, pvSpec{generation: "1"}), "1000")
	replacement := measureCapture(publishPV(t, pvSpec{generation: "2"}), "1000")
	old, admitted := original.PowerLimitOwnerKey(plantInverter, UseCaseProduction)
	next, replaced := replacement.PowerLimitOwnerKey(plantInverter, UseCaseProduction)
	if !admitted || !replaced || old == next {
		t.Fatalf("replacement inherited owner identity: admitted %t %t, same %t", admitted, replaced, old == next)
	}
}

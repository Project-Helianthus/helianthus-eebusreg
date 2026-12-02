package eebusruntime

import (
	"context"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestPowerLimitOwnerTimerReleasesWithoutPeerTraffic(t *testing.T) {
	start := time.Now().Add(-time.Second)
	service := openTimerTestService(t, start)
	acceptTimerTestLimit(t, service, start, 10*time.Millisecond)
	dispatched := make(chan operations.LimitWrite, 1)
	limit := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		dispatched <- write
		return operations.Outcome{Reply: operations.ReplyACK}, nil
	})
	limit.owned = true
	limit.startTimer()
	select {
	case write := <-dispatched:
		if write.Active || write.WireWatts != 0 {
			t.Fatalf("expiry was not a release: %+v", write)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an accepted expiry needed another inbound message")
	}
}

func TestPowerLimitOwnerHeartbeatLossAndFailsafeRelease(t *testing.T) {
	start := time.Unix(1000, 0)
	service := openTimerTestService(t, start)
	acceptTimerTestLimit(t, service, start, 0)
	var dispatched []operations.LimitWrite
	limit := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		dispatched = append(dispatched, write)
		return operations.Outcome{Reply: operations.ReplyACK}, nil
	})
	limit.owned = true
	lost := start.Add(120 * time.Second)
	limit.reconcileLocked(lost.Add(-time.Nanosecond))
	if len(dispatched) != 0 {
		t.Fatalf("dispatch before heartbeat absence: %+v", dispatched)
	}
	limit.reconcileLocked(lost)
	limit.reconcileLocked(lost.Add(time.Second))
	if len(dispatched) != 1 || !dispatched[0].Active || dispatched[0].WireWatts != -815 {
		t.Fatalf("heartbeat loss did not apply production failsafe once: %+v", dispatched)
	}
	limit.reconcileLocked(lost.Add(2 * time.Hour))
	if len(dispatched) != 2 || dispatched[1].Active {
		t.Fatalf("failsafe timer did not release: %+v", dispatched)
	}
}

func TestPowerLimitOwnerTimerRetirementCancelsDispatch(t *testing.T) {
	start := time.Now().Add(-time.Second)
	service := openTimerTestService(t, start)
	acceptTimerTestLimit(t, service, start, 10*time.Millisecond)
	entered, stopped := make(chan struct{}), make(chan struct{})
	limit := timerTestBinding(t, service, func(ctx context.Context, _ operations.LimitWrite) (operations.Outcome, error) {
		close(entered)
		<-ctx.Done()
		close(stopped)
		return operations.Outcome{Held: true}, nil
	})
	limit.owned = true
	limit.startTimer()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("owner dispatch did not start")
	}
	limit.retire()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("retiring resource did not cancel its call-bound dispatch")
	}
}

func TestPowerLimitOwnerTimerCannotReleaseAnUnownedLimit(t *testing.T) {
	start := time.Unix(1000, 0)
	limit := timerTestBinding(t, openTimerTestService(t, start), func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		t.Fatalf("unowned init limit reached the executor: %+v", write)
		return operations.Outcome{}, nil
	})
	limit.reconcileLocked(start.Add(120 * time.Second))
}

func openTimerTestService(t *testing.T, at time.Time) *operations.Service {
	t.Helper()
	fallback := int64(815)
	service, err := operations.Open(t.TempDir(), "resource:fixture", operations.UseCaseProduction, operations.Source{Declared: &fallback}, at)
	if err != nil || !service.Started() {
		t.Fatalf("open timer service: %v", err)
	}
	return service
}

func acceptTimerTestLimit(t *testing.T, service *operations.Service, at time.Time, duration time.Duration) {
	t.Helper()
	if _, err := service.Heartbeat(at); err != nil {
		t.Fatal(err)
	}
	decision, err := service.WriteLimit(at, operations.LimitWrite{
		Active: true, WireWatts: -3000, Duration: duration,
		Route: func() operations.RouteResult { return operations.RouteResultProtocolAck },
	})
	if err != nil || decision.Reply != operations.ReplyACK {
		t.Fatalf("accept fixture limit: %+v %v", decision, err)
	}
}

func timerTestBinding(t *testing.T, service *operations.Service, owner powerLimitOwnerWrite) *boundPowerLimit {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &boundPowerLimit{
		powerLimitMachine: &powerLimitMachine{service: service},
		kind:              eebusfacade.PowerLimitKindProduction,
		owner:             owner,
		ctx:               ctx,
		cancel:            cancel,
	}
}

func TestPowerLimitOwnerTimerRetainsRevokedCutDecisionForReplacement(t *testing.T) {
	start := time.Unix(1000, 0)
	service := openTimerTestService(t, start)
	acceptTimerTestLimit(t, service, start, time.Minute)
	var staleCalls, freshCalls int
	stale := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		staleCalls++
		if write.Active {
			t.Fatal("an expired limit was still active")
		}
		return operations.Outcome{Held: true}, nil
	})
	stale.owned = true
	expired := start.Add(time.Minute)
	stale.reconcileLocked(expired)
	stale.reconcileLocked(expired.Add(time.Second))
	if staleCalls != 1 || stale.pending == nil {
		t.Fatalf("revoked cut replayed locally or lost the pending transition: %d", staleCalls)
	}
	fresh := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		freshCalls++
		if write.Active {
			t.Fatal("the fresh cut did not receive a release")
		}
		return operations.Outcome{Reply: operations.ReplyACK}, nil
	})
	fresh.powerLimitMachine = stale.powerLimitMachine
	fresh.reconcileLocked(expired.Add(2 * time.Second))
	if freshCalls != 1 || fresh.pending != nil {
		t.Fatalf("fresh owner did not settle the earlier release: %d", freshCalls)
	}
}

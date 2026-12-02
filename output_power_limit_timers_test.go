package eebusruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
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
	reconcileTimerTest(limit, lost.Add(-time.Nanosecond))
	if len(dispatched) != 0 {
		t.Fatalf("dispatch before heartbeat absence: %+v", dispatched)
	}
	reconcileTimerTest(limit, lost)
	reconcileTimerTest(limit, lost.Add(time.Second))
	if len(dispatched) != 1 || !dispatched[0].Active || dispatched[0].WireWatts != -815 {
		t.Fatalf("heartbeat loss did not apply production failsafe once: %+v", dispatched)
	}
	reconcileTimerTest(limit, lost.Add(2*time.Hour))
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
	reconcileTimerTest(limit, start.Add(120*time.Second))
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
		return operations.Outcome{Delivery: operation.DeliveryNotSent}, errors.New("owner unavailable")
	})
	stale.owned = true
	expired := start.Add(time.Minute)
	reconcileTimerTest(stale, expired)
	reconcileTimerTest(stale, expired.Add(time.Second))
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
	reconcileTimerTest(fresh, expired.Add(2*time.Second))
	if freshCalls != 1 || fresh.pending != nil {
		t.Fatalf("fresh owner did not settle the earlier release: %d", freshCalls)
	}
}

func reconcileTimerTest(limit *boundPowerLimit, at time.Time) {
	limit.mu.Lock()
	defer limit.mu.Unlock()
	limit.reconcileLocked(at)
}

func TestPowerLimitOwnerStalledTimerAllowsHeartbeatAndFinitePeerWrite(t *testing.T) {
	now := time.Now()
	service := openTimerTestService(t, now.Add(-time.Second))
	entered, stopped := make(chan struct{}), make(chan struct{})
	limit := timerTestBinding(t, service, func(ctx context.Context, _ operations.LimitWrite) (operations.Outcome, error) {
		close(entered)
		<-ctx.Done()
		close(stopped)
		return operations.Outcome{Delivery: operation.DeliveryNotSent}, ctx.Err()
	})
	limit.queueFailsafe(service.Obligation(), limit.kind)
	limit.write = func(_ operations.LimitWrite, deadline time.Time) (operations.Outcome, error) {
		select {
		case <-stopped:
			return operations.Outcome{Result: operations.RouteResultProtocolAck}, nil
		case <-time.After(time.Until(deadline)):
			return operations.Outcome{}, errors.New("peer approval expired")
		}
	}
	limit.startTimer()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("startup failsafe never reached the owner")
	}

	done := make(chan struct{})
	go func() {
		limit.handle(eebusfacade.PowerLimitEvent{Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("heartbeat was blocked by the local call")
	}
	deadline := time.Now().Add(time.Second)
	answer := limit.handle(eebusfacade.PowerLimitEvent{
		Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalLimit,
		ActivePresent: true, Active: true, Watts: -3000, WriteApprovalDeadline: deadline,
	})
	if !answer.Approve || !time.Now().Before(deadline) {
		t.Fatalf("finite peer request did not settle on time: %+v", answer)
	}
}

func TestPowerLimitOwnerShortenedFailsafeDispatchesRelease(t *testing.T) {
	now := time.Now()
	start := now.Add(-130 * time.Minute)
	service := openTimerTestService(t, start)
	if _, err := service.Heartbeat(start); err != nil {
		t.Fatal(err)
	}
	if decision, err := service.WriteFailsafeDuration(start, 3*time.Hour); err != nil || decision.Reply != operations.ReplyACK {
		t.Fatalf("set three-hour fixture failsafe: %+v %v", decision, err)
	}
	acceptTimerTestLimit(t, service, start, 0)
	dispatched := make(chan operations.LimitWrite, 2)
	limit := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		dispatched <- write
		return operations.Outcome{Reply: operations.ReplyACK}, nil
	})
	reconcileTimerTest(limit, start.Add(120*time.Second))
	if write := <-dispatched; !write.Active {
		t.Fatalf("failed to establish owned failsafe: %+v", write)
	}
	limit.handle(eebusfacade.PowerLimitEvent{Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	answer := limit.handle(eebusfacade.PowerLimitEvent{
		Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalFailsafeDuration,
		Duration: 2 * time.Hour, Changeable: true,
	})
	if !answer.Approve {
		t.Fatalf("shorter failsafe duration was rejected: %+v", answer)
	}
	select {
	case write := <-dispatched:
		if write.Active {
			t.Fatalf("shortened failsafe did not release: %+v", write)
		}
	case <-time.After(time.Second):
		t.Fatal("shortened failsafe did not dispatch")
	}
}

func TestPowerLimitOwnerUncertainPeerActivationRetainsReleaseOwnership(t *testing.T) {
	for _, delivery := range []operation.DeliveryState{operation.DeliveryNotSent, operation.DeliverySent, operation.DeliveryUnknown} {
		t.Run(string(delivery), func(t *testing.T) {
			start := time.Now().Add(-time.Second)
			service := openTimerTestService(t, start)
			if _, err := service.Heartbeat(start); err != nil {
				t.Fatal(err)
			}
			var releases int
			limit := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
				if write.Active {
					return operations.Outcome{Delivery: operation.DeliveryNotSent}, errors.New("failsafe executor unavailable")
				}
				releases++
				return operations.Outcome{Reply: operations.ReplyACK}, nil
			})
			limit.write = func(_ operations.LimitWrite, _ time.Time) (operations.Outcome, error) {
				return operations.Outcome{Delivery: delivery, Result: operations.RouteResultUnknown}, nil
			}
			answer := limit.handle(eebusfacade.PowerLimitEvent{
				Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalLimit,
				Active: true, ActivePresent: true, Watts: -3000,
				WriteApprovalDeadline: time.Now().Add(time.Second),
			})
			if !answer.Answered || answer.Approve {
				t.Fatalf("uncertain peer write was not NACKed: %+v", answer)
			}
			lost := start.Add(120 * time.Second)
			reconcileTimerTest(limit, lost)
			reconcileTimerTest(limit, lost.Add(2*time.Hour))
			want := 1
			if delivery == operation.DeliveryNotSent {
				want = 0
			}
			if releases != want {
				t.Fatalf("release dispatches = %d, want %d", releases, want)
			}
		})
	}
}

func TestPowerLimitOwnerExpiryInterruptsSupersededActiveCall(t *testing.T) {
	start := time.Unix(1000, 0)
	service := openTimerTestService(t, start)
	entered, finished := make(chan struct{}), make(chan struct{})
	var releases int
	limit := timerTestBinding(t, service, func(ctx context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		if !write.Active {
			releases++
			return operations.Outcome{Reply: operations.ReplyACK}, nil
		}
		close(entered)
		<-ctx.Done()
		return operations.Outcome{Delivery: operation.DeliveryUnknown}, ctx.Err()
	})
	limit.queueFailsafe(service.Obligation(), limit.kind)
	go func() {
		reconcileTimerTest(limit, start)
		close(finished)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("startup failsafe never reached the owner")
	}
	expiry := start.Add(120 * time.Second)
	reconcileTimerTest(limit, expiry)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("expiry did not cancel the superseded active call")
	}
	reconcileTimerTest(limit, expiry)
	if releases != 1 {
		t.Fatalf("release dispatches = %d, want 1", releases)
	}
}

func TestPowerLimitOwnerAcceptedFailsafePowerUpdatesActiveObligation(t *testing.T) {
	for _, state := range []operations.State{operations.StateInit, operations.StateFailsafe} {
		t.Run(string(state), func(t *testing.T) {
			start := time.Now().Add(-time.Second)
			if state == operations.StateFailsafe {
				start = start.Add(-120 * time.Second)
			}
			service := openTimerTestService(t, start)
			dispatched := make(chan operations.LimitWrite, 4)
			limit := timerTestBinding(t, service, func(_ context.Context, write operations.LimitWrite) (operations.Outcome, error) {
				dispatched <- write
				return operations.Outcome{Reply: operations.ReplyACK}, nil
			})
			if state == operations.StateInit {
				limit.queueFailsafe(service.Obligation(), limit.kind)
				reconcileTimerTest(limit, start)
			} else {
				acceptTimerTestLimit(t, service, start, 0)
				reconcileTimerTest(limit, start.Add(120*time.Second))
			}
			assertTimerTestPower(t, dispatched, -815)
			limit.startTimer()
			limit.handle(eebusfacade.PowerLimitEvent{Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
			for _, event := range []eebusfacade.PowerLimitEvent{
				{Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalFailsafeLimit, Watts: 900, Changeable: true},
				{Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalFailsafePair, Watts: 950, Duration: 4 * time.Hour, Changeable: true},
			} {
				if answer := limit.handle(event); !answer.Approve {
					t.Fatalf("configuration was rejected: %+v", answer)
				}
				assertTimerTestPower(t, dispatched, -int64(event.Watts))
			}
		})
	}
}

func assertTimerTestPower(t *testing.T, dispatched <-chan operations.LimitWrite, watts int64) {
	t.Helper()
	select {
	case write := <-dispatched:
		if !write.Active || write.WireWatts != watts {
			t.Fatalf("failsafe dispatch = %+v, want %d W", write, watts)
		}
	case <-time.After(time.Second):
		t.Fatalf("failsafe dispatch of %d W was not received", watts)
	}
}

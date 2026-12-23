package eebusruntime

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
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

const (
	deviceChargerResource  = "resource:evse:01"
	deviceInverterResource = "resource:inverter:plant"
)

type DeviceValue struct{ Fact, Value, Unit string }

type DevicePowerLimitFixture struct {
	Binding *OutputBinding
	runtime *monitoringNodeRuntime
	port    *expiryPort
	feed    *expiryFeed
}

func NewDevicePowerLimitFixture(t *testing.T, directory string) *DevicePowerLimitFixture {
	t.Helper()
	service := newConfiguredOutputService(t, 4711, "0123456789abcdef0123456789abcdef")
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &monitoringNodeRuntime{node: node}
	binding, err := NewOutputBinding(runtime, directory)
	if err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	port := &expiryPort{callBound: make(chan expiryCall, 8), calls: make(chan expiryCall, 8)}
	feed := &expiryFeed{ctx: parent, port: port, relay: operations.NewRelay(), captures: map[string]operations.Capture{}}
	binding.RetainSession(deadlineOwnerFeed{feed}, nil)
	return &DevicePowerLimitFixture{Binding: binding, runtime: runtime, port: port, feed: feed}
}

func deviceValueFacts(plant string, values []DeviceValue) []semreg.FactCandidate {
	resource, binding, source, epoch := deviceChargerResource, "binding:driver:01", "source:driver:01", "source-epoch:driver:01"
	if plant == deviceInverterResource {
		resource, binding, source, epoch = deviceInverterResource, "binding:plant:01", "source:plant:01", "source-epoch:plant:01"
	}
	facts := make([]semreg.FactCandidate, 0, len(values))
	for _, value := range values {
		pack, dimension := "helianthus.pack.energy_management", "energy.dimension.subject"
		switch {
		case strings.HasPrefix(value.Fact, "evse."):
			pack, dimension = "helianthus.pack.evse", "evse.dimension.evse"
		case strings.HasPrefix(value.Fact, "pv."):
			pack, dimension = "helianthus.pack.pv", "pv.dimension.inverter"
		}
		fact := routerMeasuredFact("candidate:device:"+value.Fact, value.Fact, dimension, resource, value.Value, value.Unit, binding, source, epoch, "1")
		fact.Key.PackID = semreg.DefinitionID(pack)
		facts = append(facts, fact)
	}
	return sortRouterFacts(facts)
}

func sortRouterFacts(facts []semreg.FactCandidate) []semreg.FactCandidate {
	slices.SortFunc(facts, compareRouterFacts)
	return facts
}

func compareRouterFacts(left, right semreg.FactCandidate) int {
	return strings.Compare(string(left.CandidateID), string(right.CandidateID))
}

func (f *DevicePowerLimitFixture) ApplyCharger(t *testing.T, measured bool, values ...DeviceValue) []string {
	t.Helper()
	facts := deviceValueFacts(deviceChargerResource, values)
	if measured {
		for _, fact := range routerPhaseFacts("binding:driver:01", "source:driver:01", "source-epoch:driver:01", "1") {
			if fact.Key.FactID == "evse.ac.voltage" {
				number := routerDecimal("235")
				fact.Value.Quantity.Number = number
			}
			facts = append(facts, fact)
		}
	}
	f.feed.captures[deviceChargerResource] = routerMeasure(publishRouterEVSE(t, "1", sortRouterFacts(facts)).snapshot)
	f.Binding.Apply(LensResult{Family: "charger", ResourceID: deviceChargerResource, LensAdmitted: true, RuntimeEnabled: true})
	return f.Binding.MonitoringLoss(deviceChargerResource)
}

func (f *DevicePowerLimitFixture) ApplyInverter(t *testing.T, values ...DeviceValue) []string {
	t.Helper()
	plant := publishRouterPV(t, "asset:site:plant", "binding:plant:01", "source-epoch:plant:01", "1", deviceValueFacts(deviceInverterResource, values)...)
	f.feed.captures[deviceInverterResource] = routerMeasure(plant.snapshot)
	f.Binding.Apply(LensResult{Family: "inverter", ResourceID: deviceInverterResource, LensAdmitted: true, RuntimeEnabled: true,
		Facts: []LensFact{{Element: "pv.ac.aggregate_active_power", Unit: "unit.watt", Value: LensValue{Kind: "quantity", Coefficient: "1", Exponent: 3}}}})
	return f.Binding.MonitoringLoss(deviceInverterResource)
}

func (f *DevicePowerLimitFixture) limit(t *testing.T, resource string) *boundPowerLimit {
	t.Helper()
	limit, _ := f.Binding.byResource[resource].powerLimit.(*boundPowerLimit)
	if limit == nil {
		t.Fatalf("no power limit on %s: %v", resource, f.Binding.MonitoringLoss(resource))
	}
	t.Cleanup(limit.retire)
	return limit
}

// ReapplyDuringFailsafeWrite records a heartbeat and re-applies the charger's
// source after the service has stored a peer's failsafe value and before the
// node commits it. The returned function reports the stored watts and the number
// of overlaps.
func (f *DevicePowerLimitFixture) ReapplyDuringFailsafeWrite(t *testing.T) func() (int64, int) {
	t.Helper()
	limit := f.limit(t, deviceChargerResource)
	limit.handle(eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	source, _ := f.feed.captures[deviceChargerResource].PowerLimitSource(deviceChargerResource, operations.UseCaseConsumption, nil)
	source.Surface, source.Address = f.runtime.node, limit.address
	var overlaps atomic.Int32
	held := limit.service.Failsafe()
	err := f.runtime.node.ServeConfiguredPowerLimit(limit.address, limit.kind, func(event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
		answer := limit.handle(event)
		if event.Signal != eebusfacade.PowerLimitSignalHeartbeat {
			limit.refresh(source, limit.kind, true)
			overlaps.Add(1)
		}
		return answer
	}, eebusfacade.PowerLimitConfiguration{Watts: float64(held.Watts), Duration: held.Duration})
	if err != nil {
		t.Fatal(err)
	}
	return func() (int64, int) { return limit.service.Failsafe().Watts, int(overlaps.Load()) }
}

func (f *DevicePowerLimitFixture) assertNothingSent(t *testing.T, resource string) {
	t.Helper()
	limit := f.limit(t, resource)
	limit.mu.Lock()
	defer limit.mu.Unlock()
	if limit.pending != nil || limit.inFlight != nil || limit.attempted != nil || len(f.port.callBound) != 0 || len(f.port.calls) != 0 {
		t.Fatalf("a write was queued or sent before the peer wrote: pending %+v, attempted %+v", limit.pending, limit.attempted)
	}
}

func (f *DevicePowerLimitFixture) assertSentAmperes(t *testing.T, amperes string) {
	t.Helper()
	call := expiryReceive(t, f.port.callBound)
	if !routerAmperes(semdriver.Dispatch{Request: call.request}, amperes) {
		t.Fatalf("sent %+v, want %s A", call.request.Arguments, amperes)
	}
}

var configuredSixteen = DeviceValue{"evse.limit.configured_current", "16", "unit.ampere"}

func TestOutputBindingPowerLimitFromConfiguredCurrentSendsNothing(t *testing.T) {
	for name, measured := range map[string]bool{"configured current only": false, "measured 235 V": true} {
		t.Run(name, func(t *testing.T) {
			fixture := NewDevicePowerLimitFixture(t, t.TempDir())
			for range 2 {
				fixture.ApplyCharger(t, measured, configuredSixteen)
				address := fixture.Binding.EntityAddress(deviceChargerResource)
				if !powerLimitAnnounced(fixture.runtime.node, address, eebusfacade.PowerLimitKindConsumption) {
					t.Fatalf("LPC missing: %v", fixture.Binding.MonitoringLoss(deviceChargerResource))
				}
				limit := fixture.limit(t, deviceChargerResource)
				if failsafe := limit.service.Failsafe(); failsafe.Watts != 11040 || failsafe.Duration != 2*time.Hour {
					t.Fatalf("failsafe = %+v", failsafe)
				}
				fixture.assertNothingSent(t, deviceChargerResource)
				limit.handle(eebusfacade.PowerLimitEvent{Address: address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
				fixture.assertNothingSent(t, deviceChargerResource)
			}
		})
	}
}

func TestOutputBindingPowerLimitNominalAboveConfiguredCurrentSendsNothing(t *testing.T) {
	fixture := NewDevicePowerLimitFixture(t, t.TempDir())
	fixture.ApplyCharger(t, true, configuredSixteen, DeviceValue{"energy.nameplate.consumption_nominal_maximum", "11040", "unit.watt"})
	if failsafe := fixture.limit(t, deviceChargerResource).service.Failsafe(); failsafe.PowerOrigin != operations.OriginNominal {
		t.Fatalf("failsafe = %+v", failsafe)
	}
	fixture.assertNothingSent(t, deviceChargerResource)
}

func TestOutputBindingPowerLimitPeerValueWinsAfterRestart(t *testing.T) {
	directory := t.TempDir()
	first := NewDevicePowerLimitFixture(t, directory)
	first.ApplyCharger(t, true, configuredSixteen)
	limit := first.limit(t, deviceChargerResource)
	event := eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat}
	limit.handle(event)
	event.Signal, event.Watts, event.Changeable = eebusfacade.PowerLimitSignalFailsafeLimit, 7755, true
	event.WriteApprovalDeadline = time.Now().Add(10 * time.Second)
	if answer := limit.handle(event); !answer.Approve {
		t.Fatalf("peer failsafe refused: %+v", answer)
	}
	first.assertSentAmperes(t, "11")
	restarted := NewDevicePowerLimitFixture(t, directory)
	restarted.ApplyCharger(t, true, configuredSixteen)
	failsafe := restarted.limit(t, deviceChargerResource).service.Failsafe()
	if failsafe.Watts != 7755 || failsafe.PowerOrigin != operations.OriginEnergyGuard {
		t.Fatalf("failsafe after restart = %+v", failsafe)
	}
	restarted.assertSentAmperes(t, "11")
}

func TestOutputBindingPowerLimitStartsAndFollowsALateDeviceValue(t *testing.T) {
	fixture := NewDevicePowerLimitFixture(t, t.TempDir())
	loss := fixture.ApplyCharger(t, true)
	reason := "power limit preconfiguration missing for EVSE resource:evse:01: no consumption failsafe limit, nominal maximum or configured current with connector phases; set -eebus-power-limit-fallbacks consumption:<watts>:resource:evse:01"
	if !slices.Contains(loss, reason) {
		t.Fatalf("loss = %v", loss)
	}
	address := fixture.Binding.EntityAddress(deviceChargerResource)
	if address == "" || powerLimitAnnounced(fixture.runtime.node, address, eebusfacade.PowerLimitKindConsumption) {
		t.Fatal("charger without a value must stay without a limit use case")
	}
	fixture.ApplyCharger(t, true, configuredSixteen)
	machine := fixture.limit(t, deviceChargerResource).powerLimitMachine
	fixture.assertNothingSent(t, deviceChargerResource)
	fixture.ApplyCharger(t, true, configuredSixteen, DeviceValue{"energy.limit.consumption_failsafe_power", "7755", "unit.watt"},
		DeviceValue{"energy.limit.consumption_failsafe_duration_minimum", "10800", "unit.second"})
	limit := fixture.limit(t, deviceChargerResource)
	failsafe := limit.service.Failsafe()
	if limit.powerLimitMachine != machine || failsafe.Watts != 7755 || failsafe.Duration != 3*time.Hour || failsafe.PowerOrigin != operations.OriginDevice {
		t.Fatalf("failsafe = %+v", failsafe)
	}
	if !powerLimitAnnounced(fixture.runtime.node, address, eebusfacade.PowerLimitKindConsumption) {
		t.Fatal("republished charger lost its limit use case")
	}
	fixture.assertSentAmperes(t, "11")
}

func TestOutputBindingPowerLimitWithoutAnyValueKeepsMonitoring(t *testing.T) {
	fixture := NewDevicePowerLimitFixture(t, t.TempDir())
	loss := fixture.ApplyInverter(t)
	reason := "power limit preconfiguration missing for inverter resource:inverter:plant: no production failsafe limit or nominal maximum; set -eebus-power-limit-fallbacks production:<watts>:resource:inverter:plant"
	if !slices.Contains(loss, reason) {
		t.Fatalf("loss = %v", loss)
	}
	address := fixture.Binding.EntityAddress(deviceInverterResource)
	if powerLimitAnnounced(fixture.runtime.node, address, eebusfacade.PowerLimitKindProduction) {
		t.Fatal("LPP announced without a value")
	}
	if !fixture.runtime.node.HasUseCaseSupport(address, "Inverter", "monitoringOfInverter") ||
		!fixture.runtime.node.HasUseCaseSupport(address, "MonitoredUnit", "monitoringOfPowerConsumption") {
		t.Fatal("monitoring use cases are not announced as before")
	}
}

type limitDirection struct {
	name, resource, nominalFact, failsafeFact string
}

var limitDirections = []limitDirection{
	{"production", deviceInverterResource, "energy.nameplate.production_nominal_maximum", "energy.limit.production_failsafe_power"},
	{"consumption", deviceChargerResource, "energy.nameplate.consumption_nominal_maximum", "energy.limit.consumption_failsafe_power"},
}

// apply publishes one watt value of the resource, or none where fact is empty.
func (d limitDirection) apply(t *testing.T, fixture *DevicePowerLimitFixture, fact, watts string) *boundPowerLimit {
	t.Helper()
	var values []DeviceValue
	if fact != "" {
		values = []DeviceValue{{fact, watts, "unit.watt"}}
	}
	if d.resource == deviceChargerResource {
		fixture.ApplyCharger(t, true, values...)
	} else {
		fixture.ApplyInverter(t, values...)
	}
	return fixture.limit(t, d.resource)
}

func (d limitDirection) writeLimit(t *testing.T, fixture *DevicePowerLimitFixture, limit *boundPowerLimit, active bool) {
	t.Helper()
	fixture.port.status = operations.RouteResultProtocolAck
	fixture.port.outcomes = make(chan operations.Outcome, 1)
	event := eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat}
	limit.handle(event)
	event.Signal, event.Active, event.ActivePresent = eebusfacade.PowerLimitSignalLimit, active, true
	event.WriteApprovalDeadline = time.Now().Add(10 * time.Second)
	if active {
		event.Watts = 6000
		if limit.kind == eebusfacade.PowerLimitKindProduction {
			event.Watts = -event.Watts
		}
	}
	if answer := limit.handle(event); !answer.Approve {
		t.Fatalf("manager limit refused: %+v", answer)
	}
	expiryReceive(t, fixture.port.calls)
}

// refuseLimit writes a manager limit that the device refuses, so that no limit
// has been written through the output although the manager controls it.
func (d limitDirection) refuseLimit(t *testing.T, fixture *DevicePowerLimitFixture, limit *boundPowerLimit) {
	t.Helper()
	fixture.port.status = operations.RouteResultRefused
	fixture.port.outcomes = make(chan operations.Outcome, 1)
	event := eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat}
	limit.handle(event)
	event.Signal, event.Active, event.ActivePresent = eebusfacade.PowerLimitSignalLimit, true, true
	event.WriteApprovalDeadline = time.Now().Add(10 * time.Second)
	event.Watts = 6000
	if limit.kind == eebusfacade.PowerLimitKindProduction {
		event.Watts = -event.Watts
	}
	if answer := limit.handle(event); answer.Approve {
		t.Fatalf("refused limit approved: %+v", answer)
	}
	expiryReceive(t, fixture.port.calls)
}

// loseHeartbeat observes the limit after the heartbeat has lapsed and requires
// the failsafe state.
func loseHeartbeat(t *testing.T, limit *boundPowerLimit) {
	t.Helper()
	reconcileTimerTest(limit, time.Now().Add(121*time.Second))
	if state := limit.service.State(); state != operations.StateFailsafe {
		t.Fatalf("state %s, want failsafe", state)
	}
}

func TestOutputBindingPowerLimitUnpromptedFailsafeByOrigin(t *testing.T) {
	for _, direction := range limitDirections {
		t.Run(direction.name, func(t *testing.T) {
			// A nominal maximum alone: opening, a changed source and a lost
			// heartbeat after a refused limit send nothing.
			fixture := NewDevicePowerLimitFixture(t, t.TempDir())
			var limit *boundPowerLimit
			for _, watts := range []int64{9000, 8000} {
				limit = direction.apply(t, fixture, direction.nominalFact, strconv.FormatInt(watts, 10))
				if failsafe := limit.service.Failsafe(); failsafe.Watts != watts || failsafe.PowerOrigin != operations.OriginNominal {
					t.Fatalf("failsafe = %+v", failsafe)
				}
				fixture.assertNothingSent(t, direction.resource)
			}
			direction.refuseLimit(t, fixture, limit)
			loseHeartbeat(t, limit)
			fixture.assertNothingSent(t, direction.resource)

			// After a manager's limit the lost heartbeat writes the maximum,
			// also when the manager has deactivated that limit again.
			for _, deactivated := range []bool{false, true} {
				fixture = NewDevicePowerLimitFixture(t, t.TempDir())
				limit = direction.apply(t, fixture, direction.nominalFact, "9000")
				direction.writeLimit(t, fixture, limit, true)
				if deactivated {
					direction.writeLimit(t, fixture, limit, false)
				}
				loseHeartbeat(t, limit)
				direction.assertFailsafeSent(t, fixture, limit, 9000)
			}

			// The device's failsafe limit is written on open and on change.
			fixture = NewDevicePowerLimitFixture(t, t.TempDir())
			for _, watts := range []int64{7000, 6500} {
				limit = direction.apply(t, fixture, direction.failsafeFact, strconv.FormatInt(watts, 10))
				direction.assertFailsafeSent(t, fixture, limit, watts)
			}

			// So is the operator's.
			fixture = NewDevicePowerLimitFixture(t, t.TempDir())
			fixture.Binding.RetainSession(deadlineOwnerFeed{fixture.feed}, []OutputPowerLimitFallback{{
				Resource: semreg.ResourceID(direction.resource), Direction: PowerLimitDirection(direction.name),
				Power: semreg.Quantity{Number: routerDecimal("7000"), Unit: "unit.watt"},
			}})
			limit = direction.apply(t, fixture, "", "")
			if origin := limit.service.Failsafe().PowerOrigin; origin != operations.OriginDeclared {
				t.Fatalf("origin = %s", origin)
			}
			direction.assertFailsafeSent(t, fixture, limit, 7000)

			// A nominal maximum that replaces the operator's value is not written,
			// although the output has written a failsafe limit of its own.
			limit = direction.apply(t, fixture, direction.nominalFact, "9000")
			if failsafe := limit.service.Failsafe(); failsafe.Watts != 9000 || failsafe.PowerOrigin != operations.OriginNominal {
				t.Fatalf("failsafe = %+v", failsafe)
			}
			fixture.assertNothingSent(t, direction.resource)
		})
	}
}

func isRelease(request semdriver.OperationRequest) bool {
	args := request.Arguments
	return len(args) == 1 && args[0].Value.Kind == semreg.ValueBoolean
}

// assertFailsafeSent reads the unprompted write the owner received. A charger
// takes a current, so only its operation is compared there.
func (d limitDirection) assertFailsafeSent(t *testing.T, fixture *DevicePowerLimitFixture, limit *boundPowerLimit, watts int64) {
	t.Helper()
	call := expiryReceive(t, fixture.port.callBound)
	want := operationProductionLimit
	if d.resource == deviceChargerResource {
		want = operationAllocatedCurrent
	}
	if string(call.request.Operation.ID) != want {
		t.Fatalf("operation %s, want %s", call.request.Operation.ID, want)
	}
	if d.resource == deviceInverterResource {
		args := call.request.Arguments
		if len(args) != 1 || args[0].Value.Quantity == nil {
			t.Fatalf("sent %+v, want %d W", args, watts)
		}
		number := args[0].Value.Quantity.Number
		if got := number.Coefficient + strings.Repeat("0", int(max(number.Exponent10, 0))); number.Exponent10 < 0 || got != strconv.FormatInt(watts, 10) {
			t.Fatalf("sent %+v, want %d W", args, watts)
		}
	}
	for until := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		limit.mu.Lock()
		settled := limit.inFlight == nil && limit.pending == nil
		limit.mu.Unlock()
		if settled {
			return
		}
		if time.Now().After(until) {
			t.Fatal("the failsafe write did not settle")
		}
	}
}

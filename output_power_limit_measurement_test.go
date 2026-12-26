package eebusruntime

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const (
	missingLimitInput   = "power limit input missing: "
	noConfiguredCurrent = "none"
)

type chargerMeasurement struct {
	volts      [3]string
	amperes    [3]string
	connection string
	configured string
}

func measuredCharger(volts string) chargerMeasurement {
	return chargerMeasurement{volts: [3]string{volts, volts, volts}, amperes: [3]string{"10", "10", "10"}}
}

type followFeed struct {
	*expiryFeed
	dispatch semdriver.ScopedOperations
}

func (f followFeed) PowerLimitOwnerFor(resource string, use operations.UseCase) (context.Context, string, powerLimitOwnerWrite) {
	capture := f.captures[resource]
	owner, ok := capture.PowerLimitOwnerKey(resource, use)
	if !ok {
		return nil, "", nil
	}
	return f.ctx, owner, func(ctx context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		return f.relay.CallBoundLimit(ctx, f.dispatch, capture, resource, use, write)
	}
}

func (f followFeed) ObservePowerLimitSession(resource string) {
	check := operations.LimitWrite{InputsOnly: true}
	_, _ = f.relay.CallBoundLimit(f.ctx, f.dispatch, f.captures[resource], resource, operations.UseCaseConsumption, check)
}

type heldPort struct {
	*expiryPort
	entered chan context.Context
	release chan struct{}
}

func (p heldPort) InvokeCallBound(ctx context.Context, _ semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.entered <- ctx
	select {
	case <-p.release:
		return semdriver.OperationResult{Status: semdriver.OperationStatus(operations.RouteResultProtocolAck), Delivery: operation.DeliverySent}, nil
	case <-ctx.Done():
		return semdriver.OperationResult{Delivery: operation.DeliveryNotSent}, ctx.Err()
	}
}

type followFixture struct {
	binding *OutputBinding
	port    *expiryPort
	feed    *expiryFeed
}

func newFollowFixture(t *testing.T) *followFixture {
	t.Helper()
	binding, _, _, _ := NewPowerLimitHostFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	port := &expiryPort{
		status: operations.RouteResultProtocolAck, calls: make(chan expiryCall, 16),
		callBound: make(chan expiryCall, 16), outcomes: make(chan operations.Outcome, 16),
	}
	feed := &expiryFeed{ctx: ctx, port: port, relay: operations.NewRelay(), captures: map[string]operations.Capture{}}
	binding.RetainSession(followFeed{feed, port}, nil)
	return &followFixture{binding: binding, port: port, feed: feed}
}

func chargerMeasurementCapture(t *testing.T, measured chargerMeasurement) operations.Capture {
	t.Helper()
	fact := func(id, name, dimension, subject, value, unit string) semreg.FactCandidate {
		return routerMeasuredFact(id, name, dimension, subject, value, unit, "binding:driver:01", "source:driver:01", "source-epoch:driver:01", "1")
	}
	configured := measured.configured
	if configured == "" {
		configured = "32"
	}
	var facts []semreg.FactCandidate
	if configured != noConfiguredCurrent {
		facts = append(facts, fact("candidate:configured", "evse.limit.configured_current", "evse.dimension.evse", deviceChargerResource, configured, "unit.ampere"))
	}
	for index, slot := range []string{"a", "b", "c"} {
		phase := "resource:phase:" + slot
		if value := measured.volts[index]; value != "" {
			facts = append(facts, fact("candidate:voltage:"+slot, "evse.ac.voltage", "evse.dimension.phase", phase, value, "unit.volt"))
		}
		if value := measured.amperes[index]; value != "" {
			facts = append(facts, fact("candidate:current:"+slot, "evse.ac.current", "evse.dimension.phase", phase, value, "unit.ampere"))
		}
	}
	if measured.connection != "" {
		state := fact("candidate:connection", "evse.status.connection", "evse.dimension.connector", "resource:connector:01", "1", "unit.ampere")
		state.Value = &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "evse.status.connection", Token: measured.connection, Known: true}}
		facts = append(facts, state)
	}
	return routerMeasure(publishRouterEVSE(t, "1", sortRouterFacts(facts)).snapshot)
}

func (f *followFixture) measure(t *testing.T, measured chargerMeasurement) []string {
	t.Helper()
	f.feed.captures[deviceChargerResource] = chargerMeasurementCapture(t, measured)
	f.binding.Apply(LensResult{Family: "charger", ResourceID: deviceChargerResource, LensAdmitted: true, RuntimeEnabled: true})
	return f.binding.MonitoringLoss(deviceChargerResource)
}

func (f *followFixture) limit(t *testing.T, resource string) *boundPowerLimit {
	t.Helper()
	limit, _ := f.binding.byResource[resource].powerLimit.(*boundPowerLimit)
	if limit == nil {
		t.Fatalf("no power limit on %s: %v", resource, f.binding.MonitoringLoss(resource))
	}
	t.Cleanup(limit.retire)
	return limit
}

func (f *followFixture) managerWrite(t *testing.T, resource string, watts float64, active bool, duration time.Duration) {
	t.Helper()
	limit := f.limit(t, resource)
	limit.handle(eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	event := expiryEvent(limit.address, limit.kind, watts, active, time.Now().Add(10*time.Second))
	event.Duration = duration
	if answer := limit.handle(event); !answer.Approve {
		t.Fatalf("manager write of %v W refused: %+v", watts, answer)
	}
	expiryReceive(t, f.port.outcomes)
}

func (f *followFixture) settle(t *testing.T, resource string) {
	t.Helper()
	limit := f.limit(t, resource)
	deadline := time.Now().Add(5 * time.Second)
	for {
		limit.mu.Lock()
		idle := limit.inFlight == nil && !limit.readyLocked()
		limit.mu.Unlock()
		if idle {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the limit did not settle")
		}
		time.Sleep(time.Millisecond)
	}
}

func requireAllocated(t *testing.T, call expiryCall, amperes string) {
	t.Helper()
	coefficient, exponent := amperes, int32(0)
	if coefficient != "0" && strings.HasSuffix(coefficient, "0") {
		coefficient, exponent = strings.TrimSuffix(coefficient, "0"), 1
	}
	arguments := call.request.Arguments
	if len(arguments) != 1 || arguments[0].Value.Quantity == nil ||
		arguments[0].Value.Quantity.Number != (semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}) {
		t.Fatalf("requested %+v, want %s A", arguments, amperes)
	}
}

func (f *followFixture) requireManagerSent(t *testing.T, amperes string) {
	t.Helper()
	requireAllocated(t, expiryReceive(t, f.port.calls), amperes)
}

func (f *followFixture) requireFollowed(t *testing.T, amperes string) {
	t.Helper()
	f.settle(t, deviceChargerResource)
	if len(f.port.callBound) != 1 || len(f.port.calls) != 0 {
		t.Fatalf("requests: %d local, %d manager, want one local of %s A", len(f.port.callBound), len(f.port.calls), amperes)
	}
	requireAllocated(t, <-f.port.callBound, amperes)
}

func (f *followFixture) requireQuiet(t *testing.T, resource string) {
	t.Helper()
	f.settle(t, resource)
	if len(f.port.callBound) != 0 || len(f.port.calls) != 0 {
		t.Fatalf("unexpected requests: %d local, %d manager", len(f.port.callBound), len(f.port.calls))
	}
}

func requireMissingInput(t *testing.T, loss []string, want string) {
	t.Helper()
	var missing []string
	for _, entry := range loss {
		if strings.HasPrefix(entry, missingLimitInput) {
			missing = append(missing, strings.TrimPrefix(entry, missingLimitInput))
		}
	}
	var expected []string
	if want != "" {
		expected = []string{want}
	}
	if !slices.Equal(missing, expected) {
		t.Fatalf("missing inputs %v, want %v in %v", missing, expected, loss)
	}
}

func TestPowerLimitCurrentFollowsTheMeasuredVoltage(t *testing.T) {
	fixture := newFollowFixture(t)
	fixture.measure(t, measuredCharger("230"))
	fixture.requireQuiet(t, deviceChargerResource)
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	for _, step := range []struct{ volts, sent string }{
		{"231", ""},
		{"220", "16"},
		{"220", ""},
		{"219", ""},
		{"245", "14"},
		{"230", "15"},
	} {
		requireMissingInput(t, fixture.measure(t, measuredCharger(step.volts)), "")
		if step.sent == "" {
			fixture.requireQuiet(t, deviceChargerResource)
			continue
		}
		fixture.requireFollowed(t, step.sent)
	}
}

func TestPowerLimitCurrentFollowsTheConfiguredCurrent(t *testing.T) {
	fixture := newFollowFixture(t)
	lowered := measuredCharger("230")
	lowered.configured = "12"
	fixture.measure(t, measuredCharger("230"))
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	fixture.measure(t, lowered)
	fixture.requireFollowed(t, "12")
	fixture.measure(t, measuredCharger("230"))
	fixture.requireFollowed(t, "15")
}

func TestPowerLimitFollowingPauseResumesOnItsPhases(t *testing.T) {
	fixture := newFollowFixture(t)
	drawing := measuredCharger("230")
	drawing.connection, drawing.amperes = "connected", [3]string{"6", "0", "0"}
	higher := drawing
	higher.volts = [3]string{"240", "240", "240"}
	paused := drawing
	paused.amperes = [3]string{"0", "0", "0"}

	fixture.measure(t, drawing)
	fixture.managerWrite(t, deviceChargerResource, 1380, true, 0)
	fixture.requireManagerSent(t, "6")
	fixture.measure(t, higher)
	fixture.settle(t, deviceChargerResource)
	requireAllocated(t, expiryReceive(t, fixture.port.callBound), "0")
	fixture.measure(t, paused)
	fixture.requireFollowed(t, "6")
}

func TestPowerLimitCurrentFollowsOnePhaseWithoutANewWrite(t *testing.T) {
	fixture := newFollowFixture(t)
	three := measuredCharger("230")
	three.connection = "connected"
	one := three
	one.amperes = [3]string{"10", "0", "0"}
	gone := three
	gone.connection, gone.amperes = "disconnected", [3]string{"0", "0", "0"}

	fixture.measure(t, three)
	fixture.managerWrite(t, deviceChargerResource, 6900, true, 0)
	fixture.requireManagerSent(t, "10")

	fixture.measure(t, one)
	fixture.requireQuiet(t, deviceChargerResource)

	fixture.measure(t, gone)
	fixture.requireQuiet(t, deviceChargerResource)
	fixture.measure(t, one)
	fixture.requireFollowed(t, "30")
}

func TestPowerLimitDisconnectWithoutCurrentReadingsEndsTheRememberedPhases(t *testing.T) {
	three := measuredCharger("230")
	three.connection = "connected"
	one := three
	one.amperes = [3]string{"10", "0", "0"}
	gone := three
	gone.connection, gone.amperes = "disconnected", [3]string{}

	t.Run("carried", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.measure(t, three)
		fixture.managerWrite(t, deviceChargerResource, 6900, true, 0)
		fixture.requireManagerSent(t, "10")
		requireMissingInput(t, fixture.measure(t, gone), "evse.ac.current")
		fixture.requireQuiet(t, deviceChargerResource)
		fixture.measure(t, one)
		fixture.requireFollowed(t, "30")
	})
	t.Run("paused", func(t *testing.T) {
		fixture := newFollowFixture(t)
		drawing := three
		drawing.amperes = [3]string{"6", "0", "0"}
		higher := drawing
		higher.volts = [3]string{"240", "240", "240"}
		resting := three
		resting.amperes = [3]string{"0", "0", "0"}

		fixture.measure(t, drawing)
		fixture.managerWrite(t, deviceChargerResource, 1380, true, 0)
		fixture.requireManagerSent(t, "6")
		fixture.measure(t, higher)
		fixture.requireFollowed(t, "0")
		requireMissingInput(t, fixture.measure(t, gone), "evse.ac.current")
		fixture.requireQuiet(t, deviceChargerResource)
		requireMissingInput(t, fixture.measure(t, resting), "")
		fixture.requireQuiet(t, deviceChargerResource)
	})
}

func TestPowerLimitMeasurementSendsNothingWithoutAnEffectiveLimit(t *testing.T) {
	t.Run("before and after release", func(t *testing.T) {
		fixture := newFollowFixture(t)
		for _, volts := range []string{"230", "220", "245"} {
			requireMissingInput(t, fixture.measure(t, measuredCharger(volts)), "")
			fixture.requireQuiet(t, deviceChargerResource)
		}
		fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
		fixture.requireManagerSent(t, "14")
		fixture.managerWrite(t, deviceChargerResource, 0, false, 0)
		release := expiryReceive(t, fixture.port.calls)
		if !routerRelease(semdriver.Dispatch{Request: release.request}, "evse.limit.allocated_current") {
			t.Fatalf("release arguments %+v", release.request.Arguments)
		}
		for _, volts := range []string{"230", "220", ""} {
			requireMissingInput(t, fixture.measure(t, measuredCharger(volts)), "")
			fixture.requireQuiet(t, deviceChargerResource)
		}
	})
	t.Run("after its end", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.measure(t, measuredCharger("230"))
		fixture.managerWrite(t, deviceChargerResource, 11000, true, 200*time.Millisecond)
		fixture.requireManagerSent(t, "15")
		end := expiryReceive(t, fixture.port.callBound)
		if !routerRelease(semdriver.Dispatch{Request: end.request}, "evse.limit.allocated_current") {
			t.Fatalf("end arguments %+v", end.request.Arguments)
		}
		fixture.settle(t, deviceChargerResource)
		for _, volts := range []string{"220", "245"} {
			fixture.measure(t, measuredCharger(volts))
			fixture.requireQuiet(t, deviceChargerResource)
		}
	})
}

func TestPowerLimitCurrentFollowsTheFailsafe(t *testing.T) {
	fixture := newFollowFixture(t)
	fixture.measure(t, measuredCharger("230"))
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	reconcileTimerTest(fixture.limit(t, deviceChargerResource), time.Now().Add(121*time.Second))
	fixture.requireFollowed(t, "32")
	fixture.measure(t, measuredCharger("245"))
	fixture.requireFollowed(t, "30")
}

func TestPowerLimitMissingInputKeepsTheLastCurrent(t *testing.T) {
	without := func(change func(*chargerMeasurement)) chargerMeasurement {
		measured := measuredCharger("220")
		change(&measured)
		return measured
	}
	for name, test := range map[string]struct {
		measured chargerMeasurement
		missing  string
	}{
		"current of a phase":  {without(func(m *chargerMeasurement) { m.amperes[2] = "" }), "evse.ac.current"},
		"every current":       {without(func(m *chargerMeasurement) { m.amperes = [3]string{} }), "evse.ac.current"},
		"every phase reading": {chargerMeasurement{}, "evse.ac.current"},
		"carrying current":    {without(func(m *chargerMeasurement) { m.amperes[0] = "" }), "evse.ac.current"},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newFollowFixture(t)
			fixture.measure(t, measuredCharger("230"))
			fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
			fixture.requireManagerSent(t, "15")
			requireMissingInput(t, fixture.measure(t, test.measured), test.missing)
			fixture.requireQuiet(t, deviceChargerResource)
			requireMissingInput(t, fixture.measure(t, measuredCharger("220")), "")
			fixture.requireFollowed(t, "16")
		})
	}
}

func TestPowerLimitMissingVoltageIsNoMissingInput(t *testing.T) {
	resting := measuredCharger("220")
	resting.amperes = [3]string{"0", "0", "0"}
	resting.volts[1] = ""
	without := func(index int, volts string) chargerMeasurement {
		measured := measuredCharger("220")
		measured.volts[index] = volts
		return measured
	}
	everyVoltage := measuredCharger("220")
	everyVoltage.volts = [3]string{}
	for name, test := range map[string]struct {
		measured chargerMeasurement
		sent     string
	}{
		"voltage of a phase": {without(1, ""), "16"},
		"a voltage of zero":  {without(0, "0"), "16"},
		"resting voltage":    {resting, "16"},
		"every voltage":      {everyVoltage, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newFollowFixture(t)
			fixture.measure(t, measuredCharger("230"))
			fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
			fixture.requireManagerSent(t, "15")
			requireMissingInput(t, fixture.measure(t, test.measured), "")
			if test.sent == "" {
				fixture.requireQuiet(t, deviceChargerResource)
				return
			}
			fixture.requireFollowed(t, test.sent)
		})
	}
}

func TestPowerLimitMissingConfiguredCurrentNeverRaisesTheCurrent(t *testing.T) {
	one := measuredCharger("230")
	one.connection, one.amperes = "connected", [3]string{"10", "0", "0"}
	unknown := one
	unknown.configured = noConfiguredCurrent

	for name, failsafe := range map[string]bool{"limit": false, "failsafe": true} {
		t.Run(name, func(t *testing.T) {
			fixture := newFollowFixture(t)
			fixture.measure(t, one)
			fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
			fixture.requireManagerSent(t, "32")
			if failsafe {
				reconcileTimerTest(fixture.limit(t, deviceChargerResource), time.Now().Add(121*time.Second))
				fixture.requireFollowed(t, "32")
			}
			requireMissingInput(t, fixture.measure(t, unknown), "evse.limit.configured_current")
			fixture.requireQuiet(t, deviceChargerResource)
			requireMissingInput(t, fixture.measure(t, one), "")
			fixture.requireQuiet(t, deviceChargerResource)
		})
	}
}

func TestPowerLimitFollowsAChargerWithoutAConfiguredCurrent(t *testing.T) {
	fixture := newFollowFixture(t)
	fixture.binding.RetainSession(followFeed{fixture.feed, fixture.port}, []OutputPowerLimitFallback{
		{Resource: deviceChargerResource, Direction: PowerLimitDirectionConsumption, Power: semreg.Quantity{Number: routerDecimal("4200"), Unit: "unit.watt"}},
	})
	measured := func(volts string) chargerMeasurement {
		charger := measuredCharger(volts)
		charger.configured = noConfiguredCurrent
		return charger
	}
	fixture.measure(t, measured("230"))
	fixture.settle(t, deviceChargerResource)
	for len(fixture.port.callBound) != 0 {
		<-fixture.port.callBound
	}
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	for _, step := range []struct{ volts, sent string }{{"220", "16"}, {"245", "14"}} {
		requireMissingInput(t, fixture.measure(t, measured(step.volts)), "")
		fixture.requireFollowed(t, step.sent)
	}
}

func TestPowerLimitOfAnInverterDoesNotFollowMeasurements(t *testing.T) {
	fixture := newFollowFixture(t)
	const resource = deviceInverterResource
	fixture.binding.RetainSession(followFeed{fixture.feed, fixture.port}, []OutputPowerLimitFallback{
		{Resource: resource, Direction: PowerLimitDirectionProduction, Power: semreg.Quantity{Number: routerDecimal("6000"), Unit: "unit.watt"}},
	})
	measure := func(volts string) {
		fact := routerMeasuredFact("candidate:voltage", "pv.ac.aggregate_voltage", "pv.dimension.inverter", resource,
			volts, "unit.volt", "binding:plant:01", "source:plant:01", "source-epoch:plant:01", "1")
		fact.Key.PackID = "helianthus.pack.pv"
		plant := publishRouterPV(t, "asset:site:plant", "binding:plant:01", "source-epoch:plant:01", "1", fact)
		fixture.feed.captures[resource] = routerMeasure(plant.snapshot)
		fixture.binding.Apply(LensResult{Family: "inverter", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true})
		requireMissingInput(t, fixture.binding.MonitoringLoss(resource), "")
	}
	measure("230")
	expiryReceive(t, fixture.port.callBound)
	fixture.settle(t, resource)
	fixture.managerWrite(t, resource, -5000, true, 0)
	expiryReceive(t, fixture.port.calls)
	for _, volts := range []string{"220", "245"} {
		measure(volts)
		fixture.requireQuiet(t, resource)
	}
}

func TestPowerLimitCutDuringARequestDoesNotRepeatIt(t *testing.T) {
	fixture := newFollowFixture(t)
	held := heldPort{expiryPort: fixture.port, entered: make(chan context.Context, 4), release: make(chan struct{})}
	fixture.binding.RetainSession(followFeed{fixture.feed, held}, nil)
	fixture.measure(t, measuredCharger("230"))
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	fixture.measure(t, measuredCharger("220"))
	call := expiryReceive(t, held.entered)
	fixture.measure(t, measuredCharger("220"))
	if call.Err() != nil {
		t.Fatalf("the following cut cancelled the request: %v", call.Err())
	}
	close(held.release)
	fixture.requireQuiet(t, deviceChargerResource)
	if len(held.entered) != 0 {
		t.Fatal("the same current was requested again")
	}
}

func TestPowerLimitManagerWriteWinsOverAFollowingRequest(t *testing.T) {
	fixture := newFollowFixture(t)
	held := heldPort{expiryPort: fixture.port, entered: make(chan context.Context, 4), release: make(chan struct{})}
	fixture.binding.RetainSession(followFeed{fixture.feed, held}, nil)
	fixture.measure(t, measuredCharger("230"))
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	fixture.measure(t, measuredCharger("220"))
	call := expiryReceive(t, held.entered)
	fixture.managerWrite(t, deviceChargerResource, 6900, true, 0)
	if call.Err() == nil {
		t.Fatal("the manager write did not stop the earlier request")
	}
	fixture.requireManagerSent(t, "10")
	fixture.requireQuiet(t, deviceChargerResource)
	if len(held.entered) != 0 {
		t.Fatal("the superseded current was requested again")
	}
}

func TestPowerLimitFailedReplacementKeepsTheFollowingRequest(t *testing.T) {
	fixture := newFollowFixture(t)
	held := heldPort{expiryPort: fixture.port, entered: make(chan context.Context, 4), release: make(chan struct{})}
	fixture.binding.RetainSession(followFeed{fixture.feed, held}, nil)
	fixture.measure(t, measuredCharger("230"))
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	fixture.measure(t, measuredCharger("220"))
	call := expiryReceive(t, held.entered)

	entity := fixture.binding.byResource[deviceChargerResource]
	served := entity.address
	entity.address = "address:not-served"
	fixture.binding.byResource[deviceChargerResource] = entity
	fixture.binding.Apply(LensResult{Family: "charger", ResourceID: deviceChargerResource, LensAdmitted: true, RuntimeEnabled: true})
	if fixture.binding.byResource[deviceChargerResource].powerLimit != entity.powerLimit {
		t.Fatal("the replacement was served")
	}
	if call.Err() != nil {
		t.Fatalf("the failed replacement cancelled the request: %v", call.Err())
	}

	entity.address = served
	fixture.binding.byResource[deviceChargerResource] = entity
	close(held.release)
	fixture.requireQuiet(t, deviceChargerResource)
}

func TestPowerLimitRetirementStopsAFollowingRequest(t *testing.T) {
	fixture := newFollowFixture(t)
	held := heldPort{expiryPort: fixture.port, entered: make(chan context.Context, 4), release: make(chan struct{})}
	fixture.binding.RetainSession(followFeed{fixture.feed, held}, nil)
	fixture.measure(t, measuredCharger("230"))
	fixture.managerWrite(t, deviceChargerResource, 11000, true, 0)
	fixture.requireManagerSent(t, "15")
	fixture.measure(t, measuredCharger("220"))
	call := expiryReceive(t, held.entered)
	fixture.measure(t, measuredCharger("220"))
	if err := fixture.binding.Withdraw(deviceChargerResource); err != nil {
		t.Fatal(err)
	}
	select {
	case <-call.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("withdrawing the charger did not stop the request")
	}
}

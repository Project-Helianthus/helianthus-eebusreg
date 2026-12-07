package eebusfacade

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

const powerLimitRemoteSKI = "powerlimitremote"

type powerLimitRecorder struct {
	mu     sync.Mutex
	events []PowerLimitEvent
	answer PowerLimitAnswer
	delay  time.Duration
}

func (r *powerLimitRecorder) HandlePowerLimit(event PowerLimitEvent) PowerLimitAnswer {
	if r.delay > 0 {
		time.Sleep(r.delay)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	return r.answer
}

func (r *powerLimitRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

type powerLimitSink struct {
	mu       sync.Mutex
	n        int
	messages [][]byte
}

func (s *powerLimitSink) WriteShipMessageWithPayload(message []byte) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.n++
	s.messages = append(s.messages, append([]byte(nil), message...))
	s.mu.Unlock()
}

func (s *powerLimitSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func openPowerLimitNode(t *testing.T) *OutputNode {
	t.Helper()
	_, node := OpenPreparedOutputNodeForTest(t)
	t.Cleanup(func() { releasePowerLimits(node) })
	return node
}

func TestOutputPowerLimitRegistration(t *testing.T) {
	// Address, entity type and kind each decide whether the controllable system is announced.
	// A second serve of the same entity replaces nothing in the limit description.
	node := openPowerLimitNode(t)
	handler := (&powerLimitRecorder{answer: PowerLimitAnswer{Answered: true, Approve: true}}).HandlePowerLimit
	if err := node.AddEntity("EVSE", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("HeatPumpAppliance", "b", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("Inverter", "c", ""); err != nil {
		t.Fatal(err)
	}
	if err := (*OutputNode)(nil).ServePowerLimit("a", PowerLimitKindConsumption, handler); !errors.Is(err, errOutputNode) {
		t.Fatalf("nil node %v", err)
	}
	if err := node.ServePowerLimit("", PowerLimitKindConsumption, handler); !errors.Is(err, errOutputNode) {
		t.Fatalf("empty address %v", err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, nil); !errors.Is(err, errOutputNode) {
		t.Fatalf("nil handler %v", err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKind("other"), handler); !errors.Is(err, errOutputNode) {
		t.Fatalf("unknown kind %v", err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKindProduction, handler); !errors.Is(err, errOutputNode) {
		t.Fatalf("production on EVSE %v", err)
	}
	if err := node.ServePowerLimit("c", PowerLimitKindConsumption, handler); !errors.Is(err, errOutputNode) {
		t.Fatalf("consumption on inverter %v", err)
	}
	if err := node.ServePowerLimit("b", PowerLimitKindProduction, handler); !errors.Is(err, errOutputNode) {
		t.Fatalf("production on heat pump %v", err)
	}
	actor := spinemodel.UseCaseActorTypeControllableSystem
	if node.HasUseCaseSupport("a", actor, spinemodel.UseCaseNameTypeLimitationOfPowerProduction) ||
		node.HasUseCaseSupport("c", actor, spinemodel.UseCaseNameTypeLimitationOfPowerConsumption) {
		t.Fatal("crossed kind announced a use case")
	}
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, handler); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("b", PowerLimitKindConsumption, handler); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("c", PowerLimitKindProduction, handler); err != nil {
		t.Fatal(err)
	}
	assertPowerLimitServed(t, node, "a", PowerLimitKindConsumption)
	assertPowerLimitServed(t, node, "b", PowerLimitKindConsumption)
	assertPowerLimitServed(t, node, "c", PowerLimitKindProduction)
	before := powerLimitDescriptionCount(t, node, "a", PowerLimitKindConsumption)
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, (&powerLimitRecorder{}).HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	if got := powerLimitDescriptionCount(t, node, "a", PowerLimitKindConsumption); got != before || got != 1 {
		t.Fatalf("descriptions %d then %d", before, got)
	}
}

func TestOutputPowerLimitApprove(t *testing.T) {
	// Active, watts and duration are the pending write. Approving stores that write.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	before := harness.sink.count()
	harness.write(t, 1800, true, time.Minute)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Address != "a" || event.Kind != PowerLimitKindConsumption || event.Signal != PowerLimitSignalLimit {
		t.Fatalf("event %+v", event)
	}
	if !event.Active || event.Watts != 1800 || event.Duration != time.Minute || event.Changeable {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, 1800, true)
}

func TestOutputPowerLimitDeny(t *testing.T) {
	// Approve false keeps the seeded watts and active flag.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: false}
	harness.write(t, 900, true, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Watts != 900 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	assertPowerLimitResult(t, harness.sink, harness.counter, spinemodel.ErrorNumberTypeCommandRejected)
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitNegativeConsumption(t *testing.T) {
	// An active negative consumption value is denied before the handler and keeps the prior limit.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	harness.write(t, -8, true, 0)
	assertPowerLimitResult(t, harness.sink, harness.counter, spinemodel.ErrorNumberTypeCommandRejected)
	if recorder.count() != 0 {
		t.Fatalf("handler saw %d", recorder.count())
	}
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitBelowFloor(t *testing.T) {
	// A positive consumption value below a later route floor is still approved and stored as written.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	before := harness.sink.count()
	harness.write(t, 1, true, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Watts != 1 || !event.Active || event.Duration != 0 {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, 1, true)
}

func TestOutputPowerLimitUnanswered(t *testing.T) {
	// Answered false is a negative acknowledgement and keeps the seeded limit.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	recorder.answer = PowerLimitAnswer{}
	harness.write(t, 900, true, 0)
	waitPowerLimitEvent(t, recorder, 1)
	assertPowerLimitResult(t, harness.sink, harness.counter, spinemodel.ErrorNumberTypeCommandRejected)
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitLateAnswer(t *testing.T) {
	// A handler that returns after the approval window does not replace the seeded limit.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	harness.feature.SetWriteApprovalTimeout(30 * time.Millisecond)
	recorder.delay = 200 * time.Millisecond
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	harness.write(t, 700, true, 0)
	waitPowerLimitEvent(t, recorder, 1)
	time.Sleep(50 * time.Millisecond)
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitInactiveNegative(t *testing.T) {
	// Active false still delivers a negative consumption value to the handler.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	before := harness.sink.count()
	harness.write(t, -4, false, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Active || event.Watts != -4 || event.Signal != PowerLimitSignalLimit {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, -4, false)
}

func TestOutputPowerLimitProductionSign(t *testing.T) {
	// Production keeps the wire sign for the handler, including a value above zero.
	harness, recorder := newPowerLimitHarness(t, "Inverter", PowerLimitKindProduction)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	before := harness.sink.count()
	harness.write(t, -500, true, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Kind != PowerLimitKindProduction || event.Watts != -500 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, -500, true)
	before = harness.sink.count()
	harness.write(t, 40, true, 0)
	event = waitPowerLimitEvent(t, recorder, 2)
	if event.Watts != 40 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, 40, true)
}

func TestOutputPowerLimitHandlerReplacement(t *testing.T) {
	// The address and kind stay. The next write is delivered only to the replacement handler.
	harness, first := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	second := &powerLimitRecorder{answer: PowerLimitAnswer{Answered: true, Approve: true}}
	if err := harness.node.ServePowerLimit("a", PowerLimitKindConsumption, second.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	before := harness.sink.count()
	harness.write(t, 300, true, 0)
	waitPowerLimitEvent(t, second, 1)
	if first.count() != 0 {
		t.Fatalf("first handler saw %d", first.count())
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, 300, true)
}

func TestOutputPowerLimitSignals(t *testing.T) {
	// Failsafe watts, failsafe duration and heartbeat are distinct signals.
	// A configuration write for one entity does not reach the other entity.
	node := openPowerLimitNode(t)
	if err := node.AddEntity("EVSE", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("HeatPumpAppliance", "b", ""); err != nil {
		t.Fatal(err)
	}
	first := &powerLimitRecorder{}
	second := &powerLimitRecorder{}
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, first.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("b", PowerLimitKindConsumption, second.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	service := node.service
	sink := &powerLimitSink{}
	remote, guard := powerLimitRemote(t, service.LocalDevice(), sink)
	entity := powerLimitEntity(t, node, "a")
	setPowerLimitFailsafe(t, entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit, 80, false)
	setPowerLimitDuration(t, entity, 3*time.Hour, true)
	publishPowerLimitKey(t, entity, remote, guard, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit)
	event := waitPowerLimitEvent(t, first, 1)
	if event.Address != "a" || event.Signal != PowerLimitSignalFailsafeLimit || event.Watts != 80 || event.Changeable || event.Active {
		t.Fatalf("failsafe %+v", event)
	}
	publishPowerLimitKey(t, entity, remote, guard, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
	event = waitPowerLimitEvent(t, first, 2)
	if event.Signal != PowerLimitSignalFailsafeDuration || event.Duration != 3*time.Hour || !event.Changeable || event.Watts != 0 {
		t.Fatalf("duration %+v", event)
	}
	time.Sleep(100 * time.Millisecond)
	if second.count() != 0 {
		t.Fatalf("other entity saw a failsafe write: %d", second.count())
	}
	publishPowerLimitHeartbeat(t, entity, remote, guard)
	event = waitPowerLimitEvent(t, first, 3)
	if event.Signal != PowerLimitSignalHeartbeat || event.Watts != 0 || event.Duration != 0 || event.Active {
		t.Fatalf("heartbeat %+v", event)
	}
}

func TestOutputPowerLimitRemoval(t *testing.T) {
	// Removing the entity withdraws the announcement. A later write does not reach the handler.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	feature := harness.feature
	if err := harness.node.RemoveEntity("a"); err != nil {
		t.Fatal(err)
	}
	actor := spinemodel.UseCaseActorTypeControllableSystem
	if harness.node.HasUseCaseSupport("a", actor, spinemodel.UseCaseNameTypeLimitationOfPowerConsumption) {
		t.Fatal("removed entity still announces the use case")
	}
	feature.SetWriteApprovalTimeout(30 * time.Millisecond)
	before := harness.sink.count()
	harness.feature = feature
	harness.write(t, 50, true, 0)
	waitPowerLimitReply(t, harness.sink, before)
	time.Sleep(50 * time.Millisecond)
	if recorder.count() != 0 {
		t.Fatalf("handler saw %d", recorder.count())
	}
}

func TestOutputPowerLimitServiceReplacement(t *testing.T) {
	// Replacing the instance service leaves the new node without the use case.
	service, _, backend := newOutputNodeRuntimeOn(t, 4711, runtimeTestNodeToken)
	if err := service.Setup(); err != nil {
		t.Fatal(err)
	}
	node, err := OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releasePowerLimits(node) })
	if err := node.AddEntity("Inverter", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	actor := spinemodel.UseCaseActorTypeControllableSystem
	name := spinemodel.UseCaseNameTypeLimitationOfPowerProduction
	if !node.HasUseCaseSupport("a", actor, name) {
		t.Fatal("missing production support")
	}
	_, replacement := newOutputNodeService(t, 4713, outputNodeThirdToken)
	if err := replacement.Setup(); err != nil {
		t.Fatal(err)
	}
	ReplaceOutputService(backend, replacement)
	replaced, err := OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.HasUseCaseSupport("a", actor, name) {
		t.Fatal("replaced node still announces production")
	}
	if !node.HasUseCaseSupport("a", actor, name) {
		t.Fatal("the abandoned service lost the use case it still hosts")
	}
}

func TestOutputPowerLimitPartialConsumption(t *testing.T) {
	// An omitted field keeps the stored value. Activating a stored negative value,
	// or writing a negative value onto an active limit, is denied before the handler.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, -8, false)
	before := harness.sink.count()
	harness.writePartial(t, spinemodel.LoadControlLimitDataType{IsLimitActive: spineutil.Ptr(true)})
	waitPowerLimitReply(t, harness.sink, before)
	if recorder.count() != 0 {
		t.Fatalf("handler saw %d", recorder.count())
	}
	assertPowerLimitValue(t, harness, -8, false)

	harness, recorder = newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	before = harness.sink.count()
	harness.writePartial(t, spinemodel.LoadControlLimitDataType{Value: spinemodel.NewScaledNumberType(-8)})
	waitPowerLimitReply(t, harness.sink, before)
	if recorder.count() != 0 {
		t.Fatalf("handler saw %d", recorder.count())
	}
	assertPowerLimitValue(t, harness, 2500, true)

	harness, recorder = newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	seedPowerLimit(t, harness, 2500, true)
	before = harness.sink.count()
	harness.writePartial(t, spinemodel.LoadControlLimitDataType{Value: spinemodel.NewScaledNumberType(900)})
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Watts != 900 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, 900, true)
}

func TestOutputPowerLimitOmittedValueAndPeriod(t *testing.T) {
	harness, recorder := newPowerLimitHarness(t, "HeatPumpAppliance", PowerLimitKindConsumption)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	before := harness.sink.count()
	harness.write(t, 2450, true, time.Minute)
	waitPowerLimitReply(t, harness.sink, before)

	before = harness.sink.count()
	harness.writePartial(t, spinemodel.LoadControlLimitDataType{IsLimitActive: spineutil.Ptr(false)})
	event := waitPowerLimitEvent(t, recorder, 2)
	if !event.ActivePresent || event.Active || event.WattValue == nil || event.WattValue.GetValue() != 2450 ||
		event.WrittenPeriod != nil || event.Duration != time.Minute {
		t.Fatalf("partial event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
}

func TestOutputPowerLimitOverlappingPeers(t *testing.T) {
	// Two bound peers can reuse one message counter. Each write is decided on its own.
	harness, _ := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	choice := &powerLimitChoice{ready: make(chan struct{})}
	if err := harness.node.ServePowerLimit("a", PowerLimitKindConsumption, choice.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	seedPowerLimit(t, harness, 2500, true)
	peerSink := &powerLimitSink{}
	peerRemote, peerGuard := powerLimitRemoteNamed(t, harness.node.service.LocalDevice(), peerSink, "powerlimitpeer", "peer")
	peerFeature := spine.NewFeatureRemote(1, peerGuard, spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeClient)
	before := harness.sink.count()
	peerBefore := peerSink.count()
	harness.send(t, harness.remote, harness.guard, harness.remoteFeature, 4, 1000, true, nil)
	waitPowerLimitChoice(t, choice, 1)
	sendPowerLimit(t, harness.feature, peerRemote, peerGuard, peerFeature, 4, harness.id, 50, true, nil)
	waitPowerLimitChoice(t, choice, 2)
	waitPowerLimitReply(t, harness.sink, before)
	waitPowerLimitReply(t, peerSink, peerBefore)
	if !choice.saw(1000) || !choice.saw(50) {
		t.Fatalf("events %+v", choice.snapshot())
	}
	assertPowerLimitValue(t, harness, 1000, true)
}

func TestOutputPowerLimitWithdrawDuringRegistration(t *testing.T) {
	// Removing the entity while registration is held leaves that address unannounced.
	node := openPowerLimitNode(t)
	if err := node.AddEntity("Inverter", "a", ""); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	releaseGate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseGate) }) }
	t.Cleanup(func() {
		release()
		powerLimitStartGate = nil
	})
	powerLimitStartGate = func() {
		close(started)
		<-releaseGate
	}
	errc := make(chan error, 1)
	go func() {
		errc <- node.ServePowerLimit("a", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("registration did not reach the gate")
	}
	if err := node.RemoveEntity("a"); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-errc; !errors.Is(err, errOutputNode) {
		t.Fatalf("registration %v", err)
	}
	actor := spinemodel.UseCaseActorTypeControllableSystem
	if node.HasUseCaseSupport("a", actor, spinemodel.UseCaseNameTypeLimitationOfPowerProduction) {
		t.Fatal("withdrawn address still announces production")
	}
}

func TestOutputPowerLimitSelector(t *testing.T) {
	// A selector names the served limit when the data row omits the limit id.
	// Denial keeps the stored limit.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: false}
	harness.writeSelected(t, spinemodel.LoadControlLimitDataType{
		Value:         spinemodel.NewScaledNumberType(900),
		IsLimitActive: spineutil.Ptr(true),
	})
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Signal != PowerLimitSignalLimit || event.Watts != 900 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	assertPowerLimitResult(t, harness.sink, harness.counter, spinemodel.ErrorNumberTypeCommandRejected)
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitOverlappingPartial(t *testing.T) {
	// Activation and a negative value are each legal against an inactive limit.
	// Committing both must not leave an active consumption limit below 0 W.
	harness, _ := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	overlap := &powerLimitOverlap{release: make(chan struct{})}
	if err := harness.node.ServePowerLimit("a", PowerLimitKindConsumption, overlap.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	seedPowerLimit(t, harness, 2500, false)
	harness.feature.SetWriteApprovalTimeout(5 * time.Second)
	before := harness.sink.count()
	harness.writePartial(t, spinemodel.LoadControlLimitDataType{IsLimitActive: spineutil.Ptr(true)})
	harness.writePartial(t, spinemodel.LoadControlLimitDataType{Value: spinemodel.NewScaledNumberType(-8)})
	waitPowerLimitReplies(t, harness.sink, before, 2)
	if overlap.count() != 2 {
		t.Fatalf("handler saw %d", overlap.count())
	}
	load, err := server.NewLoadControl(harness.entity)
	if err != nil {
		t.Fatal(err)
	}
	value, err := load.GetLimitDataForId(harness.id)
	if err != nil || value == nil || value.Value == nil || value.IsLimitActive == nil {
		t.Fatalf("limit data %v", err)
	}
	watts := value.Value.GetValue()
	active := *value.IsLimitActive
	if active && watts < 0 {
		t.Fatalf("stored %v active %v", watts, active)
	}
	if (active && watts != 2500) || (!active && watts != -8) {
		t.Fatalf("stored %v active %v", watts, active)
	}
}

func TestOutputPowerLimitFailsafeOrder(t *testing.T) {
	// Two failsafe writes deliver the value each write carried, in order.
	// A write changes only the key it carries.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	entered := make(chan struct{})
	releaseGate := make(chan struct{})
	var once, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseGate) }) }
	t.Cleanup(func() {
		release()
		powerLimitNotifyGate = nil
	})
	powerLimitNotifyGate = func() {
		once.Do(func() {
			close(entered)
			<-releaseGate
		})
	}
	key := powerLimitKeyID(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit)
	firstBefore := harness.sink.count()
	harness.writeConfiguration(t, key, 80)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first failsafe signal did not start")
	}
	waitPowerLimitReply(t, harness.sink, firstBefore)
	secondBefore := harness.sink.count()
	harness.writeConfiguration(t, key, 140)
	waitPowerLimitReply(t, harness.sink, secondBefore)
	release()
	events := waitPowerLimitSignals(t, recorder, PowerLimitSignalFailsafeLimit, 2)
	if events[0].Watts != 80 || events[1].Watts != 140 {
		t.Fatalf("failsafe %+v", events)
	}
	time.Sleep(50 * time.Millisecond)
	if got := powerLimitSignalCount(recorder, PowerLimitSignalFailsafeDuration); got != 0 {
		t.Fatalf("duration callbacks %d", got)
	}
	durationBefore := harness.sink.count()
	harness.writeDuration(t, 4*time.Hour)
	waitPowerLimitReply(t, harness.sink, durationBefore)
	durations := waitPowerLimitSignals(t, recorder, PowerLimitSignalFailsafeDuration, 1)
	if durations[0].Duration != 4*time.Hour || durations[0].Signal != PowerLimitSignalFailsafeDuration {
		t.Fatalf("duration %+v", durations)
	}
	time.Sleep(50 * time.Millisecond)
	if got := powerLimitSignalCount(recorder, PowerLimitSignalFailsafeLimit); got != 2 {
		t.Fatalf("limit callbacks %d", got)
	}
	if got := powerLimitSignalCount(recorder, PowerLimitSignalFailsafeDuration); got != 1 {
		t.Fatalf("duration callbacks %d", got)
	}
}

func TestOutputPowerLimitNominalMax(t *testing.T) {
	// An admitted nominal maximum is the value returned for the contractual characteristic.
	node := openPowerLimitNode(t)
	if err := node.AddEntity("Inverter", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddServerFeature("a", "electrical connection"); err != nil {
		t.Fatal(err)
	}
	connectionID := spinemodel.ElectricalConnectionIdType(1)
	parameterID := spinemodel.ElectricalConnectionParameterIdType(1)
	if _, err := node.AddElectricalCharacteristic("a", spinemodel.ElectricalConnectionCharacteristicDataType{
		ElectricalConnectionId: &connectionID,
		ParameterId:            &parameterID,
		CharacteristicContext:  spineutil.Ptr(spinemodel.ElectricalConnectionCharacteristicContextTypeEntity),
		CharacteristicType:     spineutil.Ptr(spinemodel.ElectricalConnectionCharacteristicTypeTypePowerProductionNominalMax),
		Unit:                   spineutil.Ptr(spinemodel.UnitOfMeasurementTypeW),
		Value:                  spinemodel.NewScaledNumberType(6400),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := node.AddElectricalCharacteristic("a", spinemodel.ElectricalConnectionCharacteristicDataType{
		ElectricalConnectionId: &connectionID,
		ParameterId:            &parameterID,
		CharacteristicContext:  spineutil.Ptr(spinemodel.ElectricalConnectionCharacteristicContextTypeEntity),
		CharacteristicType:     spineutil.Ptr(spinemodel.ElectricalConnectionCharacteristicTypeTypeContractualProductionNominalMax),
		Unit:                   spineutil.Ptr(spinemodel.UnitOfMeasurementTypeW),
		Value:                  spinemodel.NewScaledNumberType(5200),
	}); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	assertPowerLimitServed(t, node, "a", PowerLimitKindProduction)
	entity := powerLimitEntity(t, node, "a")
	connection, err := server.NewElectricalConnection(entity)
	if err != nil {
		t.Fatal(err)
	}
	found, err := connection.GetCharacteristicsForFilter(spinemodel.ElectricalConnectionCharacteristicDataType{
		ElectricalConnectionId: spineutil.Ptr(spinemodel.ElectricalConnectionIdType(0)),
		ParameterId:            spineutil.Ptr(spinemodel.ElectricalConnectionParameterIdType(0)),
		CharacteristicContext:  spineutil.Ptr(spinemodel.ElectricalConnectionCharacteristicContextTypeEntity),
		CharacteristicType:     spineutil.Ptr(spinemodel.ElectricalConnectionCharacteristicTypeTypeContractualProductionNominalMax),
	})
	if err != nil || len(found) != 1 || found[0].Value == nil || found[0].Value.GetValue() != 5200 {
		t.Fatalf("nominal %v %+v", err, found)
	}
	for characteristic, watts := range map[spinemodel.ElectricalConnectionCharacteristicTypeType]float64{
		spinemodel.ElectricalConnectionCharacteristicTypeTypePowerProductionNominalMax:       6400,
		spinemodel.ElectricalConnectionCharacteristicTypeTypeContractualProductionNominalMax: 5200,
	} {
		rows, err := connection.GetCharacteristicsForFilter(spinemodel.ElectricalConnectionCharacteristicDataType{
			ElectricalConnectionId: &connectionID, ParameterId: &parameterID, CharacteristicType: spineutil.Ptr(characteristic),
		})
		if err != nil || len(rows) != 1 || rows[0].Value == nil || rows[0].Value.GetValue() != watts {
			t.Fatalf("characteristic %s: %v %+v", characteristic, err, rows)
		}
	}

}

func TestOutputPowerLimitShutdownDuringRegistration(t *testing.T) {
	// Closing the backend while the first registration is paused returns an error.
	service, _, backend := newOutputNodeRuntimeOn(t, 4727, "223344556677889900aabbccddeeff11")
	if err := service.Setup(); err != nil {
		t.Fatal(err)
	}
	node, err := OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("EVSE", "a", ""); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	releaseGate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseGate) }) }
	t.Cleanup(func() {
		release()
		powerLimitPublishGate = nil
		releasePowerLimits(node)
	})
	powerLimitPublishGate = func() {
		close(started)
		<-releaseGate
	}
	errc := make(chan error, 1)
	go func() {
		errc <- node.ServePowerLimit("a", PowerLimitKindConsumption, (&powerLimitRecorder{}).HandlePowerLimit)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("registration did not reach the gate")
	}
	state := powerLimitState(node)
	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-errc; !errors.Is(err, errOutputNode) {
		t.Fatalf("registration %v", err)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(state.records) != 0 || powerLimitAnnounced(powerLimitEntity(t, node, "a"), PowerLimitKindConsumption) {
		t.Fatal("closing the backend left the registration published")
	}

}

type powerLimitHold struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *powerLimitHold) HandlePowerLimit(PowerLimitEvent) PowerLimitAnswer {
	h.once.Do(func() { close(h.entered) })
	<-h.release
	return PowerLimitAnswer{Answered: true, Approve: true}
}

func TestOutputPowerLimitWithdrawDuringApproval(t *testing.T) {
	// Releasing an approving handler after the entity is gone is a negative acknowledgement.
	harness, _ := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	hold := &powerLimitHold{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-hold.release:
		default:
			close(hold.release)
		}
	})
	if err := harness.node.ServePowerLimit("a", PowerLimitKindConsumption, hold.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	harness.feature.SetWriteApprovalTimeout(5 * time.Second)
	before := harness.sink.count()
	harness.write(t, 900, true, 0)
	select {
	case <-hold.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	if err := harness.node.RemoveEntity("a"); err != nil {
		t.Fatal(err)
	}
	close(hold.release)
	waitPowerLimitReply(t, harness.sink, before)
	if got := powerLimitResultCode(t, harness.sink, harness.counter); got != spinemodel.ErrorNumberTypeCommandRejected {
		t.Fatalf("result %d", got)
	}
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitFailsafeSiblingPreserved(t *testing.T) {
	// A write of one failsafe key keeps the seeded sibling values.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	setPowerLimitFailsafe(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit, 80, true)
	setPowerLimitDuration(t, harness.entity, 3*time.Hour, true)
	identifier, err := harness.node.AddConfigurationDescription("a", spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName:   spineutil.Ptr(spinemodel.DeviceConfigurationKeyNameTypePeakPowerOfPVSystem),
		ValueType: spineutil.Ptr(spinemodel.DeviceConfigurationKeyValueTypeTypeScaledNumber),
		Unit:      spineutil.Ptr(spinemodel.UnitOfMeasurementTypeW),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.node.UpdateConfigurationValue("a", identifier, spinemodel.DeviceConfigurationKeyValueDataType{
		Value:             &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: spinemodel.NewScaledNumberType(50)},
		IsValueChangeable: spineutil.Ptr(true),
	}, nil); err != nil {
		t.Fatal(err)
	}
	key := powerLimitKeyID(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit)
	before := harness.sink.count()
	writePowerLimitConfiguration(t, harness, key, 999, false, true)
	waitPowerLimitReply(t, harness.sink, before)
	if got := powerLimitResultCode(t, harness.sink, harness.counter); got != spinemodel.ErrorNumberTypeCommandRejected {
		t.Fatalf("result %d", got)
	}
	if recorder.count() != 0 {
		t.Fatalf("handler saw %d", recorder.count())
	}
	if got := powerLimitStoredNumber(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit); got != 80 {
		t.Fatalf("failsafe %v", got)
	}
	if got := powerLimitStoredDuration(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum); got != 3*time.Hour {
		t.Fatalf("duration %v", got)
	}
	if got := powerLimitStoredNumber(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypePeakPowerOfPVSystem); got != 50 {
		t.Fatalf("sibling %v", got)
	}
}

func TestOutputPowerLimitFailsafeSelectorCallback(t *testing.T) {
	// After an id-bearing failsafe write, a partial write that names the key only in its selector
	// produces one callback carrying the committed value.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	key := powerLimitKeyID(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit)
	harness.writeConfiguration(t, key, 80)
	first := waitPowerLimitEvent(t, recorder, 1)
	if first.Signal != PowerLimitSignalFailsafeLimit || first.Watts != 80 {
		t.Fatalf("first %+v", first)
	}
	before := recorder.count()
	writePowerLimitConfiguration(t, harness, key, 140, true, false)
	event := waitPowerLimitEvent(t, recorder, before+1)
	if event.Signal != PowerLimitSignalFailsafeLimit || event.Watts != 140 {
		t.Fatalf("second %+v", event)
	}
	time.Sleep(50 * time.Millisecond)
	if recorder.count() != before+1 {
		t.Fatalf("callbacks %d", recorder.count())
	}
	if got := powerLimitStoredNumber(t, harness.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit); got != 140 {
		t.Fatalf("stored %v", got)
	}
}

func TestOutputPowerLimitMonitoringWithdrawalKeepsHeartbeat(t *testing.T) {
	// Withdrawing Monitoring of Inverter leaves Limitation of Power Production and its heartbeat.
	node := openPowerLimitNode(t)
	if err := node.AddEntity("Inverter", "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := node.RegisterUseCase("a", OutputUseCase{
		Actor:       spinemodel.UseCaseActorTypeInverter,
		Name:        spinemodel.UseCaseNameTypeMonitoringOfInverter,
		Version:     "1.0.0",
		SubRevision: spinemodel.UseCaseDocumentSubRevisionRelease,
		Available:   true,
		Scenarios:   []spinemodel.UseCaseScenarioSupportType{1},
		Features:    []string{"measurement", "device diagnosis"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	if err := node.WithdrawUseCase("a", spinemodel.UseCaseActorTypeInverter, spinemodel.UseCaseNameTypeMonitoringOfInverter); err != nil {
		t.Fatal(err)
	}
	if node.HasUseCaseSupport("a", spinemodel.UseCaseActorTypeInverter, spinemodel.UseCaseNameTypeMonitoringOfInverter) {
		t.Fatal("monitoring stayed announced")
	}
	features := node.ServerFeatures("a")
	if powerLimitNameListed(features, "measurement") || !powerLimitNameListed(features, "device diagnosis") {
		t.Fatalf("features %v", features)
	}
	assertPowerLimitServed(t, node, "a", PowerLimitKindProduction)
}

func powerLimitNameListed(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func writePowerLimitConfiguration(t *testing.T, h *powerLimitHarness, key spinemodel.DeviceConfigurationKeyIdType, watts float64, partial bool, withID bool) {
	t.Helper()
	h.counter++
	feature := h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	if feature == nil {
		t.Fatal("missing device configuration")
	}
	item := spinemodel.DeviceConfigurationKeyValueDataType{
		Value: &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: spinemodel.NewScaledNumberType(watts)},
	}
	if withID {
		item.KeyId = spineutil.Ptr(key)
	}
	remoteFeature := spine.NewFeatureRemote(2, h.guard, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeClient)
	message := &spineapi.Message{
		RequestHeader: &spinemodel.HeaderType{
			AddressSource:      remoteFeature.Address(),
			AddressDestination: feature.Address(),
			MsgCounter:         spineutil.Ptr(h.counter),
			AckRequest:         spineutil.Ptr(true),
		},
		CmdClassifier: spinemodel.CmdClassifierTypeWrite,
		FeatureRemote: remoteFeature,
		DeviceRemote:  h.remote,
		EntityRemote:  h.guard,
		Cmd: spinemodel.CmdType{
			DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{
				DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{item},
			},
		},
	}
	if partial {
		filter := spinemodel.NewFilterTypePartial()
		filter.DeviceConfigurationKeyValueListDataSelectors = &spinemodel.DeviceConfigurationKeyValueListDataSelectorsType{
			KeyId: spineutil.Ptr(key),
		}
		message.FilterPartial = filter
	}
	if err := feature.HandleMessage(message); err != nil {
		t.Fatal(err)
	}
}

func assertPowerLimitResult(t *testing.T, sink *powerLimitSink, counter spinemodel.MsgCounterType, want spinemodel.ErrorNumberType) {
	t.Helper()
	if got := powerLimitResultCode(t, sink, counter); got != want {
		t.Fatalf("result for counter %d: got %d, want %d", counter, got, want)
	}
}

func powerLimitResultCode(t *testing.T, sink *powerLimitSink, counter spinemodel.MsgCounterType) spinemodel.ErrorNumberType {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sink.mu.Lock()
		messages := append([][]byte(nil), sink.messages...)
		sink.mu.Unlock()
		for _, payload := range messages {
			var datagram spinemodel.Datagram
			if err := json.Unmarshal(payload, &datagram); err != nil {
				continue
			}
			header := datagram.Datagram.Header
			if header.MsgCounterReference == nil || *header.MsgCounterReference != counter {
				continue
			}
			for _, cmd := range datagram.Datagram.Payload.Cmd {
				if result := cmd.ResultData; result != nil && result.ErrorNumber != nil {
					return *result.ErrorNumber
				}
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("missing result for counter %d", counter)
	return 0
}

func powerLimitStoredNumber(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) float64 {
	t.Helper()
	data := powerLimitStoredKey(t, entity, name)
	if data.Value == nil || data.Value.ScaledNumber == nil {
		t.Fatalf("number %s missing", name)
	}
	return data.Value.ScaledNumber.GetValue()
}

func powerLimitStoredDuration(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) time.Duration {
	t.Helper()
	data := powerLimitStoredKey(t, entity, name)
	if data.Value == nil || data.Value.Duration == nil {
		t.Fatalf("duration %s missing", name)
	}
	got, err := data.Value.Duration.GetTimeDuration()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func powerLimitStoredKey(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) spinemodel.DeviceConfigurationKeyValueDataType {
	t.Helper()
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	data, err := configuration.GetKeyValueDataForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{KeyName: spineutil.Ptr(name)})
	if err != nil || data == nil {
		t.Fatalf("key %s %v", name, err)
	}
	return *data
}

func TestOutputPowerLimitForwardsDecodedWrittenPeriod(t *testing.T) {
	for wire, want := range map[string]time.Duration{"PT27S": 27 * time.Second, "PT0S": 0} {
		t.Run(wire, func(t *testing.T) {
			harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
			var period spinemodel.TimePeriodType
			if err := json.Unmarshal([]byte(`{"endTime":"`+wire+`"}`), &period); err != nil {
				t.Fatal(err)
			}
			time.Sleep(1100 * time.Millisecond)
			harness.writeSelected(t, spinemodel.LoadControlLimitDataType{
				IsLimitActive: spineutil.Ptr(true), Value: spinemodel.NewScaledNumberType(1800), TimePeriod: &period,
			})
			event := waitPowerLimitEvent(t, recorder, 1)
			if event.Duration != want {
				t.Fatalf("owner duration = %v, want %v", event.Duration, want)
			}
		})
	}

	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	var period spinemodel.TimePeriodType
	if err := json.Unmarshal([]byte(`{"endTime":"PT27S"}`), &period); err != nil {
		t.Fatal(err)
	}
	written, decodedAt, ok := period.WrittenRelativeEnd()
	if !ok {
		t.Fatal("decoded period has no written record")
	}
	deadline := decodedAt.Add(written)
	beforeReply := harness.sink.count()
	harness.writeSelected(t, spinemodel.LoadControlLimitDataType{
		IsLimitActive: spineutil.Ptr(true), Value: spinemodel.NewScaledNumberType(1800), TimePeriod: &period,
	})
	waitPowerLimitReply(t, harness.sink, beforeReply)

	time.Sleep(1100 * time.Millisecond)
	legacy, err := period.GetDuration()
	if err != nil {
		t.Fatal(err)
	}
	upper := time.Until(deadline)
	harness.writeSelected(t, spinemodel.LoadControlLimitDataType{Value: spinemodel.NewScaledNumberType(1700)})
	event := waitPowerLimitEvent(t, recorder, 2)
	lower := time.Until(deadline)
	if event.WrittenPeriod != nil || event.Duration < lower || event.Duration > upper {
		t.Fatalf("omitted period = %v, duration = %v, want remaining time in [%v, %v]",
			event.WrittenPeriod, event.Duration, lower, upper)
	}
	t.Logf("stored remaining time %v, legacy rounded read %v just before approval, difference %v",
		event.Duration, legacy, event.Duration-legacy)
}

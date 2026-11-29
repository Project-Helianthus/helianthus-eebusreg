package eebusfacade

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
	"unsafe"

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
	mu sync.Mutex
	n  int
}

func (s *powerLimitSink) WriteShipMessageWithPayload([]byte) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.n++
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
	before := harness.sink.count()
	harness.write(t, 900, true, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Watts != 900 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
	assertPowerLimitValue(t, harness, 2500, true)
}

func TestOutputPowerLimitNegativeConsumption(t *testing.T) {
	// An active negative consumption value is denied before the handler and keeps the prior limit.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	before := harness.sink.count()
	harness.write(t, -8, true, 0)
	waitPowerLimitReply(t, harness.sink, before)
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
	before := harness.sink.count()
	harness.write(t, 900, true, 0)
	waitPowerLimitEvent(t, recorder, 1)
	waitPowerLimitReply(t, harness.sink, before)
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

func TestOutputPowerLimitConcurrentRegistration(t *testing.T) {
	// Two first serves of one entity leave the description, callback count and announcement of one serve.
	node := openPowerLimitNode(t)
	if err := node.AddEntity("EVSE", "a", ""); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	releaseGate := make(chan struct{})
	waiting := make(chan struct{})
	var startOnce, waitOnce, releaseOnce sync.Once
	var wg sync.WaitGroup
	release := func() { releaseOnce.Do(func() { close(releaseGate) }) }
	t.Cleanup(func() {
		release()
		wg.Wait()
		powerLimitStartGate = nil
		powerLimitWaitGate = nil
	})
	powerLimitStartGate = func() {
		startOnce.Do(func() { close(started) })
		<-releaseGate
	}
	powerLimitWaitGate = func() {
		waitOnce.Do(func() { close(waiting) })
	}
	errc := make(chan error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errc <- node.ServePowerLimit("a", PowerLimitKindConsumption, (&powerLimitRecorder{}).HandlePowerLimit)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first registration did not reach the gate")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		errc <- node.ServePowerLimit("a", PowerLimitKindConsumption, (&powerLimitRecorder{}).HandlePowerLimit)
	}()
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("second registration did not wait")
	}
	release()
	for range 2 {
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
	}
	if got := powerLimitDescriptionCount(t, node, "a", PowerLimitKindConsumption); got != 1 {
		t.Fatalf("descriptions %d", got)
	}
	assertPowerLimitServed(t, node, "a", PowerLimitKindConsumption)
	entity := powerLimitEntity(t, node, "a")
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	if got := powerLimitCallbackCount(feature); got != 1 {
		t.Fatalf("callbacks %d", got)
	}
	harness := &powerLimitHarness{
		node: node, entity: entity, feature: feature, id: powerLimitID(t, entity, PowerLimitKindConsumption),
	}
	sink := &powerLimitSink{}
	harness.sink = sink
	harness.remote, harness.guard = powerLimitRemote(t, node.service.LocalDevice(), sink)
	harness.remoteFeature = spine.NewFeatureRemote(1, harness.guard, spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeClient)
	feature.SetWriteApprovalTimeout(2 * time.Second)
	recorder := &powerLimitRecorder{answer: PowerLimitAnswer{Answered: true, Approve: true}}
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, recorder.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	before := sink.count()
	harness.write(t, 400, true, 0)
	waitPowerLimitEvent(t, recorder, 1)
	waitPowerLimitReply(t, sink, before)
	if recorder.count() != 1 {
		t.Fatalf("handler saw %d", recorder.count())
	}

	// Two first registrations at different addresses both stay announced.
	if err := node.AddEntity("HeatPumpAppliance", "b", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("Inverter", "c", ""); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 2)
	releaseBoth := make(chan struct{})
	var releaseBothOnce sync.Once
	var serveGroup sync.WaitGroup
	releaseAddresses := func() { releaseBothOnce.Do(func() { close(releaseBoth) }) }
	t.Cleanup(func() {
		releaseAddresses()
		serveGroup.Wait()
	})
	powerLimitStartGate = func() {
		entered <- struct{}{}
		<-releaseBoth
	}
	powerLimitWaitGate = nil
	serveErrors := make(chan error, 2)
	serveGroup.Add(2)
	go func() {
		defer serveGroup.Done()
		serveErrors <- node.ServePowerLimit("b", PowerLimitKindConsumption, (&powerLimitRecorder{}).HandlePowerLimit)
	}()
	go func() {
		defer serveGroup.Done()
		serveErrors <- node.ServePowerLimit("c", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit)
	}()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			releaseAddresses()
			t.Fatal("registration did not reach the gate")
		}
	}
	releaseAddresses()
	serveGroup.Wait()
	for range 2 {
		if err := <-serveErrors; err != nil {
			t.Fatal(err)
		}
	}
	assertPowerLimitServed(t, node, "a", PowerLimitKindConsumption)
	assertPowerLimitServed(t, node, "b", PowerLimitKindConsumption)
	assertPowerLimitServed(t, node, "c", PowerLimitKindProduction)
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
	before := harness.sink.count()
	harness.writeSelected(t, spinemodel.LoadControlLimitDataType{
		Value:         spinemodel.NewScaledNumberType(900),
		IsLimitActive: spineutil.Ptr(true),
	})
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Signal != PowerLimitSignalLimit || event.Watts != 900 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	waitPowerLimitReply(t, harness.sink, before)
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
	if err != nil || len(found) != 1 || found[0].Value == nil || found[0].Value.GetValue() != 6400 {
		t.Fatalf("nominal %v %+v", err, found)
	}
}

type powerLimitOverlap struct {
	mu      sync.Mutex
	n       int
	release chan struct{}
	opened  sync.Once
}

func (o *powerLimitOverlap) HandlePowerLimit(PowerLimitEvent) PowerLimitAnswer {
	o.mu.Lock()
	o.n++
	count := o.n
	o.mu.Unlock()
	if count == 1 {
		select {
		case <-o.release:
		case <-time.After(time.Second):
		}
	} else {
		o.opened.Do(func() { close(o.release) })
	}
	return PowerLimitAnswer{Answered: true, Approve: true}
}

func (o *powerLimitOverlap) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n
}

type powerLimitChoice struct {
	mu     sync.Mutex
	events []PowerLimitEvent
	ready  chan struct{}
	opened sync.Once
}

func (c *powerLimitChoice) HandlePowerLimit(event PowerLimitEvent) PowerLimitAnswer {
	c.mu.Lock()
	c.events = append(c.events, event)
	count := len(c.events)
	c.mu.Unlock()
	if count == 1 {
		select {
		case <-c.ready:
		case <-time.After(2 * time.Second):
		}
	} else {
		c.opened.Do(func() { close(c.ready) })
	}
	if event.Watts == 1000 {
		return PowerLimitAnswer{Answered: true, Approve: true}
	}
	return PowerLimitAnswer{Answered: true, Approve: false}
}

func (c *powerLimitChoice) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

func (c *powerLimitChoice) saw(watts float64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, event := range c.events {
		if event.Watts == watts {
			return true
		}
	}
	return false
}

func (c *powerLimitChoice) snapshot() []PowerLimitEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]PowerLimitEvent, len(c.events))
	copy(out, c.events)
	return out
}

type powerLimitHarness struct {
	node          *OutputNode
	entity        spineapi.EntityLocalInterface
	feature       spineapi.FeatureLocalInterface
	remote        spineapi.DeviceRemoteInterface
	guard         spineapi.EntityRemoteInterface
	remoteFeature spineapi.FeatureRemoteInterface
	sink          *powerLimitSink
	id            spinemodel.LoadControlLimitIdType
	counter       spinemodel.MsgCounterType
}

func newPowerLimitHarness(t *testing.T, entityKind string, kind PowerLimitKind) (*powerLimitHarness, *powerLimitRecorder) {
	t.Helper()
	node := openPowerLimitNode(t)
	if err := node.AddEntity(entityKind, "a", ""); err != nil {
		t.Fatal(err)
	}
	recorder := &powerLimitRecorder{answer: PowerLimitAnswer{Answered: true, Approve: true}}
	if err := node.ServePowerLimit("a", kind, recorder.HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	entity := powerLimitEntity(t, node, "a")
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	if feature == nil {
		t.Fatal("missing load control")
	}
	feature.SetWriteApprovalTimeout(2 * time.Second)
	sink := &powerLimitSink{}
	remote, guard := powerLimitRemote(t, node.service.LocalDevice(), sink)
	remoteFeature := spine.NewFeatureRemote(1, guard, spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeClient)
	return &powerLimitHarness{
		node: node, entity: entity, feature: feature, remote: remote, guard: guard,
		remoteFeature: remoteFeature, sink: sink, id: powerLimitID(t, entity, kind),
	}, recorder
}

func (h *powerLimitHarness) write(t *testing.T, watts float64, active bool, duration time.Duration) {
	t.Helper()
	h.counter++
	item := spinemodel.LoadControlLimitDataType{
		LimitId:           spineutil.Ptr(h.id),
		Value:             spinemodel.NewScaledNumberType(watts),
		IsLimitActive:     spineutil.Ptr(active),
		IsLimitChangeable: spineutil.Ptr(true),
	}
	if duration > 0 {
		item.TimePeriod = &spinemodel.TimePeriodType{
			EndTime: spinemodel.NewAbsoluteOrRelativeTimeTypeFromDuration(duration),
		}
	}
	message := &spineapi.Message{
		RequestHeader: &spinemodel.HeaderType{
			AddressSource:      h.remoteFeature.Address(),
			AddressDestination: h.feature.Address(),
			MsgCounter:         spineutil.Ptr(h.counter),
			AckRequest:         spineutil.Ptr(true),
		},
		CmdClassifier: spinemodel.CmdClassifierTypeWrite,
		FeatureRemote: h.remoteFeature,
		DeviceRemote:  h.remote,
		EntityRemote:  h.guard,
		Cmd: spinemodel.CmdType{
			LoadControlLimitListData: &spinemodel.LoadControlLimitListDataType{
				LoadControlLimitData: []spinemodel.LoadControlLimitDataType{item},
			},
		},
	}
	if err := h.feature.HandleMessage(message); err != nil {
		t.Fatal(err)
	}
}

func (h *powerLimitHarness) writeSelected(t *testing.T, item spinemodel.LoadControlLimitDataType) {
	t.Helper()
	h.counter++
	filter := spinemodel.NewFilterTypePartial()
	filter.LoadControlLimitListDataSelectors = &spinemodel.LoadControlLimitListDataSelectorsType{
		LimitId: spineutil.Ptr(h.id),
	}
	remoteFeature := h.remoteFeature
	message := &spineapi.Message{
		RequestHeader: &spinemodel.HeaderType{
			AddressSource:      remoteFeature.Address(),
			AddressDestination: h.feature.Address(),
			MsgCounter:         spineutil.Ptr(h.counter),
			AckRequest:         spineutil.Ptr(true),
		},
		CmdClassifier: spinemodel.CmdClassifierTypeWrite,
		FeatureRemote: remoteFeature,
		DeviceRemote:  h.remote,
		EntityRemote:  h.guard,
		FilterPartial: filter,
		Cmd: spinemodel.CmdType{
			LoadControlLimitListData: &spinemodel.LoadControlLimitListDataType{
				LoadControlLimitData: []spinemodel.LoadControlLimitDataType{item},
			},
		},
	}
	if item.LimitId != nil {
		t.Fatal("selector write carried a limit id")
	}
	if err := h.feature.HandleMessage(message); err != nil {
		t.Fatal(err)
	}
}

func (h *powerLimitHarness) writePartial(t *testing.T, item spinemodel.LoadControlLimitDataType) {
	t.Helper()
	h.counter++
	filter := spinemodel.NewFilterTypePartial()
	filter.LoadControlLimitListDataSelectors = &spinemodel.LoadControlLimitListDataSelectorsType{
		LimitId: spineutil.Ptr(h.id),
	}
	h.send(t, h.remote, h.guard, h.remoteFeature, h.counter, 0, false, &powerLimitWrite{
		item:   item,
		filter: filter,
	})
}

func (h *powerLimitHarness) send(t *testing.T, remote spineapi.DeviceRemoteInterface, guard spineapi.EntityRemoteInterface, remoteFeature spineapi.FeatureRemoteInterface, counter spinemodel.MsgCounterType, watts float64, active bool, partial *powerLimitWrite) {
	t.Helper()
	sendPowerLimit(t, h.feature, remote, guard, remoteFeature, counter, h.id, watts, active, partial)
}

func (h *powerLimitHarness) writeConfiguration(t *testing.T, key spinemodel.DeviceConfigurationKeyIdType, watts float64) {
	t.Helper()
	h.counter++
	filter := spinemodel.NewFilterTypePartial()
	filter.DeviceConfigurationKeyValueListDataSelectors = &spinemodel.DeviceConfigurationKeyValueListDataSelectorsType{
		KeyId: spineutil.Ptr(key),
	}
	feature := h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	if feature == nil {
		t.Fatal("missing device configuration")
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
		FilterPartial: filter,
		Cmd: spinemodel.CmdType{
			DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{
				DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{{
					KeyId: spineutil.Ptr(key),
					Value: &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: spinemodel.NewScaledNumberType(watts)},
				}},
			},
		},
	}
	if err := feature.HandleMessage(message); err != nil {
		t.Fatal(err)
	}
}

func (h *powerLimitHarness) writeDuration(t *testing.T, duration time.Duration) {
	t.Helper()
	h.counter++
	key := powerLimitKeyID(t, h.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
	filter := spinemodel.NewFilterTypePartial()
	filter.DeviceConfigurationKeyValueListDataSelectors = &spinemodel.DeviceConfigurationKeyValueListDataSelectorsType{
		KeyId: spineutil.Ptr(key),
	}
	feature := h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	if feature == nil {
		t.Fatal("missing device configuration")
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
		FilterPartial: filter,
		Cmd: spinemodel.CmdType{
			DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{
				DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{{
					KeyId: spineutil.Ptr(key),
					Value: &spinemodel.DeviceConfigurationKeyValueValueType{Duration: spinemodel.NewDurationType(duration)},
				}},
			},
		},
	}
	if err := feature.HandleMessage(message); err != nil {
		t.Fatal(err)
	}
}

type powerLimitWrite struct {
	item   spinemodel.LoadControlLimitDataType
	filter *spinemodel.FilterType
}

func powerLimitEntity(t *testing.T, node *OutputNode, address string) spineapi.EntityLocalInterface {
	t.Helper()
	node.mu.Lock()
	entity := node.byLetter[address]
	node.mu.Unlock()
	if entity == nil {
		t.Fatalf("missing %s", address)
	}
	return entity
}

func powerLimitID(t *testing.T, entity spineapi.EntityLocalInterface, kind PowerLimitKind) spinemodel.LoadControlLimitIdType {
	t.Helper()
	descriptions := powerLimitDescriptions(t, entity, kind)
	if len(descriptions) != 1 || descriptions[0].LimitId == nil {
		t.Fatalf("descriptions %d", len(descriptions))
	}
	return *descriptions[0].LimitId
}

func seedPowerLimit(t *testing.T, harness *powerLimitHarness, watts float64, active bool) {
	t.Helper()
	load, err := server.NewLoadControl(harness.entity)
	if err != nil {
		t.Fatal(err)
	}
	data := spinemodel.LoadControlLimitDataType{
		LimitId:           spineutil.Ptr(harness.id),
		Value:             spinemodel.NewScaledNumberType(watts),
		IsLimitActive:     spineutil.Ptr(active),
		IsLimitChangeable: spineutil.Ptr(true),
	}
	if err := load.UpdateLimitDataForId(data, nil, harness.id); err != nil {
		t.Fatal(err)
	}
}

func assertPowerLimitValue(t *testing.T, harness *powerLimitHarness, watts float64, active bool) {
	t.Helper()
	load, err := server.NewLoadControl(harness.entity)
	if err != nil {
		t.Fatal(err)
	}
	value, err := load.GetLimitDataForId(harness.id)
	if err != nil || value == nil || value.Value == nil {
		t.Fatalf("limit data %v", err)
	}
	gotActive := value.IsLimitActive != nil && *value.IsLimitActive
	if value.Value.GetValue() != watts || gotActive != active {
		t.Fatalf("stored %v active %v", value.Value.GetValue(), gotActive)
	}
}

func waitPowerLimitEvent(t *testing.T, recorder *powerLimitRecorder, count int) PowerLimitEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		recorder.mu.Lock()
		if len(recorder.events) >= count {
			event := recorder.events[count-1]
			recorder.mu.Unlock()
			return event
		}
		recorder.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("handler calls %d, want %d", recorder.count(), count)
	return PowerLimitEvent{}
}

func waitPowerLimitReply(t *testing.T, sink *powerLimitSink, before int) {
	t.Helper()
	waitPowerLimitReplies(t, sink, before, 1)
}

func waitPowerLimitReplies(t *testing.T, sink *powerLimitSink, before, extra int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sink.count() >= before+extra {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("write replies %d, want %d", sink.count()-before, extra)
}

func assertPowerLimitServed(t *testing.T, node *OutputNode, address string, kind PowerLimitKind) {
	t.Helper()
	actor := spinemodel.UseCaseActorTypeControllableSystem
	name := powerLimitUseCaseName(kind)
	if !node.HasUseCaseSupport(address, actor, name) {
		t.Fatalf("%s missing %s", address, name)
	}
	entity := powerLimitEntity(t, node, address)
	assertPowerLimitAnnouncement(t, entity, name)
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	if feature == nil || feature.Operations()[spinemodel.FunctionTypeDeviceDiagnosisHeartbeatData] == nil {
		t.Fatal("heartbeat function missing")
	}
	if entity.HeartbeatManager() == nil || !entity.HeartbeatManager().IsHeartbeatRunning() {
		t.Fatal("heartbeat is not running")
	}
	assertPowerLimitKey(t, entity, powerLimitFailsafeName(kind))
	assertPowerLimitKey(t, entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
	descriptions := powerLimitDescriptions(t, entity, kind)
	if len(descriptions) != 1 || descriptions[0].Unit == nil || *descriptions[0].Unit != spinemodel.UnitOfMeasurementTypeW {
		t.Fatalf("description %+v", descriptions)
	}
	connection, err := server.NewElectricalConnection(entity)
	if err != nil {
		t.Fatal(err)
	}
	found, err := connection.GetCharacteristicsForFilter(spinemodel.ElectricalConnectionCharacteristicDataType{
		CharacteristicType: spineutil.Ptr(powerLimitCharacteristic(kind)),
	})
	if err != nil || len(found) == 0 {
		t.Fatalf("characteristic %v %d", err, len(found))
	}
}

func assertPowerLimitAnnouncement(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.UseCaseNameType) {
	t.Helper()
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.NodeManagementUseCaseDataType](
		entity.Device().NodeManagement(), spinemodel.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		t.Fatal(err)
	}
	for _, info := range data.UseCaseInformation {
		if info.Actor == nil || *info.Actor != spinemodel.UseCaseActorTypeControllableSystem || info.Address == nil {
			continue
		}
		if entity.Address() == nil || !equalAddress(info.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range info.UseCaseSupport {
			if support.UseCaseName == nil || *support.UseCaseName != name {
				continue
			}
			if support.UseCaseVersion == nil || string(*support.UseCaseVersion) != "1.0.0" ||
				support.UseCaseDocumentSubRevision == nil || *support.UseCaseDocumentSubRevision != spinemodel.UseCaseDocumentSubRevisionRelease ||
				support.UseCaseAvailable == nil || !*support.UseCaseAvailable ||
				!powerLimitScenarios(support.ScenarioSupport) {
				t.Fatalf("support %+v", support)
			}
			return
		}
	}
	t.Fatal("announcement missing")
}

func equalAddress(left, right []spinemodel.AddressEntityType) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func assertPowerLimitKey(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) {
	t.Helper()
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name),
	})
	if err != nil || len(descriptions) != 1 {
		t.Fatalf("key %s %v %d", name, err, len(descriptions))
	}
}

func powerLimitDescriptions(t *testing.T, entity spineapi.EntityLocalInterface, kind PowerLimitKind) []spinemodel.LoadControlLimitDescriptionDataType {
	t.Helper()
	load, err := server.NewLoadControl(entity)
	if err != nil {
		t.Fatal(err)
	}
	descriptions, err := load.GetLimitDescriptionsForFilter(powerLimitDescriptionFilter(kind))
	if err != nil {
		t.Fatal(err)
	}
	return descriptions
}

func powerLimitDescriptionCount(t *testing.T, node *OutputNode, address string, kind PowerLimitKind) int {
	t.Helper()
	return len(powerLimitDescriptions(t, powerLimitEntity(t, node, address), kind))
}

func setPowerLimitFailsafe(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType, watts float64, changeable bool) {
	t.Helper()
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	data := spinemodel.DeviceConfigurationKeyValueDataType{
		Value:             &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: spinemodel.NewScaledNumberType(watts)},
		IsValueChangeable: spineutil.Ptr(changeable),
	}
	if err := configuration.UpdateKeyValueDataForFilter(data, nil, spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name),
	}); err != nil {
		t.Fatal(err)
	}
}

func setPowerLimitDuration(t *testing.T, entity spineapi.EntityLocalInterface, duration time.Duration, changeable bool) {
	t.Helper()
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	data := spinemodel.DeviceConfigurationKeyValueDataType{
		Value:             &spinemodel.DeviceConfigurationKeyValueValueType{Duration: spinemodel.NewDurationType(duration)},
		IsValueChangeable: spineutil.Ptr(changeable),
	}
	if err := configuration.UpdateKeyValueDataForFilter(data, nil, spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum),
	}); err != nil {
		t.Fatal(err)
	}
}

func publishPowerLimitKey(t *testing.T, entity spineapi.EntityLocalInterface, remote spineapi.DeviceRemoteInterface, guard spineapi.EntityRemoteInterface, name spinemodel.DeviceConfigurationKeyNameType) {
	t.Helper()
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name),
	})
	if err != nil || len(descriptions) != 1 || descriptions[0].KeyId == nil {
		t.Fatalf("key %s", name)
	}
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	classifier := spinemodel.CmdClassifierTypeWrite
	spine.Events.Publish(spineapi.EventPayload{
		Ski:           powerLimitRemoteSKI,
		EventType:     spineapi.EventTypeDataChange,
		ChangeType:    spineapi.ElementChangeUpdate,
		Device:        remote,
		Entity:        guard,
		LocalFeature:  feature,
		Function:      spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
		CmdClassifier: &classifier,
		Data: &spinemodel.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{{
				KeyId: descriptions[0].KeyId,
			}},
		},
	})
}

func publishPowerLimitHeartbeat(t *testing.T, entity spineapi.EntityLocalInterface, remote spineapi.DeviceRemoteInterface, guard spineapi.EntityRemoteInterface) {
	t.Helper()
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	classifier := spinemodel.CmdClassifierTypeNotify
	spine.Events.Publish(spineapi.EventPayload{
		Ski:           powerLimitRemoteSKI,
		EventType:     spineapi.EventTypeDataChange,
		ChangeType:    spineapi.ElementChangeUpdate,
		Device:        remote,
		Entity:        guard,
		LocalFeature:  feature,
		Function:      spinemodel.FunctionTypeDeviceDiagnosisHeartbeatData,
		CmdClassifier: &classifier,
		Data:          &spinemodel.DeviceDiagnosisHeartbeatDataType{},
	})
}

func powerLimitRemote(t *testing.T, local spineapi.DeviceLocalInterface, sink *powerLimitSink) (spineapi.DeviceRemoteInterface, spineapi.EntityRemoteInterface) {
	t.Helper()
	return powerLimitRemoteNamed(t, local, sink, powerLimitRemoteSKI, "guard")
}

func powerLimitRemoteNamed(t *testing.T, local spineapi.DeviceLocalInterface, sink *powerLimitSink, ski, device string) (spineapi.DeviceRemoteInterface, spineapi.EntityRemoteInterface) {
	t.Helper()
	remote := spine.NewDeviceRemote(local, ski, spine.NewSender(sink))
	deviceName := spinemodel.AddressDeviceType(device)
	data := &spinemodel.NodeManagementDetailedDiscoveryDataType{
		DeviceInformation: &spinemodel.NodeManagementDetailedDiscoveryDeviceInformationType{
			Description: &spinemodel.NetworkManagementDeviceDescriptionDataType{
				DeviceAddress: &spinemodel.DeviceAddressType{Device: spineutil.Ptr(deviceName)},
			},
		},
		EntityInformation: []spinemodel.NodeManagementDetailedDiscoveryEntityInformationType{{
			Description: &spinemodel.NetworkManagementEntityDescriptionDataType{
				EntityAddress: &spinemodel.EntityAddressType{
					Device: spineutil.Ptr(deviceName),
					Entity: []spinemodel.AddressEntityType{1},
				},
				EntityType: spineutil.Ptr(spinemodel.EntityTypeTypeGridGuard),
			},
		}},
		FeatureInformation: []spinemodel.NodeManagementDetailedDiscoveryFeatureInformationType{{
			Description: &spinemodel.NetworkManagementFeatureDescriptionDataType{
				FeatureAddress: &spinemodel.FeatureAddressType{
					Device:  spineutil.Ptr(deviceName),
					Entity:  []spinemodel.AddressEntityType{1},
					Feature: spineutil.Ptr(spinemodel.AddressFeatureType(0)),
				},
				FeatureType: spineutil.Ptr(spinemodel.FeatureTypeTypeLoadControl),
				Role:        spineutil.Ptr(spinemodel.RoleTypeClient),
			},
		}},
	}
	entities, err := remote.AddEntityAndFeatures(true, data)
	if err != nil || len(entities) == 0 {
		t.Fatal(err)
	}
	remote.UpdateDevice(data.DeviceInformation.Description)
	for _, entity := range entities {
		entity.UpdateDeviceAddress(*remote.Address())
	}
	local.AddRemoteDeviceForSki(ski, remote)
	return remote, entities[0]
}

func sendPowerLimit(t *testing.T, feature spineapi.FeatureLocalInterface, remote spineapi.DeviceRemoteInterface, guard spineapi.EntityRemoteInterface, remoteFeature spineapi.FeatureRemoteInterface, counter spinemodel.MsgCounterType, id spinemodel.LoadControlLimitIdType, watts float64, active bool, partial *powerLimitWrite) {
	t.Helper()
	item := spinemodel.LoadControlLimitDataType{
		LimitId:           spineutil.Ptr(id),
		Value:             spinemodel.NewScaledNumberType(watts),
		IsLimitActive:     spineutil.Ptr(active),
		IsLimitChangeable: spineutil.Ptr(true),
	}
	var filter *spinemodel.FilterType
	if partial != nil {
		item = partial.item
		item.LimitId = spineutil.Ptr(id)
		filter = partial.filter
	}
	message := &spineapi.Message{
		RequestHeader: &spinemodel.HeaderType{
			AddressSource:      remoteFeature.Address(),
			AddressDestination: feature.Address(),
			MsgCounter:         spineutil.Ptr(counter),
			AckRequest:         spineutil.Ptr(true),
		},
		CmdClassifier: spinemodel.CmdClassifierTypeWrite,
		FeatureRemote: remoteFeature,
		DeviceRemote:  remote,
		EntityRemote:  guard,
		FilterPartial: filter,
		Cmd: spinemodel.CmdType{
			LoadControlLimitListData: &spinemodel.LoadControlLimitListDataType{
				LoadControlLimitData: []spinemodel.LoadControlLimitDataType{item},
			},
		},
	}
	if err := feature.HandleMessage(message); err != nil {
		t.Fatal(err)
	}
}

func waitPowerLimitChoice(t *testing.T, choice *powerLimitChoice, count int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if choice.count() >= count {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("handler calls %d, want %d", choice.count(), count)
}

func powerLimitSignalCount(recorder *powerLimitRecorder, signal PowerLimitSignal) int {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	matched := 0
	for _, event := range recorder.events {
		if event.Signal == signal {
			matched++
		}
	}
	return matched
}

func waitPowerLimitSignals(t *testing.T, recorder *powerLimitRecorder, signal PowerLimitSignal, count int) []PowerLimitEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		recorder.mu.Lock()
		matched := make([]PowerLimitEvent, 0, count)
		for _, event := range recorder.events {
			if event.Signal == signal {
				matched = append(matched, event)
			}
		}
		recorder.mu.Unlock()
		if len(matched) >= count {
			return matched[:count]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("signal %s calls, want %d", signal, count)
	return nil
}

func powerLimitKeyID(t *testing.T, entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) spinemodel.DeviceConfigurationKeyIdType {
	t.Helper()
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name),
	})
	if err != nil || len(descriptions) != 1 || descriptions[0].KeyId == nil {
		t.Fatalf("key %s", name)
	}
	return *descriptions[0].KeyId
}

func powerLimitCallbackCount(feature spineapi.FeatureLocalInterface) int {
	value := reflect.ValueOf(feature)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return -1
	}
	field := value.Elem().FieldByName("writeApprovalCallbacks")
	if !field.IsValid() {
		return -1
	}
	callbacks := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	return callbacks.Len()
}

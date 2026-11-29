package eebusfacade

import (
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
	handler := &powerLimitRecorder{answer: PowerLimitAnswer{Answered: true, Approve: true}}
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
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, &powerLimitRecorder{}); err != nil {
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
	harness.write(t, 1800, true, time.Minute)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Address != "a" || event.Kind != PowerLimitKindConsumption || event.Signal != PowerLimitSignalLimit {
		t.Fatalf("event %+v", event)
	}
	if !event.Active || event.Watts != 1800 || event.Duration != time.Minute || event.Changeable {
		t.Fatalf("event %+v", event)
	}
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
	harness.write(t, 1, true, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Watts != 1 || !event.Active || event.Duration != 0 {
		t.Fatalf("event %+v", event)
	}
	assertPowerLimitValue(t, harness, 1, true)
}

func TestOutputPowerLimitUnanswered(t *testing.T) {
	// Answered false is a negative acknowledgement and keeps the seeded limit.
	harness, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, harness, 2500, true)
	recorder.answer = PowerLimitAnswer{}
	harness.write(t, 900, true, 0)
	waitPowerLimitEvent(t, recorder, 1)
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
	harness.write(t, -4, false, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Active || event.Watts != -4 || event.Signal != PowerLimitSignalLimit {
		t.Fatalf("event %+v", event)
	}
	assertPowerLimitValue(t, harness, -4, false)
}

func TestOutputPowerLimitProductionSign(t *testing.T) {
	// Production keeps the wire sign for the handler, including a value above zero.
	harness, recorder := newPowerLimitHarness(t, "Inverter", PowerLimitKindProduction)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	harness.write(t, -500, true, 0)
	event := waitPowerLimitEvent(t, recorder, 1)
	if event.Kind != PowerLimitKindProduction || event.Watts != -500 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	assertPowerLimitValue(t, harness, -500, true)
	harness.write(t, 40, true, 0)
	event = waitPowerLimitEvent(t, recorder, 2)
	if event.Watts != 40 || !event.Active {
		t.Fatalf("event %+v", event)
	}
	assertPowerLimitValue(t, harness, 40, true)
}

func TestOutputPowerLimitHandlerReplacement(t *testing.T) {
	// The address and kind stay. The next write is delivered only to the replacement handler.
	harness, first := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	second := &powerLimitRecorder{answer: PowerLimitAnswer{Answered: true, Approve: true}}
	if err := harness.node.ServePowerLimit("a", PowerLimitKindConsumption, second); err != nil {
		t.Fatal(err)
	}
	harness.write(t, 300, true, 0)
	waitPowerLimitEvent(t, second, 1)
	if first.count() != 0 {
		t.Fatalf("first handler saw %d", first.count())
	}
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
	if err := node.ServePowerLimit("a", PowerLimitKindConsumption, first); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("b", PowerLimitKindConsumption, second); err != nil {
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
	if err := node.ServePowerLimit("a", PowerLimitKindProduction, &powerLimitRecorder{}); err != nil {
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
	if err := node.ServePowerLimit("a", kind, recorder); err != nil {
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
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sink.count() > before {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("write was not answered")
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
	remote := spine.NewDeviceRemote(local, powerLimitRemoteSKI, spine.NewSender(sink))
	deviceName := spinemodel.AddressDeviceType("guard")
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
	local.AddRemoteDeviceForSki(powerLimitRemoteSKI, remote)
	return remote, entities[0]
}

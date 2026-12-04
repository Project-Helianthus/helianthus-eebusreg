package eebusfacade

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type useCaseService struct {
	*fakeRuntimeService
	added []eebusapi.UseCaseInterface
}

func (service *useCaseService) AddUseCase(useCase eebusapi.UseCaseInterface) {
	service.added = append(service.added, useCase)
	useCase.AddFeatures()
	useCase.AddUseCase()
}

type useCaseCall struct {
	class       spinemodel.CmdClassifierType
	source      string
	destination string
}

type useCaseSender struct {
	spineapi.SenderInterface
	mu        sync.Mutex
	calls     []useCaseCall
	responses []spinemodel.MsgCounterType
}

func (sender *useCaseSender) record(class spinemodel.CmdClassifierType, source, destination *spinemodel.FeatureAddressType) *spinemodel.MsgCounterType {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	sender.calls = append(sender.calls, useCaseCall{class: class, source: source.String(), destination: destination.String()})
	return util.Ptr(spinemodel.MsgCounterType(len(sender.calls)))
}

func (sender *useCaseSender) Request(
	class spinemodel.CmdClassifierType, source, destination *spinemodel.FeatureAddressType, _ bool, _ []spinemodel.CmdType,
) (*spinemodel.MsgCounterType, error) {
	return sender.record(class, source, destination), nil
}

func (sender *useCaseSender) Subscribe(
	source, destination *spinemodel.FeatureAddressType, _ spinemodel.FeatureTypeType,
) (*spinemodel.MsgCounterType, error) {
	return sender.record(spinemodel.CmdClassifierTypeCall, source, destination), nil
}

func (sender *useCaseSender) snapshot() []useCaseCall {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	return append([]useCaseCall(nil), sender.calls...)
}

type useCaseSessions struct {
	mu    sync.Mutex
	index uint64
	up    bool
}

func (sessions *useCaseSessions) get(string) (uint64, bool) {
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	return sessions.index, sessions.up
}

func (sessions *useCaseSessions) set(index uint64, up bool) {
	sessions.mu.Lock()
	sessions.index, sessions.up = index, up
	sessions.mu.Unlock()
}

type useCaseRig struct {
	local    *spine.DeviceLocal
	service  *useCaseService
	peer     *spine.DeviceRemote
	entity   *spine.EntityRemote
	sender   *useCaseSender
	sessions *useCaseSessions
	clock    *remoteSubscriptionClock
	useCases *remoteUseCases
	ski      string
	address  string
}

func newUseCaseRig(t *testing.T, name, ski string, entityID spinemodel.AddressEntityType,
	announce func(*spinemodel.NodeManagementUseCaseDataType, spinemodel.FeatureAddressType),
	publisher ...func(*remoteUseCases, string),
) *useCaseRig {
	t.Helper()
	rig := &useCaseRig{
		sender: &useCaseSender{}, sessions: &useCaseSessions{index: 1, up: true}, ski: ski, address: "peer-" + name,
		clock: &remoteSubscriptionClock{now: time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)},
	}
	rig.local = spine.NewDeviceLocal("", "", "", "", "local-"+name, spinemodel.DeviceTypeTypeEnergyManagementSystem, "")
	cem := spine.NewEntityLocal(rig.local, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1}, 0)
	rig.local.AddEntity(cem)
	rig.service = &useCaseService{fakeRuntimeService: &fakeRuntimeService{started: make(chan struct{}), localDevice: rig.local}}
	rig.peer = spine.NewDeviceRemote(rig.local, ski, rig.sender)
	rig.peer.UpdateDevice(&spinemodel.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &spinemodel.DeviceAddressType{Device: util.Ptr(spinemodel.AddressDeviceType(rig.address))},
		DeviceType:    util.Ptr(spinemodel.DeviceTypeTypeElectricitySupplySystem),
	})
	rig.entity = spine.NewEntityRemote(rig.peer, spinemodel.EntityTypeTypeGridConnectionPointOfPremises, []spinemodel.AddressEntityType{entityID})
	rig.peer.AddEntity(rig.entity)
	rig.local.AddRemoteDeviceForSki(ski, rig.peer)
	server := spine.NewFeatureRemote(5, rig.entity, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	server.SetOperations([]spinemodel.FunctionPropertyType{
		{
			Function:           util.Ptr(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData),
			PossibleOperations: &spinemodel.PossibleOperationsType{Read: &spinemodel.PossibleOperationsReadType{}},
		},
		{
			Function:           util.Ptr(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData),
			PossibleOperations: &spinemodel.PossibleOperationsType{Read: &spinemodel.PossibleOperationsReadType{}},
		},
	})
	rig.entity.AddFeature(server)
	var publish func(*remoteUseCases, string)
	if len(publisher) != 0 {
		publish = publisher[0]
	}
	useCases, err := registerRemoteUseCases(rig.service, rig.clock.Now, nil, rig.sessions.get, nil, publish)
	if err != nil || useCases == nil {
		t.Fatalf("registerRemoteUseCases() = %v, %v", useCases, err)
	}
	rig.useCases = useCases
	t.Cleanup(useCases.stop)
	if announce != nil {
		data := &spinemodel.NodeManagementUseCaseDataType{}
		announce(data, *server.Address())
		rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
	}
	return rig
}

func (rig *useCaseRig) useCaseEvent(data *spinemodel.NodeManagementUseCaseDataType, classifier spinemodel.CmdClassifierType) spineapi.EventPayload {
	node := rig.peer.Entity(spine.DeviceInformationAddressEntity).FeatureOfTypeAndRole(
		spinemodel.FeatureTypeTypeNodeManagement, spinemodel.RoleTypeSpecial,
	)
	return spineapi.EventPayload{
		Ski: rig.ski, EventType: spineapi.EventTypeDataChange, ChangeType: spineapi.ElementChangeUpdate,
		Device: rig.peer, Entity: node.Entity(), Feature: node, CmdClassifier: &classifier, Data: data,
	}
}

func (rig *useCaseRig) dataEvent(function spinemodel.FunctionType, data any, classifier spinemodel.CmdClassifierType) spineapi.EventPayload {
	return addressedUseCaseEvent(rig.ski, rig.peer, rig.entity, function, data, classifier)
}

func (rig *useCaseRig) publishDirect(t *testing.T, payload spineapi.EventPayload) {
	t.Helper()
	rig.useCases.HandleEvent(payload)
}

func (rig *useCaseRig) observation(connected bool) runtimeGraphObservation {
	index, up := rig.sessions.get(rig.ski)
	state := "disconnected"
	if connected && up {
		state = "connected"
	}
	return runtimeGraphObservation{
		RemoteSKI: rig.ski, SessionState: state, SessionIndex: index, Paired: true, PairingState: "paired",
		ShipID: "ship-" + rig.ski[:4],
	}
}

func (rig *useCaseRig) snapshot() RemoteMonitoringRemote {
	snapshot := rig.useCases.snapshot([]runtimeGraphObservation{rig.observation(true)})
	return snapshot.Remotes[0]
}

func useCaseDescription(id uint, measurement spinemodel.MeasurementTypeType, scope spinemodel.ScopeTypeType, unit spinemodel.UnitOfMeasurementType) spinemodel.MeasurementDescriptionDataType {
	identifier := spinemodel.MeasurementIdType(id)
	commodity := spinemodel.CommodityTypeTypeElectricity
	description := spinemodel.MeasurementDescriptionDataType{
		MeasurementId: &identifier, MeasurementType: &measurement, CommodityType: &commodity, ScopeType: &scope,
	}
	if unit != "" {
		description.Unit = &unit
	}
	return description
}

func useCaseValue(id uint, number int64, scale int) spinemodel.MeasurementDataType {
	identifier := spinemodel.MeasurementIdType(id)
	n, s := spinemodel.NumberType(number), spinemodel.ScaleType(scale)
	return spinemodel.MeasurementDataType{MeasurementId: &identifier, Value: &spinemodel.ScaledNumberType{Number: &n, Scale: &s}}
}

func useCasePhase(id uint, phase spinemodel.ElectricalConnectionPhaseNameType) spinemodel.ElectricalConnectionParameterDescriptionDataType {
	identifier := spinemodel.MeasurementIdType(id)
	return spinemodel.ElectricalConnectionParameterDescriptionDataType{MeasurementId: &identifier, AcMeasuredPhases: &phase}
}

func announceBoth(scenariosGrid, scenariosPower []spinemodel.UseCaseScenarioSupportType) func(*spinemodel.NodeManagementUseCaseDataType, spinemodel.FeatureAddressType) {
	return func(data *spinemodel.NodeManagementUseCaseDataType, address spinemodel.FeatureAddressType) {
		if scenariosGrid != nil {
			data.AddUseCaseSupport(address, spinemodel.UseCaseActorTypeGridConnectionPoint,
				spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, "1.0.0", "release", true, scenariosGrid)
		}
		if scenariosPower != nil {
			data.AddUseCaseSupport(address, spinemodel.UseCaseActorTypeMonitoredUnit,
				spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, "1.0.0", "release", true, scenariosPower)
		}
	}
}

func scenarioRange(count int) []spinemodel.UseCaseScenarioSupportType {
	out := make([]spinemodel.UseCaseScenarioSupportType, 0, count)
	for scenario := 1; scenario <= count; scenario++ {
		out = append(out, spinemodel.UseCaseScenarioSupportType(scenario))
	}
	return out
}

func feedUseCaseData(t *testing.T, rig *useCaseRig, classifier spinemodel.CmdClassifierType) map[string]any {
	t.Helper()
	descriptions := &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
		useCaseDescription(1, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
		useCaseDescription(2, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeGridFeedIn, spinemodel.UnitOfMeasurementTypeWh),
		useCaseDescription(3, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeGridConsumption, spinemodel.UnitOfMeasurementTypeWh),
		useCaseDescription(4, spinemodel.MeasurementTypeTypeCurrent, spinemodel.ScopeTypeTypeACCurrent, spinemodel.UnitOfMeasurementTypeA),
		useCaseDescription(5, spinemodel.MeasurementTypeTypeCurrent, spinemodel.ScopeTypeTypeACCurrent, spinemodel.UnitOfMeasurementTypeA),
		useCaseDescription(6, spinemodel.MeasurementTypeTypeVoltage, spinemodel.ScopeTypeTypeACVoltage, spinemodel.UnitOfMeasurementTypeV),
		useCaseDescription(7, spinemodel.MeasurementTypeTypeFrequency, spinemodel.ScopeTypeTypeACFrequency, spinemodel.UnitOfMeasurementTypeHz),
		useCaseDescription(8, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPower, spinemodel.UnitOfMeasurementTypeW),
		useCaseDescription(9, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeACEnergyConsumed, spinemodel.UnitOfMeasurementTypeWh),
		useCaseDescription(10, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeACEnergyProduced, spinemodel.UnitOfMeasurementTypeWh),
	}}
	phases := &spinemodel.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []spinemodel.ElectricalConnectionParameterDescriptionDataType{
			useCasePhase(4, spinemodel.ElectricalConnectionPhaseNameTypeA),
			useCasePhase(5, spinemodel.ElectricalConnectionPhaseNameTypeB),
			useCasePhase(6, spinemodel.ElectricalConnectionPhaseNameTypeC),
			useCasePhase(8, spinemodel.ElectricalConnectionPhaseNameTypeA),
		},
	}
	values := &spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{
		useCaseValue(1, 1500, 0), useCaseValue(2, 70, 1), useCaseValue(3, 4200, 0), useCaseValue(4, 12, -1),
		useCaseValue(5, 34, -1), useCaseValue(6, 2301, -1), useCaseValue(7, 5001, -2), useCaseValue(8, 480, 0),
		useCaseValue(9, 9000, 0), useCaseValue(10, 15, 2),
	}}
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	keyName := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	keys := &spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
		DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{{KeyId: &key, KeyName: &keyName}},
	}
	number, scale := spinemodel.NumberType(70), spinemodel.ScaleType(0)
	factor := &spinemodel.DeviceConfigurationKeyValueListDataType{
		DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{{
			KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: &spinemodel.ScaledNumberType{Number: &number, Scale: &scale}},
		}},
	}
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, classifier))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, phases, classifier))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, keys, classifier))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData, values, classifier))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData, factor, classifier))
	if os.Getenv("MANIFEST_CASE") != "mpc" {
		return nil
	}
	phaseByMeasurement := make(map[spinemodel.MeasurementIdType]spinemodel.ElectricalConnectionPhaseNameType)
	for _, phase := range phases.ElectricalConnectionParameterDescriptionData {
		phaseByMeasurement[*phase.MeasurementId] = *phase.AcMeasuredPhases
	}
	var measurements []map[string]any
	for index, description := range descriptions.MeasurementDescriptionData {
		switch *description.ScopeType {
		case spinemodel.ScopeTypeTypeGridFeedIn, spinemodel.ScopeTypeTypeGridConsumption:
			continue
		}
		row := values.MeasurementData[index]
		measurement := manifestMeasurement(t, description, row)
		if phase, ok := phaseByMeasurement[*row.MeasurementId]; ok {
			measurement["phase"] = phase
		}
		measurements = append(measurements, measurement)
	}
	return map[string]any{"classifier": classifier, "measurements": measurements}
}

type useCaseKey struct {
	useCase  string
	scenario uint
	name     string
	phase    string
}

func useCaseObservationsByKey(t *testing.T, remote RemoteMonitoringRemote) map[useCaseKey]RemoteMonitoringObservation {
	t.Helper()
	out := map[useCaseKey]RemoteMonitoringObservation{}
	for _, entity := range remote.Entities {
		for _, observation := range entity.Observations {
			key := useCaseKey{useCase: entity.UseCase, scenario: observation.Scenario, name: observation.Name, phase: observation.Phase}
			if _, duplicate := out[key]; duplicate {
				t.Fatalf("duplicate observation %+v", key)
			}
			out[key] = observation
		}
	}
	return out
}

func TestRemoteUseCasesServeEveryGridAndPowerScenario(t *testing.T) {
	rig := newUseCaseRig(t, "a", strings.Repeat("a", 40), 3, announceBoth(scenarioRange(7), scenarioRange(5)))
	input := feedUseCaseData(t, rig, spinemodel.CmdClassifierTypeReply)
	remote := rig.snapshot()
	if len(remote.Entities) != 2 {
		t.Fatalf("entities = %+v, want one per announced use case", remote.Entities)
	}
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	power := string(spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption)
	want := []struct {
		key    useCaseKey
		number float64
		unit   string
	}{
		{useCaseKey{grid, 1, "powerLimitationFactor", ""}, 70, "%"},
		{useCaseKey{grid, 2, "power", ""}, 1500, "W"},
		{useCaseKey{grid, 3, "energyFeedIn", ""}, 700, "Wh"},
		{useCaseKey{grid, 4, "energyConsumed", ""}, 4200, "Wh"},
		{useCaseKey{grid, 5, "currentPerPhase", "a"}, 1.2, "A"},
		{useCaseKey{grid, 5, "currentPerPhase", "b"}, 3.4, "A"},
		{useCaseKey{grid, 6, "voltagePerPhase", "c"}, 230.1, "V"},
		{useCaseKey{grid, 7, "frequency", ""}, 50.01, "Hz"},
		{useCaseKey{power, 1, "power", ""}, 1500, "W"},
		{useCaseKey{power, 1, "powerPerPhase", "a"}, 480, "W"},
		{useCaseKey{power, 2, "energyConsumed", ""}, 9000, "Wh"},
		{useCaseKey{power, 2, "energyProduced", ""}, 1500, "Wh"},
		{useCaseKey{power, 3, "currentPerPhase", "a"}, 1.2, "A"},
		{useCaseKey{power, 4, "voltagePerPhase", "c"}, 230.1, "V"},
		{useCaseKey{power, 5, "frequency", ""}, 50.01, "Hz"},
	}
	got := useCaseObservationsByKey(t, remote)
	if len(got) != len(want)+1 {
		t.Fatalf("observation count = %d, want %d (power-use-case current phase b is served too): %+v", len(got), len(want)+1, got)
	}
	for _, expected := range want {
		observation, ok := got[expected.key]
		if !ok {
			t.Errorf("%+v missing", expected.key)
			continue
		}
		if diff := observation.Number - expected.number; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%+v number = %v, want %v", expected.key, observation.Number, expected.number)
		}
		if observation.Unit != expected.unit || observation.Source != RemoteMonitoringSourceReply ||
			!observation.Updated.Equal(rig.clock.Now()) || observation.Stale {
			t.Errorf("%+v = %+v, want unit %s, reply source, update time %v, not stale", expected.key, observation, expected.unit, rig.clock.Now())
		}
	}
	entity := remote.Entities[0]
	if entity.DeviceAddress != rig.address || entity.DeviceType != string(spinemodel.DeviceTypeTypeElectricitySupplySystem) ||
		len(entity.EntityAddress) != 1 || entity.EntityAddress[0] != 3 ||
		entity.EntityType != string(spinemodel.EntityTypeTypeGridConnectionPointOfPremises) || len(entity.Scenarios) == 0 {
		t.Fatalf("entity identity = %+v", entity)
	}
	if os.Getenv("MANIFEST_CASE") == "mpc" && !t.Failed() {
		unannouncedInput, unannounced := checkUseCasesConsumeOnlyAnnouncedScenarios(t)
		liveState := manifestUseCaseState(remote, power)
		liveState["functions"] = []spinemodel.FunctionType{
			spinemodel.FunctionTypeMeasurementDescriptionListData,
			spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
			spinemodel.FunctionTypeMeasurementListData,
		}
		logUseCaseManifest(t, "mpc", "eebus.remote.mpc",
			map[string]any{"live": input, "unannounced": unannouncedInput},
			map[string]any{"live": liveState, "unannounced": manifestUseCaseState(unannounced, power)})
		for _, expected := range want {
			if expected.key.useCase == power {
				for _, field := range manifestNumberFields(expected.key, expected.number, expected.unit, got[expected.key]) {
					t.Log(field)
				}
			}
		}
		for _, entity := range unannounced.Entities {
			if entity.UseCase == power {
				_, present := observationNamed(entity, 5, "frequency", "")
				t.Logf("MANIFEST_FIELD field=unannounced.observation_count expected=1 observed=%d", len(entity.Observations))
				t.Logf("MANIFEST_FIELD field=unannounced.s5.frequency.present expected=true observed=%t", present)
			}
		}
	}
	if os.Getenv("MANIFEST_CASE") == "mgcp" && !t.Failed() {
		for _, expected := range want {
			if expected.key.useCase == grid {
				for _, field := range manifestNumberFields(expected.key, expected.number, expected.unit, got[expected.key]) {
					t.Log(field)
				}
			}
		}
	}

}

func TestRemoteUseCasesConsumeOnlyAnnouncedScenarios(t *testing.T) {
	checkUseCasesConsumeOnlyAnnouncedScenarios(t)
}

func checkUseCasesConsumeOnlyAnnouncedScenarios(t *testing.T) (map[string]any, RemoteMonitoringRemote) {
	t.Helper()
	rig := newUseCaseRig(t, "b", strings.Repeat("b", 40), 3,
		announceBoth([]spinemodel.UseCaseScenarioSupportType{2}, []spinemodel.UseCaseScenarioSupportType{5}))
	input := feedUseCaseData(t, rig, spinemodel.CmdClassifierTypeNotify)
	remote := rig.snapshot()
	got := useCaseObservationsByKey(t, remote)
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	power := string(spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption)
	if len(got) != 2 {
		t.Fatalf("observations = %+v, want only the announced scenarios", got)
	}
	if observation := got[useCaseKey{grid, 2, "power", ""}]; observation.Source != RemoteMonitoringSourceNotify {
		t.Fatalf("grid power = %+v, want a notify source", observation)
	}
	if _, ok := got[useCaseKey{power, 5, "frequency", ""}]; !ok {
		t.Fatalf("power frequency missing: %+v", got)
	}
	if os.Getenv("MANIFEST_CASE") == "mgcp" {
		for _, entity := range remote.Entities {
			if entity.UseCase == grid {
				observation, _ := observationNamed(entity, 2, "power", "")
				t.Logf("MANIFEST_FIELD field=unannounced.observation_count expected=1 observed=%d", len(entity.Observations))
				t.Logf("MANIFEST_FIELD field=unannounced.s2.power.source expected=notify observed=%s", observation.Source)
			}
		}
	}

	return input, remote
}

func TestRemoteUseCasesAbsentValueIsAbsentNeverZero(t *testing.T) {
	rig := newUseCaseRig(t, "c", strings.Repeat("c", 40), 3, announceBoth(scenarioRange(7), nil))
	descriptions := &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
		useCaseDescription(1, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
		useCaseDescription(7, spinemodel.MeasurementTypeTypeFrequency, spinemodel.ScopeTypeTypeACFrequency, spinemodel.UnitOfMeasurementTypeHz),
		useCaseDescription(4, spinemodel.MeasurementTypeTypeCurrent, spinemodel.ScopeTypeTypeACCurrent, spinemodel.UnitOfMeasurementTypeA),
		useCaseDescription(3, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeGridConsumption, "kWh"),
	}}
	values := &spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{
		useCaseValue(1, 0, 0), useCaseValue(4, 5, 0), useCaseValue(3, 9, 0),
		{MeasurementId: util.Ptr(spinemodel.MeasurementIdType(7))},
	}}
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, spinemodel.CmdClassifierTypeReply))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData, values, spinemodel.CmdClassifierTypeReply))
	got := useCaseObservationsByKey(t, rig.snapshot())
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	if len(got) != 1 {
		t.Fatalf("observations = %+v, want only the real zero power value", got)
	}
	if observation, ok := got[useCaseKey{grid, 2, "power", ""}]; !ok || observation.Number != 0 {
		t.Fatalf("power = %+v, want the value the remote sent", observation)
	}
	if os.Getenv("MANIFEST_CASE") == "mgcp" {
		t.Logf("MANIFEST_FIELD field=invalid.observation_count expected=1 observed=%d", len(got))
		t.Logf("MANIFEST_FIELD field=invalid.s2.power.value expected=0 observed=%g", got[useCaseKey{grid, 2, "power", ""}].Number)
		for _, key := range []useCaseKey{{grid, 4, "energyConsumed", ""}, {grid, 5, "currentPerPhase", ""}, {grid, 7, "frequency", ""}} {
			_, present := got[key]
			t.Logf("MANIFEST_FIELD field=invalid.s%d.%s.present expected=false observed=%t", key.scenario, key.name, present)
		}
	}

}

func TestRemoteUseCasesStaleAfterDisconnectKeepsValueAndTime(t *testing.T) {
	rig := newUseCaseRig(t, "d", strings.Repeat("d", 40), 3, announceBoth(scenarioRange(7), nil))
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	descriptions := &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
		useCaseDescription(1, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
	}}
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, spinemodel.CmdClassifierTypeReply))
	notifiedAt := rig.clock.Now()
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(1, 1500, 0)}},
		spinemodel.CmdClassifierTypeNotify))
	rig.clock.set(notifiedAt.Add(time.Minute))
	repliedAt := rig.clock.Now()
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	name := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
		&spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{{KeyId: &key, KeyName: &name}}},
		spinemodel.CmdClassifierTypeReply))
	number, scale := spinemodel.NumberType(60), spinemodel.ScaleType(0)
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
		&spinemodel.DeviceConfigurationKeyValueListDataType{DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{{
			KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: &spinemodel.ScaledNumberType{Number: &number, Scale: &scale}},
		}}}, spinemodel.CmdClassifierTypeReply))
	rig.clock.set(repliedAt.Add(time.Hour))

	before := useCaseObservationsByKey(t, rig.snapshot())
	rig.sessions.set(1, false)
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(1, 1800, 0)}},
		spinemodel.CmdClassifierTypeReply))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(1, 1900, 0)}},
		spinemodel.CmdClassifierTypeNotify))
	after := useCaseObservationsByKey(t, rig.useCases.snapshot([]runtimeGraphObservation{rig.observation(false)}).Remotes[0])
	for _, key := range []useCaseKey{{grid, 2, "power", ""}, {grid, 1, "powerLimitationFactor", ""}} {
		current, retained := before[key], after[key]
		if current.Stale || !retained.Stale {
			t.Errorf("%+v stale before = %v, after = %v; want false then true", key, current.Stale, retained.Stale)
		}
		if retained.Number != current.Number || !retained.Updated.Equal(current.Updated) || retained.Source != current.Source {
			t.Errorf("%+v after disconnect = %+v, before = %+v; want the same value, time and source", key, retained, current)
		}
	}
	if before[useCaseKey{grid, 2, "power", ""}].Source != RemoteMonitoringSourceNotify ||
		!before[useCaseKey{grid, 2, "power", ""}].Updated.Equal(notifiedAt) {
		t.Errorf("notified value = %+v, want notify at %v", before[useCaseKey{grid, 2, "power", ""}], notifiedAt)
	}
	if before[useCaseKey{grid, 1, "powerLimitationFactor", ""}].Source != RemoteMonitoringSourceReply ||
		!before[useCaseKey{grid, 1, "powerLimitationFactor", ""}].Updated.Equal(repliedAt) {
		t.Errorf("reply-only value = %+v, want reply at %v", before[useCaseKey{grid, 1, "powerLimitationFactor", ""}], repliedAt)
	}

	rig.sessions.set(2, true)
	reconnected := useCaseObservationsByKey(t, rig.snapshot())
	if !reconnected[useCaseKey{grid, 2, "power", ""}].Stale {
		t.Fatalf("a value from the previous connection must stay stale until the remote replies again")
	}
	rig.clock.set(repliedAt.Add(2 * time.Hour))
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(1, 1600, 0)}},
		spinemodel.CmdClassifierTypeReply))
	refreshed := useCaseObservationsByKey(t, rig.snapshot())
	if power := refreshed[useCaseKey{grid, 2, "power", ""}]; power.Stale || power.Number != 1600 || power.Source != RemoteMonitoringSourceReply {
		t.Fatalf("power after the new reply = %+v", power)
	}
	if !refreshed[useCaseKey{grid, 1, "powerLimitationFactor", ""}].Stale {
		t.Fatalf("the factor was not replied again and stays stale")
	}
	if os.Getenv("MANIFEST_CASE") == "mgcp" {
		powerKey := useCaseKey{grid, 2, "power", ""}
		factorKey := useCaseKey{grid, 1, "powerLimitationFactor", ""}
		for _, key := range []useCaseKey{powerKey, factorKey} {
			prefix := fmt.Sprintf("retained.disconnected.s%d.%s", key.scenario, key.name)
			current, kept := before[key], after[key]
			t.Logf("MANIFEST_FIELD field=%s.stale expected=true observed=%t", prefix, kept.Stale)
			t.Logf("MANIFEST_FIELD field=%s.source expected=%s observed=%s", prefix, current.Source, kept.Source)
			t.Logf("MANIFEST_FIELD field=%s.value_retained expected=true observed=%t", prefix, kept.Number == current.Number)
			t.Logf("MANIFEST_FIELD field=%s.time_retained expected=true observed=%t", prefix, kept.Updated.Equal(current.Updated))
		}
		t.Logf("MANIFEST_FIELD field=retained.reconnected.s2.power.stale expected=true observed=%t", reconnected[powerKey].Stale)
		t.Logf("MANIFEST_FIELD field=retained.refreshed.s2.power.value expected=1600 observed=%g", refreshed[powerKey].Number)
		t.Logf("MANIFEST_FIELD field=retained.refreshed.s2.power.source expected=reply observed=%s", refreshed[powerKey].Source)
		t.Logf("MANIFEST_FIELD field=retained.refreshed.s2.power.stale expected=false observed=%t", refreshed[powerKey].Stale)
		t.Logf("MANIFEST_FIELD field=retained.refreshed.s1.powerLimitationFactor.stale expected=true observed=%t", refreshed[factorKey].Stale)
	}

}

func TestRemoteUseCasesNotifiedAccessorStaysUnavailableForReplyOnlyValue(t *testing.T) {
	specs := []remoteSubscriptionFeatureSpec{
		{address: 11, featureType: spinemodel.FeatureTypeTypeMeasurement, role: spinemodel.RoleTypeServer,
			function: spinemodel.FunctionTypeMeasurementListData, readable: true},
		{address: 13, featureType: spinemodel.FeatureTypeTypeDeviceConfiguration, role: spinemodel.RoleTypeServer,
			function: spinemodel.FunctionTypeDeviceConfigurationKeyValueListData, readable: true},
	}
	fixture := newRemoteSubscriptionFixture(t, strings.Repeat("e", 40), specs)
	handler := newRemoteSubscriptionHandler(t, fixture, remoteSubscriptionTrustAll)
	sessions := &useCaseSessions{index: 4, up: true}
	service := &useCaseService{fakeRuntimeService: &fakeRuntimeService{started: make(chan struct{}), localDevice: fixture.local}}
	useCases, err := registerRemoteUseCases(service, fixture.clock.Now, nil, sessions.get, nil, nil)
	if err != nil || useCases == nil {
		t.Fatalf("registerRemoteUseCases() = %v, %v", useCases, err)
	}
	t.Cleanup(useCases.stop)
	backend := &serviceBackend{rawFeatures: fixture.bridge, handler: handler, useCases: useCases}
	observe := func(state string, index uint64) {
		handler.mu.Lock()
		handler.observations[fixture.remoteSKI] = runtimeGraphObservation{
			RemoteSKI: fixture.remoteSKI, SessionState: state, SessionIndex: index, Paired: true, PairingState: "paired",
		}
		handler.mu.Unlock()
	}
	observe("connected", 4)
	fixture.admit(t, 4)
	fixture.establish(t, 2)

	classifierReply := spinemodel.CmdClassifierTypeReply
	data := &spinemodel.NodeManagementUseCaseDataType{}
	data.AddUseCaseSupport(*fixture.feature(11).Address(), spinemodel.UseCaseActorTypeGridConnectionPoint,
		spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, "1.0.0", "release", true,
		[]spinemodel.UseCaseScenarioSupportType{1, 2})
	node := fixture.base.Entity(spine.DeviceInformationAddressEntity).FeatureOfTypeAndRole(
		spinemodel.FeatureTypeTypeNodeManagement, spinemodel.RoleTypeSpecial)
	useCases.HandleEvent(spineapi.EventPayload{
		Ski: fixture.remoteSKI, EventType: spineapi.EventTypeDataChange, ChangeType: spineapi.ElementChangeUpdate,
		Device: fixture.remote, Entity: node.Entity(), Feature: node, CmdClassifier: &classifierReply, Data: data,
	})
	descriptionID := spinemodel.MeasurementIdType(3)
	power := spinemodel.MeasurementTypeTypePower
	scope := spinemodel.ScopeTypeTypeACPowerTotal
	commodity := spinemodel.CommodityTypeTypeElectricity
	reply := func(function spinemodel.FunctionType, payload any) {
		event := addressedUseCaseEvent(fixture.remoteSKI, fixture.remote, fixture.entity, function, payload, classifierReply)
		if event.Feature == nil {
			event.Feature = fixture.feature(11)
		}
		useCases.HandleEvent(event)
	}
	reply(spinemodel.FunctionTypeMeasurementDescriptionListData, &spinemodel.MeasurementDescriptionListDataType{
		MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{{
			MeasurementId: &descriptionID, MeasurementType: &power, ScopeType: &scope, CommodityType: &commodity,
		}},
	})
	key := spinemodel.DeviceConfigurationKeyIdType(5)
	keyName := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	reply(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, &spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
		DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{{KeyId: &key, KeyName: &keyName}},
	})
	number, plainScale := spinemodel.NumberType(55), spinemodel.ScaleType(0)
	reply(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData, &spinemodel.DeviceConfigurationKeyValueListDataType{
		DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{{
			KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: &spinemodel.ScaledNumberType{Number: &number, Scale: &plainScale}},
		}},
	})
	repliedAt := fixture.clock.Now()
	fixture.clock.set(repliedAt.Add(time.Minute))
	notified := remoteSubscriptionNotify(t, fixture, fixture.feature(11), spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(3, 1500, 0)}})
	handler.HandleEvent(notified)
	useCases.HandleEvent(notified)
	notifiedAt := fixture.clock.Now()

	read := func() map[useCaseKey]RemoteMonitoringObservation {
		snapshot, err := backend.RemoteMonitoringGet(context.Background())
		if err != nil || len(snapshot.Remotes) != 1 {
			t.Fatalf("RemoteMonitoringGet() = %+v, %v", snapshot, err)
		}
		return useCaseObservationsByKey(t, snapshot.Remotes[0])
	}
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	factorKey, powerKey := useCaseKey{grid, 1, "powerLimitationFactor", ""}, useCaseKey{grid, 2, "power", ""}
	connected := read()
	factorTarget := fixture.target(13, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.FunctionTypeDeviceConfigurationKeyValueListData)
	powerTarget := fixture.target(11, spinemodel.FeatureTypeTypeMeasurement, spinemodel.FunctionTypeMeasurementListData)
	if _, terminal := backend.FeatureNotifiedDataGet(context.Background(), remoteSubscriptionAuthorization(), powerTarget); terminal != nil {
		t.Fatalf("notified read of the notified value = %+v", terminal)
	}
	if _, terminal := backend.FeatureNotifiedDataGet(
		context.Background(), remoteSubscriptionAuthorization(), factorTarget,
	); terminal == nil || terminal.Code != eebusraw.ErrorCodeV1NotFound {
		t.Fatalf("last-notified accessor for the reply-only value = %+v, want not_found", terminal)
	}
	subscribed, _ := fixture.sender.calls()

	fixture.bridge.retireRemote(fixture.remoteSKI, 4)
	observe("disconnected", 4)
	disconnected := read()
	for _, key := range []useCaseKey{factorKey, powerKey} {
		if connected[key].Stale || !disconnected[key].Stale ||
			disconnected[key].Number != connected[key].Number || !disconnected[key].Updated.Equal(connected[key].Updated) {
			t.Errorf("%+v before = %+v, after disconnect = %+v", key, connected[key], disconnected[key])
		}
	}
	if !disconnected[factorKey].Updated.Equal(repliedAt) || disconnected[factorKey].Number != 55 ||
		!disconnected[powerKey].Updated.Equal(notifiedAt) || disconnected[powerKey].Number != 1500 {
		t.Errorf("retained values = %+v / %+v", disconnected[factorKey], disconnected[powerKey])
	}
	for _, target := range []eebusraw.FeatureTargetV1{factorTarget, powerTarget} {
		if _, terminal := backend.FeatureNotifiedDataGet(
			context.Background(), remoteSubscriptionAuthorization(), target,
		); terminal == nil || terminal.Code != eebusraw.ErrorCodeV1NotFound {
			t.Errorf("last-notified accessor after disconnect = %+v, want not_found", terminal)
		}
	}

	observe("connected", 5)
	fixture.admit(t, 5)
	again, unsubscribed := fixture.sender.calls()
	if len(again) != len(subscribed) || len(unsubscribed) != 0 {
		t.Fatalf("reconnect sent subscriptions %+v (before %+v) and unsubscriptions %+v", again, subscribed, unsubscribed)
	}
}

func TestRemoteUseCasesRevokedRemoteLosesRetainedValues(t *testing.T) {
	rig := newUseCaseRig(t, "f", strings.Repeat("f", 40), 3, announceBoth(scenarioRange(7), nil))
	feedUseCaseData(t, rig, spinemodel.CmdClassifierTypeReply)
	if len(rig.snapshot().Entities) == 0 {
		t.Fatal("no entities before revocation")
	}
	revoked := false
	rig.useCases.revoked = func(string) bool { return revoked }
	revoked = true
	snapshot := rig.useCases.snapshot([]runtimeGraphObservation{rig.observation(false)})
	if len(snapshot.Remotes) != 1 || len(snapshot.Remotes[0].Entities) != 0 {
		t.Fatalf("revoked remote = %+v, want it listed without values", snapshot.Remotes)
	}
	revoked = false
	if after := rig.useCases.snapshot([]runtimeGraphObservation{rig.observation(true)}); len(after.Remotes[0].Entities) != 0 {
		t.Fatalf("values returned after revocation: %+v", after.Remotes[0].Entities)
	}
}

func TestRemoteUseCasesUnpairedRemoteIsListedWithItsStateAndNoValues(t *testing.T) {
	rig := newUseCaseRig(t, "g", strings.Repeat("0", 40), 3, announceBoth(scenarioRange(7), nil))
	other := strings.Repeat("9", 40)
	snapshot := rig.useCases.snapshot([]runtimeGraphObservation{{
		RemoteSKI: other, SessionState: "disconnected", PairingState: "unpaired", Visible: true,
		ServiceName: "synthetic", ServiceBrand: "brand", ServiceModel: "model", ServiceType: "type", ServiceIdentifier: "id",
	}})
	if len(snapshot.Remotes) != 1 {
		t.Fatalf("remotes = %+v", snapshot.Remotes)
	}
	remote := snapshot.Remotes[0]
	if remote.SKI != other || remote.SHIPState != "disconnected" || remote.PairingState != "unpaired" || !remote.Visible ||
		remote.Paired || remote.ServiceName != "synthetic" || remote.ServiceBrand != "brand" ||
		remote.ServiceModel != "model" || remote.ServiceType != "type" || remote.ServiceIdentifier != "id" || len(remote.Entities) != 0 {
		t.Fatalf("unpaired remote = %+v", remote)
	}
}

func TestRemoteUseCasesKeyVariesEverySkiEntityUseCaseAndMeasurement(t *testing.T) {
	rigA := newUseCaseRig(t, "k1", strings.Repeat("1", 40), 3, announceBoth(scenarioRange(7), scenarioRange(5)))
	rigB := newUseCaseRig(t, "k2", strings.Repeat("2", 40), 4, announceBoth(scenarioRange(7), nil))
	for index, rig := range []*useCaseRig{rigA, rigB} {
		descriptions := &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
			useCaseDescription(1, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
			useCaseDescription(2, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
		}}
		rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, spinemodel.CmdClassifierTypeReply))
		rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData,
			&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(1, int64(100*(index+1)), 0)}},
			spinemodel.CmdClassifierTypeReply))
	}
	a, b := rigA.snapshot(), rigB.snapshot()
	if len(a.Entities) != 2 || len(b.Entities) != 1 {
		t.Fatalf("entities a = %+v, b = %+v", a.Entities, b.Entities)
	}
	for _, entity := range a.Entities {
		if len(entity.EntityAddress) != 1 || entity.EntityAddress[0] != 3 {
			t.Errorf("remote a entity address = %v, want 3", entity.EntityAddress)
		}
		if len(entity.Observations) == 0 || entity.Observations[0].Number != 100 {
			t.Errorf("remote a %s observations = %+v, want value 100", entity.UseCase, entity.Observations)
		}
	}
	if len(b.Entities[0].EntityAddress) != 1 || b.Entities[0].EntityAddress[0] != 4 ||
		len(b.Entities[0].Observations) != 1 || b.Entities[0].Observations[0].Number != 200 {
		t.Fatalf("remote b entity = %+v, want address 4 and value 200 only", b.Entities[0])
	}
}

func TestRemoteUseCasesRegistrationStopsClientsAndDropsQueuedEvents(t *testing.T) {
	rig := newUseCaseRig(t, "h", strings.Repeat("3", 40), 3, announceBoth(scenarioRange(7), scenarioRange(5)))
	if len(rig.service.added) != 8 {
		t.Fatalf("registered use cases = %d, want 8", len(rig.service.added))
	}
	added := spineapi.EventPayload{
		Ski: rig.ski, Device: rig.peer, Entity: rig.entity,
		EventType: spineapi.EventTypeEntityChange, ChangeType: spineapi.ElementChangeAdd,
		Data: &spinemodel.NodeManagementDetailedDiscoveryDataType{},
	}
	rig.useCases.clients[0].client.HandleEvent(added)
	if calls := rig.sender.snapshot(); len(calls) == 0 {
		t.Fatalf("a running client sent no request for its own remote")
	}
	before := len(rig.sender.snapshot())
	rig.useCases.stop()
	rig.useCases.stop()
	for _, client := range rig.useCases.clients {
		client.client.HandleEvent(added)
		client.base.HandleEvent(rig.useCaseEvent(&spinemodel.NodeManagementUseCaseDataType{}, spinemodel.CmdClassifierTypeReply))
	}
	if after := len(rig.sender.snapshot()); after != before {
		t.Fatalf("stopped clients sent %d requests", after-before)
	}
	feedUseCaseData(t, rig, spinemodel.CmdClassifierTypeReply)
	if len(rig.useCases.remotes[rig.ski].entities[strings.TrimSpace("3")].measurements) != 0 {
		t.Fatalf("a stopped instance recorded an event")
	}
}

func TestRemoteUseCasesTwoRuntimesKeepTheirRequestsAndEventsApart(t *testing.T) {
	announce := announceBoth([]spinemodel.UseCaseScenarioSupportType{1}, nil)
	a := newUseCaseRig(t, "ra", strings.Repeat("4", 40), 3, announce)
	b := newUseCaseRig(t, "rb", strings.Repeat("5", 40), 3, announce)
	connected := func(rig *useCaseRig) spineapi.EventPayload {
		return spineapi.EventPayload{
			Ski: rig.ski, Device: rig.peer, Entity: rig.entity,
			EventType: spineapi.EventTypeEntityChange, ChangeType: spineapi.ElementChangeAdd,
			Data: &spinemodel.NodeManagementDetailedDiscoveryDataType{},
		}
	}
	described := func(rig *useCaseRig) spineapi.EventPayload {
		return rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
			&spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{}, spinemodel.CmdClassifierTypeReply)
	}
	for _, rig := range []*useCaseRig{a, b} {
		spine.Events.Publish(connected(rig))
		spine.Events.Publish(described(rig))
	}
	waitCalls := func(rig *useCaseRig, count int) {
		t.Helper()
		remoteSubscriptionEventually(t, "peer requests for "+rig.address, func() bool { return len(rig.sender.snapshot()) >= count })
	}
	waitCalls(a, 3)
	waitCalls(b, 3)
	time.Sleep(100 * time.Millisecond)
	local := func(rig *useCaseRig) string { return "local-" + strings.TrimPrefix(rig.address, "peer-") }
	for _, rig := range []*useCaseRig{a, b} {
		calls := rig.sender.snapshot()
		if len(calls) != 3 {
			t.Fatalf("%s peer saw %d requests, want 3: %+v", rig.address, len(calls), calls)
		}
		for _, call := range calls {
			if !strings.Contains(call.source, local(rig)) || !strings.Contains(call.destination, rig.address) {
				t.Errorf("%s peer saw a request from %s to %s", rig.address, call.source, call.destination)
			}
		}
	}

	number := useCaseValue(1, 77, 0)
	descriptions := &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
		useCaseDescription(1, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
	}}
	announceMeasurement := announceBoth(scenarioRange(7), nil)
	for _, rig := range []*useCaseRig{a, b} {
		data := &spinemodel.NodeManagementUseCaseDataType{}
		announceMeasurement(data, *rig.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer).Address())
		rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
		rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, spinemodel.CmdClassifierTypeReply))
	}
	update := a.dataEvent(spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{number}}, spinemodel.CmdClassifierTypeNotify)
	spine.Events.Publish(update)
	remoteSubscriptionEventually(t, "instance a records its update", func() bool {
		return len(useCaseObservationsByKey(t, a.snapshot())) > 0
	})
	time.Sleep(50 * time.Millisecond)
	if got := useCaseObservationsByKey(t, b.snapshot()); len(got) != 0 {
		t.Fatalf("instance b read an update of instance a: %+v", got)
	}
	b.useCases.mu.Lock()
	foreign := b.useCases.remotes[a.ski]
	b.useCases.mu.Unlock()
	if foreign != nil {
		t.Fatalf("instance b retained data of the remote of instance a")
	}

	b.useCases.stop()
	spine.Events.Publish(connected(b))
	spine.Events.Publish(b.dataEvent(spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{number}}, spinemodel.CmdClassifierTypeNotify))
	bBefore := len(b.sender.snapshot())
	aBefore := len(a.sender.snapshot())
	spine.Events.Publish(described(a))
	remoteSubscriptionEventually(t, "instance a still works after b stopped", func() bool { return len(a.sender.snapshot()) > aBefore })
	time.Sleep(50 * time.Millisecond)
	if after := len(b.sender.snapshot()); after != bBefore {
		t.Fatalf("stopped instance b sent %d requests", after-bBefore)
	}
	if got := useCaseObservationsByKey(t, b.snapshot()); len(got) != 0 {
		t.Fatalf("stopped instance b recorded %+v", got)
	}
}

type chargingRig struct {
	*useCaseRig
	evse *spine.EntityRemote
	ev   *spine.EntityRemote
	ec   *spine.FeatureRemote
}

func newChargingRig(t *testing.T, name, ski string, evseScenarios, evccScenarios, evcemScenarios, evsocScenarios []spinemodel.UseCaseScenarioSupportType) *chargingRig {
	t.Helper()
	rig := newUseCaseRig(t, name, ski, 9, nil)
	charging := &chargingRig{useCaseRig: rig}
	charging.evse = spine.NewEntityRemote(rig.peer, spinemodel.EntityTypeTypeEVSE, []spinemodel.AddressEntityType{1})
	rig.peer.AddEntity(charging.evse)
	charging.ev = spine.NewEntityRemote(rig.peer, spinemodel.EntityTypeTypeEV, []spinemodel.AddressEntityType{1, 1})
	rig.peer.AddEntity(charging.ev)
	charging.ec = spine.NewFeatureRemote(7, charging.ev, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	charging.ec.SetOperations([]spinemodel.FunctionPropertyType{{
		Function:           util.Ptr(spinemodel.FunctionTypeElectricalConnectionCharacteristicListData),
		PossibleOperations: &spinemodel.PossibleOperationsType{Read: &spinemodel.PossibleOperationsReadType{}},
	}})
	charging.ev.AddFeature(charging.ec)
	charging.ev.AddFeature(spine.NewFeatureRemote(9, charging.ev, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer))
	diagnosis := spine.NewFeatureRemote(8, charging.evse, spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	charging.evse.AddFeature(diagnosis)
	data := &spinemodel.NodeManagementUseCaseDataType{}
	if evseScenarios != nil {
		data.AddUseCaseSupport(*diagnosis.Address(), spinemodel.UseCaseActorTypeEVSE,
			spinemodel.UseCaseNameTypeEVSECommissioningAndConfiguration, "1.0.1", "release", true, evseScenarios)
	}
	for _, announcement := range []struct {
		name      spinemodel.UseCaseNameType
		scenarios []spinemodel.UseCaseScenarioSupportType
	}{
		{spinemodel.UseCaseNameTypeEVCommissioningAndConfiguration, evccScenarios},
		{spinemodel.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, evcemScenarios},
		{spinemodel.UseCaseNameTypeEVStateOfCharge, evsocScenarios},
	} {
		if announcement.scenarios != nil {
			data.AddUseCaseSupport(*charging.ec.Address(), spinemodel.UseCaseActorTypeEV, announcement.name, "1.0.1", "release", true, announcement.scenarios)
		}
	}
	rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
	return charging
}

func (rig *chargingRig) feed(t *testing.T, entity spineapi.EntityRemoteInterface, function spinemodel.FunctionType, data any, classifier spinemodel.CmdClassifierType) {
	t.Helper()
	rig.publishDirect(t, addressedUseCaseEvent(rig.ski, rig.peer, entity, function, data, classifier))
}

func (rig *chargingRig) entities() map[string]RemoteMonitoringEntity {
	out := map[string]RemoteMonitoringEntity{}
	for _, entity := range rig.snapshot().Entities {
		out[entity.EntityType+"/"+entity.UseCase] = entity
	}
	return out
}

func observationNamed(entity RemoteMonitoringEntity, scenario uint, name, phase string) (RemoteMonitoringObservation, bool) {
	for _, observation := range entity.Observations {
		if observation.Scenario == scenario && observation.Name == name && observation.Phase == phase {
			return observation, true
		}
	}
	return RemoteMonitoringObservation{}, false
}

func feedChargingData(t *testing.T, rig *chargingRig, classifier spinemodel.CmdClassifierType, witness *evseCCWitness) map[string]any {
	t.Helper()
	text := func(value string) *spinemodel.DeviceClassificationStringType {
		v := spinemodel.DeviceClassificationStringType(value)
		return &v
	}
	label := spinemodel.LabelType("evse label")
	manufacturer := &spinemodel.DeviceClassificationManufacturerDataType{
		DeviceName: text("evse-name"), DeviceCode: text("evse-code"), SerialNumber: text("evse-serial"), SoftwareRevision: text("evse-sw"),
		HardwareRevision: text("evse-hw"), VendorName: text("evse-vendor"), VendorCode: text("evse-vendor-code"),
		BrandName: text("evse-brand"), ManufacturerLabel: &label,
	}
	manufacturerFunction := spinemodel.FunctionTypeDeviceClassificationManufacturerData
	rig.feed(t, rig.evse, manufacturerFunction, manufacturer, classifier)
	state, failure := spinemodel.DeviceDiagnosisOperatingStateTypeFailure, spinemodel.LastErrorCodeType("E7: überlast \"x\"")
	diagnosis := &spinemodel.DeviceDiagnosisStateDataType{OperatingState: &state, LastErrorCode: &failure}
	diagnosisFunction := spinemodel.FunctionTypeDeviceDiagnosisStateData
	rig.feed(t, rig.evse, diagnosisFunction, diagnosis, classifier)
	if witness != nil {
		publishedManufacturer := manifestObject(t, manufacturer)
		// The published operand excludes serial numbers.
		delete(publishedManufacturer, "serialNumber")
		witness.raw["live"] = map[string]any{
			"classifier": classifier, "manufacturer": publishedManufacturer, "diagnosis": manifestObject(t, diagnosis),
		}
		liveState := manifestUseCaseState(rig.snapshot(), evseCCUseCase)
		liveState["functions"] = []spinemodel.FunctionType{manufacturerFunction, diagnosisFunction}
		witness.state["live"] = liveState
	}

	standardKey, asymmetricKey := spinemodel.DeviceConfigurationKeyIdType(1), spinemodel.DeviceConfigurationKeyIdType(2)
	standard, asymmetric := spinemodel.DeviceConfigurationKeyNameTypeCommunicationsStandard, spinemodel.DeviceConfigurationKeyNameTypeAsymmetricChargingSupported
	rig.feed(t, rig.ev, spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, &spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
		DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
			{KeyId: &standardKey, KeyName: &standard}, {KeyId: &asymmetricKey, KeyName: &asymmetric},
		}}, classifier)
	iso, yes := spinemodel.DeviceConfigurationKeyValueStringType("iso15118-2ed2"), true
	rig.feed(t, rig.ev, spinemodel.FunctionTypeDeviceConfigurationKeyValueListData, &spinemodel.DeviceConfigurationKeyValueListDataType{
		DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{
			{KeyId: &standardKey, Value: &spinemodel.DeviceConfigurationKeyValueValueType{String: &iso}},
			{KeyId: &asymmetricKey, Value: &spinemodel.DeviceConfigurationKeyValueValueType{Boolean: &yes}},
		}}, classifier)
	euiShortID, euiLongID := spinemodel.IdentificationIdType(1), spinemodel.IdentificationIdType(2)
	euiShortType, euiLongType := spinemodel.IdentificationTypeTypeEui48, spinemodel.IdentificationTypeTypeEui64
	euiShortValue, euiLongValue := spinemodel.IdentificationValueType("AA-BB-CC-DD-EE-FF"), spinemodel.IdentificationValueType("00-11-22-33-44-55-66-77")
	rig.feed(t, rig.ev, spinemodel.FunctionTypeIdentificationListData, &spinemodel.IdentificationListDataType{IdentificationData: []spinemodel.IdentificationDataType{
		{IdentificationId: &euiShortID, IdentificationType: &euiShortType, IdentificationValue: &euiShortValue},
		{IdentificationId: &euiLongID, IdentificationType: &euiLongType, IdentificationValue: &euiLongValue},
	}}, classifier)
	rig.feed(t, rig.ev, spinemodel.FunctionTypeDeviceClassificationManufacturerData, &spinemodel.DeviceClassificationManufacturerDataType{
		DeviceName: text("ev-name"), VendorName: text("ev-vendor"),
	}, classifier)
	standby := spinemodel.DeviceDiagnosisOperatingStateTypeStandby
	rig.feed(t, rig.ev, spinemodel.FunctionTypeDeviceDiagnosisStateData, &spinemodel.DeviceDiagnosisStateDataType{OperatingState: &standby}, classifier)
	return feedChargingElectrical(t, rig, classifier)
}

func feedChargingElectrical(t *testing.T, rig *chargingRig, classifier spinemodel.CmdClassifierType) map[string]any {
	t.Helper()
	phases := uint(3)
	one, totalParameter, currentAParameter, currentBParameter, powerParameter := spinemodel.ElectricalConnectionIdType(1), spinemodel.ElectricalConnectionParameterIdType(1),
		spinemodel.ElectricalConnectionParameterIdType(2), spinemodel.ElectricalConnectionParameterIdType(3), spinemodel.ElectricalConnectionParameterIdType(4)
	rig.feed(t, rig.ev, spinemodel.FunctionTypeElectricalConnectionDescriptionListData, &spinemodel.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []spinemodel.ElectricalConnectionDescriptionDataType{{ElectricalConnectionId: &one, AcConnectedPhases: &phases}},
	}, classifier)
	total := spinemodel.ScopeTypeTypeACPowerTotal
	phaseA, phaseB := spinemodel.ElectricalConnectionPhaseNameTypeA, spinemodel.ElectricalConnectionPhaseNameTypeB
	currentAMeasurement, currentBMeasurement, powerMeasurement := spinemodel.MeasurementIdType(1), spinemodel.MeasurementIdType(2), spinemodel.MeasurementIdType(3)
	parameters := &spinemodel.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []spinemodel.ElectricalConnectionParameterDescriptionDataType{
			{ElectricalConnectionId: &one, ParameterId: &totalParameter, ScopeType: &total},
			{ElectricalConnectionId: &one, ParameterId: &currentAParameter, MeasurementId: &currentAMeasurement, AcMeasuredPhases: &phaseA},
			{ElectricalConnectionId: &one, ParameterId: &currentBParameter, MeasurementId: &currentBMeasurement, AcMeasuredPhases: &phaseB},
			{ElectricalConnectionId: &one, ParameterId: &powerParameter, MeasurementId: &powerMeasurement, AcMeasuredPhases: &phaseA},
		},
	}
	rig.feed(t, rig.ev, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters, classifier)
	number := func(n int64, scale int) spinemodel.ScaledNumberType {
		value, exponent := spinemodel.NumberType(n), spinemodel.ScaleType(scale)
		return spinemodel.ScaledNumberType{Number: &value, Scale: &exponent}
	}
	minimum, maximum := number(1380, 0), number(11, 3)
	rig.feed(t, rig.ev, spinemodel.FunctionTypeElectricalConnectionPermittedValueSetListData, &spinemodel.ElectricalConnectionPermittedValueSetListDataType{
		ElectricalConnectionPermittedValueSetData: []spinemodel.ElectricalConnectionPermittedValueSetDataType{{
			ElectricalConnectionId: &one, ParameterId: &totalParameter,
			PermittedValueSet: []spinemodel.ScaledNumberSetType{{
				Range: []spinemodel.ScaledNumberRangeType{{Min: &minimum, Max: &maximum}}, Value: []spinemodel.ScaledNumberType{number(5, 0)},
			}},
		}},
	}, classifier)
	capacity := number(64, 3)
	context, kind, unit := spinemodel.ElectricalConnectionCharacteristicContextTypeEntity,
		spinemodel.ElectricalConnectionCharacteristicTypeTypeEnergyCapacityNominalMax, spinemodel.UnitOfMeasurementTypeWh
	rig.feed(t, rig.ev, spinemodel.FunctionTypeElectricalConnectionCharacteristicListData, &spinemodel.ElectricalConnectionCharacteristicListDataType{
		ElectricalConnectionCharacteristicData: []spinemodel.ElectricalConnectionCharacteristicDataType{{
			ElectricalConnectionId: &one, ParameterId: &totalParameter, CharacteristicContext: &context, CharacteristicType: &kind, Value: &capacity, Unit: &unit,
		}},
	}, classifier)
	noCommodity := func(description spinemodel.MeasurementDescriptionDataType) spinemodel.MeasurementDescriptionDataType {
		description.CommodityType = nil
		return description
	}
	descriptions := &spinemodel.MeasurementDescriptionListDataType{
		MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
			useCaseDescription(1, spinemodel.MeasurementTypeTypeCurrent, spinemodel.ScopeTypeTypeACCurrent, spinemodel.UnitOfMeasurementTypeA),
			useCaseDescription(2, spinemodel.MeasurementTypeTypeCurrent, spinemodel.ScopeTypeTypeACCurrent, spinemodel.UnitOfMeasurementTypeA),
			useCaseDescription(3, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPower, spinemodel.UnitOfMeasurementTypeW),
			useCaseDescription(4, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeCharge, spinemodel.UnitOfMeasurementTypeWh),
			useCaseDescription(5, spinemodel.MeasurementTypeTypePercentage, spinemodel.ScopeTypeTypeStateOfCharge, spinemodel.UnitOfMeasurementTypepct),
			noCommodity(useCaseDescription(6, spinemodel.MeasurementTypeTypePercentage, spinemodel.ScopeTypeTypeStateOfHealth, spinemodel.UnitOfMeasurementTypepct)),
			noCommodity(useCaseDescription(7, spinemodel.MeasurementTypeTypeDistance, spinemodel.ScopeTypeTypeTravelRange, spinemodel.UnitOfMeasurementTypem)),
		},
	}
	rig.feed(t, rig.ev, spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, classifier)
	readings := &spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{
		useCaseValue(1, 160, -1), useCaseValue(2, 170, -1), useCaseValue(3, 3680, 0), useCaseValue(4, 12345, 0),
		useCaseValue(5, 55, 0), useCaseValue(6, 97, 0), useCaseValue(7, 312, 3),
	}}
	rig.feed(t, rig.ev, spinemodel.FunctionTypeMeasurementListData, readings, classifier)

	phaseParameters := make([][]any, 0, len(parameters.ElectricalConnectionParameterDescriptionData)-1)
	for _, parameter := range parameters.ElectricalConnectionParameterDescriptionData {
		if parameter.MeasurementId != nil {
			phaseParameters = append(phaseParameters, []any{*parameter.ElectricalConnectionId, *parameter.ParameterId,
				*parameter.MeasurementId, *parameter.AcMeasuredPhases})
		}
	}
	measurements := make([]map[string]any, 0, 4)
	for index, description := range descriptions.MeasurementDescriptionData[:4] {
		measurements = append(measurements, manifestMeasurement(t, description, readings.MeasurementData[index]))
	}
	return map[string]any{
		"ac_connected_phases": phases, "classifier": classifier, "connection_id": one,
		"measurements": measurements, "phase_parameters": phaseParameters,
	}
}

func TestRemoteUseCasesServeEveryEVSEAndEVScenario(t *testing.T) {
	rig := newChargingRig(t, "c1", strings.Repeat("c", 40), scenarioRange(2), scenarioRange(8), scenarioRange(3), scenarioRange(4))
	var witness *evseCCWitness
	if os.Getenv("MANIFEST_CASE") == "evsecc" {
		witness = &evseCCWitness{raw: map[string]any{}, state: map[string]any{}}
	}
	electricalInput := feedChargingData(t, rig, spinemodel.CmdClassifierTypeReply, witness)
	remote := rig.snapshot()
	if len(remote.Entities) != 4 {
		t.Fatalf("entities = %+v", remote.Entities)
	}
	if first := remote.Entities[0]; first.EntityType != "EVSE" || len(first.ParentAddress) != 0 {
		t.Fatalf("first entity = %+v, want the EVSE without a parent", first)
	}
	for _, entity := range remote.Entities[1:] {
		if entity.EntityType != "EV" || len(entity.EntityAddress) != 2 || len(entity.ParentAddress) != 1 || entity.ParentAddress[0] != 1 {
			t.Fatalf("EV entity = %+v, want address 1.1 listed under parent 1", entity)
		}
	}
	type want struct {
		entity   string
		scenario uint
		name     string
		phase    string
		kind     string
		number   float64
		text     string
		flag     bool
		unit     string
	}
	const evse, evcc, evcem, evsoc = "EVSE/evseCommissioningAndConfiguration", "EV/evCommissioningAndConfiguration",
		"EV/measurementOfElectricityDuringEvCharging", "EV/evStateOfCharge"
	wants := []want{
		{evse, 1, "deviceName", "", "text", 0, "evse-name", false, ""},
		{evse, 1, "deviceCode", "", "text", 0, "evse-code", false, ""},
		{evse, 1, "serialNumber", "", "text", 0, "evse-serial", false, ""},
		{evse, 1, "softwareRevision", "", "text", 0, "evse-sw", false, ""},
		{evse, 1, "hardwareRevision", "", "text", 0, "evse-hw", false, ""},
		{evse, 1, "vendorName", "", "text", 0, "evse-vendor", false, ""},
		{evse, 1, "vendorCode", "", "text", 0, "evse-vendor-code", false, ""},
		{evse, 1, "brandName", "", "text", 0, "evse-brand", false, ""},
		{evse, 1, "manufacturerLabel", "", "text", 0, "evse label", false, ""},
		{evse, 2, "operatingState", "", "text", 0, "failure", false, ""},
		{evse, 2, "lastErrorCode", "", "text", 0, "E7: überlast \"x\"", false, ""},
		{evcc, 1, "connected", "", "boolean", 0, "", true, ""},
		{evcc, 2, "communicationStandard", "", "text", 0, "iso15118-2ed2", false, ""},
		{evcc, 3, "asymmetricChargingSupported", "", "boolean", 0, "", true, ""},
		{evcc, 4, "identificationEui48", "", "text", 0, "AA-BB-CC-DD-EE-FF", false, ""},
		{evcc, 4, "identificationEui64", "", "text", 0, "00-11-22-33-44-55-66-77", false, ""},
		{evcc, 5, "deviceName", "", "text", 0, "ev-name", false, ""},
		{evcc, 5, "vendorName", "", "text", 0, "ev-vendor", false, ""},
		{evcc, 6, "minimumChargingPower", "", "number", 1380, "", false, "W"},
		{evcc, 6, "maximumChargingPower", "", "number", 11000, "", false, "W"},
		{evcc, 6, "standbyChargingPower", "", "number", 5, "", false, "W"},
		{evcc, 7, "chargeState", "", "text", 0, "standby", false, ""},
		{evcc, 7, "sleepMode", "", "boolean", 0, "", true, ""},
		{evcem, 1, "phasesConnected", "", "number", 3, "", false, ""},
		{evcem, 1, "currentPerPhase", "a", "number", 16, "", false, "A"},
		{evcem, 1, "currentPerPhase", "b", "number", 17, "", false, "A"},
		{evcem, 2, "powerPerPhase", "", "number", 0, "", false, "W"},
		{evcem, 3, "energyCharged", "", "number", 12345, "", false, "Wh"},
		{evsoc, 1, "stateOfCharge", "", "number", 55, "", false, "%"},
		{evsoc, 2, "nominalCapacity", "", "number", 64000, "", false, "Wh"},
		{evsoc, 3, "stateOfHealth", "", "number", 97, "", false, "%"},
		{evsoc, 4, "travelRange", "", "number", 312000, "", false, "m"},
	}
	entities := rig.entities()
	var witnessFields []string
	for _, expected := range wants {
		if expected.name == "powerPerPhase" {
			expected.phase, expected.number = "a", 3680
		}
		observation, ok := observationNamed(entities[expected.entity], expected.scenario, expected.name, expected.phase)
		if !ok {
			t.Errorf("%s scenario %d %s %s missing", expected.entity, expected.scenario, expected.name, expected.phase)
			continue
		}
		if expected.entity == evcem && os.Getenv("MANIFEST_CASE") == "evcem" {
			key := useCaseKey{scenario: expected.scenario, name: expected.name, phase: expected.phase}
			witnessFields = append(witnessFields, manifestNumberFields(key, expected.number, expected.unit, observation)...)
		}
		if witness != nil && expected.entity == evse && expected.name != "serialNumber" {
			prefix := fmt.Sprintf("live.s%d.%s", expected.scenario, expected.name)
			logEVSECCField(t, prefix+".kind", expected.kind, observation.Kind)
			logEVSECCField(t, prefix+".value", expected.text, observation.Text)
			logEVSECCField(t, prefix+".source", RemoteMonitoringSourceReply, observation.Source)
			logEVSECCField(t, prefix+".stale", false, observation.Stale)
		}
		caseID := os.Getenv("MANIFEST_CASE")
		if expected.entity == evsoc && caseID == "evsoc" {
			for _, field := range manifestNumberFields(useCaseKey{scenario: expected.scenario, name: expected.name}, expected.number, expected.unit, observation) {
				t.Log(field)
			}
		}
		if expected.entity == evcc && caseID == "evcc" && expected.scenario != 4 {
			if expected.kind == "number" {
				for _, field := range manifestNumberFields(useCaseKey{scenario: expected.scenario, name: expected.name}, expected.number, expected.unit, observation) {
					t.Log(field)
				}
			} else {
				prefix := fmt.Sprintf("live.s%d.%s", expected.scenario, expected.name)
				want, got := any(expected.text), any(observation.Text)
				if expected.kind == "boolean" {
					want, got = expected.flag, observation.Boolean
				}
				t.Logf("MANIFEST_FIELD field=%s.kind expected=%s observed=%s", prefix, expected.kind, observation.Kind)
				t.Logf("MANIFEST_FIELD field=%s.value expected=%v observed=%v", prefix, want, got)
				t.Logf("MANIFEST_FIELD field=%s.source expected=reply observed=%s", prefix, observation.Source)
				t.Logf("MANIFEST_FIELD field=%s.stale expected=false observed=%t", prefix, observation.Stale)
			}
		}

		if observation.Kind != expected.kind || observation.Number != expected.number || observation.Text != expected.text ||
			observation.Boolean != expected.flag || observation.Unit != expected.unit || observation.Stale ||
			observation.Source != RemoteMonitoringSourceReply || !observation.Updated.Equal(rig.clock.Now()) {
			t.Errorf("%s %s = %+v, want %+v", expected.entity, expected.name, observation, expected)
		}
	}
	if os.Getenv("MANIFEST_CASE") == "evcem" && !t.Failed() {
		absent, connected := checkAbsentChargingValues(t, nil)
		live := entities[evcem]
		state := func(entity RemoteMonitoringEntity, connected bool) map[string]any {
			return map[string]any{"announced": entity.Scenarios, "connected": connected,
				"entity": entity.EntityAddress, "parent": entity.ParentAddress}
		}
		liveState := state(live, remote.Paired)
		liveState["functions"] = []spinemodel.FunctionType{
			spinemodel.FunctionTypeElectricalConnectionDescriptionListData,
			spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
			spinemodel.FunctionTypeMeasurementDescriptionListData,
			spinemodel.FunctionTypeMeasurementListData,
		}
		logUseCaseManifest(t, "evcem", "eebus.remote.evcem",
			map[string]any{"absent": map[string]any{"ev_measurements": []any{}}, "live": electricalInput},
			map[string]any{"absent": state(absent, connected), "live": liveState})
		for _, field := range witnessFields {
			t.Log(field)
		}
		t.Logf("MANIFEST_FIELD field=absent.observation_count expected=0 observed=%d", len(absent.Observations))
	}
	if witness != nil {
		checkAbsentChargingValues(t, witness)
		checkFailureTextReplacement(t, witness)
		checkReplyOnlyChargingValues(t, witness)
		if !t.Failed() {
			t.Log("MANIFEST_RESULT case=evsecc row=eebus.remote.evsecc assertion=evsecc")
			t.Log("MANIFEST_INPUT " + manifestJSON(t, map[string]string{
				"raw": manifestJSON(t, witness.raw), "state": manifestJSON(t, witness.state),
				"qualifiers": "", "clock": "",
			}))
		}
	}
}

func TestRemoteUseCasesAbsentChargingValueIsAbsentNeverZero(t *testing.T) {
	checkAbsentChargingValues(t, nil)
}

func checkAbsentChargingValues(t *testing.T, witness *evseCCWitness) (RemoteMonitoringEntity, bool) {
	t.Helper()
	rig := newChargingRig(t, "c2", strings.Repeat("b", 40), scenarioRange(2), scenarioRange(8), scenarioRange(3), scenarioRange(4))
	name := spinemodel.DeviceClassificationStringType("only-name")
	manufacturer := &spinemodel.DeviceClassificationManufacturerDataType{DeviceName: &name}
	reply := spinemodel.CmdClassifierTypeReply
	rig.feed(t, rig.evse, spinemodel.FunctionTypeDeviceClassificationManufacturerData, manufacturer, reply)
	entities := rig.entities()
	if got := entities["EVSE/evseCommissioningAndConfiguration"].Observations; len(got) != 1 || got[0].Text != "only-name" {
		t.Fatalf("EVSE observations = %+v, want only the served device name", got)
	}
	for _, key := range []string{"EV/evCommissioningAndConfiguration", "EV/measurementOfElectricityDuringEvCharging", "EV/evStateOfCharge"} {
		observations := entities[key].Observations
		if key == "EV/evCommissioningAndConfiguration" && len(observations) == 1 && observations[0].Name == "connected" {
			continue
		}
		if len(observations) != 0 {
			t.Errorf("%s served %+v without any data", key, observations)
		}
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		t.Logf("MANIFEST_FIELD field=absent.observation_count expected=%s observed=%v", "0", len(entities["EV/evStateOfCharge"].Observations))
	}

	remote := rig.snapshot()
	if witness != nil {
		witness.raw["partial"] = map[string]any{"classifier": reply, "manufacturer": manifestObject(t, manufacturer)}
		witness.state["partial"] = manifestUseCaseState(remote, evseCCUseCase)
		observations := entities["EVSE/"+evseCCUseCase].Observations
		logEVSECCField(t, "partial.observation_count", 1, len(observations))
		logEVSECCField(t, "partial.only_observation.text", "only-name", observations[0].Text)
	}
	return entities["EV/measurementOfElectricityDuringEvCharging"], remote.Paired
}

func TestRemoteUseCasesReplyOnlyChargingValuesKeepReplyTimeAndTurnStale(t *testing.T) {
	checkReplyOnlyChargingValues(t, nil)
}

func checkReplyOnlyChargingValues(t *testing.T, witness *evseCCWitness) {
	t.Helper()
	rig := newChargingRig(t, "c3", strings.Repeat("d", 40), scenarioRange(2), nil, nil, scenarioRange(4))
	repliedAt := rig.clock.Now()
	text := func(value string) *spinemodel.DeviceClassificationStringType {
		v := spinemodel.DeviceClassificationStringType(value)
		return &v
	}
	manufacturer := &spinemodel.DeviceClassificationManufacturerDataType{
		DeviceName: text("  exact name  "), VendorName: text("Ünï \"v\""),
	}
	reply := spinemodel.CmdClassifierTypeReply
	rig.feed(t, rig.evse, spinemodel.FunctionTypeDeviceClassificationManufacturerData, manufacturer, reply)
	rig.clock.set(repliedAt.Add(time.Hour))
	one, totalParameter := spinemodel.ElectricalConnectionIdType(1), spinemodel.ElectricalConnectionParameterIdType(1)
	value, scale := spinemodel.NumberType(64), spinemodel.ScaleType(3)
	context, kind, unit := spinemodel.ElectricalConnectionCharacteristicContextTypeEntity,
		spinemodel.ElectricalConnectionCharacteristicTypeTypeEnergyCapacityNominalMax, spinemodel.UnitOfMeasurementTypeWh
	rig.feed(t, rig.ev, spinemodel.FunctionTypeElectricalConnectionCharacteristicListData, &spinemodel.ElectricalConnectionCharacteristicListDataType{
		ElectricalConnectionCharacteristicData: []spinemodel.ElectricalConnectionCharacteristicDataType{{
			ElectricalConnectionId: &one, ParameterId: &totalParameter, CharacteristicContext: &context, CharacteristicType: &kind,
			Value: &spinemodel.ScaledNumberType{Number: &value, Scale: &scale}, Unit: &unit,
		}},
	}, spinemodel.CmdClassifierTypeReply)
	before := rig.entities()
	if witness != nil {
		witness.state["stale"] = manifestUseCaseState(rig.snapshot(), evseCCUseCase)
	}
	rig.sessions.set(1, false)
	disconnected := map[string]RemoteMonitoringEntity{}
	for _, entity := range rig.useCases.snapshot([]runtimeGraphObservation{rig.observation(false)}).Remotes[0].Entities {
		disconnected[entity.EntityType+"/"+entity.UseCase] = entity
	}
	for key, name := range map[string]string{"EVSE/evseCommissioningAndConfiguration": "deviceName", "EV/evStateOfCharge": "nominalCapacity"} {
		scenario := uint(1)
		if name == "nominalCapacity" {
			scenario = 2
		}
		live, _ := observationNamed(before[key], scenario, name, "")
		kept, ok := observationNamed(disconnected[key], scenario, name, "")
		if !ok || live.Stale || !kept.Stale || kept.Updated != live.Updated || kept.Text != live.Text || kept.Number != live.Number ||
			kept.Source != RemoteMonitoringSourceReply {
			t.Errorf("%s before = %+v, after disconnect = %+v", name, live, kept)
		}
	}
	if observation, _ := observationNamed(before["EVSE/evseCommissioningAndConfiguration"], 1, "deviceName", ""); observation.Text != "  exact name  " ||
		!observation.Updated.Equal(repliedAt) {
		t.Errorf("manufacturer data = %+v, want the exact text with the reply time", observation)
	}
	if observation, _ := observationNamed(before["EV/evStateOfCharge"], 2, "nominalCapacity", ""); observation.Number != 64000 ||
		observation.Unit != "Wh" || !observation.Updated.Equal(repliedAt.Add(time.Hour)) {
		t.Errorf("nominal capacity = %+v, want 64000 Wh at its own reply time", observation)
	}
	if witness != nil {
		const key = "EVSE/" + evseCCUseCase
		witness.raw["stale"] = map[string]any{
			"classifier": reply, "manufacturer": manifestObject(t, manufacturer), "after_reply": "disconnect",
		}
		live, _ := observationNamed(before[key], 1, "deviceName", "")
		kept, _ := observationNamed(disconnected[key], 1, "deviceName", "")
		logEVSECCField(t, "stale.s1.deviceName.value", "  exact name  ", kept.Text)
		logEVSECCField(t, "stale.s1.deviceName.source", RemoteMonitoringSourceReply, kept.Source)
		logEVSECCField(t, "stale.s1.deviceName.stale", true, kept.Stale)
		logEVSECCField(t, "stale.s1.deviceName.reply_time_retained", true, kept.Updated.Equal(live.Updated))
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		const key = "EV/evStateOfCharge"
		live, _ := observationNamed(before[key], 2, "nominalCapacity", "")
		kept, _ := observationNamed(disconnected[key], 2, "nominalCapacity", "")
		t.Logf("MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.value expected=64000 observed=%g", kept.Number)
		t.Logf("MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.unit expected=Wh observed=%s", kept.Unit)
		t.Logf("MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.source expected=reply observed=%s", kept.Source)
		t.Logf("MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.stale expected=true observed=%t", kept.Stale)
		t.Logf("MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.reply_time_retained expected=true observed=%t", kept.Updated.Equal(live.Updated))
	}

}

func TestRemoteUseCasesFailureTextIsReplacedByTheNextStateReply(t *testing.T) {
	checkFailureTextReplacement(t, nil)
}

func checkFailureTextReplacement(t *testing.T, witness *evseCCWitness) {
	t.Helper()
	rig := newChargingRig(t, "c4", strings.Repeat("e", 40), []spinemodel.UseCaseScenarioSupportType{2}, nil, nil, nil)
	failure, code := spinemodel.DeviceDiagnosisOperatingStateTypeFailure, spinemodel.LastErrorCodeType("E-17")
	failed := &spinemodel.DeviceDiagnosisStateDataType{OperatingState: &failure, LastErrorCode: &code}
	notify := spinemodel.CmdClassifierTypeNotify
	rig.feed(t, rig.evse, spinemodel.FunctionTypeDeviceDiagnosisStateData, failed, notify)
	entity := rig.entities()["EVSE/"+evseCCUseCase]
	text, ok := observationNamed(entity, 2, "lastErrorCode", "")
	if !ok || text.Text != "E-17" || text.Source != RemoteMonitoringSourceNotify {
		t.Fatalf("failure text = %+v, %v", text, ok)
	}
	normal := spinemodel.DeviceDiagnosisOperatingStateTypeNormalOperation
	recovered := &spinemodel.DeviceDiagnosisStateDataType{OperatingState: &normal}
	reply := spinemodel.CmdClassifierTypeReply
	rig.feed(t, rig.evse, spinemodel.FunctionTypeDeviceDiagnosisStateData, recovered, reply)
	entity = rig.entities()["EVSE/"+evseCCUseCase]
	_, stillPresent := observationNamed(entity, 2, "lastErrorCode", "")
	if stillPresent {
		t.Fatalf("a cleared failure text is still served: %+v", entity.Observations)
	}
	if witness != nil {
		before, after := manifestObject(t, failed), manifestObject(t, recovered)
		before["classifier"], after["classifier"] = notify, reply
		witness.raw["cleared_error"] = []map[string]any{before, after}
		witness.state["cleared_error"] = manifestUseCaseState(rig.snapshot(), evseCCUseCase)
		logEVSECCField(t, "cleared_error.before.s2.lastErrorCode.value", "E-17", text.Text)
		logEVSECCField(t, "cleared_error.before.s2.lastErrorCode.source", RemoteMonitoringSourceNotify, text.Source)
		logEVSECCField(t, "cleared_error.after.s2.lastErrorCode.present", false, stillPresent)
	}
}

func TestRemoteUseCasesEVRemovalDropsOnlyTheEV(t *testing.T) {
	rig := newChargingRig(t, "c5", strings.Repeat("f", 40), scenarioRange(2), scenarioRange(1), nil, nil)
	rig.publishDirect(t, spineapi.EventPayload{
		Ski: rig.ski, Device: rig.peer, Entity: rig.ev, EventType: spineapi.EventTypeEntityChange, ChangeType: spineapi.ElementChangeRemove,
		Data: &spinemodel.NodeManagementDetailedDiscoveryDataType{},
	})
	entities := rig.entities()
	if _, ok := entities["EV/evCommissioningAndConfiguration"]; ok {
		t.Fatalf("a disconnected EV is still listed: %+v", entities)
	}
	if _, ok := entities["EVSE/evseCommissioningAndConfiguration"]; !ok {
		t.Fatalf("the EVSE disappeared with its EV: %+v", entities)
	}
	if os.Getenv("MANIFEST_CASE") == "evcc" {
		_, evPresent := entities["EV/evCommissioningAndConfiguration"]
		_, evsePresent := entities["EVSE/evseCommissioningAndConfiguration"]
		t.Logf("MANIFEST_FIELD field=removed.ev.present expected=false observed=%t", evPresent)
		t.Logf("MANIFEST_FIELD field=removed.evse.present expected=true observed=%t", evsePresent)
	}

}

func TestRemoteUseCasesNominalCapacityIsReadOncePerConnection(t *testing.T) {
	rig := newChargingRig(t, "c6", strings.Repeat("a", 40), nil, nil, nil, scenarioRange(4))
	reads := func() (count int) {
		for _, call := range rig.sender.snapshot() {
			if call.class == spinemodel.CmdClassifierTypeRead && strings.Contains(call.destination, "7") {
				count++
			}
		}
		return count
	}
	if got := reads(); got != 1 {
		t.Fatalf("characteristic reads = %d, want 1: %+v", got, rig.sender.snapshot())
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		t.Logf("MANIFEST_FIELD field=nominal_capacity_reads.initial.count expected=%s observed=%v", "1", reads())
	}

	data := &spinemodel.NodeManagementUseCaseDataType{}
	data.AddUseCaseSupport(*rig.ec.Address(), spinemodel.UseCaseActorTypeEV, spinemodel.UseCaseNameTypeEVStateOfCharge, "1.0.0", "RC1", true, scenarioRange(4))
	rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeNotify))
	if got := reads(); got != 1 {
		t.Fatalf("a repeated announcement sent a duplicate read: %d", got)
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		t.Logf("MANIFEST_FIELD field=nominal_capacity_reads.repeat_notify.count expected=%s observed=%v", "1", reads())
	}

	rig.sessions.set(2, true)
	rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
	if got := reads(); got != 2 {
		t.Fatalf("reads after reconnect = %d, want 2", got)
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		t.Logf("MANIFEST_FIELD field=nominal_capacity_reads.reconnect_reply.count expected=%s observed=%v", "2", reads())
	}

}

func TestRemoteUseCasesChargingKeyVariesEntityUseCaseScenarioAndPhase(t *testing.T) {
	rig := newChargingRig(t, "c7", strings.Repeat("9", 40), scenarioRange(1), []spinemodel.UseCaseScenarioSupportType{5}, nil, nil)
	evseName, evName := spinemodel.DeviceClassificationStringType("same-field-evse"), spinemodel.DeviceClassificationStringType("same-field-ev")
	rig.feed(t, rig.evse, spinemodel.FunctionTypeDeviceClassificationManufacturerData,
		&spinemodel.DeviceClassificationManufacturerDataType{DeviceName: &evseName}, spinemodel.CmdClassifierTypeReply)
	rig.feed(t, rig.ev, spinemodel.FunctionTypeDeviceClassificationManufacturerData,
		&spinemodel.DeviceClassificationManufacturerDataType{DeviceName: &evName}, spinemodel.CmdClassifierTypeReply)
	entities := rig.entities()
	if got, _ := observationNamed(entities["EVSE/evseCommissioningAndConfiguration"], 1, "deviceName", ""); got.Text != "same-field-evse" {
		t.Errorf("EVSE device name = %+v", got)
	}
	if got, _ := observationNamed(entities["EV/evCommissioningAndConfiguration"], 5, "deviceName", ""); got.Text != "same-field-ev" {
		t.Errorf("EV device name = %+v", got)
	}
	if _, ok := observationNamed(entities["EV/evCommissioningAndConfiguration"], 1, "deviceName", ""); ok {
		t.Errorf("a scenario the EV does not announce served manufacturer data")
	}
	other := newChargingRig(t, "c8", strings.Repeat("8", 40), []spinemodel.UseCaseScenarioSupportType{1}, nil, nil, nil)
	otherName := spinemodel.DeviceClassificationStringType("same-field-other-remote")
	other.feed(t, other.evse, spinemodel.FunctionTypeDeviceClassificationManufacturerData,
		&spinemodel.DeviceClassificationManufacturerDataType{DeviceName: &otherName}, spinemodel.CmdClassifierTypeReply)
	if got, _ := observationNamed(other.entities()["EVSE/evseCommissioningAndConfiguration"], 1, "deviceName", ""); got.Text != "same-field-other-remote" {
		t.Errorf("second remote device name = %+v", got)
	}
	if got, _ := observationNamed(rig.entities()["EVSE/evseCommissioningAndConfiguration"], 1, "deviceName", ""); got.Text != "same-field-evse" {
		t.Errorf("first remote device name changed to %+v", got)
	}
}

const evseCCUseCase = "evseCommissioningAndConfiguration"

type evseCCWitness struct {
	raw   map[string]any
	state map[string]any
}

func manifestJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func manifestObject(t *testing.T, value any) map[string]any {
	t.Helper()
	// Re-encoding the SPINE fields as a map orders the keys for the input string.
	var fields map[string]any
	if err := json.Unmarshal([]byte(manifestJSON(t, value)), &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func logEVSECCField(t *testing.T, field string, expected, observed any) {
	t.Helper()
	t.Log("MANIFEST_FIELD " + manifestJSON(t, map[string]string{
		"field": field, "expected": fmt.Sprint(expected), "observed": fmt.Sprint(observed),
	}))
}

func manifestMeasurement(t *testing.T, description spinemodel.MeasurementDescriptionDataType, row spinemodel.MeasurementDataType) map[string]any {
	t.Helper()
	if *row.MeasurementId != *description.MeasurementId {
		t.Fatal("measurement and description IDs differ")
	}
	return map[string]any{
		"commodity": *description.CommodityType, "id": *row.MeasurementId,
		"scope": *description.ScopeType, "type": *description.MeasurementType, "unit": *description.Unit,
		"scaled_number": []any{*row.Value.Number, *row.Value.Scale},
	}
}

func manifestUseCaseState(remote RemoteMonitoringRemote, useCase string) map[string]any {
	for _, entity := range remote.Entities {
		if entity.UseCase == useCase {
			return map[string]any{"announced": entity.Scenarios, "connected": remote.Paired, "entity": entity.EntityAddress}
		}
	}
	return nil
}

func logUseCaseManifest(t *testing.T, caseID, row string, raw, state map[string]any) {
	t.Helper()
	rawJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	stateJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("MANIFEST_RESULT case=%s row=%s assertion=%s", caseID, row, caseID)
	t.Logf("MANIFEST_INPUT raw=%s state=%s", rawJSON, stateJSON)
}

func manifestNumberFields(key useCaseKey, number float64, unit string, observation RemoteMonitoringObservation) []string {
	prefix := fmt.Sprintf("live.s%d.%s", key.scenario, key.name)
	if key.phase != "" {
		prefix += "." + key.phase
	}
	field := func(name string, want, got any) string {
		return fmt.Sprintf("MANIFEST_FIELD field=%s.%s expected=%v observed=%v", prefix, name, want, got)
	}
	fields := []string{
		field("kind", "number", observation.Kind),
		// The native collector returns float64 after applying the SPINE decimal scale.
		field("value", number, fmt.Sprintf("%.15g", observation.Number)),
		field("source", RemoteMonitoringSourceReply, observation.Source),
		field("stale", false, observation.Stale),
	}
	if unit != "" {
		fields = append(fields, field("unit", unit, observation.Unit))
	}
	return fields
}

package eebusfacade

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/manifestresult"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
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
	caseID := os.Getenv("MANIFEST_CASE")
	if caseID != "mpc" && caseID != "mgcp" {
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
			if caseID == "mpc" {
				continue
			}
		case spinemodel.ScopeTypeTypeACPower, spinemodel.ScopeTypeTypeACEnergyConsumed, spinemodel.ScopeTypeTypeACEnergyProduced:
			if caseID == "mgcp" {
				continue
			}
		}
		row := values.MeasurementData[index]
		measurement := manifestMeasurement(t, description, row)
		if phase, ok := phaseByMeasurement[*row.MeasurementId]; ok {
			measurement["phase"] = phase
		}
		measurements = append(measurements, measurement)
	}
	input := map[string]any{"classifier": classifier, "measurements": measurements}
	if caseID == "mgcp" {
		input["configuration"] = []any{manifestConfiguration(keys.DeviceConfigurationKeyValueDescriptionData[0], factor.DeviceConfigurationKeyValueData[0])}
	}
	return input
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
	caseID := os.Getenv("MANIFEST_CASE")
	receipt := manifestresult.New(caseID)
	if caseID == "mpc" && !t.Failed() {
		unannouncedInput, unannounced := checkUseCasesConsumeOnlyAnnouncedScenarios(t, receipt)
		liveState := manifestUseCaseState(remote, power)
		liveState["functions"] = []spinemodel.FunctionType{
			spinemodel.FunctionTypeMeasurementDescriptionListData,
			spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
			spinemodel.FunctionTypeMeasurementListData,
		}
		receipt.Record(t)
		logUseCaseManifest(t, "mpc", "eebus.remote.mpc",
			map[string]any{"live": input, "unannounced": unannouncedInput},
			map[string]any{"live": liveState, "unannounced": manifestUseCaseState(unannounced, power)})
		for _, expected := range want {
			if expected.key.useCase == power {
				for _, field := range manifestNumberFields(expected.key, expected.number, expected.unit, got[expected.key]) {
					receipt.Log(t, field)
				}
			}
		}
		for _, entity := range unannounced.Entities {
			if entity.UseCase == power {
				_, present := observationNamed(entity, 5, "frequency", "")
				receipt.Logf(t, "MANIFEST_FIELD field=unannounced.observation_count expected=1 observed=%d", len(entity.Observations))
				receipt.Logf(t, "MANIFEST_FIELD field=unannounced.s5.frequency.present expected=true observed=%t", present)
			}
		}
	}
	if caseID == "mgcp" && !t.Failed() {
		unannouncedInput, unannounced := checkUseCasesConsumeOnlyAnnouncedScenarios(t, receipt)
		liveState := manifestUseCaseState(remote, grid)
		liveState["functions"] = []spinemodel.FunctionType{
			spinemodel.FunctionTypeMeasurementDescriptionListData,
			spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
			spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
			spinemodel.FunctionTypeMeasurementListData,
			spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
		}
		witness := &evseCCWitness{
			raw:     map[string]any{"live": input, "unannounced": unannouncedInput},
			state:   map[string]any{"live": liveState, "unannounced": manifestUseCaseState(unannounced, grid)},
			receipt: receipt,
		}
		checkGridAbsentValue(t, witness)
		checkGridRetention(t, witness)
		collectMonitoringManifest(t, witness, "./driver/inbound", "^TestGrid(Publication|RejectsSignedQuantities)$")
		collectMonitoringManifest(t, witness, "./driver", "^TestGridCurtailmentSourcePreservesNativeCarrierAndRank$")
		collectMonitoringManifest(t, witness, "./driver/rows/inbound", "^TestGridFeedInRetainsSignedEvidence$")
		if !t.Failed() {
			logUseCaseManifest(t, "mgcp", "eebus.remote.mgcp", witness.raw, witness.state)
			receipt.Record(t)
		}
		for _, expected := range want {
			if expected.key.useCase == grid {
				for _, field := range manifestNumberFields(expected.key, expected.number, expected.unit, got[expected.key]) {
					receipt.Log(t, field)
				}
			}
		}
	}

}

func TestRemoteUseCasesConsumeOnlyAnnouncedScenarios(t *testing.T) {
	checkUseCasesConsumeOnlyAnnouncedScenarios(t, nil)
}

func checkUseCasesConsumeOnlyAnnouncedScenarios(t *testing.T, receipt *manifestresult.Result) (map[string]any, RemoteMonitoringRemote) {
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
				receipt.Logf(t, "MANIFEST_FIELD field=unannounced.observation_count expected=1 observed=%d", len(entity.Observations))
				receipt.Logf(t, "MANIFEST_FIELD field=unannounced.s2.power.source expected=notify observed=%s", observation.Source)
			}
		}
	}

	return input, remote
}

func TestRemoteUseCasesAbsentValueIsAbsentNeverZero(t *testing.T) {
	checkGridAbsentValue(t, nil)
}

func checkGridAbsentValue(t *testing.T, witness *evseCCWitness) {
	t.Helper()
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
	remote := rig.snapshot()
	got := useCaseObservationsByKey(t, remote)
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	if len(got) != 1 {
		t.Fatalf("observations = %+v, want only the real zero power value", got)
	}
	if observation, ok := got[useCaseKey{grid, 2, "power", ""}]; !ok || observation.Number != 0 {
		t.Fatalf("power = %+v, want the value the remote sent", observation)
	}
	if witness != nil {
		witness.raw["invalid"] = map[string]any{"classifier": spinemodel.CmdClassifierTypeReply,
			"measurements": manifestMeasurements(t, descriptions.MeasurementDescriptionData, values.MeasurementData)}
		witness.state["invalid"] = manifestUseCaseState(remote, grid)
	}
	if os.Getenv("MANIFEST_CASE") == "mgcp" {
		witness.result().Logf(t, "MANIFEST_FIELD field=invalid.observation_count expected=1 observed=%d", len(got))
		witness.result().Logf(t, "MANIFEST_FIELD field=invalid.s2.power.value expected=0 observed=%g", got[useCaseKey{grid, 2, "power", ""}].Number)
		for _, key := range []useCaseKey{{grid, 4, "energyConsumed", ""}, {grid, 5, "currentPerPhase", ""}, {grid, 7, "frequency", ""}} {
			_, present := got[key]
			witness.result().Logf(t, "MANIFEST_FIELD field=invalid.s%d.%s.present expected=false observed=%t", key.scenario, key.name, present)
		}
	}

}

func TestRemoteUseCasesStaleAfterDisconnectKeepsValueAndTime(t *testing.T) {
	checkGridRetention(t, nil)
}

func checkGridRetention(t *testing.T, witness *evseCCWitness) {
	t.Helper()
	rig := newUseCaseRig(t, "d", strings.Repeat("d", 40), 3, announceBoth(scenarioRange(7), nil))
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	descriptions := &spinemodel.MeasurementDescriptionListDataType{MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
		useCaseDescription(1, spinemodel.MeasurementTypeTypePower, spinemodel.ScopeTypeTypeACPowerTotal, spinemodel.UnitOfMeasurementTypeW),
	}}
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementDescriptionListData, descriptions, spinemodel.CmdClassifierTypeReply))
	var sequence []any
	feedPower := func(value int64, classifier spinemodel.CmdClassifierType) {
		row := useCaseValue(1, value, 0)
		rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeMeasurementListData,
			&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{row}}, classifier))
		if witness != nil {
			sequence = append(sequence, []any{classifier, manifestMeasurement(t, descriptions.MeasurementDescriptionData[0], row)})
		}
	}
	notifiedAt := rig.clock.Now()
	feedPower(1500, spinemodel.CmdClassifierTypeNotify)
	rig.clock.set(notifiedAt.Add(time.Minute))
	repliedAt := rig.clock.Now()
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	name := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	description := spinemodel.DeviceConfigurationKeyValueDescriptionDataType{KeyId: &key, KeyName: &name}
	reply := spinemodel.CmdClassifierTypeReply
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
		&spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{description}}, reply))
	number, scale := spinemodel.NumberType(60), spinemodel.ScaleType(0)
	value := spinemodel.DeviceConfigurationKeyValueDataType{
		KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: &spinemodel.ScaledNumberType{Number: &number, Scale: &scale}},
	}
	rig.publishDirect(t, rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
		&spinemodel.DeviceConfigurationKeyValueListDataType{DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{value}}, reply))
	if witness != nil {
		sequence = append(sequence, []any{reply, manifestConfiguration(description, value)})
	}
	rig.clock.set(repliedAt.Add(time.Hour))

	remote := rig.snapshot()
	before := useCaseObservationsByKey(t, remote)
	rig.sessions.set(1, false)
	sequence = append(sequence, "disconnect")
	feedPower(1800, reply)
	feedPower(1900, spinemodel.CmdClassifierTypeNotify)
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
	sequence = append(sequence, "reconnect")
	reconnected := useCaseObservationsByKey(t, rig.snapshot())
	if !reconnected[useCaseKey{grid, 2, "power", ""}].Stale {
		t.Fatalf("a value from the previous connection must stay stale until the remote replies again")
	}
	rig.clock.set(repliedAt.Add(2 * time.Hour))
	feedPower(1600, reply)
	if witness != nil {
		witness.raw["retained"] = map[string]any{"sequence": sequence}
		state := manifestUseCaseState(remote, grid)
		state["reconnect_session_index"], _ = rig.sessions.get(rig.ski)
		witness.state["retained"] = state
	}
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
			witness.result().Logf(t, "MANIFEST_FIELD field=%s.stale expected=true observed=%t", prefix, kept.Stale)
			witness.result().Logf(t, "MANIFEST_FIELD field=%s.source expected=%s observed=%s", prefix, current.Source, kept.Source)
			witness.result().Logf(t, "MANIFEST_FIELD field=%s.value_retained expected=true observed=%t", prefix, kept.Number == current.Number)
			witness.result().Logf(t, "MANIFEST_FIELD field=%s.time_retained expected=true observed=%t", prefix, kept.Updated.Equal(current.Updated))
		}
		witness.result().Logf(t, "MANIFEST_FIELD field=retained.reconnected.s2.power.stale expected=true observed=%t", reconnected[powerKey].Stale)
		witness.result().Logf(t, "MANIFEST_FIELD field=retained.refreshed.s2.power.value expected=1600 observed=%g", refreshed[powerKey].Number)
		witness.result().Logf(t, "MANIFEST_FIELD field=retained.refreshed.s2.power.source expected=reply observed=%s", refreshed[powerKey].Source)
		witness.result().Logf(t, "MANIFEST_FIELD field=retained.refreshed.s2.power.stale expected=false observed=%t", refreshed[powerKey].Stale)
		witness.result().Logf(t, "MANIFEST_FIELD field=retained.refreshed.s1.powerLimitationFactor.stale expected=true observed=%t", refreshed[factorKey].Stale)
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

func TestManagedGridFeedInRequiresCurrentAddressedDirection(t *testing.T) {
	ski := strings.Repeat("a", 39) + "c"
	notices := make(chan RemoteSourceNotice, 8)
	rig := newUseCaseRig(t, "feed-in", ski, 3, announceBoth(scenarioRange(4), nil),
		func(useCases *remoteUseCases, _ string) {
			notices <- useCases.qualifiedReadings(runtimeGraphObservation{
				RemoteSKI: ski, SessionState: "connected", SessionIndex: 1, Paired: true,
			})
		})
	<-notices
	rig.clock.set(time.Now())
	measurement := spine.NewFeatureRemote(7, rig.entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := spine.NewFeatureRemote(8, rig.entity, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	for feature, functions := range map[*spine.FeatureRemote][]spinemodel.FunctionType{
		measurement: {spinemodel.FunctionTypeMeasurementDescriptionListData, spinemodel.FunctionTypeMeasurementListData},
		electrical:  {spinemodel.FunctionTypeElectricalConnectionDescriptionListData, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData},
	} {
		var operations []spinemodel.FunctionPropertyType
		for _, function := range functions {
			operations = append(operations, spinemodel.FunctionPropertyType{
				Function:           util.Ptr(function),
				PossibleOperations: &spinemodel.PossibleOperationsType{Read: &spinemodel.PossibleOperationsReadType{}},
			})
		}
		feature.SetOperations(operations)
		rig.entity.AddFeature(feature)
	}
	counter := spinemodel.MsgCounterType(1)
	send := func(feature spineapi.FeatureRemoteInterface, cmd spinemodel.CmdType) RemoteSourceNotice {
		t.Helper()
		local := rig.useCases.cem.GetOrAddFeature(feature.Type(), spinemodel.RoleTypeClient)
		data, err := cmd.Data()
		if err != nil {
			t.Fatal(err)
		}
		reference, requestErr := local.RequestRemoteData(*data.Function, nil, nil, feature)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		payload, err := json.Marshal(spinemodel.Datagram{Datagram: spinemodel.DatagramType{
			Header: spinemodel.HeaderType{
				AddressSource: feature.Address(), AddressDestination: local.Address(), MsgCounter: &counter,
				MsgCounterReference: reference, CmdClassifier: util.Ptr(spinemodel.CmdClassifierTypeReply),
			},
			Payload: spinemodel.PayloadType{Cmd: []spinemodel.CmdType{cmd}},
		}})
		counter++
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.peer.HandleSpineMesssage(payload); err != nil {
			t.Fatal(err)
		}
		select {
		case notice := <-notices:
			return notice
		case <-time.After(5 * time.Second):
			t.Fatal("addressed reply did not reach managed publication")
			return RemoteSourceNotice{}
		}
	}
	send(measurement, spinemodel.CmdType{MeasurementDescriptionListData: &spinemodel.MeasurementDescriptionListDataType{
		MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
			useCaseDescription(4, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeGridFeedIn, spinemodel.UnitOfMeasurementTypeWh),
			useCaseDescription(5, spinemodel.MeasurementTypeTypeEnergy, spinemodel.ScopeTypeTypeGridConsumption, spinemodel.UnitOfMeasurementTypeWh),
		},
	}})
	notice := send(measurement, spinemodel.CmdType{MeasurementListData: &spinemodel.MeasurementListDataType{
		MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(4, -2, 0), useCaseValue(5, 6, 0)},
	}})
	if len(notice.AggregateEnergy) != 0 {
		t.Fatal("grid feed-in qualified without a direction witness")
	}
	send(electrical, spinemodel.CmdType{ElectricalConnectionParameterDescriptionListData: &spinemodel.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []spinemodel.ElectricalConnectionParameterDescriptionDataType{{
			MeasurementId:          util.Ptr(spinemodel.MeasurementIdType(4)),
			ParameterId:            util.Ptr(spinemodel.ElectricalConnectionParameterIdType(9)),
			ElectricalConnectionId: util.Ptr(spinemodel.ElectricalConnectionIdType(2)),
		}},
	}})
	connection := func(id spinemodel.ElectricalConnectionIdType, direction spinemodel.EnergyDirectionType) RemoteSourceNotice {
		t.Helper()
		return send(electrical, spinemodel.CmdType{ElectricalConnectionDescriptionListData: &spinemodel.ElectricalConnectionDescriptionListDataType{
			ElectricalConnectionDescriptionData: []spinemodel.ElectricalConnectionDescriptionDataType{{
				ElectricalConnectionId:  &id,
				PowerSupplyType:         util.Ptr(spinemodel.ElectricalConnectionVoltageTypeTypeAc),
				PositiveEnergyDirection: &direction,
			}},
		}})
	}
	notice = connection(3, spinemodel.EnergyDirectionTypeConsume)
	if len(notice.AggregateEnergy) != 0 {
		t.Fatal("an unrelated connection qualified grid feed-in")
	}
	notice = connection(2, spinemodel.EnergyDirectionTypeConsume)
	if len(notice.AggregateEnergy) != 1 {
		t.Fatalf("qualified grid readings = %+v", notice.AggregateEnergy)
	}
	got := notice.AggregateEnergy[0]
	want := AggregateDirection{Session: 1, MeasurementFeature: 7, MeasurementID: 4, ElectricalFeature: 8,
		ConnectionID: 2, ParameterID: 9, Coefficient: -2, PositiveDirection: "consume"}
	if got.Field != "energyFeedIn" || got.Device != rig.address || !slices.Equal(got.Entity, []uint64{3}) ||
		got.EntityType != "GridConnectionPointOfPremises" || got.Actor != "GridConnectionPoint" ||
		got.Unit != "Wh" || got.Carrier != "reply" || got.Direction != want {
		t.Fatalf("grid qualification lost native evidence: %+v", got)
	}
	site, grid := openGridFeedInSession(t, got, notice.SKI)
	assertGridFeedInSession(t, site, semreg.AvailabilityAvailable)
	notice = connection(2, spinemodel.EnergyDirectionTypeProduce)
	if len(notice.AggregateEnergy) != 0 {
		t.Fatal("grid feed-in qualified with the opposite direction")
	}
	if _, err := grid.publisher.Apply(context.Background(), grid.session, []inbound.Remote{{
		SKI: notice.SKI, Device: got.Device, Generation: notice.Generation,
	}}); err != nil {
		t.Fatal(err)
	}
	assertGridFeedInSession(t, site, semreg.AvailabilityUnavailable)
}

const gridFeedInDriverKind = "eebusreg"

type gridFeedInFactory struct{ instance *gridFeedInInstance }

func (f gridFeedInFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{gridFeedInDriverKind}}
}

func (f gridFeedInFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: gridFeedInDriverKind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (f gridFeedInFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return f.instance, nil
}

type gridFeedInInstance struct {
	initial   inbound.Remote
	commands  []QualifiedInboundCommand
	settings  []QualifiedSetting
	publisher *inbound.Publisher
	session   semdriver.Session
}

func (i *gridFeedInInstance) Start(ctx context.Context, session semdriver.Session) error {
	i.session = session
	scope := session.(semdriver.ResourceIdentitySession).ResourceIdentity().Scope()
	var err error
	i.publisher, err = inbound.New(inbound.Scope{Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge)})
	if err != nil {
		return err
	}
	ctx = WithInboundCommands(ctx, i.initial.SKI, i.initial.Generation, i.commands, i.settings...)
	_, err = i.publisher.Apply(ctx, session, []inbound.Remote{i.initial})
	return err
}

func (*gridFeedInInstance) FenceWithdrawal() {}
func (*gridFeedInInstance) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}

func openGridFeedInSession(t *testing.T, value QualifiedAggregateEnergy, ski string) (*host.Site, *gridFeedInInstance) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	direction := value.Direction
	grid := &gridFeedInInstance{initial: inbound.Remote{
		SKI: ski, Device: value.Device, Generation: direction.Session, Ready: true,
		Entities: []inbound.Entity{{
			Type: value.EntityType, Actor: value.Actor, Address: value.Entity,
			Readings: []inbound.Reading{{
				Field: value.Field, Text: fmt.Sprintf("%de%d", direction.Coefficient, direction.Scale), Unit: value.Unit,
				Carrier: value.Carrier, Generation: direction.Session, ObservedUnix: value.ObservedAt.UnixNano(),
				Feature: fmt.Sprintf("measurement/%d/value/%d/electrical_connection/%d/connection/%d/parameter/%d",
					direction.MeasurementFeature, direction.MeasurementID, direction.ElectricalFeature, direction.ConnectionID, direction.ParameterID),
				EnergyDirection: direction.PositiveDirection,
			}},
		}},
	}}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.grid", BridgeID: "bridge.grid", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: gridFeedInDriverKind, Instance: "instance.grid", Enabled: true}},
	}, gridFeedInFactory{instance: grid})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := site.Close(ctx); err != nil {
			t.Errorf("close synthetic host: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return site, grid
}

func assertGridFeedInSession(t *testing.T, site *host.Site, availability semreg.Availability) {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range cut.Snapshots {
		var meter semreg.ResourceID
		for _, resource := range snapshot.Resources {
			if resource.Kind == "resource.meter" {
				meter = resource.ResourceID
			}
		}
		for _, fact := range snapshot.Facts {
			if fact.Key.FactID != "infrastructure.energy.export" {
				continue
			}
			if meter == "" || len(fact.Candidates) != 1 || len(fact.Key.Dimensions) != 1 ||
				fact.Key.Dimensions[0].Value.Text == nil || *fact.Key.Dimensions[0].Value.Text != string(meter) {
				t.Fatalf("managed export owner = %+v, want meter %s", fact.Key, meter)
			}
			candidate := fact.Candidates[0]
			if candidate.Value == nil || candidate.Value.Quantity == nil || candidate.Value.Quantity.Unit != "unit.joule" ||
				candidate.Value.Quantity.Number != (semreg.Decimal{Coefficient: "72", Exponent10: 2}) ||
				candidate.Quality.Availability != availability {
				t.Fatalf("managed export = %+v, want 7200 J with availability %s", candidate, availability)
			}
			return
		}
	}
	t.Fatal("managed export missing")
}

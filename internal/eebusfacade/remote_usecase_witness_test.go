package eebusfacade

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/manifestresult"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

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

func feedChargingData(t *testing.T, rig *chargingRig, classifier spinemodel.CmdClassifierType, witness, vehicle *evseCCWitness) map[string]any {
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
	evManufacturer := &spinemodel.DeviceClassificationManufacturerDataType{DeviceName: text("ev-name"), VendorName: text("ev-vendor")}
	rig.feed(t, rig.ev, manufacturerFunction, evManufacturer, classifier)
	standby := spinemodel.DeviceDiagnosisOperatingStateTypeStandby
	evDiagnosis := &spinemodel.DeviceDiagnosisStateDataType{OperatingState: &standby}
	rig.feed(t, rig.ev, diagnosisFunction, evDiagnosis, classifier)
	if vehicle != nil && os.Getenv("MANIFEST_CASE") == "evcc" {
		vehicle.raw["live"] = map[string]any{
			"classifier": classifier, "configuration": [][]any{{standardKey, standard, iso}, {asymmetricKey, asymmetric, yes}},
			"manufacturer": manifestObject(t, evManufacturer), "diagnosis": manifestObject(t, evDiagnosis),
		}
	}
	return feedChargingElectrical(t, rig, classifier, vehicle)
}

func feedChargingElectrical(t *testing.T, rig *chargingRig, classifier spinemodel.CmdClassifierType, vehicle *evseCCWitness) map[string]any {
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
	if vehicle != nil {
		switch os.Getenv("MANIFEST_CASE") {
		case "evcc":
			vehicle.raw["live"].(map[string]any)["permitted_power"] = map[string]any{
				"ac_connected_phases": phases, "connection_id": one, "parameter_id": totalParameter, "scope": total,
				"minimum": manifestScale(minimum), "maximum": manifestScale(maximum), "discrete": [][]any{manifestScale(number(5, 0))},
			}
		case "evsoc":
			vehicle.raw["live"] = map[string]any{"classifier": classifier,
				"characteristic": manifestCapacity(one, totalParameter, context, kind, capacity, unit),
				"measurements": []any{
					manifestMeasurement(t, descriptions.MeasurementDescriptionData[4], readings.MeasurementData[4]),
					manifestMeasurement(t, descriptions.MeasurementDescriptionData[5], readings.MeasurementData[5]),
					manifestMeasurement(t, descriptions.MeasurementDescriptionData[6], readings.MeasurementData[6]),
				},
			}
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
	caseID := os.Getenv("MANIFEST_CASE")
	receipt := manifestresult.New(caseID)
	var witness *evseCCWitness
	if caseID == "evsecc" {
		witness = &evseCCWitness{raw: map[string]any{}, state: map[string]any{}, receipt: receipt}
	}
	var vehicle *evseCCWitness
	if caseID == "evcc" || caseID == "evsoc" {
		vehicle = &evseCCWitness{raw: map[string]any{}, state: map[string]any{}, receipt: receipt}
	}
	electricalInput := feedChargingData(t, rig, spinemodel.CmdClassifierTypeReply, witness, vehicle)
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
			witness.logEVSECCField(t, prefix+".kind", expected.kind, observation.Kind)
			witness.logEVSECCField(t, prefix+".value", expected.text, observation.Text)
			witness.logEVSECCField(t, prefix+".source", RemoteMonitoringSourceReply, observation.Source)
			witness.logEVSECCField(t, prefix+".stale", false, observation.Stale)
		}
		if expected.entity == evsoc && caseID == "evsoc" {
			for _, field := range manifestNumberFields(useCaseKey{scenario: expected.scenario, name: expected.name}, expected.number, expected.unit, observation) {
				receipt.Log(t, field)
			}
		}
		if expected.entity == evcc && caseID == "evcc" && expected.scenario != 4 {
			if expected.kind == "number" {
				for _, field := range manifestNumberFields(useCaseKey{scenario: expected.scenario, name: expected.name}, expected.number, expected.unit, observation) {
					receipt.Log(t, field)
				}
			} else {
				prefix := fmt.Sprintf("live.s%d.%s", expected.scenario, expected.name)
				want, got := any(expected.text), any(observation.Text)
				if expected.kind == "boolean" {
					want, got = expected.flag, observation.Boolean
				}
				receipt.Logf(t, "MANIFEST_FIELD field=%s.kind expected=%s observed=%s", prefix, expected.kind, observation.Kind)
				receipt.Logf(t, "MANIFEST_FIELD field=%s.value expected=%v observed=%v", prefix, want, got)
				receipt.Logf(t, "MANIFEST_FIELD field=%s.source expected=reply observed=%s", prefix, observation.Source)
				receipt.Logf(t, "MANIFEST_FIELD field=%s.stale expected=false observed=%t", prefix, observation.Stale)
			}
		}

		if observation.Kind != expected.kind || observation.Number != expected.number || observation.Text != expected.text ||
			observation.Boolean != expected.flag || observation.Unit != expected.unit || observation.Stale ||
			observation.Source != RemoteMonitoringSourceReply || !observation.Updated.Equal(rig.clock.Now()) {
			t.Errorf("%s %s = %+v, want %+v", expected.entity, expected.name, observation, expected)
		}
	}
	if vehicle != nil && !t.Failed() {
		checkVehicleManifest(t, caseID, vehicle, remote, entities)
	}

	if os.Getenv("MANIFEST_CASE") == "evcem" && !t.Failed() {
		absent, connected := checkAbsentChargingValues(t, nil, nil)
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
			receipt.Log(t, field)
		}
		receipt.Logf(t, "MANIFEST_FIELD field=absent.observation_count expected=0 observed=%d", len(absent.Observations))
		receipt.Record(t)
	}
	if witness != nil {
		checkAbsentChargingValues(t, witness, nil)
		checkFailureTextReplacement(t, witness)
		checkReplyOnlyChargingValues(t, witness, nil)
		if !t.Failed() {
			receipt.Record(t)
			t.Log("MANIFEST_RESULT case=evsecc row=eebus.remote.evsecc assertion=evsecc")
			t.Log("MANIFEST_INPUT " + manifestJSON(t, map[string]string{
				"raw": manifestJSON(t, witness.raw), "state": manifestJSON(t, witness.state),
				"qualifiers": "", "clock": "",
			}))
		}
	}
}

func TestRemoteUseCasesAbsentChargingValueIsAbsentNeverZero(t *testing.T) {
	checkAbsentChargingValues(t, nil, nil)
}

func checkAbsentChargingValues(t *testing.T, witness, vehicle *evseCCWitness) (RemoteMonitoringEntity, bool) {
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
		vehicle.result().Logf(t, "MANIFEST_FIELD field=absent.observation_count expected=%s observed=%v", "0", len(entities["EV/evStateOfCharge"].Observations))
	}

	remote := rig.snapshot()
	if vehicle != nil {
		vehicle.raw["absent"] = map[string]any{"characteristics": []any{}, "ev_measurements": []any{}}
		vehicle.state["absent"] = manifestVehicleState(entities["EV/evStateOfCharge"], remote.Paired)
	}
	if witness != nil {
		witness.raw["partial"] = map[string]any{"classifier": reply, "manufacturer": manifestObject(t, manufacturer)}
		witness.state["partial"] = manifestUseCaseState(remote, evseCCUseCase)
		observations := entities["EVSE/"+evseCCUseCase].Observations
		witness.logEVSECCField(t, "partial.observation_count", 1, len(observations))
		witness.logEVSECCField(t, "partial.only_observation.text", "only-name", observations[0].Text)
	}
	return entities["EV/measurementOfElectricityDuringEvCharging"], remote.Paired
}

func TestRemoteUseCasesReplyOnlyChargingValuesKeepReplyTimeAndTurnStale(t *testing.T) {
	checkReplyOnlyChargingValues(t, nil, nil)
}

func checkReplyOnlyChargingValues(t *testing.T, witness, vehicle *evseCCWitness) {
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
	if vehicle != nil {
		vehicle.raw["stale_capacity"] = map[string]any{"after_reply": "disconnect", "classifier": reply,
			"characteristic": manifestCapacity(one, totalParameter, context, kind, spinemodel.ScaledNumberType{Number: &value, Scale: &scale}, unit),
		}
		vehicle.state["stale_capacity"] = manifestVehicleState(before["EV/evStateOfCharge"], rig.snapshot().Paired)
	}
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
		witness.logEVSECCField(t, "stale.s1.deviceName.value", "  exact name  ", kept.Text)
		witness.logEVSECCField(t, "stale.s1.deviceName.source", RemoteMonitoringSourceReply, kept.Source)
		witness.logEVSECCField(t, "stale.s1.deviceName.stale", true, kept.Stale)
		witness.logEVSECCField(t, "stale.s1.deviceName.reply_time_retained", true, kept.Updated.Equal(live.Updated))
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		const key = "EV/evStateOfCharge"
		live, _ := observationNamed(before[key], 2, "nominalCapacity", "")
		kept, _ := observationNamed(disconnected[key], 2, "nominalCapacity", "")
		vehicle.result().Logf(t, "MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.value expected=64000 observed=%g", kept.Number)
		vehicle.result().Logf(t, "MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.unit expected=Wh observed=%s", kept.Unit)
		vehicle.result().Logf(t, "MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.source expected=reply observed=%s", kept.Source)
		vehicle.result().Logf(t, "MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.stale expected=true observed=%t", kept.Stale)
		vehicle.result().Logf(t, "MANIFEST_FIELD field=stale_capacity.s2.nominalCapacity.reply_time_retained expected=true observed=%t", kept.Updated.Equal(live.Updated))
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
		witness.logEVSECCField(t, "cleared_error.before.s2.lastErrorCode.value", "E-17", text.Text)
		witness.logEVSECCField(t, "cleared_error.before.s2.lastErrorCode.source", RemoteMonitoringSourceNotify, text.Source)
		witness.logEVSECCField(t, "cleared_error.after.s2.lastErrorCode.present", false, stillPresent)
	}
}

func TestRemoteUseCasesEVRemovalDropsOnlyTheEV(t *testing.T) {
	checkEVRemoval(t, nil)
}

func checkEVRemoval(t *testing.T, vehicle *evseCCWitness) {
	t.Helper()
	rig := newChargingRig(t, "c5", strings.Repeat("f", 40), scenarioRange(2), scenarioRange(1), nil, nil)
	if vehicle != nil {
		before := rig.entities()
		ev := before["EV/evCommissioningAndConfiguration"]
		state := manifestVehicleState(ev, rig.snapshot().Paired)
		state["evse_announced"] = before["EVSE/"+evseCCUseCase].Scenarios
		vehicle.state["removed"] = state
		vehicle.raw["removed"] = map[string]any{"entity": rig.ev.Address().Entity, "event": "entityRemove"}
	}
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
		vehicle.result().Logf(t, "MANIFEST_FIELD field=removed.ev.present expected=false observed=%t", evPresent)
		vehicle.result().Logf(t, "MANIFEST_FIELD field=removed.evse.present expected=true observed=%t", evsePresent)
	}

}

func TestRemoteUseCasesNominalCapacityIsReadOncePerConnection(t *testing.T) {
	checkNominalCapacityReads(t, nil)
}

func checkNominalCapacityReads(t *testing.T, vehicle *evseCCWitness) {
	t.Helper()
	rig := newChargingRig(t, "c6", strings.Repeat("a", 40), nil, nil, nil, scenarioRange(4))
	reads := func() (count int) {
		for _, call := range rig.sender.snapshot() {
			if call.class == spinemodel.CmdClassifierTypeRead && call.destination == rig.ec.Address().String() {
				count++
			}
		}
		return count
	}
	if got := reads(); got != 1 {
		t.Fatalf("characteristic reads = %d, want 1: %+v", got, rig.sender.snapshot())
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		vehicle.result().Logf(t, "MANIFEST_FIELD field=nominal_capacity_reads.initial.count expected=%s observed=%v", "1", reads())
	}

	data := &spinemodel.NodeManagementUseCaseDataType{}
	data.AddUseCaseSupport(*rig.ec.Address(), spinemodel.UseCaseActorTypeEV, spinemodel.UseCaseNameTypeEVStateOfCharge, "1.0.0", "RC1", true, scenarioRange(4))
	rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeNotify))
	if got := reads(); got != 1 {
		t.Fatalf("a repeated announcement sent a duplicate read: %d", got)
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		vehicle.result().Logf(t, "MANIFEST_FIELD field=nominal_capacity_reads.repeat_notify.count expected=%s observed=%v", "1", reads())
	}

	initialSession, _ := rig.sessions.get(rig.ski)
	rig.sessions.set(2, true)
	rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
	if vehicle != nil {
		reconnectedSession, _ := rig.sessions.get(rig.ski)
		entity := rig.entities()["EV/evStateOfCharge"]
		vehicle.raw["nominal_capacity_reads"] = map[string]any{"read_feature": rig.ec.Address().Feature,
			"sequence": []string{"initial_announcement", "repeat_notify", "reconnect_reply"}}
		vehicle.state["nominal_capacity_reads"] = map[string]any{"announced": entity.Scenarios, "entity": entity.EntityAddress,
			"function":              spinemodel.FunctionTypeElectricalConnectionCharacteristicListData,
			"initial_session_index": initialSession, "reconnected_session_index": reconnectedSession}
	}
	if got := reads(); got != 2 {
		t.Fatalf("reads after reconnect = %d, want 2", got)
	}
	if os.Getenv("MANIFEST_CASE") == "evsoc" {
		vehicle.result().Logf(t, "MANIFEST_FIELD field=nominal_capacity_reads.reconnect_reply.count expected=%s observed=%v", "2", reads())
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
	raw, state map[string]any
	receipt    *manifestresult.Result
}

func (w *evseCCWitness) result() *manifestresult.Result {
	if w == nil {
		return nil
	}
	return w.receipt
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

func (w *evseCCWitness) logEVSECCField(t *testing.T, field string, expected, observed any) {
	t.Helper()
	w.result().Log(t, "MANIFEST_FIELD "+manifestJSON(t, map[string]string{
		"field": field, "expected": fmt.Sprint(expected), "observed": fmt.Sprint(observed),
	}))
}

func manifestMeasurement(t *testing.T, description spinemodel.MeasurementDescriptionDataType, row spinemodel.MeasurementDataType) map[string]any {
	t.Helper()
	if *row.MeasurementId != *description.MeasurementId {
		t.Fatal("measurement and description IDs differ")
	}
	fields := map[string]any{
		"commodity": description.CommodityType, "id": *row.MeasurementId,
		"scope": *description.ScopeType, "type": *description.MeasurementType, "unit": *description.Unit,
		"scaled_number": nil,
	}
	if row.Value != nil {
		fields["scaled_number"] = manifestScale(*row.Value)
	}
	return fields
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

func manifestScale(value spinemodel.ScaledNumberType) []any {
	return []any{*value.Number, *value.Scale}
}

func manifestCapacity(connection spinemodel.ElectricalConnectionIdType, parameter spinemodel.ElectricalConnectionParameterIdType,
	context spinemodel.ElectricalConnectionCharacteristicContextType, kind spinemodel.ElectricalConnectionCharacteristicTypeType,
	value spinemodel.ScaledNumberType, unit spinemodel.UnitOfMeasurementType,
) map[string]any {
	return map[string]any{"connection_id": connection, "parameter_id": parameter, "context": context, "type": kind,
		"scaled_number": manifestScale(value), "unit": unit}
}

func manifestVehicleState(entity RemoteMonitoringEntity, connected bool) map[string]any {
	return map[string]any{"announced": entity.Scenarios, "connected": connected, "entity": entity.EntityAddress, "parent": entity.ParentAddress}
}

func checkVehicleManifest(t *testing.T, caseID string, vehicle *evseCCWitness, remote RemoteMonitoringRemote, entities map[string]RemoteMonitoringEntity) {
	t.Helper()
	if caseID == "evcc" {
		live := manifestVehicleState(entities["EV/evCommissioningAndConfiguration"], remote.Paired)
		live["functions"] = []spinemodel.FunctionType{
			spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
			spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
			spinemodel.FunctionTypeDeviceClassificationManufacturerData,
			spinemodel.FunctionTypeElectricalConnectionDescriptionListData,
			spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
			spinemodel.FunctionTypeElectricalConnectionPermittedValueSetListData,
			spinemodel.FunctionTypeDeviceDiagnosisStateData,
		}
		vehicle.state["live"] = live
		checkEVRemoval(t, vehicle)
	} else {
		live := manifestVehicleState(entities["EV/evStateOfCharge"], remote.Paired)
		live["functions"] = []spinemodel.FunctionType{
			spinemodel.FunctionTypeElectricalConnectionCharacteristicListData,
			spinemodel.FunctionTypeMeasurementDescriptionListData,
			spinemodel.FunctionTypeMeasurementListData,
		}
		vehicle.state["live"] = live
		checkAbsentChargingValues(t, nil, vehicle)
		checkReplyOnlyChargingValues(t, nil, vehicle)
		checkNominalCapacityReads(t, vehicle)
	}
	collectChargerManifest(t, vehicle)
	if !t.Failed() {
		logUseCaseManifest(t, caseID, "eebus.remote."+caseID, vehicle.raw, vehicle.state)
		vehicle.result().Record(t)
	}
}

func collectChargerManifest(t *testing.T, vehicle *evseCCWitness) {
	t.Helper()
	// Run the existing inbound fixture in its own package and preserve its assertions.
	cmd := exec.Command("go", "test", "-count=1", "-v", "-run", "^TestChargerVehicle$", "./driver/inbound")
	cmd.Dir = "../.."
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("TestChargerVehicle: %v\n%s", err, output)
	}
	var input struct {
		Scenario   string
		Raw, State json.RawMessage
	}
	for _, line := range strings.Split(string(output), "\n") {
		if _, field, ok := strings.Cut(line, "MANIFEST_FIELD "); ok {
			vehicle.result().Log(t, "MANIFEST_FIELD "+field)
		}
		if _, payload, ok := strings.Cut(line, "MANIFEST_CHARGER_INPUT "); ok {
			if err := json.Unmarshal([]byte(payload), &input); err != nil {
				t.Fatal(err)
			}
		}
	}
	if input.Scenario == "" {
		t.Fatal("TestChargerVehicle emitted no comparator input")
	}
	vehicle.raw[input.Scenario], vehicle.state[input.Scenario] = input.Raw, input.State
}

// collectMonitoringManifest joins observations from an existing test in another package.
func collectMonitoringManifest(t *testing.T, witness *evseCCWitness, target, tests string) {
	t.Helper()
	cmd := exec.Command("go", "test", "-count=1", "-v", "-run", tests, target)
	cmd.Dir = "../.."
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", target, err, output)
	}
	if strings.Contains(string(output), "no tests to run") {
		t.Fatalf("%s matched no tests in %s", tests, target)
	}
	for _, line := range strings.Split(string(output), "\n") {
		if _, field, ok := strings.Cut(line, "MANIFEST_FIELD "); ok {
			witness.result().Log(t, "MANIFEST_FIELD "+field)
		}
		if _, payload, ok := strings.Cut(line, "MANIFEST_MONITORING_INPUT "); ok {
			var input struct {
				Scenario   string
				Raw, State json.RawMessage
			}
			if err := json.Unmarshal([]byte(payload), &input); err != nil {
				t.Fatal(err)
			}
			witness.raw[input.Scenario], witness.state[input.Scenario] = input.Raw, input.State
		}
	}
}

func manifestMeasurements(t *testing.T, descriptions []spinemodel.MeasurementDescriptionDataType, readings []spinemodel.MeasurementDataType) []map[string]any {
	t.Helper()
	out := make([]map[string]any, 0, len(descriptions))
	for _, description := range descriptions {
		for _, row := range readings {
			if *description.MeasurementId == *row.MeasurementId {
				out = append(out, manifestMeasurement(t, description, row))
				break
			}
		}
	}
	return out
}

func manifestConfiguration(key spinemodel.DeviceConfigurationKeyValueDescriptionDataType, value spinemodel.DeviceConfigurationKeyValueDataType) map[string]any {
	return map[string]any{"key_id": value.KeyId, "key_name": key.KeyName, "scaled_number": manifestScale(*value.Value.ScaledNumber)}
}

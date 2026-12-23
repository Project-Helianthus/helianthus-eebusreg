package grid

import (
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestGridAndMeterPeerRead(t *testing.T) {
	node, grid, meter := preparedGrid(t)
	gridFacts := []fact{
		sample("infrastructure.power.pcc", "", "-25", 2, "unit.watt"),
		sample("infrastructure.energy.import", "", "36", 5, "unit.joule"),
		sample("infrastructure.energy.export", "", "36", 5, "unit.joule"),
		sample("infrastructure.ac.frequency", "", "5", 1, "unit.hertz"),
		sample("infrastructure.limit.pv_curtailment_factor", "", "5", -1, "unit.ratio"),
		sample("infrastructure.ac.current", "a", "1", 0, "unit.ampere"),
		sample("infrastructure.ac.current", "b", "2", 0, "unit.ampere"),
		sample("infrastructure.ac.current", "c", "3", 0, "unit.ampere"),
		sample("infrastructure.ac.active_power", "a", "1", 2, "unit.watt"),
		sample("infrastructure.ac.active_power", "b", "2", 2, "unit.watt"),
		sample("infrastructure.ac.active_power", "c", "3", 2, "unit.watt"),
		sample("infrastructure.ac.voltage", "a", "231", 0, "unit.volt"),
		sample("infrastructure.ac.voltage", "b", "232", 0, "unit.volt"),
		sample("infrastructure.ac.voltage", "c", "233", 0, "unit.volt"),
		sample("infrastructure.ac.voltage_line_line", "ab", "401", 0, "unit.volt"),
		sample("infrastructure.ac.voltage_line_line", "bc", "402", 0, "unit.volt"),
		sample("infrastructure.ac.voltage_line_line", "ca", "403", 0, "unit.volt"),
	}
	if losses, err := Serve(node, "a", "resource.grid_connection", gridFacts); err != nil || len(losses) != 0 {
		t.Fatalf("grid serve losses %v, error %v", losses, err)
	}

	meterFacts := []fact{
		sample("infrastructure.mpc.ac_power", "", "71", 1, "unit.watt"),
		sample("infrastructure.ac.active_power", "a", "11", 1, "unit.watt"),
		sample("infrastructure.ac.active_power", "b", "12", 1, "unit.watt"),
		sample("infrastructure.ac.active_power", "c", "13", 1, "unit.watt"),
		sample("infrastructure.energy.import", "", "72", 5, "unit.joule"),
		sample("infrastructure.energy.export", "", "0", 0, "unit.joule"),
		sample("infrastructure.ac.current", "b", "7", 0, "unit.ampere"),
		sample("infrastructure.ac.voltage", "b", "235", 0, "unit.volt"),
		sample("infrastructure.ac.voltage_line_line", "ca", "405", 0, "unit.volt"),
		sample("infrastructure.ac.frequency", "", "499", -1, "unit.hertz"),
	}
	if losses, err := Serve(node, "b", "resource.meter", meterFacts); err != nil || len(losses) != 0 {
		t.Fatalf("meter serve losses %v, error %v", losses, err)
	}

	checkUseCase(t, grid, "GridConnectionPoint", "monitoringOfGridConnectionPoint", []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5, 6, 7})
	checkUseCase(t, meter, "MonitoredUnit", "monitoringOfPowerConsumption", []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5})
	checkReadings(t, grid, []reading{
		{"acPowerTotal", "", "", "W", -2500, false},
		{"gridFeedIn", "", "", "Wh", -1000, false},
		{"gridConsumption", "", "", "Wh", 1000, false},
		{"acCurrent", "a", "", "A", 1, false}, {"acCurrent", "b", "", "A", 2, false}, {"acCurrent", "c", "", "A", 3, false},
		{"acVoltage", "a", "neutral", "V", 231, false}, {"acVoltage", "b", "neutral", "V", 232, false}, {"acVoltage", "c", "neutral", "V", 233, false},
		{"acVoltage", "a", "b", "V", 401, false}, {"acVoltage", "b", "c", "V", 402, false}, {"acVoltage", "c", "a", "V", 403, false},
		{"acFrequency", "", "", "Hz", 50, false},
	})
	checkReadings(t, meter, []reading{
		{"acPowerTotal", "", "", "W", 710, false},
		{"acPower", "a", "", "W", 110, false}, {"acPower", "b", "", "W", 120, false}, {"acPower", "c", "", "W", 130, false},
		{"acEnergyProduced", "", "", "Wh", 0, false}, {"acEnergyConsumed", "", "", "Wh", 2000, false},
		{"acCurrent", "b", "", "A", 7, false},
		{"acVoltage", "b", "neutral", "V", 235, false}, {"acVoltage", "c", "a", "V", 405, false},
		{"acFrequency", "", "", "Hz", 49.9, false},
	})
	checkFactor(t, grid, false)
	checkFactorWriteDenied(t, grid)
	checkFactor(t, grid, false)
	if meter.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceConfiguration, model.RoleTypeServer) != nil {
		t.Fatal("meter has grid configuration")
	}

	ambiguous := sample("infrastructure.ac.current", "a", "5", 0, "unit.ampere")
	updates := []fact{
		ambiguous, ambiguous,
		{Element: "infrastructure.power.pcc", Value: semreg.Value{Kind: semreg.ValueQuantity}, Assertion: semreg.AssertionObserved},
		sample("infrastructure.ac.frequency", "", "5", 1, "unit.watt"),
		sample("infrastructure.ac.voltage_line_line", "bad", "401", 0, "unit.volt"),
		{Element: "infrastructure.limit.pv_curtailment_factor"},
	}
	if losses, err := Serve(node, "a", "resource.grid_connection", updates); err != nil ||
		!slices.Equal(losses, []string{"infrastructure.ac.current", "infrastructure.ac.frequency", "infrastructure.ac.voltage_line_line",
			"infrastructure.limit.pv_curtailment_factor", "infrastructure.power.pcc"}) {
		t.Fatalf("grid update losses %v, error %v", losses, err)
	}
	readings := peerReadings(t, grid)
	if len(readings) != 13 || !readings[0].unknown || !readings[3].unknown || readings[4].value != 2 ||
		readings[6].value != 231 || !readings[12].unknown {
		t.Fatalf("conflict or omission corrupted rows: %+v", readings)
	}
	checkFactor(t, grid, true)
}

func TestGridAndMeterScenarioObligations(t *testing.T) {
	for _, tc := range []struct {
		scenarios []scenario
		want      []string
	}{
		{gridScenarios, []string{"optional", "mandatory", "mandatory", "mandatory", "recommended", "optional", "optional"}},
		{meterScenarios, []string{"mandatory", "optional", "recommended", "optional", "optional"}},
	} {
		var got []string
		for i, scenario := range tc.scenarios {
			if scenario.number != model.UseCaseScenarioSupportType(i+1) {
				t.Fatalf("unexpected scenario number %d at row %d", scenario.number, i)
			}
			got = append(got, scenario.obligation)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("scenario obligations %v, want %v", got, tc.want)
		}
	}
}

func TestGridRejectsWrongEntityAndScope(t *testing.T) {
	node, _, _ := preparedGrid(t)
	for _, tc := range []struct{ address, kind string }{
		{"a", "resource.meter"}, {"b", "resource.grid_connection"}, {"a", "resource.load"},
		{"c", "resource.grid_connection"},
	} {
		if _, err := Serve(node, tc.address, tc.kind, nil); err == nil {
			t.Fatalf("admitted %s on %s", tc.kind, tc.address)
		}
	}
	if len(node.ServerFeatures("a")) != 0 || len(node.ServerFeatures("b")) != 0 {
		t.Fatal("rejected calls created server features")
	}
}

type reading struct {
	scope, phase, reference, unit string
	value                         float64
	unknown                       bool
}

func checkReadings(t *testing.T, entity spineapi.EntityLocalInterface, want []reading) {
	t.Helper()
	got := peerReadings(t, entity)
	if !slices.EqualFunc(got, want, func(got, want reading) bool {
		if math.Abs(got.value-want.value) > 1e-10 {
			return false
		}
		got.value = want.value
		return got == want
	}) {
		t.Fatalf("peer readings\n got %+v\nwant %+v", got, want)
	}
}

func peerReadings(t *testing.T, entity spineapi.EntityLocalInterface) []reading {
	t.Helper()
	measurement := model.FeatureTypeTypeMeasurement
	list := readFeature(t, entity, measurement, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
	descriptions := readFeature(t, entity, measurement, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}}).MeasurementDescriptionListData
	parameters := readFeature(t, entity, model.FeatureTypeTypeElectricalConnection, model.CmdType{
		ElectricalConnectionParameterDescriptionListData: &model.ElectricalConnectionParameterDescriptionListDataType{},
	}).ElectricalConnectionParameterDescriptionListData
	if len(list.MeasurementData) != len(descriptions.MeasurementDescriptionData) ||
		len(list.MeasurementData) != len(parameters.ElectricalConnectionParameterDescriptionData) {
		t.Fatal("inconsistent measurement, description and electrical parameter counts")
	}
	var result []reading
	for i, row := range list.MeasurementData {
		desc := descriptions.MeasurementDescriptionData[i]
		param := parameters.ElectricalConnectionParameterDescriptionData[i]
		if *row.MeasurementId != *desc.MeasurementId || *row.MeasurementId != *param.MeasurementId {
			t.Fatalf("unlinked measurement %v", row.MeasurementId)
		}
		r := reading{scope: string(*desc.ScopeType), unit: string(*desc.Unit)}
		if param.AcMeasuredPhases != nil {
			r.phase = string(*param.AcMeasuredPhases)
		}
		if param.AcMeasuredInReferenceTo != nil {
			r.reference = string(*param.AcMeasuredInReferenceTo)
		}
		if row.Value == nil {
			if row.ValueState == nil || *row.ValueState != "error" || row.ValueSource != nil {
				t.Fatal("unknown row carries a stale state or source")
			}
			r.unknown = true
		} else {
			if row.ValueSource == nil || *row.ValueSource != "measuredValue" {
				t.Fatal("observed row lost its value source")
			}
			r.value = row.Value.GetValue()
		}
		result = append(result, r)
	}
	return result
}

func checkFactor(t *testing.T, entity spineapi.EntityLocalInterface, unknown bool) {
	t.Helper()
	kind := model.FeatureTypeTypeDeviceConfiguration
	description := readFeature(t, entity, kind, model.CmdType{DeviceConfigurationKeyValueDescriptionListData: &model.DeviceConfigurationKeyValueDescriptionListDataType{}})
	keys := description.DeviceConfigurationKeyValueDescriptionListData.DeviceConfigurationKeyValueDescriptionData
	if len(keys) != 1 || *keys[0].KeyName != "pvCurtailmentLimitFactor" || *keys[0].Unit != "pct" {
		t.Fatalf("unexpected grid factor description %+v", keys)
	}
	cmd := readFeature(t, entity, kind, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}})
	values := cmd.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData
	if len(values) != 1 || *values[0].KeyId != *keys[0].KeyId ||
		values[0].IsValueChangeable == nil || *values[0].IsValueChangeable {
		t.Fatalf("unexpected factor keys %+v", values)
	}
	value := values[0].Value
	if unknown {
		if value != nil {
			t.Fatal("unknown factor retained prior value")
		}
	} else if value == nil || value.ScaledNumber == nil || value.ScaledNumber.GetValue() != 50 {
		t.Fatalf("expected 50 percent, got %+v", value)
	}
}

func checkFactorWriteDenied(t *testing.T, entity spineapi.EntityLocalInterface) {
	t.Helper()
	kind := model.FeatureTypeTypeDeviceConfiguration
	server := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
	peer, client := featurePeer(server, kind)
	err := sendCommand(server, client, model.CmdClassifierTypeWrite,
		model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{
				KeyId: ptr(model.DeviceConfigurationKeyIdType(1)),
				Value: &model.DeviceConfigurationKeyValueValueType{ScaledNumber: scaledNumber(17, 0)},
			}},
		}})
	if err == nil || !strings.Contains(err.Error(), "write is not allowed on this function") || peer.rejection == nil {
		t.Fatalf("grid factor did not reject the write at function admission: %v", err)
	}
}

func checkUseCase(t *testing.T, entity spineapi.EntityLocalInterface, actor model.UseCaseActorType, name model.UseCaseNameType, scenarios []model.UseCaseScenarioSupportType) {
	t.Helper()
	data, err := spine.LocalFeatureDataCopyOfType[*model.NodeManagementUseCaseDataType](entity.Device().NodeManagement(), model.FunctionTypeNodeManagementUseCaseData)
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range data.UseCaseInformation {
		if info.Actor == nil || *info.Actor != actor || info.Address == nil || !slices.Equal(info.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range info.UseCaseSupport {
			if *support.UseCaseName == name && *support.UseCaseVersion == "1.0.0" && *support.UseCaseAvailable &&
				slices.Equal(support.ScenarioSupport, scenarios) {
				return
			}
		}
	}
	t.Fatalf("%s did not announce %s with %v", entity.EntityType(), name, scenarios)
}

func preparedGrid(t *testing.T) (*eebusfacade.OutputNode, spineapi.EntityLocalInterface, spineapi.EntityLocalInterface) {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-interface", ListenPort: 4711,
		ListenAddress: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), 4711),
	}, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.NewOutputNode(service)
	if err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("GridConnectionPointOfPremises", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("SubMeterElectricity", "b", ""); err != nil {
		t.Fatal(err)
	}
	return node, service.LocalDevice().Entity([]model.AddressEntityType{2}), service.LocalDevice().Entity([]model.AddressEntityType{3})
}

func sample(element, phase, coefficient string, exponent int32, unit semreg.DefinitionID) fact {
	return fact{Element: element, Phase: phase, Assertion: semreg.AssertionObserved, PassiveSign: true, Value: semreg.Value{
		Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit},
	}}
}

func readFeature(t *testing.T, entity spineapi.EntityLocalInterface, kind model.FeatureTypeType, command model.CmdType) model.CmdType {
	t.Helper()
	server := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
	if server == nil {
		t.Fatalf("%s has no %s server", entity.EntityType(), kind)
	}
	peer, client := featurePeer(server, kind)
	if err := sendCommand(server, client, model.CmdClassifierTypeRead, command); err != nil {
		t.Fatal(err)
	}
	return peer.reply
}

func sendCommand(server spineapi.FeatureLocalInterface, client spineapi.FeatureRemoteInterface, classifier model.CmdClassifierType, command model.CmdType) error {
	return server.Device().ProcessCmd(model.DatagramType{
		Header:  model.HeaderType{AddressSource: client.Address(), AddressDestination: server.Address(), CmdClassifier: &classifier},
		Payload: model.PayloadType{Cmd: []model.CmdType{command}},
	}, client.Device())
}

func featurePeer(server spineapi.FeatureLocalInterface, kind model.FeatureTypeType) (*readingPeer, spineapi.FeatureRemoteInterface) {
	peer := &readingPeer{}
	remote := spine.NewDeviceRemote(server.Device(), "synthetic-peer", peer)
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, entity, kind, model.RoleTypeClient)
	entity.AddFeature(client)
	remote.AddEntity(entity)
	return peer, client
}

type readingPeer struct {
	spineapi.SenderInterface
	reply     model.CmdType
	rejection *model.ErrorType
}

func (p *readingPeer) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	p.reply = data
	return nil
}

func (p *readingPeer) ResultError(_ *model.HeaderType, _ *model.FeatureAddressType, err *model.ErrorType) error {
	p.rejection = err
	return nil
}

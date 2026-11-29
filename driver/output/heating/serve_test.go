package heating

import (
	"reflect"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestHeatingPeerMeasurementsPreserveEntityScopeAndUnknowns(t *testing.T) {
	node := preparedNode(t)
	for _, tc := range []struct {
		address, element, scope, commodity, coefficient string
		exponent                                        int32
		celsius                                         int64
	}{
		{"a", "thermal.measurement.circuit_flow_temperature", "flowTemperature", "", "31315", -2, 40},
		{"b", "thermal.measurement.air_temperature", "roomAirTemperature", "air", "29115", -2, 18},
		{"c", "thermal.room.measurement_air_temperature", "roomAirTemperature", "air", "29315", -2, 20},
		{"d", "thermal.room.measurement_air_temperature", "roomAirTemperature", "air", "29615", -2, 23},
		{"e", "thermal.measurement.dhw_temperature", "dhwTemperature", "domesticHotWater", "32315", -2, 50},
		{"f", "thermal.measurement.outdoor_air_temperature", "outsideAirTemperature", "air", "26815", -2, -5},
	} {
		facts := []fact{{Element: tc.element, Value: temperature(tc.coefficient, tc.exponent), Assertion: semreg.AssertionObserved}}
		if tc.address == "c" || tc.address == "d" {
			facts = append(facts, fact{Element: "thermal.measurement.air_temperature", Value: temperature("3", 2)})
		}
		serveHeating(t, node, tc.address, facts, route{})
		peer := featurePeer(t, node, tc.address, model.FeatureTypeTypeMeasurement)
		peer.read(t, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}})
		desc := peer.reply.MeasurementDescriptionListData.MeasurementDescriptionData
		want := model.MeasurementDescriptionDataType{MeasurementId: ptr(model.MeasurementIdType(1)),
			MeasurementType: ptr(model.MeasurementTypeTypeTemperature), ScopeType: ptr(model.ScopeTypeType(tc.scope)),
			Unit: ptr(model.UnitOfMeasurementType("degC"))}
		if tc.commodity != "" {
			want.CommodityType = ptr(model.CommodityTypeType(tc.commodity))
		}
		if !reflect.DeepEqual(desc, []model.MeasurementDescriptionDataType{want}) {
			t.Fatalf("%s measurement description %+v, want %+v", tc.address, desc, want)
		}
		readValue := func() model.MeasurementDataType {
			peer.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
			data := peer.reply.MeasurementListData.MeasurementData
			if len(data) != 1 {
				t.Fatalf("%s measurement rows %+v", tc.address, data)
			}
			return data[0]
		}
		first := readValue()
		if first.Value == nil || first.Value.GetValue() != float64(tc.celsius) ||
			first.ValueSource == nil || *first.ValueSource != "measuredValue" {
			t.Fatalf("%s measurement %+v, want %d °C", tc.address, first, tc.celsius)
		}
		serveHeating(t, node, tc.address, nil, route{})
		if got := readValue(); !reflect.DeepEqual(got, first) {
			t.Fatalf("%s omitted sample replaced the last sample", tc.address)
		}
		losses := serveHeating(t, node, tc.address, []fact{{Element: tc.element}}, route{})
		got := readValue()
		if got.Value != nil || got.ValueState == nil || *got.ValueState != "error" || !slices.Contains(losses, tc.element) {
			t.Fatalf("%s unknown sample %+v, losses %v", tc.address, got, losses)
		}
	}
}

func TestHeatingDiscoveryUsesRoomAndSensorActors(t *testing.T) {
	node := preparedNode(t)
	for _, tc := range []struct {
		address string
		actor   model.UseCaseActorType
		names   []model.UseCaseNameType
	}{
		{"c", "HVACRoom", []model.UseCaseNameType{"monitoringOfRoomTemperature", "monitoringOfRoomHeatingSystemFunction",
			"monitoringOfRoomCoolingSystemFunction", "configurationOfRoomHeatingTemperature", "configurationOfRoomCoolingTemperature",
			"configurationOfRoomHeatingSystemFunction", "configurationOfRoomCoolingSystemFunction"}},
		{"d", "HVACRoom", []model.UseCaseNameType{"monitoringOfRoomTemperature", "monitoringOfRoomHeatingSystemFunction",
			"monitoringOfRoomCoolingSystemFunction", "configurationOfRoomHeatingTemperature", "configurationOfRoomCoolingTemperature",
			"configurationOfRoomHeatingSystemFunction", "configurationOfRoomCoolingSystemFunction"}},
		{"e", "DHWCircuit", []model.UseCaseNameType{"monitoringOfDhwTemperature", "monitoringOfDhwSystemFunction",
			"configurationOfDhwTemperature", "configurationOfDhwSystemFunction"}},
		{"f", "OutdoorTemperatureSensor", []model.UseCaseNameType{"monitoringOfOutdoorTemperature"}},
	} {
		serveHeating(t, node, tc.address, nil, route{})
		entity := outputEntity(node, tc.address)
		peer := remotePeer(entity.Device().NodeManagement(), model.EntityTypeTypeCEM)
		peer.read(t, model.CmdType{NodeManagementUseCaseData: &model.NodeManagementUseCaseDataType{}})
		got := map[model.UseCaseNameType][]model.UseCaseScenarioSupportType{}
		for _, item := range peer.reply.NodeManagementUseCaseData.UseCaseInformation {
			if item.Actor == nil || *item.Actor != tc.actor || item.Address == nil || !slices.Equal(item.Address.Entity, entity.Address().Entity) {
				continue
			}
			for _, support := range item.UseCaseSupport {
				if support.UseCaseName != nil && support.UseCaseVersion != nil && *support.UseCaseVersion == "1.0.0" &&
					support.UseCaseAvailable != nil && *support.UseCaseAvailable {
					got[*support.UseCaseName] = support.ScenarioSupport
				}
			}
		}
		if len(got) != len(tc.names) {
			t.Fatalf("%s use cases %v", tc.address, got)
		}
		for _, want := range tc.names {
			if !slices.Equal(got[want], []model.UseCaseScenarioSupportType{1}) {
				t.Fatalf("%s %s scenarios %v", tc.address, want, got[want])
			}
		}
	}
	if !node.NestedUnder("c", "a") || !node.NestedUnder("d", "b") || !node.NestedUnder("b", "a") {
		t.Fatal("native room chains changed")
	}
	for _, address := range []string{"a", "b"} {
		if node.HasUseCaseSupport(address, "HVACRoom", "monitoringOfRoomTemperature") {
			t.Fatalf("room monitoring leaked to %s", address)
		}
	}
	losses := serveHeating(t, node, "g", nil, route{})
	if !slices.Contains(losses, "heating consumption-limit operation unknown") ||
		node.HasUseCaseSupport("g", "ControllableSystem", "limitationOfPowerConsumption") {
		t.Fatalf("heat pump without a limit operation advertised control, losses %v", losses)
	}
}

func TestHeatingPeerReadsThermalModes(t *testing.T) {
	for _, tc := range []struct {
		name, address, element, token string
		modeID                        model.HvacOperationModeIdType
	}{
		{"room_heating", "c", "thermal.room.mode_zone", "on", 2},
		{"room_cooling", "d", "thermal.room.mode_zone_cooling", "eco", 8},
		{"dhw", "e", "thermal.mode.dhw", "on", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := preparedNode(t)
			serveHeating(t, node, tc.address, []fact{{Element: tc.element, Value: symbol(tc.element, tc.token)}}, route{})
			peer := featurePeer(t, node, tc.address, model.FeatureTypeTypeHvac)
			peer.read(t, model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}})
			data := peer.reply.HvacSystemFunctionListData.HvacSystemFunctionData
			if len(data) != 1 || data[0].CurrentOperationModeId == nil || *data[0].CurrentOperationModeId != tc.modeID {
				t.Errorf("peer mode %+v, want ID %d", data, tc.modeID)
			}
			if tc.address == "e" {
				peer.read(t, model.CmdType{HvacSystemFunctionOperationModeRelationListData: &model.HvacSystemFunctionOperationModeRelationListDataType{}})
				relations := peer.reply.HvacSystemFunctionOperationModeRelationListData.HvacSystemFunctionOperationModeRelationData
				if len(relations) != 1 || !slices.Equal(relations[0].OperationModeId, []model.HvacOperationModeIdType{tc.modeID}) {
					t.Errorf("DHW supported modes %+v, want ID %d from the current mode", relations, tc.modeID)
				}
			}
		})
	}
}

func TestUnmappedHotWaterModesRemainUnknown(t *testing.T) {
	node := preparedNode(t)
	const element = "thermal.mode.dhw"
	initial := symbol(element, "on")
	supported := fact{Element: "thermal.mode.dhw_supported", Value: semreg.Value{Kind: semreg.ValueSymbols,
		Symbols: []semreg.Symbol{*symbol("thermal.mode.dhw_supported", "manual").Symbol, *symbol("thermal.mode.dhw_supported", "on").Symbol}}}
	serveHeating(t, node, "e", []fact{{Element: element, Value: initial}, supported}, route{})
	peer := featurePeer(t, node, "e", model.FeatureTypeTypeHvac)
	cmd := model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}}
	peer.read(t, cmd)
	data := peer.reply.HvacSystemFunctionListData.HvacSystemFunctionData
	if len(data) != 1 || data[0].CurrentOperationModeId == nil || *data[0].CurrentOperationModeId != 2 {
		t.Fatalf("DHW on mode %+v", data)
	}

	for _, token := range []string{"manual", "timed", "vacation"} {
		losses := serveHeating(t, node, "e", []fact{{Element: element, Value: symbol(element, token)}}, route{})
		peer.read(t, cmd)
		data = peer.reply.HvacSystemFunctionListData.HvacSystemFunctionData
		if len(data) != 1 || data[0].CurrentOperationModeId != nil || !slices.Contains(losses, element+"."+token) {
			t.Fatalf("DHW %s unexpectedly had a SPINE mode %+v, losses %v", token, data, losses)
		}
	}
}

func featurePeer(t *testing.T, node *eebusfacade.OutputNode, address string, kind model.FeatureTypeType) *offlinePeer {
	t.Helper()
	feature := serverFeature(outputEntity(node, address), kind)
	if feature == nil {
		t.Fatalf("%s has no %s feature", address, kind)
	}
	return remotePeer(feature, model.EntityTypeTypeHvacController)
}

func serveHeating(t *testing.T, node *eebusfacade.OutputNode, address string, facts []fact, owner route) []string {
	t.Helper()
	losses, err := Serve(node, address, facts, owner)
	if err != nil {
		t.Fatal(err)
	}
	return losses
}

func symbol(element, token string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
		Namespace: semreg.DefinitionID(element), Token: token, Known: true,
	}}
}

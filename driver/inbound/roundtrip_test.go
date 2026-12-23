package inbound

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/grid"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/inverter"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type forwarded = struct {
	Element     string
	Phase       string
	Value       semreg.Value
	Assertion   semreg.AssertionKind
	PassiveSign bool
}

func forward(view FactView, phase string) forwarded {
	return forwarded{Element: view.FactID, Phase: phase, Assertion: semreg.AssertionObserved, Value: semreg.Value{
		Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: view.Coefficient, Exponent10: view.Exponent}, Unit: semreg.DefinitionID(view.Unit),
		},
	}}
}

func wireValues(t *testing.T, kind, resource string, facts []forwarded) map[model.ScopeTypeType]float64 {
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
	if err := node.AddEntity(kind, "a", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.RemoveEntity("a") })
	if resource == "" {
		_, err = inverter.Serve(node, "a", facts)
	} else {
		_, err = grid.Serve(node, "a", resource, facts)
	}
	if err != nil {
		t.Fatal(err)
	}
	feature := service.LocalDevice().Entity([]model.AddressEntityType{2}).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	descriptions, err := spine.LocalFeatureDataCopyOfType[*model.MeasurementDescriptionListDataType](feature, model.FunctionTypeMeasurementDescriptionListData)
	if err != nil {
		t.Fatal(err)
	}
	list, err := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](feature, model.FunctionTypeMeasurementListData)
	if err != nil {
		t.Fatal(err)
	}
	values := map[model.ScopeTypeType]float64{}
	for _, row := range list.MeasurementData {
		index := slices.IndexFunc(descriptions.MeasurementDescriptionData, func(description model.MeasurementDescriptionDataType) bool {
			return *description.MeasurementId == *row.MeasurementId
		})
		if row.Value != nil {
			values[*descriptions.MeasurementDescriptionData[index].ScopeType] = row.Value.GetValue()
		}
	}
	return values
}

func TestPartnerValuesLeaveInTheDirectionOfTheSecondUseCase(t *testing.T) {
	type input struct{ field, text, unit, fact, kind, phase string }
	cases := []struct {
		name, entity, output, resource string
		inputs                         []input
		want                           map[model.ScopeTypeType]float64
	}{
		{"MPC inverter producing", "Inverter", "Inverter", "", []input{
			{"powerPerPhase", "-700", "W", "pv.ac.active_power", "resource.phase", "b"},
			{"currentPerPhase", "3", "A", "pv.ac.current", "resource.phase", "b"},
		}, map[model.ScopeTypeType]float64{"acPower": -700, "acCurrent": -3}},
		{"MPC inverter consuming", "Inverter", "Inverter", "", []input{
			{"powerPerPhase", "700", "W", "pv.ac.active_power", "resource.phase", "a"},
			{"currentPerPhase", "3", "A", "pv.ac.current", "resource.phase", "a"},
		}, map[model.ScopeTypeType]float64{"acPower": 700, "acCurrent": 3}},
		{"MGCP feed-in", "GridConnectionPointOfPremises", "GridConnectionPointOfPremises", "resource.grid_connection", []input{
			{"power", "-700", "W", "infrastructure.power.pcc", "resource.grid_connection", ""},
			{"energyFeedIn", "3", "Wh", "infrastructure.energy.export", "resource.meter", ""},
		}, map[model.ScopeTypeType]float64{"acPowerTotal": -700, "gridFeedIn": -3}},
		{"MPC monitored unit returning power", "HeatPumpAppliance", "SubMeterElectricity", "resource.meter", []input{
			{"powerPerPhase", "-700", "W", "infrastructure.ac.active_power", "resource.phase", "c"},
			{"currentPerPhase", "3", "A", "infrastructure.ac.current", "resource.phase", "c"},
		}, map[model.ScopeTypeType]float64{"acPower": -700, "acCurrent": -3}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := Remote{Device: "device.roundtrip", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
				Entities: []Entity{{Type: tc.entity, Address: []uint64{1}}}}
			for _, in := range tc.inputs {
				remote.Entities[0].Readings = append(remote.Entities[0].Readings, measure(in.field, in.text, in.unit, in.phase))
			}
			result, _ := publish(t, electricalScope("instance.roundtrip"), remote)
			var facts []forwarded
			for _, in := range tc.inputs {
				facts = append(facts, forward(requireFact(t, result, in.kind, in.fact, in.text), in.phase))
			}
			got := wireValues(t, tc.output, tc.resource, facts)
			for scope, want := range tc.want {
				if value, ok := got[scope]; !ok || value != want {
					t.Fatalf("%s = %v (%t), want %v; all %v", scope, value, ok, want, got)
				}
			}
		})
	}
}

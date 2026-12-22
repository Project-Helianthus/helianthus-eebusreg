package ev

import (
	"testing"

	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestHeldMeasurementSlotIsPublishedWithoutItsValue(t *testing.T) {
	const element = "evse.vehicle.state_of_charge"
	for _, test := range []struct {
		name  string
		facts []fact
		slot  bool
	}{
		{"held and cleared", []fact{{Element: element}}, true},
		{"held and omitted", nil, true},
		{"held value that was never publishable", []fact{{Element: element}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			node, entity := preparedVehicle(t)
			held := quantity(element, "", "5", -1, "unit.ratio")
			if !test.slot {
				held = quantity(element, "", "5", -1, "unit.watt")
			}
			held.Assertion = slotHeld
			if _, err := Serve(node, "b", "a", append(test.facts, held)); err != nil {
				t.Fatal(err)
			}
			feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
			values := localData[*model.MeasurementListDataType](feature, model.FunctionTypeMeasurementListData)
			if !test.slot {
				if values != nil && len(values.MeasurementData) != 0 {
					t.Fatalf("unpublishable value created a slot: %+v", values.MeasurementData)
				}
				return
			}
			if values == nil || len(values.MeasurementData) != 1 || values.MeasurementData[0].Value != nil {
				t.Fatalf("held slot %+v, want one without a value", values)
			}
			assertSupport(t, entity, model.UseCaseNameTypeEVStateOfCharge, "1.0.0", []model.UseCaseScenarioSupportType{1})
		})
	}
}

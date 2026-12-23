package ev

import (
	"slices"
	"testing"

	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestVehicleCurrentTakesTheSignOfItsPhasePower(t *testing.T) {
	for _, discharging := range []string{"a", "b", "c"} {
		node, entity := preparedVehicle(t)
		var facts []fact
		for _, phase := range []string{"a", "b", "c"} {
			power := "7"
			if phase == discharging {
				power = "-7"
			}
			facts = append(facts, quantity("evse.ac.current", phase, "5", 0, "unit.ampere"),
				quantity("evse.ac.active_power", phase, power, 0, "unit.watt"))
		}
		if _, err := Serve(node, "b", "a", facts); err != nil {
			t.Fatal(err)
		}
		data := readFeature(t, entity, model.FeatureTypeTypeMeasurement, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
		var got []float64
		for _, entry := range data.MeasurementData {
			got = append(got, number(entry.Value))
		}
		want := []float64{5, 5, 5, 7, 7, 7}
		index := int(discharging[0] - 'a')
		want[index], want[index+3] = -5, -7
		if !slices.Equal(got, want) {
			t.Fatalf("discharging %s: %v, want %v", discharging, got, want)
		}
	}
}

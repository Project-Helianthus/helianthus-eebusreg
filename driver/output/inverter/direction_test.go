package inverter

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func servedValue(t *testing.T, facts []fact, element, phase string) *float64 {
	t.Helper()
	node, entity := preparedInverter(t, "PV")
	if _, err := Serve(node, "b", facts); err != nil {
		t.Fatal(err)
	}
	row := slices.IndexFunc(measurements, func(row measurementRow) bool { return row.element == element })
	column := slices.IndexFunc(phases, func(candidate phaseRow) bool { return candidate.key == phase })
	id := model.MeasurementIdType(row*len(phases) + column + 1)
	list := peerMeasurementRead(t, serverFeature(entity, model.FeatureTypeTypeMeasurement))
	for _, data := range list.MeasurementData {
		if *data.MeasurementId == id {
			if data.Value == nil {
				return nil
			}
			value := data.Value.GetValue()
			return &value
		}
	}
	t.Fatalf("no row for %s %q", element, phase)
	return nil
}

func TestInverterValuesAreSentConsumptionPositive(t *testing.T) {
	for _, tc := range []struct {
		element string
		phases  []string
		unit    semreg.DefinitionID
		factor  float64
	}{
		{"pv.ac.aggregate_active_power", []string{""}, "unit.watt", -1},
		{"pv.ac.active_power", []string{"a", "b", "c"}, "unit.watt", -1},
		{"pv.ac.aggregate_reactive_power", []string{""}, "unit.volt_ampere_reactive", -1},
		{"pv.ac.reactive_power", []string{"a", "b", "c"}, "unit.volt_ampere_reactive", -1},
		{"pv.ac.power_factor", []string{""}, "unit.ratio", -1},
		{"pv.ac.phase_power_factor", []string{"a", "b", "c"}, "unit.ratio", -1},
		{"pv.ac.aggregate_apparent_power", []string{""}, "unit.volt_ampere", 1},
		{"pv.ac.apparent_power", []string{"a", "b", "c"}, "unit.volt_ampere", 1},
	} {
		for _, phase := range tc.phases {
			for coefficient, native := range map[string]float64{"7": 7, "-7": -7, "0": 0} {
				got := servedValue(t, []fact{quantityFact(tc.element, phase, coefficient, 0, tc.unit)}, tc.element, phase)
				if got == nil || *got != native*tc.factor {
					t.Fatalf("%s %q %s: %v", tc.element, phase, coefficient, got)
				}
			}
		}
	}
}

func TestInverterEnergyIsSentAsProductionOrConsumption(t *testing.T) {
	for _, tc := range []struct {
		element, coefficient string
		exponent             int32
		want                 float64
		unknown              bool
	}{
		{"pv.energy.generated", "36", 2, -1, false},
		{"pv.energy.generated", "0", 0, 0, false},
		{"pv.energy.generated", "-36", 2, 0, true},
		{"pv.energy.consumed", "36", 2, 1, false},
	} {
		got := servedValue(t, []fact{quantityFact(tc.element, "", tc.coefficient, tc.exponent, "unit.joule")}, tc.element, "")
		if (got == nil) != tc.unknown || (got != nil && *got != tc.want) {
			t.Fatalf("%s %s: %v", tc.element, tc.coefficient, got)
		}
	}
}

func TestInverterCurrentTakesTheSignOfItsOwnActivePower(t *testing.T) {
	for _, subject := range []struct {
		current, power, phase, other string
	}{
		{"pv.ac.aggregate_current", "pv.ac.aggregate_active_power", "", "a"},
		{"pv.ac.current", "pv.ac.active_power", "a", "b"},
		{"pv.ac.current", "pv.ac.active_power", "b", "c"},
		{"pv.ac.current", "pv.ac.active_power", "c", "a"},
	} {
		for _, tc := range []struct {
			current, power string
			want           float64
		}{
			{"5", "7", -5},
			{"5", "-7", 5},
			{"5", "0", 5},
			{"-5", "7", -5},
			{"5", "", 5},
		} {
			otherPower := "pv.ac.active_power"
			facts := []fact{
				quantityFact(subject.current, subject.phase, tc.current, 0, "unit.ampere"),
				quantityFact(otherPower, subject.other, "9", 0, "unit.watt"),
			}
			if tc.power != "" {
				facts = append(facts, quantityFact(subject.power, subject.phase, tc.power, 0, "unit.watt"))
			}
			got := servedValue(t, facts, subject.current, subject.phase)
			if got == nil || *got != tc.want {
				t.Fatalf("%s %q current %s power %q: %v", subject.current, subject.phase, tc.current, tc.power, got)
			}
		}
	}
}

package string

import "testing"

func TestStringMeasurementMapping(t *testing.T) {
	for _, tc := range []struct {
		element, scope string
	}{
		{"pv.string.power", "dcPower"},
		{"pv.string.current", "dcCurrent"},
		{"pv.string.voltage", "dcVoltage"},
		{"pv.dc.energy", "dcEnergy"},
		{"pv.string.insulation_resistance", "insulationResistance"},
		{"pv.string.temperature", "componentTemperature"},
	} {
		found := false
		for _, row := range measurements {
			if row.element == tc.element && string(row.scope) == tc.scope {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing %s → %s", tc.element, tc.scope)
		}
	}
}

package battery

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestFamilyConversion(t *testing.T) {
	for _, tc := range []struct {
		element, coefficient string
		exponent             int32
		unit                 string
		want                 float64
	}{
		{"storage.energy.charged", "36", 5, "unit.joule", 1000},
		{"storage.temperature.pack", "29315", -2, "unit.kelvin", 20},
		{"storage.state.soc", "5", -1, "unit.ratio", 50},
		{"storage.pack.power", "-41", 0, "unit.watt", -41},
	} {
		t.Run(tc.element, func(t *testing.T) {
			for _, row := range measurements {
				if row.element != tc.element {
					continue
				}
				value := quantity(tc.coefficient, tc.exponent, tc.unit)
				number := convert(value, row.unit, row.conversion)
				if number == nil || number.GetValue() != tc.want {
					t.Fatalf("conversion got %v, want %v", number, tc.want)
				}
				if convert(value, "unit.second", row.conversion) != nil || convert(semreg.Value{}, row.unit, row.conversion) != nil {
					t.Fatal("invalid or unknown quantity became a number")
				}
				return
			}
			t.Fatal("missing measurement row")
		})
	}
}

func quantity(coefficient string, exponent int32, unit string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent},
		Unit:   semreg.DefinitionID(unit),
	}}
}

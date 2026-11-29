package inverter

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestFamilyConversion(t *testing.T) {
	cases := []struct {
		name, coefficient, unit, wireUnit string
		exponent                          int32
		want                              float64
	}{
		{"energy", "36", "unit.joule", "Wh", 5, 1000},
		{"temperature", "29315", "unit.kelvin", "degC", -2, 20},
		{"percentage", "5", "unit.ratio", "pct", -1, 50},
		{"power factor", "5", "unit.ratio", "1", -1, 0.5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := semreg.Decimal{Coefficient: tc.coefficient, Exponent10: tc.exponent}
			got := scaledNumber(input, tc.unit, tc.wireUnit)
			if got == nil || got.GetValue() != tc.want {
				t.Fatalf("converted %v, want %v", got, tc.want)
			}
		})
	}
}

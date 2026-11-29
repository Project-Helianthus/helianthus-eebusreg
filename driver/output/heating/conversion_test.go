package heating

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestFamilyConversion(t *testing.T) {
	for _, tc := range []struct {
		name, coefficient string
		exponent          int32
		number, scale     int64
	}{
		{"room", "29315", -2, 2, 1},
		{"below_freezing", "258125", -3, -15025, -3},
		{"freezing", "27315", -2, 0, 0},
		{"fractional_dhw", "323155", -3, 50005, -3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := temperature(tc.coefficient, tc.exponent)
			got := inCelsius(input)
			if got == nil || got.Number == nil || got.Scale == nil || int64(*got.Number) != tc.number || int64(*got.Scale) != tc.scale {
				t.Fatalf("Celsius value = %v, want %de%d", got, tc.number, tc.scale)
			}
			back := inKelvin(got)
			if back.Quantity == nil || *back.Quantity != *input.Quantity {
				t.Fatalf("kelvin round trip = %v, want %+v", back, input.Quantity)
			}
		})
	}
	wrongUnit := temperature("29315", -2)
	wrongUnit.Quantity.Unit = "unit.watt"
	if inCelsius(wrongUnit) != nil || inCelsius(semreg.Value{}) != nil {
		t.Fatal("wrong-unit and unknown values must remain unknown")
	}
}

func temperature(coefficient string, exponent int32) semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Unit: "unit.kelvin", Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent},
	}}
}

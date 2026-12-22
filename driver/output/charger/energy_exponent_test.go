package charger

import (
	"math"
	"runtime"
	"strings"
	"testing"
)

func TestChargerOutputUnsupportedEnergyExponent(t *testing.T) {
	// The inputs are coefficient, exponent and direction. An exponent whose value
	// cannot be a scaled watt-hour number is not served, stays the named loss and
	// does not build the power of ten.
	for _, element := range []string{elementLifetime, elementExported} {
		produced := element == elementExported
		for _, exponent := range []int32{math.MinInt32, -(1 << 20), 1 << 20, math.MaxInt32} {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			number, scale, ok := jouleToWattHour("1", exponent, produced)
			result := Result{Facts: []quantityFact{{
				Element: element, Kind: kindQuantity, Unit: unitJoule, Coefficient: "1", Exponent: exponent,
			}}}
			loss := energyLosses(result)
			runtime.ReadMemStats(&after)
			if ok {
				t.Fatalf("%s exponent %d served %d scale %d", element, exponent, number, scale)
			}
			if len(loss) != 1 || loss[0] != element {
				t.Fatalf("%s exponent %d loss %v", element, exponent, loss)
			}
			if spent := after.TotalAlloc - before.TotalAlloc; spent > 64<<10 {
				t.Fatalf("%s exponent %d allocated %d bytes", element, exponent, spent)
			}
		}
	}
	negative := Result{Facts: []quantityFact{{
		Element: elementExported, Kind: kindQuantity, Unit: unitJoule, Coefficient: "-1", Exponent: math.MaxInt32,
	}}}
	if loss := energyLosses(negative); len(loss) != 0 {
		t.Fatalf("negative exported counter loss %v", loss)
	}
}

func TestChargerOutputEnergyExponentEdges(t *testing.T) {
	// The bound follows the value, so a long coefficient, a zero and the ends of
	// the scaled number range are served as before.
	cases := []struct {
		coefficient string
		exponent    int32
		number      int64
		scale       int8
	}{
		{"36", -125, 1, -127},
		{"36", 129, 1000000000000000000, 109},
		{"1", 149, 2777777777777777778, 127},
		{"36" + strings.Repeat("0", 400), -400, 1, -2},
		{"36", 2, 1, 0},
		{"0", math.MaxInt32, 0, 0},
		{"0", math.MinInt32, 0, 0},
	}
	for _, test := range cases {
		number, scale, ok := jouleToWattHour(test.coefficient, test.exponent, false)
		if !ok || number != test.number || scale != test.scale {
			t.Fatalf("exponent %d length %d = %d scale %d ok %v", test.exponent, len(test.coefficient), number, scale, ok)
		}
	}
}

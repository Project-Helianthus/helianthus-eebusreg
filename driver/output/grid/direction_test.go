package grid

import (
	"testing"

	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func served(t *testing.T, resource string, facts []fact) map[string]reading {
	t.Helper()
	node, grid, meter := preparedGrid(t)
	address, entity := "a", grid
	if resource == "resource.meter" {
		address, entity = "b", meter
	}
	if _, err := Serve(node, address, resource, facts); err != nil {
		t.Fatal(err)
	}
	result := map[string]reading{}
	for _, row := range peerReadings(t, entity) {
		result[row.scope+"/"+row.phase] = row
	}
	return result
}

func TestGridValuesAreSentWithTheSignOfTheUseCase(t *testing.T) {
	for _, tc := range []struct {
		coefficient   string
		exponent      int32
		power, export float64
		exportUnknown bool
	}{
		{"36", 2, 3600, -1, false},
		{"-36", 2, -3600, 0, true},
		{"0", 0, 0, 0, false},
	} {
		grid := served(t, "resource.grid_connection", []fact{
			sample("infrastructure.power.pcc", "", tc.coefficient, tc.exponent, "unit.watt"),
			sample("infrastructure.energy.export", "", tc.coefficient, tc.exponent, "unit.joule"),
			sample("infrastructure.energy.import", "", "36", 2, "unit.joule"),
		})
		if got := grid["acPowerTotal/"]; got.value != tc.power || got.unknown {
			t.Fatalf("pcc %s: %+v", tc.coefficient, got)
		}
		if got := grid["gridFeedIn/"]; got.value != tc.export || got.unknown != tc.exportUnknown {
			t.Fatalf("export %s: %+v", tc.coefficient, got)
		}
		if got := grid["gridConsumption/"]; got.value != 1 {
			t.Fatalf("import: %+v", got)
		}
		meter := served(t, "resource.meter", []fact{
			sample("infrastructure.mpc.ac_power", "", tc.coefficient, tc.exponent, "unit.watt"),
			sample("infrastructure.ac.active_power", "c", tc.coefficient, tc.exponent, "unit.watt"),
			sample("infrastructure.energy.export", "", tc.coefficient, tc.exponent, "unit.joule"),
		})
		if meter["acPowerTotal/"].value != tc.power || meter["acPower/c"].value != tc.power {
			t.Fatalf("meter power %s: %+v", tc.coefficient, meter)
		}
		if got := meter["acEnergyProduced/"]; got.value != tc.export || got.unknown != tc.exportUnknown {
			t.Fatalf("meter export %s: %+v", tc.coefficient, got)
		}
	}
}

func TestPhaseCurrentTakesTheSignOfItsOwnActivePower(t *testing.T) {
	for _, resource := range []string{"resource.grid_connection", "resource.meter"} {
		for _, phase := range []string{"a", "b", "c"} {
			for _, tc := range []struct {
				name, current, power string
				want                 float64
				unknown              bool
			}{
				{"flowing out", "5", "-7", -5, false},
				{"flowing in", "5", "7", 5, false},
				{"no flow", "5", "0", 5, false},
				{"signed current", "-5", "-7", -5, false},
				{"no power", "5", "", 0, true},
				{"signed current without power", "-5", "", 0, true},
				{"no current and no power", "0", "", 0, false},
			} {
				facts := []fact{
					sample("infrastructure.ac.current", "a", "5", 0, "unit.ampere"),
					sample("infrastructure.ac.current", "b", "5", 0, "unit.ampere"),
					sample("infrastructure.ac.current", "c", "5", 0, "unit.ampere"),
					sample("infrastructure.power.pcc", "", "-9", 0, "unit.watt"),
				}
				facts[int(phase[0]-'a')] = sample("infrastructure.ac.current", phase, tc.current, 0, "unit.ampere")
				for _, other := range []string{"a", "b", "c"} {
					if other != phase {
						facts = append(facts, sample("infrastructure.ac.active_power", other, "9", 0, "unit.watt"))
					}
				}
				if tc.power != "" {
					facts = append(facts, sample("infrastructure.ac.active_power", phase, tc.power, 0, "unit.watt"))
				}
				got := served(t, resource, facts)
				for _, other := range []string{"a", "b", "c"} {
					want, unknown := 5.0, false
					if other == phase {
						want, unknown = tc.want, tc.unknown
					}
					if row := got[string(model.ScopeTypeTypeACCurrent)+"/"+other]; row.value != want || row.unknown != unknown {
						t.Fatalf("%s %s %s current %s: %+v", resource, tc.name, phase, other, row)
					}
				}
			}
		}
	}
}

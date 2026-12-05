package inbound

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestAggregatePVYieldRequiresQualifiedConsumptionDirection(t *testing.T) {
	useCase := model.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData
	in := numeric(useCase, 3, "yieldTotal", "Wh", "-2")
	in.Direction = model.EnergyDirectionTypeConsume
	expectQuantity(t, in, "resource.pv_system", "pv.energy.generated", "unit.joule", "72", 2)
	in.Phase = model.ElectricalConnectionPhaseNameTypeA
	if got := Project(in); len(got.Facts) != 0 || got.Native.Phase != in.Phase {
		t.Fatalf("system yield with a phase = %+v", got)
	}
	in.Phase = ""
	for _, direction := range []model.EnergyDirectionType{"", model.EnergyDirectionTypeProduce} {
		in.Direction = direction
		if got := Project(in); len(got.Facts) != 0 || got.Native.Number.Coefficient != "-2" {
			t.Fatalf("yield with direction %q = %+v", direction, got)
		}
	}
	in.Scenario, in.Name, in.Unit, in.Direction = 2, "power", "W", model.EnergyDirectionTypeConsume
	expectQuantity(t, in, "resource.pv_system", "pv.system.active_power", "unit.watt", "-2", 0)
	expectQuantity(t, numeric(useCase, 1, "nominalPeakPower", "W", "321"), "resource.pv_system", "pv.nameplate.peak_power", "unit.watt", "321", 0)
}

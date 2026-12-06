package inbound

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestAggregateBatteryUsesSystemAndSignedCounters(t *testing.T) {
	useCase := model.UseCaseNameTypeVisualizationOfAggregatedBatteryData
	in := numeric(useCase, 3, "energyDischarged", "Wh", "-3")
	in.Direction = model.EnergyDirectionTypeConsume
	expectQuantity(t, in, "resource.storage_system", "storage.system.energy_discharged", "unit.joule", "108", 2)
	in.Scenario, in.Name, in.Number.Coefficient = 2, "energyCharged", "4"
	expectQuantity(t, in, "resource.storage_system", "storage.system.energy_charged", "unit.joule", "144", 2)
	in.Scenario, in.Name, in.Unit, in.Number.Coefficient = 1, "power", "W", "-7"
	expectQuantity(t, in, "resource.storage_system", "storage.system.ac_power", "unit.watt", "-7", 0)
	soc := numeric(useCase, 4, "stateOfCharge", "%", "59")
	expectQuantity(t, soc, "resource.storage_system", "storage.system.state_of_charge", "unit.ratio", "59", -2)
	soc.Unavailable = true
	if got := Project(soc); len(got.Facts) != 0 || !got.Native.Unavailable || got.Native.Number == nil || *got.Native.Number != *soc.Number {
		t.Fatalf("unavailable aggregate state of charge = %+v", got)
	}
	soc.Unavailable, soc.Number.Coefficient = false, "150"
	if got := Project(soc); len(got.Facts) != 0 || got.Native.Number == nil || *got.Native.Number != *soc.Number {
		t.Fatalf("out-of-range aggregate state of charge = %+v", got)
	}
}

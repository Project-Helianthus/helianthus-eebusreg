package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestMonitoredUnitTypeSelectsPowerSubject(t *testing.T) {
	for _, tc := range []struct {
		entity                 model.EntityTypeType
		resource, total, phase semreg.DefinitionID
		consumed, produced     string
	}{
		{model.EntityTypeTypeHeatPumpAppliance, "resource.load", "infrastructure.load.active_power", "infrastructure.ac.active_power", "137", "-137"},
		{model.EntityTypeTypeInverter, "resource.inverter", "pv.ac.aggregate_active_power", "pv.ac.active_power", "-137", "137"},
		{model.EntityTypeTypeEVSE, "resource.evse", "evse.ac.total_active_power", "evse.ac.active_power", "137", "-137"},
	} {
		t.Run(string(tc.entity), func(t *testing.T) {
			in := numeric(model.UseCaseNameTypeMonitoringOfPowerConsumption, 1, "power", "W", "137")
			in.Entity = tc.entity
			for _, direction := range []model.EnergyDirectionType{"", model.EnergyDirectionTypeConsume, model.EnergyDirectionTypeProduce} {
				want := tc.consumed
				if direction == model.EnergyDirectionTypeProduce {
					want = tc.produced
				}
				in.Direction = direction
				in.Name, in.Phase = "power", ""
				expectQuantity(t, in, tc.resource, tc.total, "unit.watt", want, 0)
				in.Name, in.Phase = "powerPerPhase", "c"
				expectQuantity(t, in, "resource.phase", tc.phase, "unit.watt", want, 0)
			}
		})
	}
}

func TestMonitoredInverterProductionRemainsNative(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfPowerConsumption, 2, "energyProduced", "Wh", "-2")
	in.Entity = model.EntityTypeTypeInverter
	if got := Project(in); len(got.Facts) != 0 || got.Native.Number.Coefficient != "-2" {
		t.Fatalf("individual PV production = %+v", got)
	}
	in.Entity = model.EntityTypeTypeEVSE
	expectQuantity(t, in, "resource.meter", "evse.energy.lifetime_exported", "unit.joule", "72", 2)
	in.Entity = model.EntityTypeTypeHeatPumpAppliance
	expectQuantity(t, in, "resource.load", "infrastructure.load.energy_produced", "unit.joule", "72", 2)
}

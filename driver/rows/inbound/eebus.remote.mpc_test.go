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
	}{
		{model.EntityTypeTypeHeatPumpAppliance, "resource.load", "infrastructure.load.active_power", "infrastructure.ac.active_power"},
		{model.EntityTypeTypeInverter, "resource.inverter", "pv.ac.aggregate_active_power", "pv.ac.active_power"},
		{model.EntityTypeTypeEVSE, "resource.evse", "evse.ac.total_active_power", "evse.ac.active_power"},
	} {
		t.Run(string(tc.entity), func(t *testing.T) {
			in := numeric(model.UseCaseNameTypeMonitoringOfPowerConsumption, 1, "power", "W", "137")
			in.Entity = tc.entity
			expectQuantity(t, in, tc.resource, tc.total, "unit.watt", "137", 0)
			in.Name, in.Phase = "powerPerPhase", "c"
			expectQuantity(t, in, "resource.phase", tc.phase, "unit.watt", "137", 0)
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

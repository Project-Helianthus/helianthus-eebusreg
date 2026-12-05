package inbound

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestMonitoringOfBatteryProjectsOnlyStateOfCharge(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfBattery, 2, "stateOfCharge", "%", "77")
	expectQuantity(t, in, "resource.battery_pack", "storage.state.soc", "unit.ratio", "77", -2)
	in.Name = "stateOfHealth"
	if got := Project(in); len(got.Facts) != 0 {
		t.Fatalf("battery health = %+v", got)
	}
}

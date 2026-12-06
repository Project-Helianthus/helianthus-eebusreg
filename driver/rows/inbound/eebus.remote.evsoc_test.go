package inbound

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestVehicleBatteryAndRangeUseVehicleSubject(t *testing.T) {
	useCase := model.UseCaseNameTypeEVStateOfCharge
	expectQuantity(t, numeric(useCase, 1, "stateOfCharge", "%", "55"), "resource.vehicle", "evse.vehicle.state_of_charge", "unit.ratio", "55", -2)
	expectQuantity(t, numeric(useCase, 2, "nominalCapacity", "Wh", "123"), "resource.vehicle", "evse.vehicle.battery_capacity", "unit.joule", "4428", 2)
	expectQuantity(t, numeric(useCase, 3, "stateOfHealth", "%", "93"), "resource.vehicle", "evse.vehicle.state_of_health", "unit.ratio", "93", -2)
	expectQuantity(t, numeric(useCase, 4, "travelRange", "m", "987"), "resource.vehicle", "evse.vehicle.travel_range", "unit.metre", "987", 0)
}

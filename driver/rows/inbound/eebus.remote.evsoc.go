package inbound

var evsocRows = []readRow{
	quantityRow(1, "stateOfCharge", "%", "resource.vehicle", "evse.vehicle.state_of_charge", "unit.ratio"),
	quantityRow(2, "nominalCapacity", "Wh", "resource.vehicle", "evse.vehicle.battery_capacity", "unit.joule"),
	quantityRow(3, "stateOfHealth", "%", "resource.vehicle", "evse.vehicle.state_of_health", "unit.ratio"),
	quantityRow(4, "travelRange", "m", "resource.vehicle", "evse.vehicle.travel_range", "unit.metre"),
}

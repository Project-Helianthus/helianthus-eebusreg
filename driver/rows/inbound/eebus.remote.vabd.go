package inbound

var vabdRows = []readRow{
	directional(quantityRow(1, "power", "W", "resource.storage_system", "storage.system.ac_power", "unit.watt"), false),
	directional(quantityRow(2, "energyCharged", "Wh", "resource.storage_system", "storage.system.energy_charged", "unit.joule"), false),
	directional(quantityRow(3, "energyDischarged", "Wh", "resource.storage_system", "storage.system.energy_discharged", "unit.joule"), true),
	quantityRow(4, "stateOfCharge", "%", "resource.storage_system", "storage.system.state_of_charge", "unit.ratio"),
}

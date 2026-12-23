package inbound

var vapdRows = []readRow{
	quantityRow(1, "nominalPeakPower", "W", "resource.pv_system", "pv.nameplate.peak_power", "unit.watt"),
	generatedPower(directional(quantityRow(2, "power", "W", "resource.pv_system", "pv.system.active_power", "unit.watt"), false)),
	directional(quantityRow(3, "yieldTotal", "Wh", "resource.pv_system", "pv.energy.generated", "unit.joule"), true),
}

package inbound

func qualifiedAggregateEnergyRow(entity Entity, reading Reading, generation uint64) (elecRow, bool) {
	if reading.EnergyDirection != "consume" || reading.Generation == 0 || reading.Generation != generation || reading.Feature == "" {
		return elecRow{}, false
	}
	row := elecRow{entity: entity.Type, field: reading.Field, target: "self",
		unit: "unit.joule", native: "Wh", mode: "negative_watt_hour_magnitude"}
	switch {
	case entity.Type == "PVSystem" && entity.Actor == "PVSystem" && reading.Field == "yieldTotal":
		row.fact = "pv.energy.generated"
	case entity.Type == "BatterySystem" && entity.Actor == "BatterySystem" && reading.Field == "energyDischarged":
		row.fact = "storage.system.energy_discharged"
	case entity.Type == "BatterySystem" && entity.Actor == "BatterySystem" && reading.Field == "energyCharged":
		row.fact = "storage.system.energy_charged"
		row.mode, row.nonnegative = "watt_hour", true
	default:
		return elecRow{}, false
	}
	return row, true
}

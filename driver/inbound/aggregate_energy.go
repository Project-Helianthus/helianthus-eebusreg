package inbound

func directionalEnergyRow(entity Entity, field string) (elecRow, bool) {
	row := elecRow{entity: entity.Type, field: field, target: "self",
		unit: "unit.joule", native: "Wh", mode: "negative_watt_hour_magnitude"}
	switch {
	case entity.Type == "PVSystem" && entity.Actor == "PVSystem" && field == "yieldTotal":
		row.fact = "pv.energy.generated"
	case entity.Type == "BatterySystem" && entity.Actor == "BatterySystem" && field == "energyDischarged":
		row.fact = "storage.system.energy_discharged"
	case entity.Type == "BatterySystem" && entity.Actor == "BatterySystem" && field == "energyCharged":
		row.fact = "storage.system.energy_charged"
		row.mode, row.nonnegative = "watt_hour", true
	case electricalEntityType(entity) == "GridConnectionPointOfPremises" && entity.Actor == "GridConnectionPoint" && field == "energyFeedIn":
		row.target, row.fact = "meter", "infrastructure.energy.export"
	default:
		return elecRow{}, false
	}
	return row, true
}

func currentEnergyDirection(reading Reading, generation uint64) bool {
	return reading.EnergyDirection == "consume" && reading.Generation != 0 &&
		reading.Generation == generation && reading.Feature != "" && reading.Unit == "Wh"
}

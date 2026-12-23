package inbound

import "github.com/Project-Helianthus/helianthus-spine-go/model"

var mpcRows = monitoredUnitRows()

func monitoredUnitRows() []readRow {
	var rows []readRow
	rows = append(rows, forEntity(model.EntityTypeTypeInverter,
		generatedPower(quantityRow(1, "power", "W", "resource.inverter", "pv.ac.aggregate_active_power", "unit.watt")),
		generatedPower(quantityRow(1, "powerPerPhase", "W", "resource.phase", "pv.ac.active_power", "unit.watt")),
		quantityRow(2, "energyConsumed", "Wh", "resource.inverter", "pv.energy.consumed", "unit.joule"),
		quantityRow(3, "currentPerPhase", "A", "resource.phase", "pv.ac.current", "unit.ampere"),
		quantityRow(4, "voltagePerPhase", "V", "resource.phase", "pv.ac.voltage", "unit.volt"),
		quantityRow(5, "frequency", "Hz", "resource.inverter", "pv.ac.frequency", "unit.hertz"),
	)...)
	rows = append(rows, forEntity(model.EntityTypeTypeEVSE,
		consumedPower(quantityRow(1, "power", "W", "resource.evse", "evse.ac.total_active_power", "unit.watt")),
		consumedPower(quantityRow(1, "powerPerPhase", "W", "resource.phase", "evse.ac.active_power", "unit.watt")),
		quantityRow(2, "energyConsumed", "Wh", "resource.meter", "evse.energy.lifetime", "unit.joule"),
		productionCounter(2, "energyProduced", "resource.meter", "evse.energy.lifetime_exported"),
		quantityRow(3, "currentPerPhase", "A", "resource.phase", "evse.ac.current", "unit.ampere"),
		quantityRow(4, "voltagePerPhase", "V", "resource.phase", "evse.ac.voltage", "unit.volt"),
		quantityRow(5, "frequency", "Hz", "resource.evse", "evse.ac.frequency", "unit.hertz"),
	)...)
	return append(rows,
		consumedPower(quantityRow(1, "power", "W", "resource.load", "infrastructure.load.active_power", "unit.watt")),
		consumedPower(quantityRow(1, "powerPerPhase", "W", "resource.phase", "infrastructure.ac.active_power", "unit.watt")),
		quantityRow(2, "energyConsumed", "Wh", "resource.load", "infrastructure.load.energy_consumed", "unit.joule"),
		productionCounter(2, "energyProduced", "resource.load", "infrastructure.load.energy_produced"),
		quantityRow(3, "currentPerPhase", "A", "resource.phase", "infrastructure.ac.current", "unit.ampere"),
		quantityRow(4, "voltagePerPhase", "V", "resource.phase", "infrastructure.ac.voltage", "unit.volt"),
		quantityRow(4, "voltagePerPhase", "V", "resource.line_pair", "infrastructure.ac.voltage_line_line", "unit.volt"),
	)
}

func forEntity(entity model.EntityTypeType, rows ...readRow) []readRow {
	for i := range rows {
		rows[i].entity = entity
	}
	return rows
}

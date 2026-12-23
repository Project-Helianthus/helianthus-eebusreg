package inbound

import semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

var mgcpRows = []readRow{
	consumedPower(quantityRow(2, "power", "W", "resource.grid_connection", "infrastructure.power.pcc", "unit.watt")),
	productionCounter(3, "energyFeedIn", "resource.meter", "infrastructure.energy.export"),
	quantityRow(4, "energyConsumed", "Wh", "resource.meter", "infrastructure.energy.import", "unit.joule"),
	quantityRow(5, "currentPerPhase", "A", "resource.phase", "infrastructure.ac.current", "unit.ampere"),
	quantityRow(6, "voltagePerPhase", "V", "resource.phase", "infrastructure.ac.voltage", "unit.volt"),
	quantityRow(6, "voltagePerPhase", "V", "resource.line_pair", "infrastructure.ac.voltage_line_line", "unit.volt"),
	quantityRow(7, "frequency", "Hz", "resource.grid_connection", "infrastructure.ac.frequency", "unit.hertz"),
}

func productionCounter(scenario uint, name string, resource, element semreg.DefinitionID) readRow {
	row := quantityRow(scenario, name, "Wh", resource, element, "unit.joule")
	row.read.ToRegistry.Numeric.Num = -3600
	return row
}

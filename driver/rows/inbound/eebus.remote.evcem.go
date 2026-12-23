package inbound

var evcemRows = []readRow{
	quantityRow(1, "phasesConnected", "", "resource.connector", "evse.ac.connected_phases", "unit.one"),
	quantityRow(1, "currentPerPhase", "A", "resource.phase", "evse.ac.current", "unit.ampere"),
	consumedPower(quantityRow(2, "powerPerPhase", "W", "resource.phase", "evse.ac.active_power", "unit.watt")),
	quantityRow(3, "energyCharged", "Wh", "resource.charging_session", "evse.energy.session", "unit.joule"),
}

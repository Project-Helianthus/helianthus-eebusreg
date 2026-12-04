package inbound

var evccRows = []readRow{
	symbolRow(1, "connected", "resource.connector", "evse.status.connection",
		map[string]string{"true": "connected", "false": "disconnected"}),
	symbolRow(2, "communicationStandard", "resource.charging_session", "evse.session.communication_standard",
		map[string]string{"iec61851": "iec_61851", "iso15118-2ed1": "iso_15118_2"}),
	symbolRow(3, "asymmetricChargingSupported", "resource.charging_session", "evse.session.asymmetric_charging", nil),
	symbolRow(4, "identificationEui48", "resource.vehicle", "evse.vehicle.identifier", nil),
	symbolRow(4, "identificationEui64", "resource.vehicle", "evse.vehicle.identifier", nil),
	quantityRow(6, "minimumChargingPower", "W", "resource.vehicle", "evse.vehicle.minimum_power", "unit.watt"),
	quantityRow(6, "maximumChargingPower", "W", "resource.vehicle", "evse.vehicle.maximum_power", "unit.watt"),
	quantityRow(6, "standbyChargingPower", "W", "resource.vehicle", "evse.vehicle.standby_power", "unit.watt"),
	symbolRow(7, "chargeState", "resource.connector", "evse.status.charging",
		map[string]string{"normalOperation": "charging", "active": "charging", "standby": "idle", "paused": "idle", "finished": "complete"}),
	symbolRow(7, "sleepMode", "resource.vehicle", "evse.vehicle.sleep",
		map[string]string{"true": "sleeping", "false": "awake"}),
}

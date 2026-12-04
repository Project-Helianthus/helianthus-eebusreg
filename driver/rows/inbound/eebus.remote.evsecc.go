package inbound

var evseccRows = []readRow{
	symbolRow(2, "operatingState", "resource.evse", "evse.status.fault",
		map[string]string{"normalOperation": "clear", "failure": "present"}),
	symbolRow(2, "operatingState", "resource.evse", "evse.status.readiness",
		map[string]string{"normalOperation": "ready", "failure": "not_ready"}),
}

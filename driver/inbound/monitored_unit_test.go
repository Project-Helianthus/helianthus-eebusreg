package inbound

import "testing"

func TestHeatingRemotePublishesItsUnfamiliarMonitoredUnit(t *testing.T) {
	phase := measure("currentPerPhase", "4", "A", "a")
	for _, kind := range []string{"Compressor", "Battery"} {
		result, _ := publish(t, heatingScope("instance.monitored"), Remote{
			Device: "device.pump", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
			Entities: []Entity{
				{Type: "DHWCircuit", Address: []uint64{1}, Readings: []Reading{measure("dhw_temperature", "48", "degC", "")}},
				{Type: kind, Actor: "MonitoredUnit", Address: []uint64{2}, Readings: []Reading{phase}},
			},
		})
		requireQuantity(t, requireFact(t, result, "resource.phase", "infrastructure.ac.current", "4"), "4", 0, "unit.ampere")
	}
}

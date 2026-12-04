package inbound

import "testing"

func TestBatteryMonitoredUnitPublishesElectricalReadings(t *testing.T) {
	remote := Remote{
		Device: "device.battery", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
		Entities: []Entity{{
			Type: "Battery", Actor: "MonitoredUnit", Address: []uint64{3},
			Readings: []Reading{
				measure("currentPerPhase", "10", "A", "a"),
				measure("voltagePerPhase", "230", "V", "a"),
				measure("powerPerPhase", "2300", "W", "a"),
				measure("power", "2400", "W", ""),
				measure("energyConsumed", "2", "Wh", ""),
			},
		}},
	}
	result, host := publish(t, electricalScope("instance.battery"), remote)
	assertPhaseQuantity(t, result, "3", "a", "infrastructure.ac.current", "10", "1", 1, "unit.ampere")
	assertPhaseQuantity(t, result, "3", "a", "infrastructure.ac.voltage", "230", "23", 1, "unit.volt")
	assertPhaseQuantity(t, result, "3", "a", "infrastructure.ac.active_power", "2300", "23", 2, "unit.watt")
	if power, ok := memberValue(result, "power_total"); !ok || power != "2400" {
		t.Fatalf("power total member = %q, present = %v", power, ok)
	}
	energy := requireFact(t, result, "resource.meter", "infrastructure.energy.import", "2")
	requireQuantity(t, energy, "72", 2, "unit.joule")

	batch := host.batches[0]
	meters := resourcesOf(batch, "resource.meter")
	phases := resourcesOf(batch, "resource.phase")
	if len(meters) != 1 || len(phases) != 1 {
		t.Fatalf("resources: %d meters, %d phases", len(meters), len(phases))
	}
	if parent := phases[0].Anchor.Parent; parent == nil || *parent != meters[0].ResourceID {
		t.Fatalf("phase anchor = %+v, want parent %s", phases[0].Anchor, meters[0].ResourceID)
	}
	if packs := resourcesOf(batch, "resource.battery_pack"); len(packs) != 0 {
		t.Fatalf("generic monitoring published battery packs: %+v", packs)
	}
}

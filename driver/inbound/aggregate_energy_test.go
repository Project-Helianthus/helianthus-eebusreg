package inbound

import "testing"

func TestQualifiedAggregateEnergyKeepsSignedNativeEvidence(t *testing.T) {
	remote := aggregateRemote("50")
	for index := range remote.Entities {
		entity := &remote.Entities[index]
		entity.Actor = entity.Type
		entity.Readings = nil
	}
	sample := func(field, native string) Reading {
		return Reading{
			Field: field, Text: native, Unit: "Wh", Generation: remote.Generation,
			Feature: "measurement/7/4", EnergyDirection: "consume",
		}
	}
	remote.Entities[0].Readings = []Reading{sample("yieldTotal", "-2")}
	remote.Entities[1].Readings = []Reading{sample("energyCharged", "4"), sample("energyDischarged", "-3")}
	result, _ := publish(t, electricalScope("instance.qualified_aggregate"), remote)
	requireQuantity(t, requireFact(t, result, "resource.pv_system", "pv.energy.generated", "-2"), "72", 2, "unit.joule")
	requireQuantity(t, requireFact(t, result, "resource.storage_system", "storage.system.energy_charged", "4"), "144", 2, "unit.joule")
	requireQuantity(t, requireFact(t, result, "resource.storage_system", "storage.system.energy_discharged", "-3"), "108", 2, "unit.joule")
	denyFact(t, result, "pv.vapd.ac_yield_total", "-2")

	remote.Entities[0].Readings[0].Generation--
	remote.Entities[0].Readings = append(remote.Entities[0].Readings, measure("yieldTotal", "5", "Wh", ""))
	remote.Entities[1].Readings[0].EnergyDirection = "produce"
	remote.Entities[1].Readings[1].Text = "3"
	remote.Entities[1].Readings = append(remote.Entities[1].Readings, measure("energyDischarged", "7", "Wh", ""))
	result, _ = publish(t, electricalScope("instance.unqualified_aggregate"), remote)
	denyFact(t, result, "pv.energy.generated", "-2")
	denyFact(t, result, "pv.vapd.ac_yield_total", "5")
	denyFact(t, result, "storage.system.energy_charged", "4")
	denyFact(t, result, "storage.system.energy_discharged", "3")
	denyFact(t, result, "storage.system.energy_discharged", "7")
}

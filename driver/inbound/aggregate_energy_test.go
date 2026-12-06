package inbound

import (
	"os"
	"testing"
)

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
	yield := requireFact(t, result, "resource.pv_system", "pv.energy.generated", "-2")
	requireQuantity(t, yield, "72", 2, "unit.joule")
	charged := requireFact(t, result, "resource.storage_system", "storage.system.energy_charged", "4")
	requireQuantity(t, charged, "144", 2, "unit.joule")
	discharged := requireFact(t, result, "resource.storage_system", "storage.system.energy_discharged", "-3")
	requireQuantity(t, discharged, "108", 2, "unit.joule")
	denyFact(t, result, "pv.vapd.ac_yield_total", "-2")

	if os.Getenv("MANIFEST_CASE") == "vapd" {
		entity := remote.Entities[0]
		logMonitoringInput(t, "qualified_yield", remote, entity, entity.Readings, nil)
		t.Logf("MANIFEST_FIELD field=qualified_yield.pv.energy.generated.subject expected=%s observed=%v", "resource.pv_system", yield.SubjectKind)
		t.Logf("MANIFEST_FIELD field=qualified_yield.pv.energy.generated.coefficient expected=%s observed=%v", "72", yield.Coefficient)
		t.Logf("MANIFEST_FIELD field=qualified_yield.pv.energy.generated.exponent expected=%s observed=%v", "2", yield.Exponent)
		t.Logf("MANIFEST_FIELD field=qualified_yield.pv.energy.generated.unit expected=%s observed=%v", "unit.joule", yield.Unit)
		t.Logf("MANIFEST_FIELD field=qualified_yield.pv.vapd.ac_yield_total.present expected=%s observed=%v", "false", manifestHasFact(result, "pv.vapd.ac_yield_total"))
	}

	if os.Getenv("MANIFEST_CASE") == "vabd" {
		entity := remote.Entities[1]
		logMonitoringInput(t, "qualified_energy", remote, entity, entity.Readings, nil)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_charged.subject expected=%s observed=%v", "resource.storage_system", charged.SubjectKind)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_charged.coefficient expected=%s observed=%v", "144", charged.Coefficient)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_charged.exponent expected=%s observed=%v", "2", charged.Exponent)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_charged.unit expected=%s observed=%v", "unit.joule", charged.Unit)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_discharged.subject expected=%s observed=%v", "resource.storage_system", discharged.SubjectKind)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_discharged.coefficient expected=%s observed=%v", "108", discharged.Coefficient)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_discharged.exponent expected=%s observed=%v", "2", discharged.Exponent)
		t.Logf("MANIFEST_FIELD field=qualified_energy.storage.system.energy_discharged.unit expected=%s observed=%v", "unit.joule", discharged.Unit)
	}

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
	if os.Getenv("MANIFEST_CASE") == "vapd" {
		entity := remote.Entities[0]
		logMonitoringInput(t, "stale_generation", remote, entity, entity.Readings, nil)
		t.Logf("MANIFEST_FIELD field=stale_generation.pv.energy.generated.present expected=%s observed=%v", "false", manifestHasFact(result, "pv.energy.generated"))
	}

	if os.Getenv("MANIFEST_CASE") == "vabd" {
		entity := remote.Entities[1]
		logMonitoringInput(t, "refused_energy", remote, entity, entity.Readings, nil)
		t.Logf("MANIFEST_FIELD field=refused_energy.storage.system.energy_charged.present expected=%s observed=%v", "false", manifestHasFact(result, "storage.system.energy_charged"))
		t.Logf("MANIFEST_FIELD field=refused_energy.storage.system.energy_discharged.present expected=%s observed=%v", "false", manifestHasFact(result, "storage.system.energy_discharged"))
	}

}

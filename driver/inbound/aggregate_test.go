package inbound

import (
	"context"
	"os"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestAggregatePublication(t *testing.T) {
	remote := aggregateRemote("50")
	result, session := publish(t, electricalScope("instance.aggregate"), remote)
	assertNoAccuracy(t, result)
	peak := requireFact(t, result, "resource.pv_system", "pv.nameplate.peak_power", "4000")
	requireQuantity(t, peak, "4", 3, "unit.watt")
	power := requireFact(t, result, "resource.pv_system", "pv.vapd.ac_power_total", "-1500")
	requireQuantity(t, power, "-15", 2, "unit.watt")
	yield := requireFact(t, result, "resource.pv_system", "pv.vapd.ac_yield_total", "5")
	requireQuantity(t, yield, "18", 3, "unit.joule")
	denyFact(t, result, "pv.system.active_power", "-1500")
	denyFact(t, result, "pv.energy.generated", "5")
	battery := requireFact(t, result, "resource.storage_system", "storage.system.ac_power", "-800")
	requireQuantity(t, battery, "-8", 2, "unit.watt")
	charged := requireFact(t, result, "resource.storage_system", "storage.system.energy_charged", "3")
	requireQuantity(t, charged, "108", 2, "unit.joule")
	discharged := requireFact(t, result, "resource.storage_system", "storage.system.energy_discharged", "4")
	requireQuantity(t, discharged, "144", 2, "unit.joule")
	stored := requireFact(t, result, "resource.storage_system", "storage.system.state_of_charge", "50")
	requireQuantity(t, stored, "5", -1, "unit.ratio")
	denyFact(t, result, "storage.state.soc", "50")
	if len(nodeSlots(result, "resource.battery_pack")) != 0 || len(nodeSlots(result, "resource.inverter")) != 0 {
		t.Fatal("aggregate landed on a pack or inverter")
	}
	gaps := gapSet(result)
	for _, gap := range []string{
		"device.plant:sign_reference_uninstantiated:pv.vapd.ac_power_total",
		"device.plant:sign_reference_uninstantiated:pv.vapd.ac_yield_total",
		"device.plant:sign_reference_uninstantiated:storage.system.ac_power",
	} {
		if !gaps[gap] {
			t.Fatalf("missing %s in %+v", gap, result.Gaps)
		}
	}
	seenStorage, seenPV := false, false
	for _, sample := range session.samples {
		switch sample.Candidate.Key.FactID {

		case "storage.system.state_of_charge":
			if os.Getenv("MANIFEST_CASE") == "vabd" {
				t.Logf("MANIFEST_FIELD field=normalized.pack.id expected=%s observed=%v", "helianthus.pack.storage", sample.Candidate.Key.PackID)
				t.Logf("MANIFEST_FIELD field=normalized.pack.version expected=%s observed=%v", "1.1.0", sample.Candidate.Key.PackVersion)
			}
			seenStorage = true
			if sample.Candidate.Key.PackVersion != "1.1.0" || sample.Candidate.Key.PackID != "helianthus.pack.storage" {
				t.Fatalf("storage key = %+v", sample.Candidate.Key)
			}

		case "pv.vapd.ac_yield_total":
			if os.Getenv("MANIFEST_CASE") == "vapd" {
				t.Logf("MANIFEST_FIELD field=normalized.pack.id expected=%s observed=%v", "helianthus.pack.pv", sample.Candidate.Key.PackID)
				t.Logf("MANIFEST_FIELD field=normalized.pack.version expected=%s observed=%v", "1.0.0", sample.Candidate.Key.PackVersion)
			}
			seenPV = true
			if sample.Candidate.Key.PackVersion != "1.0.0" || sample.Candidate.Key.PackID != "helianthus.pack.pv" {
				t.Fatalf("pv key = %+v", sample.Candidate.Key)
			}
		}
	}
	if !seenStorage || !seenPV {
		t.Fatal("aggregate samples were not staged")
	}
	other, _ := publish(t, electricalScope("instance.aggregate"), aggregateRemote("80"))
	ratio := requireFact(t, other, "resource.storage_system", "storage.system.state_of_charge", "80")
	requireQuantity(t, ratio, "8", -1, "unit.ratio")
	if os.Getenv("MANIFEST_CASE") == "vabd" {
		entity := remote.Entities[1]
		logMonitoringInput(t, "normalized", remote, entity, monitoringReadings(entity, "stateOfCharge", "power", "energyCharged", "energyDischarged"), nil)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.ac_power.subject expected=%s observed=%v", "resource.storage_system", battery.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.ac_power.coefficient expected=%s observed=%v", "-8", battery.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.ac_power.exponent expected=%s observed=%v", "2", battery.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.ac_power.unit expected=%s observed=%v", "unit.watt", battery.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_charged.subject expected=%s observed=%v", "resource.storage_system", charged.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_charged.coefficient expected=%s observed=%v", "108", charged.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_charged.exponent expected=%s observed=%v", "2", charged.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_charged.unit expected=%s observed=%v", "unit.joule", charged.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_discharged.subject expected=%s observed=%v", "resource.storage_system", discharged.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_discharged.coefficient expected=%s observed=%v", "144", discharged.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_discharged.exponent expected=%s observed=%v", "2", discharged.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.energy_discharged.unit expected=%s observed=%v", "unit.joule", discharged.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.state_of_charge.subject expected=%s observed=%v", "resource.storage_system", stored.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.state_of_charge.coefficient expected=%s observed=%v", "5", stored.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.state_of_charge.exponent expected=%s observed=%v", "-1", stored.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.storage.system.state_of_charge.unit expected=%s observed=%v", "unit.ratio", stored.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.storage.state.soc.present expected=%s observed=%v", "false", manifestHasFact(result, "storage.state.soc"))
		t.Logf("MANIFEST_FIELD field=normalized.gap.sign_reference_uninstantiated:storage.system.ac_power expected=%s observed=%v", "true", gaps["device.plant:sign_reference_uninstantiated:storage.system.ac_power"])
	}

	if os.Getenv("MANIFEST_CASE") == "vapd" {
		entity := remote.Entities[0]
		logMonitoringInput(t, "normalized", remote, entity, monitoringReadings(entity, "nominalPeakPower", "power", "yieldTotal"), nil)
		t.Logf("MANIFEST_FIELD field=normalized.pv.nameplate.peak_power.subject expected=%s observed=%v", "resource.pv_system", peak.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.pv.nameplate.peak_power.coefficient expected=%s observed=%v", "4", peak.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.pv.nameplate.peak_power.exponent expected=%s observed=%v", "3", peak.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.pv.nameplate.peak_power.unit expected=%s observed=%v", "unit.watt", peak.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_power_total.subject expected=%s observed=%v", "resource.pv_system", power.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_power_total.coefficient expected=%s observed=%v", "-15", power.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_power_total.exponent expected=%s observed=%v", "2", power.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_power_total.unit expected=%s observed=%v", "unit.watt", power.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_yield_total.subject expected=%s observed=%v", "resource.pv_system", yield.SubjectKind)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_yield_total.coefficient expected=%s observed=%v", "18", yield.Coefficient)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_yield_total.exponent expected=%s observed=%v", "3", yield.Exponent)
		t.Logf("MANIFEST_FIELD field=normalized.pv.vapd.ac_yield_total.unit expected=%s observed=%v", "unit.joule", yield.Unit)
		t.Logf("MANIFEST_FIELD field=normalized.pv.system.active_power.present expected=%s observed=%v", "false", manifestHasFact(result, "pv.system.active_power"))
		t.Logf("MANIFEST_FIELD field=normalized.pv.energy.generated.present expected=%s observed=%v", "false", manifestHasFact(result, "pv.energy.generated"))
		t.Logf("MANIFEST_FIELD field=normalized.gap.sign_reference_uninstantiated:pv.vapd.ac_power_total expected=%s observed=%v", "true", gaps["device.plant:sign_reference_uninstantiated:pv.vapd.ac_power_total"])
		t.Logf("MANIFEST_FIELD field=normalized.gap.sign_reference_uninstantiated:pv.vapd.ac_yield_total expected=%s observed=%v", "true", gaps["device.plant:sign_reference_uninstantiated:pv.vapd.ac_yield_total"])
	}

}

func TestAggregateUnavailableKeepsValue(t *testing.T) {
	publisher, err := New(electricalScope("instance.aggregate"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	initial := aggregateRemote("50")
	if _, err := publisher.Apply(context.Background(), session, []Remote{initial}); err != nil {
		t.Fatal(err)
	}
	remote := aggregateRemote("50")
	remote.Ready = false
	result, err := publisher.Apply(context.Background(), session, []Remote{remote})
	if err != nil {
		t.Fatal(err)
	}
	fact := requireFact(t, result, "resource.storage_system", "storage.system.state_of_charge", "50")
	if fact.Coefficient != "5" || fact.Exponent != -1 || fact.Availability != string(semreg.AvailabilityUnavailable) {
		t.Fatalf("unavailable = %+v", fact)
	}
	if os.Getenv("MANIFEST_CASE") == "vabd" {
		entity := initial.Entities[1]
		logMonitoringInput(t, "unavailable_soc", initial, entity, monitoringReadings(entity, "stateOfCharge"), []bool{initial.Ready, remote.Ready})
		t.Logf("MANIFEST_FIELD field=unavailable_soc.storage.system.state_of_charge.subject expected=%s observed=%v", "resource.storage_system", fact.SubjectKind)
		t.Logf("MANIFEST_FIELD field=unavailable_soc.storage.system.state_of_charge.coefficient expected=%s observed=%v", "5", fact.Coefficient)
		t.Logf("MANIFEST_FIELD field=unavailable_soc.storage.system.state_of_charge.exponent expected=%s observed=%v", "-1", fact.Exponent)
		t.Logf("MANIFEST_FIELD field=unavailable_soc.storage.system.state_of_charge.unit expected=%s observed=%v", "unit.ratio", fact.Unit)
		t.Logf("MANIFEST_FIELD field=unavailable_soc.storage.system.state_of_charge.availability expected=%s observed=%v", "unavailable", fact.Availability)
	}

}

func TestAggregateRatioBounds(t *testing.T) {
	remote := aggregateRemote("150")
	result, _ := publish(t, electricalScope("instance.aggregate"), remote)
	denyFact(t, result, "storage.system.state_of_charge", "150")
	if !gapSet(result)["device.plant:ratio_out_of_range:stateOfCharge"] {
		t.Fatalf("gaps = %+v", result.Gaps)
	}
	if os.Getenv("MANIFEST_CASE") == "vabd" {
		entity := remote.Entities[1]
		logMonitoringInput(t, "invalid_soc", remote, entity, monitoringReadings(entity, "stateOfCharge"), nil)
		t.Logf("MANIFEST_FIELD field=invalid_soc.storage.system.state_of_charge.present expected=%s observed=%v", "false", manifestHasFact(result, "storage.system.state_of_charge"))
		t.Logf("MANIFEST_FIELD field=invalid_soc.gap.ratio_out_of_range:stateOfCharge expected=%s observed=%v", "true", gapSet(result)[remote.Device+":ratio_out_of_range:stateOfCharge"])
	}

}

func aggregateRemote(percent string) Remote {
	return Remote{
		Device: "device.plant", SKI: "synthetic-ship-ski", Manufacturer: "synthetic-maker", Serial: "synthetic-serial",
		Ready: true, Generation: 4,
		Entities: []Entity{
			{Type: "PVSystem", Address: []uint64{1}, Readings: []Reading{
				measure("nominalPeakPower", "4000", "W", ""), measure("power", "-1500", "W", ""), measure("yieldTotal", "5", "Wh", ""),
			}},
			{Type: "BatterySystem", Address: []uint64{2}, Readings: []Reading{
				measure("power", "-800", "W", ""), measure("energyCharged", "3", "Wh", ""), measure("energyDischarged", "4", "Wh", ""),
				measure("stateOfCharge", percent, "%", ""),
			}},
		},
	}
}

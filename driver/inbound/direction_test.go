package inbound

import (
	"context"
	"math/big"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type directedRow struct {
	entity, field, unit, phase, kind, fact string
	scale                                  int64
	consume                                int64
	witnessed                              bool
}

var directedRows = []directedRow{
	{"GridConnectionPointOfPremises", "power", "W", "", "resource.grid_connection", "infrastructure.power.pcc", 1, 1, false},
	{"GridConnectionPointOfPremises", "powerPerPhase", "W", "a", "resource.phase", "infrastructure.ac.active_power", 1, 1, false},
	{"HeatPumpAppliance", "powerPerPhase", "W", "b", "resource.phase", "infrastructure.ac.active_power", 1, 1, false},
	{"Inverter", "powerPerPhase", "W", "a", "resource.phase", "pv.ac.active_power", 1, -1, false},
	{"Inverter", "powerPerPhase", "W", "b", "resource.phase", "pv.ac.active_power", 1, -1, false},
	{"Inverter", "powerPerPhase", "W", "c", "resource.phase", "pv.ac.active_power", 1, -1, false},
	{"EVSE", "power", "W", "", "resource.evse", "evse.ac.total_active_power", 1, 1, false},
	{"PVSystem", "power", "W", "", "resource.pv_system", "pv.vapd.ac_power_total", 1, -1, true},
	{"PVSystem", "yieldTotal", "Wh", "", "resource.pv_system", "pv.vapd.ac_yield_total", 3600, -1, true},
	{"BatterySystem", "power", "W", "", "resource.storage_system", "storage.system.ac_power", 1, 1, true},
}

func directedRemote(row directedRow, direction, text string) Remote {
	reading := measure(row.field, text, row.unit, row.phase)
	reading.EnergyDirection = direction
	return Remote{
		Device: "device.direction", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
		Entities: []Entity{{Type: row.entity, Address: []uint64{1}, Readings: []Reading{reading}}},
	}
}

func publishedQuality(t *testing.T, session *host, id string) semreg.FactCandidate {
	t.Helper()
	batch := session.batches[len(session.batches)-1]
	for _, fact := range batch.FactUpserts {
		if string(fact.Key.FactID) == id {
			return fact
		}
	}
	t.Fatalf("no published fact %s", id)
	return semreg.FactCandidate{}
}

func TestSignedPowerFollowsTheCatalogDirection(t *testing.T) {
	for _, row := range directedRows {
		for _, direction := range []string{"", "consume", "produce"} {
			for _, native := range []int64{700, -700, 0} {
				factor, unstated := row.consume, false
				switch {
				case direction == "produce":
					factor = -factor
				case direction == "" && row.witnessed:
					factor, unstated = 1, true
				}
				text := big.NewInt(native).String()
				result, session := publish(t, electricalScope("instance.direction"), directedRemote(row, direction, text))
				fact := requireFact(t, result, row.kind, row.fact, text)
				got, err := decimalRat(semreg.Decimal{Coefficient: fact.Coefficient, Exponent10: fact.Exponent})
				if err != nil {
					t.Fatal(err)
				}
				if want := big.NewRat(native*factor*row.scale, 1); got.Cmp(want) != 0 {
					t.Fatalf("%s.%s %q %s: published %s, want %s", row.entity, row.field, direction, text, got.RatString(), want.RatString())
				}
				quality := publishedQuality(t, session, row.fact).Quality
				if quality.DirectionUnstated() != unstated {
					t.Fatalf("%s.%s %q %s: reasons = %v", row.entity, row.field, direction, text, quality.Reasons)
				}
				if err := quality.Validate(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestStatedDirectionChangesTheObservation(t *testing.T) {
	row := directedRow{"BatterySystem", "power", "W", "", "resource.storage_system", "storage.system.ac_power", 1, 1, true}
	publisher, err := New(electricalScope("instance.direction"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	var revisions []semreg.Uint64
	for _, direction := range []string{"", "consume", "consume", ""} {
		if _, err := publisher.Apply(context.Background(), session, []Remote{directedRemote(row, direction, "700")}); err != nil {
			t.Fatal(err)
		}
		revisions = append(revisions, publishedQuality(t, session, row.fact).Revision)
	}
	if revisions[0] == revisions[1] || revisions[1] != revisions[2] || revisions[2] == revisions[3] {
		t.Fatalf("revisions = %v", revisions)
	}
}

func TestDirectionReachesNoUnsignedRow(t *testing.T) {
	reading := measure("frequency", "50", "Hz", "")
	reading.EnergyDirection = "consume"
	result, _ := publish(t, electricalScope("instance.direction"), Remote{
		Device: "device.direction", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
		Entities: []Entity{{Type: "Inverter", Address: []uint64{1}, Readings: []Reading{reading}}},
	})
	denyFact(t, result, "pv.ac.frequency", "50")
	if !gapSet(result)["device.direction:field:frequency"] {
		t.Fatalf("gaps = %v", result.Gaps)
	}
}

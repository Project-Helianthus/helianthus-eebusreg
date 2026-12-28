package inbound

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func electricalScope(instance string) Scope {
	return Scope{Installation: "installation.synthetic", Instance: instance, Bridge: "bridge.heating"}
}

func measure(field, text, unit, phase string) Reading {
	return Reading{Field: field, Phase: phase, Text: text, Unit: unit, Rank: "producer", Carrier: "notify", Generation: 4, ObservedUnix: 500}
}

func requireQuantity(t *testing.T, fact FactView, coefficient string, exponent int32, unit string) {
	t.Helper()
	if fact.Coefficient != coefficient || fact.Exponent != exponent || fact.Unit != unit {
		t.Fatalf("quantity = %+v", fact)
	}
	if fact.Availability != string(semreg.AvailabilityAvailable) || fact.Freshness != string(semreg.FreshnessFresh) || !fact.Authoritative || fact.Priority != PriorityProducer {
		t.Fatalf("source = %+v", fact)
	}
}

func requireSymbol(t *testing.T, result Result, kind, id, token string) FactView {
	t.Helper()
	for _, fact := range result.Facts {
		if fact.SubjectKind == kind && fact.FactID == id && fact.SymbolToken == token && !fact.Withdrawn {
			if fact.SymbolNamespace != id || !fact.SymbolKnown {
				t.Fatalf("symbol %s = %+v", id, fact)
			}
			return fact
		}
	}
	t.Fatalf("missing symbol %s %s %s", kind, id, token)
	return FactView{}
}

func denyFact(t *testing.T, result Result, id, native string) {
	t.Helper()
	for _, fact := range result.Facts {
		if fact.FactID == id && fact.Native == native && !fact.Withdrawn {
			t.Fatalf("published %s native %s", id, native)
		}
	}
}

func assertNoAccuracy(t *testing.T, result Result) {
	t.Helper()
	for _, fact := range result.Facts {
		if strings.Contains(fact.FactID, "accuracy") {
			t.Fatalf("accuracy fact %s", fact.FactID)
		}
	}
}

func nodeSlots(result Result, kind string) []string {
	var slots []string
	for _, node := range result.Nodes {
		if string(node.Key.Kind) == kind {
			slots = append(slots, node.Key.Anchor.Slot)
		}
	}
	return slots
}

func linkCount(result Result, id string) int {
	count := 0
	for _, link := range result.Links {
		if string(link.Key.Type.ID) == id {
			count++
		}
	}
	return count
}

func memberValue(result Result, local string) (string, bool) {
	for _, member := range result.Members {
		if string(member.Member.Key.Local) == local {
			return member.Value, true
		}
	}
	return "", false
}

func resourcesOf(batch semreg.PublicationBatch, kind string) []semreg.Resource {
	var out []semreg.Resource
	for _, resource := range batch.ResourceUpserts {
		if string(resource.Kind) == kind {
			out = append(out, resource)
		}
	}
	return out
}

func assertParent(t *testing.T, resource semreg.Resource, class semreg.AnchorClass, parent bool) {
	t.Helper()
	if resource.Anchor.Class != class || resource.Anchor.Basis != semreg.AnchorNativeSlot || resource.Anchor.Slot == nil {
		t.Fatalf("anchor = %+v", resource.Anchor)
	}
	if parent != (resource.Anchor.Parent != nil) {
		t.Fatalf("parent presence = %v for %s", resource.Anchor.Parent != nil, resource.Kind)
	}
}

func sortedKeyText(result Result) []string {
	out := make([]string, 0, len(result.Nodes))
	for _, node := range result.Nodes {
		out = append(out, nodeKeyText(node.Key)+"\n"+string(node.ID))
	}
	sort.Strings(out)
	return out
}

func nodeKeyText(key driver.NodeKey) string {
	return string(key.Kind) + "\n" + key.Anchor.Slot + "\n" + string(key.Driver)
}

func chargerAt(station, vehicle []uint64, identifier, current string) []Entity {
	evse := []Reading{measure("deviceName", "station-"+identifier, "", ""), measure("energyCharged", current, "Wh", "")}
	ev := []Reading{
		measure("connected", "true", "", ""), measure("chargeState", "normalOperation", "", ""),
		measure("identification", identifier, "", ""), measure("serialNumber", "serial-"+identifier, "", ""),
		measure("currentPerPhase", current, "A", "a"), measure("maximumChargingPower", current+"00", "W", ""),
		measure("phasesConnected", "3", "", ""),
	}
	return []Entity{{Type: "EVSE", Address: station, Readings: evse}, {Type: "EV", Address: vehicle, Readings: ev}}
}

func twoChargers(device, ski string) Remote {
	remote := Remote{Device: device, SKI: ski, Ready: true, Generation: 4}
	remote.Entities = append(chargerAt([]uint64{1}, []uint64{1, 1}, "first", "11"), chargerAt([]uint64{2}, []uint64{2, 1}, "second", "12")...)
	return remote
}

func factsOfSlot(result Result, slot string) map[string]string {
	out := map[string]string{}
	for _, fact := range result.Facts {
		if fact.SubjectSlot != slot || fact.Withdrawn {
			continue
		}
		value := fact.SymbolToken + fact.Text
		if fact.Coefficient != "" {
			value = fact.Coefficient + "e" + strconv.Itoa(int(fact.Exponent))
		}
		out[fact.FactID] = value
	}
	return out
}

func linkSet(result Result, id string) []string {
	var out []string
	for _, link := range result.Links {
		if string(link.Key.Type.ID) == id {
			out = append(out, link.FromSlot+">"+link.ToSlot)
		}
	}
	sort.Strings(out)
	return out
}

func requireChargerValues(t *testing.T, result Result, device, station, vehicle, identifier, current string) {
	t.Helper()
	prefix := "device/" + device + "/entity/"
	connector := prefix + station + "/connector"
	want := map[string]string{
		"evse.evsecc.device_name": "station-" + identifier, "evse.evcc.serial_number": "serial-" + identifier,
		"evse.status.connection": "connected", "evse.status.charging": "charging", "evse.status.state": "plugged_in_charging",
		"evse.ac.connected_phases": "3e0",
	}
	if got := factsOfSlot(result, connector); !maps.Equal(got, want) {
		t.Errorf("%s = %v, want %v", connector, got, want)
	}
	car := factsOfSlot(result, prefix+vehicle)
	if car["evse.vehicle.identifier"] != identifier || car["evse.vehicle.maximum_power"] != current+"e2" || len(car) != 2 {
		t.Errorf("vehicle %s = %v", vehicle, car)
	}
	phase := factsOfSlot(result, connector+"/phase/a")
	if phase["evse.ac.current"] != current+"e0" || len(phase) != 1 {
		t.Errorf("%s phase = %v", connector, phase)
	}
	session := factsOfSlot(result, connector+"/session/500")
	if session["evse.energy.session"] != map[string]string{"11": "396e2", "12": "432e2"}[current] || len(session) != 1 {
		t.Errorf("%s session = %v", connector, session)
	}
}

func TestEveryChargerKeepsItsOwnVehicle(t *testing.T) {
	remote := twoChargers("device.first", "synthetic-first-ski")
	other := twoChargers("device.other", "synthetic-other-ski")
	other.Entities[1].Readings[0].Text = "false"
	result, _ := publish(t, electricalScope("instance.chargers"), remote, other)
	stations := nodeSlots(result, "resource.charging_station")
	sort.Strings(stations)
	if !slices.Equal(stations, []string{"device/device.first", "device/device.other"}) {
		t.Errorf("charging stations = %v", stations)
	}
	requireChargerValues(t, result, "device.first", "1", "1.1", "first", "11")
	requireChargerValues(t, result, "device.first", "2", "2.1", "second", "12")
	requireChargerValues(t, result, "device.other", "2", "2.1", "second", "12")
	if got := factsOfSlot(result, "device/device.other/entity/1/connector")["evse.status.connection"]; got != "disconnected" {
		t.Errorf("the connection of the other device = %q", got)
	}
	for id, to := range map[string]string{
		"evse.relation.connector_vehicle": "", "evse.relation.connector_session": "/connector/session/500",
		"evse.relation.connector_phase": "/connector/phase/a",
	} {
		var want []string
		for _, link := range [][2]string{{"first/entity/1", "1.1"}, {"first/entity/2", "2.1"}, {"other/entity/1", "1.1"}, {"other/entity/2", "2.1"}} {
			from := "device/device." + link[0]
			target := from + to
			if to == "" {
				target = from[:strings.LastIndex(from, "/")+1] + link[1]
			}
			if link[0] == "other/entity/1" && id != "evse.relation.connector_phase" {
				continue
			}
			want = append(want, from+"/connector>"+target)
		}
		if got := linkSet(result, id); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", id, got, want)
		}
	}
	for _, gap := range result.Gaps {
		// The charger of the other device without a vehicle has no session for its energy.
		if strings.Contains(gap, "connector_ambiguous") || strings.Contains(gap, ":subject:") && gap != "device.other:subject:energyCharged" {
			t.Errorf("gap %s", gap)
		}
	}
}

func TestOneChargerHasNoVehicleRelation(t *testing.T) {
	remote := twoChargers("device.first", "synthetic-first-ski")
	remote.Entities = remote.Entities[:2]
	result, _ := publish(t, electricalScope("instance.chargers"), remote)
	if got := linkSet(result, "evse.relation.connector_vehicle"); len(got) != 0 {
		t.Fatalf("vehicle relations = %v", got)
	}
}

func TestALeavingVehicleChangesOnlyItsConnector(t *testing.T) {
	for name, leaving := range map[string]int{"first": 0, "second": 1} {
		t.Run(name, func(t *testing.T) {
			publisher, err := New(electricalScope("instance.chargers"))
			if err != nil {
				t.Fatal(err)
			}
			session := newHost()
			remote := twoChargers("device.first", "synthetic-first-ski")
			before := applyState(t, publisher, session, remote)
			station := remote.Entities[2*leaving]
			station.Readings = append(slices.Clone(station.Readings), measure("connected", "false", "", ""))
			gone := remote
			gone.Entities = append(slices.Clone(remote.Entities[2*(1-leaving):2*(1-leaving)+2]), station)
			after := applyState(t, publisher, session, gone)

			own := "device/device.first/entity/" + entityText(station.Address) + "/connector"
			state := factsOfSlot(after, own)
			if state["evse.status.connection"] != "disconnected" || state["evse.status.charging"] != "idle" ||
				state["evse.status.state"] != "not_plugged_in" {
				t.Errorf("departed connector = %v", state)
			}
			other := "device/device.first/entity/" + entityText(remote.Entities[2*(1-leaving)].Address)
			for _, fact := range before.Facts {
				if !strings.HasPrefix(fact.SubjectSlot, other) {
					continue
				}
				if !slices.Contains(after.Facts, fact) {
					t.Errorf("the staying vehicle changed: %+v", fact)
				}
			}
			if got := linkSet(after, "evse.relation.connector_session"); !slices.Equal(got, []string{other + "/connector>" + other + "/connector/session/500"}) {
				t.Errorf("sessions = %v", got)
			}
			if got := linkSet(after, "evse.relation.connector_vehicle"); !slices.Equal(got, []string{other + "/connector>" + other + ".1"}) {
				t.Errorf("vehicles = %v", got)
			}
		})
	}
}

func TestChargersThatTheAddressesDoNotNameStayAmbiguous(t *testing.T) {
	remote := Remote{Device: "device.flat", SKI: "synthetic-ship-ski", Ready: true, Generation: 4}
	remote.Entities = append(chargerAt([]uint64{1}, []uint64{3}, "first", "11"), chargerAt([]uint64{2}, []uint64{4}, "second", "12")...)
	result, _ := publish(t, electricalScope("instance.chargers"), remote)
	gaps := gapSet(result)
	for _, gap := range []string{"connector_ambiguous", "subject:connected", "subject:chargeState", "subject:serialNumber", "subject:phasesConnected"} {
		if !gaps["device.flat:"+gap] {
			t.Errorf("gap %s is missing: %v", gap, result.Gaps)
		}
	}
	for address, name := range map[string]string{"1": "station-first", "2": "station-second"} {
		connector := "device/device.flat/entity/" + address + "/connector"
		if got := factsOfSlot(result, connector); !maps.Equal(got, map[string]string{"evse.evsecc.device_name": name}) {
			t.Errorf("%s = %v", connector, got)
		}
	}
	if len(nodeSlots(result, "resource.charging_session")) != 0 {
		t.Error("a session was placed on a connector that the addresses do not name")
	}
}

func TestALimitReachesTheChargerOfItsConnectorOnly(t *testing.T) {
	publisher, err := New(electricalScope("instance.chargers"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	sent := map[string]int{}
	var commands []eebusfacade.QualifiedInboundCommand
	for _, address := range []uint64{1, 2} {
		entity := strconv.FormatUint(address, 10)
		commands = append(commands, eebusfacade.QualifiedInboundCommand{
			Device: "device.first", Entity: []uint64{address, 1}, EntityType: "EV", Connector: []uint64{address},
			Operation: phaseAllocation, Feature: "LoadControl/" + entity, Phase: "a",
			Current: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "1" + entity}, Unit: "unit.ampere"},
			Execute: func(context.Context, []semreg.TypedField) (bool, *uint) {
				sent[entity]++
				return true, nil
			},
		})
	}
	ctx := eebusfacade.WithInboundCommands(context.Background(), "synthetic-first-ski", 4, commands)
	result, err := publisher.Apply(ctx, session, []Remote{twoChargers("device.first", "synthetic-first-ski")})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Routes) != 2 {
		t.Fatalf("routes = %+v", result.Routes)
	}
	for address := range map[string]bool{"1": true, "2": true} {
		slot := "device/device.first/entity/" + address + "/connector/phase/a"
		var subject semreg.ResourceID
		for _, node := range result.Nodes {
			if node.Key.Anchor.Slot == slot {
				subject = node.ID
			}
		}
		for _, route := range result.Routes {
			if route.For.Subject.ID != subject {
				continue
			}
			before := maps.Clone(sent)
			executor := executorFor(t, session, route)
			dispatch := dispatchFor(route, quantityValue("1"+address, 0, "unit.ampere"))
			dispatch.ExpectedEffect.Rule = thermalRef("evse.effect.set_allocated_current_phase")
			dispatch.ExpectedEffect.Fact = route.For.Key
			dispatch.ExpectedEffect.Fact.FactID += "_active"
			dispatch.Request.Operation = route.Operation
			if _, err := executor.Execute(context.Background(), dispatch); err != nil {
				t.Fatal(err)
			}
			before[address]++
			if !maps.Equal(sent, before) {
				t.Fatalf("the limit of charger %s reached %v", address, sent)
			}
		}
	}
	if !maps.Equal(sent, map[string]int{"1": 1, "2": 1}) {
		t.Fatalf("limits sent = %v", sent)
	}
}

func TestBatteryUnitKeepsItsConsumptionBesideThePack(t *testing.T) {
	remote := Remote{
		Device: "device.battery", SKI: "synthetic-ship-ski", Serial: "synthetic-serial", Manufacturer: "synthetic-maker",
		Ready: true, Generation: 4,
	}
	charge := measure("stateOfCharge", "67", "pct", "")
	charge.Feature = "measurement/1"
	remote.Entities = []Entity{{Type: "Battery", Actor: "Battery", Address: []uint64{3}, Readings: []Reading{
		charge, measure("power", "2400", "W", ""), measure("energyConsumed", "2", "Wh", ""), measure("energyProduced", "3", "Wh", ""),
		measure("currentPerPhase", "10", "A", "a"), measure("voltagePerPhase", "230", "V", "a"), measure("frequency", "50", "Hz", ""),
	}}}
	result, _ := publish(t, electricalScope("instance.battery"), remote)
	pack, meter := "device/device.battery/entity/3", "device/device.battery/entity/3/meter"
	if got := factsOfSlot(result, pack); !maps.Equal(got, map[string]string{"storage.state.soc": "67e-2"}) {
		t.Errorf("pack = %v", got)
	}
	if got := factsOfSlot(result, meter); !maps.Equal(got, map[string]string{"infrastructure.energy.import": "72e2", "infrastructure.energy.export": "108e2"}) {
		t.Errorf("meter = %v", got)
	}
	if got := factsOfSlot(result, meter+"/phase/a"); !maps.Equal(got, map[string]string{"infrastructure.ac.current": "1e1", "infrastructure.ac.voltage": "23e1"}) {
		t.Errorf("phase = %v", got)
	}
	members := map[string]string{}
	for _, member := range result.Members {
		members[string(member.Member.Key.Local)+"@"+string(member.Member.Key.Node)] = member.Value
	}
	for local, value := range map[string]string{"power_total": "2400", "frequency": "50"} {
		if members[local+"@node."+meter] != value {
			t.Errorf("member %s of the meter = %v", local, members)
		}
	}
	if len(result.Serials) != 1 {
		t.Fatalf("serials = %+v", result.Serials)
	}
	for _, node := range result.Nodes {
		if node.ID == result.Serials[0].Member.ID && node.Key.Kind != "resource.battery_pack" {
			t.Errorf("the identity of the device moved to %s", node.Key.Kind)
		}
	}
}

func TestHeatingTakesTheDeviceIdentityFromElectricalValues(t *testing.T) {
	publisher, err := New(electricalScope("instance.composite"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	charge := measure("stateOfCharge", "67", "pct", "")
	charge.Feature = "measurement/1"
	remote := Remote{
		Device: "device.composite", SKI: "synthetic-ship-ski", Serial: "synthetic-serial", Manufacturer: "synthetic-maker",
		Ready: true, Generation: 4,
		Entities: []Entity{{Type: "Battery", Actor: "Battery", Address: []uint64{3}, Readings: []Reading{charge}}},
	}
	holder := func(result Result) []string {
		var out []string
		for _, claim := range result.Serials {
			for _, node := range result.Nodes {
				if node.ID == claim.Member.ID {
					out = append(out, node.Key.Anchor.Slot)
				}
			}
		}
		return out
	}
	alone := applyState(t, publisher, session, remote)
	if got := holder(alone); !slices.Equal(got, []string{"device/device.composite/entity/3"}) {
		t.Fatalf("identity without heating = %v", got)
	}
	remote.Entities = []Entity{zone(1, nil, "zone", "auto", "20", "21")}
	beside := applyState(t, publisher, session, remote)
	if got := holder(beside); !slices.Equal(got, []string{"device/device.composite"}) {
		t.Fatalf("identity beside heating = %v", got)
	}
}

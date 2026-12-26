package inbound

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestChargingStateWalksThroughASession(t *testing.T) {
	publisher, session := stateSession(t)
	for _, step := range []struct {
		name      string
		connected string
		operating string
		want      string
	}{
		{name: "no vehicle", connected: "false", want: "not_plugged_in"},
		{name: "connected", connected: "true"},
		{name: "charging", connected: "true", operating: "normalOperation", want: "plugged_in_charging"},
		{name: "finished", connected: "true", operating: "finished", want: "plugged_in_no_demand"},
		{name: "disconnected", connected: "false", want: "not_plugged_in"},
	} {
		result := applyState(t, publisher, session, stateRemote(step.connected, step.operating))
		requireChargingState(t, step.name, result, step.want)
		if step.want == "" {
			continue
		}
		candidate, ok := stagedState(session)
		if !ok || candidate.Value == nil || candidate.Value.Symbol == nil || candidate.Value.Symbol.Token != step.want {
			t.Fatalf("%s: staged state = %+v", step.name, candidate)
		}
		if len(candidate.Key.Dimensions) != 1 || candidate.Key.Dimensions[0].ID != "evse.dimension.connector" {
			t.Fatalf("%s: state key = %+v", step.name, candidate.Key)
		}
	}
}

func TestChargingStateDoesNotDependOnArrivalOrder(t *testing.T) {
	for operating, want := range map[string]string{"normalOperation": "plugged_in_charging", "finished": "plugged_in_no_demand"} {
		reversed := stateRemote("true", operating)
		slices.Reverse(reversed.Entities[1].Readings)
		split := stateRemote("true", "")
		split.Entities = append(split.Entities, Entity{Type: "EV", Address: []uint64{2}, Readings: []Reading{measure("chargeState", operating, "", "")}})
		for name, snapshots := range map[string][]Remote{
			"together":         {stateRemote("true", operating)},
			"reversed":         {reversed},
			"split entries":    {split},
			"connection first": {stateRemote("true", ""), stateRemote("true", operating)},
			"operating first":  {stateRemote("", operating), stateRemote("true", operating)},
		} {
			publisher, session := stateSession(t)
			var result Result
			for i, snapshot := range snapshots {
				result = applyState(t, publisher, session, snapshot)
				if i < len(snapshots)-1 {
					requireChargingState(t, name+" first reading", result, "")
				}
			}
			requireChargingState(t, name, result, want)
		}
	}
}

func TestChargingStateNeverComesFromOneReadingOfAnEndedSession(t *testing.T) {
	publisher, session := stateSession(t)
	requireChargingState(t, "finished", applyState(t, publisher, session, stateRemote("true", "finished")), "plugged_in_no_demand")
	requireChargingState(t, "ended", applyState(t, publisher, session, stateRemote("false", "")), "not_plugged_in")
	requireChargingState(t, "late operating state", applyState(t, publisher, session, stateRemote("", "normalOperation")), "")
	requireChargingState(t, "next connection", applyState(t, publisher, session, stateRemote("true", "")), "")

	for name, older := range map[string]string{"older operating state": "chargeState", "older connection": "connected"} {
		publisher, session = stateSession(t)
		remote := stateRemote("true", "normalOperation")
		remote.Generation = 5
		for i, reading := range remote.Entities[1].Readings {
			if reading.Field != older {
				remote.Entities[1].Readings[i].Generation = 5
			}
		}
		requireChargingState(t, name, applyState(t, publisher, session, remote), "")
	}
}

func TestChargingStateTakesTheOlderAge(t *testing.T) {
	for _, item := range []struct {
		name                  string
		connected             string
		connection, operating int64
		want                  int64
	}{
		{name: "operating state older", connected: "true", connection: 500, operating: 300, want: 300},
		{name: "connection older", connected: "true", connection: 200, operating: 700, want: 200},
		{name: "no vehicle", connected: "false", connection: 500, operating: 300, want: 500},
	} {
		publisher, session := stateSession(t)
		remote := stateRemote(item.connected, "normalOperation")
		remote.Entities[1].Readings[0].ObservedUnix = item.connection
		remote.Entities[1].Readings[1].ObservedUnix = item.operating
		result := applyState(t, publisher, session, remote)
		fact, ok := chargingStateFact(result)
		if !ok || fact.ObservedUnix != item.want || fact.Generation != 4 {
			t.Fatalf("%s: state = %+v", item.name, fact)
		}
	}
}

func TestChargingStateTakesTheWeakerRank(t *testing.T) {
	for name, weaker := range map[string]int{"connection": 0, "operating state": 1} {
		publisher, session := stateSession(t)
		remote := stateRemote("true", "normalOperation")
		remote.Entities[1].Readings[weaker].Rank = "relayed"
		result := applyState(t, publisher, session, remote)
		fact, ok := chargingStateFact(result)
		if !ok || fact.Priority != PriorityRelayed || fact.SymbolToken != "plugged_in_charging" {
			t.Fatalf("%s: state = %+v", name, fact)
		}
	}
}

func TestChargingStateGoesAwayWhenAReadingEnds(t *testing.T) {
	for name, partial := range map[string]Remote{
		"operating state ends": stateRemote("true", ""),
		"connection ends":      stateRemote("", "normalOperation"),
		"vehicle ends":         {Device: "device.charger", SKI: "synthetic-ship-ski", Ready: true, Generation: 4, Entities: stateRemote("", "").Entities[:1]},
	} {
		publisher, session := stateSession(t)
		applyState(t, publisher, session, stateRemote("true", "normalOperation"))
		published, ok := stagedState(session)
		if !ok {
			t.Fatalf("%s: no state was staged", name)
		}
		result := applyState(t, publisher, session, partial)
		requireChargingState(t, name, result, "")
		if !slices.Contains(session.batches[len(session.batches)-1].FactWithdrawals, published.CandidateID) {
			t.Fatalf("%s: withdrawals = %v", name, session.batches[len(session.batches)-1].FactWithdrawals)
		}
		again := applyState(t, publisher, session, stateRemote("true", "normalOperation"))
		requireChargingState(t, name+" returns", again, "plugged_in_charging")
		returned, ok := stagedState(session)
		if !ok || returned.CandidateID != published.CandidateID || returned.Revision == published.Revision {
			t.Fatalf("%s: returned state = %+v", name, returned)
		}
	}
}

func TestChargingStateFollowsItsReadingsThroughTheSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	publisher, session := stateSession(t)
	applyState(t, publisher, session, stateRemote("true", "normalOperation"))
	waiting := stateRemote("true", "normalOperation")
	waiting.Ready = false
	unavailable, ok := chargingStateFact(applyState(t, publisher, session, waiting))
	if !ok || unavailable.Availability != string(semreg.AvailabilityUnavailable) || unavailable.SymbolToken != "plugged_in_charging" {
		t.Fatalf("not ready: state = %+v", unavailable)
	}
	stopped, err := publisher.StopGeneration(ctx, session, waiting.SKI, 4)
	if err != nil {
		t.Fatal(err)
	}
	stale, ok := chargingStateFact(stopped)
	if !ok || stale.Freshness != string(semreg.FreshnessStale) {
		t.Fatalf("stopped: state = %+v", stale)
	}
	ignored, ok := chargingStateFact(applyState(t, publisher, session, stateRemote("true", "finished")))
	if !ok || ignored.SymbolToken != "plugged_in_charging" || ignored.Freshness != string(semreg.FreshnessStale) {
		t.Fatalf("observation of a stopped generation: state = %+v", ignored)
	}
	next := stateRemote("true", "")
	next.Generation = 5
	next.Entities[1].Readings[0].Generation = 5
	requireChargingState(t, "new generation with one reading", applyState(t, publisher, session, next), "")

	publisher, session = stateSession(t)
	applyState(t, publisher, session, stateRemote("true", "normalOperation"))
	revoked, err := publisher.Revoke(ctx, session, "synthetic-ship-ski")
	if err != nil {
		t.Fatal(err)
	}
	requireChargingState(t, "revoked", revoked, "")
}

func TestChargingStateStaysWithItsCharger(t *testing.T) {
	publisher, session := stateSession(t)
	second := stateRemote("true", "finished")
	second.Device, second.SKI, second.Serial = "device.second", "synthetic-second-ski", "synthetic-second-serial"
	applyState(t, publisher, session, stateRemote("true", "normalOperation"), second)
	partial := second
	partial.Entities = stateRemote("true", "").Entities
	result := applyState(t, publisher, session, partial)
	fact, ok := chargingStateFact(result)
	if !ok || fact.SymbolToken != "plugged_in_charging" {
		t.Fatalf("states = %+v", fact)
	}
}

func TestChargingStateNamesOperatingStatesWithoutACounterpart(t *testing.T) {
	const gap = "device.charger:projection_loss:evse.status.state:"
	for _, operating := range []string{"standby", "failure", "temporarilyNotReady", "active", "synthetic-state"} {
		result, _ := publish(t, electricalScope("instance.charger"), stateRemote("true", operating))
		requireChargingState(t, operating, result, "")
		requireSymbol(t, result, "resource.connector", "evse.status.connection", "connected")
		denySymbol(t, result, "evse.status.charging")
		gaps := gapSet(result)
		if !gaps[gap+operating] || !gaps["device.charger:projection_loss:evse.status.charging:"+operating] {
			t.Fatalf("%s: gaps = %v", operating, result.Gaps)
		}
		for connected, want := range map[string]string{"false": "not_plugged_in", "": ""} {
			other, _ := publish(t, electricalScope("instance.charger"), stateRemote(connected, operating))
			requireChargingState(t, operating+" connected="+connected, other, want)
			if gapSet(other)[gap+operating] {
				t.Fatalf("%s connected=%q: gaps = %v", operating, connected, other.Gaps)
			}
		}
	}
}

func TestChargingStateIgnoresTheStationState(t *testing.T) {
	remote := stateRemote("true", "normalOperation")
	remote.Entities[0].Readings = []Reading{measure("operatingState", "failure", "", "")}
	result, _ := publish(t, electricalScope("instance.charger"), remote)
	requireSymbol(t, result, "resource.evse", "evse.status.fault", "present")
	requireChargingState(t, "station failure", result, "plugged_in_charging")
}

func stateRemote(connected, operating string) Remote {
	var readings []Reading
	if connected != "" {
		readings = append(readings, measure("connected", connected, "", ""))
	}
	if operating != "" {
		readings = append(readings, measure("chargeState", operating, "", ""))
	}
	return Remote{
		Device: "device.charger", SKI: "synthetic-ship-ski", Manufacturer: "synthetic-maker", Serial: "synthetic-serial",
		Ready: true, Generation: 4,
		Entities: []Entity{
			{Type: "EVSE", Address: []uint64{1}},
			{Type: "EV", Address: []uint64{2}, Readings: readings},
		},
	}
}

func stateSession(t *testing.T) (*Publisher, *host) {
	t.Helper()
	publisher, err := New(electricalScope("instance.charger"))
	if err != nil {
		t.Fatal(err)
	}
	return publisher, newHost()
}

func applyState(t *testing.T, publisher *Publisher, session *host, remotes ...Remote) Result {
	t.Helper()
	session.samples = nil
	result, err := publisher.Apply(context.Background(), session, remotes)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func chargingStateFact(result Result) (FactView, bool) {
	for _, fact := range result.Facts {
		if fact.FactID == "evse.status.state" && !fact.Withdrawn && fact.SubjectSlot == "device/device.charger/entity/1/connector" {
			return fact, true
		}
	}
	return FactView{}, false
}

func requireChargingState(t *testing.T, name string, result Result, want string) {
	t.Helper()
	fact, ok := chargingStateFact(result)
	if want == "" {
		if ok {
			t.Fatalf("%s: state = %+v", name, fact)
		}
		return
	}
	if !ok || fact.SymbolToken != want || fact.SymbolNamespace != "evse.status.state" || !fact.SymbolKnown ||
		fact.SubjectKind != "resource.connector" || fact.Availability != string(semreg.AvailabilityAvailable) ||
		fact.Freshness != string(semreg.FreshnessFresh) || !fact.Authoritative {
		t.Fatalf("%s: state = %+v, want %s", name, fact, want)
	}
}

func stagedState(session *host) (semreg.FactCandidate, bool) {
	for _, sample := range session.samples {
		if sample.Candidate.Key.FactID == "evse.status.state" {
			return sample.Candidate, true
		}
	}
	return semreg.FactCandidate{}, false
}

func TestChargingStateIsDerivedOnEveryConnector(t *testing.T) {
	remote := func(first, second string) Remote {
		entity := func(address []uint64, operating string) Entity {
			return Entity{Type: "EV", Address: address, Readings: []Reading{measure("connected", "true", "", ""), measure("chargeState", operating, "", "")}}
		}
		return Remote{
			Device: "device.charger", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
			Entities: []Entity{
				{Type: "EVSE", Address: []uint64{1}}, entity([]uint64{1, 1}, first),
				{Type: "EVSE", Address: []uint64{2}}, entity([]uint64{2, 1}, second),
			},
		}
	}
	for name, item := range map[string]struct {
		first, second string
		want          map[string]string
		lost          string
	}{
		"both known": {
			first: "normalOperation", second: "finished",
			want: map[string]string{"1": "plugged_in_charging", "2": "plugged_in_no_demand"},
		},
		"first without a counterpart":  {first: "standby", second: "finished", want: map[string]string{"2": "plugged_in_no_demand"}, lost: "standby"},
		"second without a counterpart": {first: "finished", second: "failure", want: map[string]string{"1": "plugged_in_no_demand"}, lost: "failure"},
	} {
		result, _ := publish(t, electricalScope("instance.charger"), remote(item.first, item.second))
		got := map[string]string{}
		for _, address := range []string{"1", "2"} {
			if value, ok := factsOfSlot(result, "device/device.charger/entity/"+address+"/connector")["evse.status.state"]; ok {
				got[address] = value
			}
		}
		if !maps.Equal(got, item.want) {
			t.Errorf("%s: states = %v, want %v", name, got, item.want)
		}
		var lost []string
		for _, gap := range result.Gaps {
			if value, ok := strings.CutPrefix(gap, "device.charger:projection_loss:evse.status.state:"); ok {
				lost = append(lost, value)
			}
		}
		if want := strings.Fields(item.lost); !slices.Equal(lost, want) {
			t.Errorf("%s: losses = %v, want %v", name, lost, want)
		}
	}
}

func TestCoordinatedChargingNamesEveryCharger(t *testing.T) {
	for name, connected := range map[string][2]string{
		"no vehicle": {"false", "false"}, "first": {"true", "false"}, "second": {"false", "true"}, "both": {"true", "true"},
	} {
		remote := Remote{
			Device: "device.charger", SKI: "synthetic-ship-ski", Ready: true, Generation: 4,
			Commands: []string{"coordinated_charging"},
		}
		var want []string
		for index, address := range []uint64{1, 2} {
			remote.Entities = append(remote.Entities, Entity{Type: "EVSE", Address: []uint64{address}},
				Entity{Type: "EV", Address: []uint64{address, 1}, Readings: []Reading{measure("connected", connected[index], "", "")}})
			slot := "device/device.charger/entity/" + entityText([]uint64{address}) + "/connector"
			if connected[index] == "true" {
				slot += "/session/500"
			}
			want = append(want, slot)
		}
		result, _ := publish(t, electricalScope("instance.charger"), remote)
		subjects := map[semreg.ResourceID]string{}
		for _, node := range result.Nodes {
			subjects[node.ID] = node.Key.Anchor.Slot
		}
		var got []string
		for _, route := range result.Routes {
			if route.Operation.ID == "energy.operation.write_incentive_slot" {
				got = append(got, subjects[route.For.Subject.ID])
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: routes on %v, want %v", name, got, want)
		}
	}
}

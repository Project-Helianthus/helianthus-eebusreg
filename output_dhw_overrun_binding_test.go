package eebusruntime_test

import (
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestOutputBindingServesIndependentDHWOverrunObservations(t *testing.T) {
	stale := dhwOverrunMonitoringCut("lost", "running", "3", "103")
	for _, fact := range stale.Facts {
		if fact.Subject == "dhw-a" && fact.Definition.ID == "thermal.dhw.one_time_overrun" {
			fact.Candidates[0].Quality.Freshness = semreg.FreshnessStale
		}
	}
	input := &vehicleCutInput{
		pages: map[semreg.Digest]graph.LensResult{
			"bare":     dhwOverrunMonitoringCut("bare", "running", "1", "100"),
			"complete": dhwOverrunMonitoringCut("complete", "finished", "2", "102"),
			"lost":     stale,
		},
		next: make(chan semdriver.SemanticCut), resume: make(chan struct{}),
	}
	service, _ := startVehicleOutput(t, input)
	input.settled(t)
	peer := newVehicleReader(t, service)
	const monitoring = "monitoringOfDhwSystemFunction"
	addresses := peer.discover(t)["DHWCircuit"]
	if len(addresses) != 2 {
		t.Fatalf("DHW circuits = %v", addresses)
	}
	scenarios := func(address []uint) []uint {
		got, available := heatingUseCaseScenarios(t, peer, address, "DHWCircuit", monitoring)
		if !available {
			t.Fatalf("no DHW system-function support at %v", address)
		}
		return got
	}
	if !slices.Equal(scenarios(addresses[0]), []uint{1, 2}) ||
		!slices.Equal(scenarios(addresses[1]), []uint{1, 2}) {
		t.Fatal("DHW circuit must announce mode and overrun monitoring")
	}
	atA := peer.discovery(t).server(t, addresses[0], "HVAC")
	atB := peer.discovery(t).server(t, addresses[1], "HVAC")
	assertDHWOverrunStatus(t, peer, atA, "running")
	assertDHWOverrunStatus(t, peer, atB, "active")

	notifications := offlinepeer.SubscribeDHWOverrun(t, service.LocalDevice(), atA.Entity, atA.Feature)
	input.advance(t, "complete")
	if got := notifications(); !slices.Equal(got, []string{"finished"}) {
		t.Fatalf("native live completion notifications = %v, want [finished]", got)
	}
	assertDHWOverrunStatus(t, peer, atA, "inactive")
	assertDHWOverrunStatus(t, peer, atB, "active")
	input.advance(t, "lost")
	if !slices.Equal(scenarios(addresses[0]), []uint{1}) ||
		!slices.Equal(scenarios(addresses[1]), []uint{1, 2}) {
		t.Fatal("withdrawing A's overrun affected unrelated support")
	}
	assertDHWOverrunStatus(t, peer, atA, "")
	assertDHWOverrunStatus(t, peer, atB, "active")
}

func dhwOverrunMonitoringCut(id semreg.Digest, statusA string, revision, receipt semreg.Uint64) graph.LensResult {
	result := graph.LensResult{Cut: graph.CutRef{CutID: id, Completeness: graph.CutComplete}}
	for _, circuit := range []string{"dhw-a", "dhw-b"} {
		result.Resources = append(result.Resources, graph.LensResource{
			AssetID:  "asset:dhw",
			Resource: semreg.Resource{ResourceID: semreg.ResourceID(circuit), Kind: "resource.domestic_hot_water", State: semreg.ResourceCurrent},
		})
		fact := func(element string, value *semreg.Value) graph.LensFact {
			item := subjectFact(semreg.ResourceID(circuit), vehicleFact(element, "", value))
			item.AssetID = "asset:dhw"
			item.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.dhw", Value: semreg.Value{Kind: semreg.ValueText, Text: &circuit}}}
			return item
		}
		symbol := func(element, token string) semreg.Symbol {
			return semreg.Symbol{Namespace: semreg.DefinitionID(element), Token: token, Known: true}
		}
		mode := symbol("thermal.mode.dhw", "off")
		const supported = "thermal.mode.dhw_supported"
		result.Facts = append(result.Facts, fact("thermal.mode.dhw", &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &mode}),
			fact(supported, &semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{symbol(supported, "off"), symbol(supported, "on")}}))
		status, version, tick := statusA, revision, receipt
		if circuit == "dhw-b" {
			status, version, tick = "active", "1", "101"
		}
		if status == "" {
			continue
		}
		const overrun = "thermal.dhw.one_time_overrun"
		state := symbol(overrun, status)
		item := fact(overrun, &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &state})
		candidate := &item.Candidates[0]
		binding, epoch, generation := semreg.NativeBindingID("binding:"+circuit), semreg.SourceEpochID("epoch:dhw"), semreg.Uint64("1")
		candidate.BindingID, candidate.SourceEpochID, candidate.DriverGeneration = &binding, &epoch, &generation
		candidate.CandidateID, candidate.Revision = semreg.CandidateID("candidate:"+circuit), version
		candidate.Times.ReceiptMonotonic = semreg.MonotonicPoint{ClockEpochID: "clock:dhw", Nanoseconds: tick}
		result.Facts = append(result.Facts, item)
	}
	return result
}

func assertDHWOverrunStatus(t *testing.T, peer *vehicleReader, address vehicleWireAddress, expected string) {
	t.Helper()
	var response struct {
		HvacOverrunData []struct {
			OverrunStatus             string
			IsOverrunStatusChangeable bool
		}
	}
	peer.read(t, address, "hvacOverrunListData", &response)
	if expected == "" && len(response.HvacOverrunData) == 0 {
		return
	}
	if len(response.HvacOverrunData) != 1 || response.HvacOverrunData[0].OverrunStatus != expected ||
		response.HvacOverrunData[0].IsOverrunStatusChangeable {
		t.Fatalf("DHW overrun read: %+v, want %q (read only)", response, expected)
	}
}

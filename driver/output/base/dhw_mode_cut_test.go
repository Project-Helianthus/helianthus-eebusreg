package base

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestDHWModeCutKeepsOnlyPromotedModesOfTheCircuit(t *testing.T) {
	const current = "thermal.mode.dhw"
	const supported = "thermal.mode.dhw_supported"
	mode := semreg.Symbol{Namespace: current, Token: current + ".on", Known: true}
	currentFact := dhwModeFact("dhw", "dhw", current, semreg.Value{Kind: semreg.ValueSymbol, Symbol: &mode})
	supportedFact := dhwModeFact("dhw", "dhw", supported, semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
		{Namespace: supported, Token: supported + ".on", Known: true},
		{Namespace: supported, Token: supported + ".off", Known: true},
		{Namespace: "thermal.room.mode_zone", Token: "auto", Known: true},
	}})
	stale := supportedFact
	stale.Evaluation = []semreg.EvaluatedFact{{
		CandidateID: stale.Candidates[0].CandidateID,
		Freshness:   semreg.FreshnessStale, EffectiveAvailability: semreg.AvailabilityAvailable,
	}}
	wrongScope := dhwModeFact("dhw", "other", supported, *supportedFact.Candidates[0].Value)
	for _, test := range []struct {
		name     string
		coverage graph.Completeness
		facts    []graph.LensFact
		missing  bool
	}{
		{"current and supported", graph.CutComplete, []graph.LensFact{currentFact, wrongScope, supportedFact}, false},
		{"wrong circuit", graph.CutComplete, []graph.LensFact{currentFact, wrongScope}, true},
		{"partial omission", graph.CutPartial, []graph.LensFact{currentFact}, false},
		{"cut-time stale choices", graph.CutComplete, []graph.LensFact{currentFact, stale}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref := cutRef(test.name, test.coverage)
			input := newFeedScript(ref)
			input.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref,
				Resources: []graph.LensResource{lensResource("dhw", "resource.domestic_hot_water", "asset-dhw")},
				Facts:     test.facts,
			})
			input.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
			prepared := mustPrepare(t, input, ref, true)
			result, ok := resultByID(prepared.results, "dhw")
			if !ok || !slices.Contains(result.Elements, current) || slices.Contains(result.MissingElements, supported) != test.missing {
				t.Fatalf("DHW mode cut: %+v", result)
			}
			admitted := currentRoomModes(result.Facts, current)
			if test.name == "cut-time stale choices" && len(admitted) != 0 {
				t.Fatalf("stale evaluated modes admitted: %v", admitted)
			}
			if test.name == "current and supported" {
				if !slices.Equal(admitted, []string{"on", "off"}) {
					t.Fatalf("qualified native mode tokens were lost: %v", admitted)
				}
				if len(result.Facts) != 2 || result.Facts[0].Value.Symbol != current+".on" ||
					!slices.Equal(result.Facts[1].Value.Symbols, []string{supported + ".on", supported + ".off"}) {
					t.Fatalf("DHW fact conversion: %+v", result.Facts)
				}
			}
		})
	}
}

func dhwModeFact(subject, dimension string, element semreg.DefinitionID, value semreg.Value) graph.LensFact {
	fact := powerFact(subject, "", "0", "1.0.0")
	fact.Definition.ID = element
	fact.Key.FactID = element
	fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.dhw", Value: textValue(dimension)}}
	fact.AssetID = "asset-dhw"
	fact.Candidates[0].Value = &value
	return fact
}

func TestDHWOverrunCutAdmitsOnlyFreshCompletionLineageOnTheCircuit(t *testing.T) {
	const element = "thermal.dhw.one_time_overrun"
	value := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: element, Token: "finished", Known: true}}
	observed := dhwModeFact("dhw", "dhw", element, value)
	candidate := &observed.Candidates[0]
	binding, epoch, generation := semreg.NativeBindingID("binding:dhw"), semreg.SourceEpochID("epoch:dhw"), semreg.Uint64("1")
	candidate.BindingID, candidate.SourceEpochID, candidate.DriverGeneration = &binding, &epoch, &generation
	candidate.Times.ReceiptMonotonic = semreg.MonotonicPoint{ClockEpochID: "clock:dhw", Nanoseconds: "120"}
	candidate.Quality.Assertion, candidate.Quality.Freshness = semreg.AssertionObserved, semreg.FreshnessFresh

	ref := cutRef("dhw-completion", graph.CutComplete)
	input := newFeedScript(ref)
	input.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	prepare := func(fact graph.LensFact) preparedCut {
		t.Helper()
		input.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref,
			Resources: []graph.LensResource{lensResource("dhw", "resource.domestic_hot_water", "asset-dhw")},
			Facts:     []graph.LensFact{fact},
		})
		return mustPrepare(t, input, ref, true)
	}

	prepared := prepare(observed)
	row, ok := resultByID(prepared.results, "dhw")
	stamp := prepared.overruns["dhw"]
	if !ok || len(row.Facts) != 1 || stamp == nil {
		t.Fatalf("qualified circuit observation lost: %+v", row)
	}
	if stamp.ReceiptNS != 120 || stamp.Binding != string(binding) || stamp.Epoch != string(epoch) || stamp.Live {
		t.Fatalf("initial cut completion stamp: %+v", stamp)
	}

	candidate.Quality.Freshness = semreg.FreshnessStale
	stale := prepare(observed)
	row, _ = resultByID(stale.results, "dhw")
	if len(row.Facts) != 0 || !slices.Contains(row.MissingElements, element) {
		t.Fatalf("stale overrun can still be served: %+v", row)
	}
	observed.Key.Dimensions[0].Value = textValue("wrong-circuit")
	wrong := prepare(observed)
	row, _ = resultByID(wrong.results, "dhw")
	if len(row.Facts) != 0 || !slices.Contains(row.MissingElements, element) {
		t.Fatalf("wrong circuit overrun was admitted: %+v", row)
	}
}

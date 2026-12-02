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
			if test.name == "current and supported" {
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

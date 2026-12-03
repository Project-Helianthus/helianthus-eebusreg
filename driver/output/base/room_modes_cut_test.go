package base

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestRoomModeCutOnlyRetainsOmittedHierarchy(t *testing.T) {
	const current = "thermal.room.mode_zone"
	const supported = "thermal.room.mode_zone_supported"
	for _, test := range []struct {
		name      string
		parents   int
		coverage  graph.Completeness
		wantKeep  bool
		wantClear bool
	}{
		{"complete covered loss", 1, graph.CutComplete, false, true},
		{"partial omitted parent", 0, graph.CutPartial, true, false},
		{"partial conflicting parents", 2, graph.CutPartial, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref := cutRef(test.name, test.coverage)
			fact := powerFact("room", "", "1", "1.0.0")
			fact.Definition.ID = current
			fact.Key.FactID = current
			fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue("room")}}
			fact.AssetID = "asset-room"
			fact.Candidates = nil
			differentRoom := fact
			differentRoom.Definition.ID = supported
			differentRoom.Key.FactID = supported
			differentRoom.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue("other-room")}}
			page := graph.LensResult{Cut: ref,
				Resources: []graph.LensResource{
					lensResource("room", "resource.room", "asset-room"),
					lensResource("circuit", "resource.thermal_circuit", "asset-circuit"),
					lensResource("other", "resource.thermal_circuit", "asset-other"),
				},
				Facts: []graph.LensFact{fact, differentRoom},
			}
			if test.parents > 0 {
				page.Relations = append(page.Relations, namedRelation(relationCircuitRoom, "circuit", "room", "asset-circuit"))
			}
			if test.parents > 1 {
				page.Relations = append(page.Relations, namedRelation(relationCircuitRoom, "other", "room", "asset-other"))
			}
			input := newFeedScript(ref)
			input.setLens(ref, lensHierarchy, page)
			input.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
			prepared := mustPrepare(t, input, ref, true)
			result, ok := resultByID(prepared.results, "room")
			if !ok || result.RetainParent != test.wantKeep || result.ContainsCited != (test.parents == 1) ||
				!slices.Contains(result.MissingElements, current) || slices.Contains(result.MissingElements, supported) != test.wantClear {
				t.Fatalf("prepared room modes: %+v", result)
			}
		})
	}
}

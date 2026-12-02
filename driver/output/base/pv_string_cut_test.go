package base

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestPVStringCutPreservesOmissionAndCarriesExplicitInvalidation(t *testing.T) {
	const current = "pv.string.current"
	for _, test := range []struct {
		name       string
		coverage   graph.Completeness
		parents    int
		invalid    bool
		wantRetain bool
		wantLoss   bool
	}{
		{"complete absence", graph.CutComplete, 1, false, false, true},
		{"partial absence", graph.CutPartial, 1, false, false, false},
		{"partial invalidation with omitted parent", graph.CutPartial, 0, true, true, true},
		{"partial ambiguous parents", graph.CutPartial, 2, true, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref := cutRef(test.name, test.coverage)
			page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{
				lensResource("array-string", "resource.pv_string", "asset-string"),
				lensResource("inverter", "resource.inverter", "asset-inverter"),
			}}
			if test.parents > 0 {
				page.Relations = []graph.LensRelation{containsRelation("inverter", "array-string", "asset-inverter")}
			}
			if test.parents == 2 {
				page.Resources = append(page.Resources, lensResource("other-inverter", "resource.inverter", "other-asset"))
				page.Relations = append(page.Relations, containsRelation("other-inverter", "array-string", "other-asset"))
			}
			if test.invalid {
				fact := powerFact("array-string", "", "1", "1.0.0")
				fact.Definition.ID = current
				fact.Key.FactID = current
				fact.Key.Dimensions = []semreg.Dimension{{ID: "pv.dimension.string", Value: textValue("array-string")}}
				fact.AssetID = "asset-string"
				fact.Candidates = nil
				page.Facts = []graph.LensFact{fact}
			}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
			prepared := mustPrepare(t, script, ref, true)
			result, ok := resultByID(prepared.results, "array-string")
			if !ok || result.RetainParent != test.wantRetain || result.ContainsCited != (test.parents == 1) || slices.Contains(result.MissingElements, current) != test.wantLoss {
				t.Fatalf("PV string result %+v", result)
			}
		})
	}
}

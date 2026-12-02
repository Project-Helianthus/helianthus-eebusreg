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
		withParent bool
		invalid    bool
		wantLoss   bool
	}{
		{"complete absence", graph.CutComplete, true, false, true},
		{"partial absence", graph.CutPartial, true, false, false},
		{"partial invalidation with omitted parent", graph.CutPartial, false, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref := cutRef(test.name, test.coverage)
			page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{
				lensResource("array-string", "resource.pv_string", "asset-string"),
				lensResource("inverter", "resource.inverter", "asset-inverter"),
			}}
			if test.withParent {
				page.Relations = []graph.LensRelation{containsRelation("inverter", "array-string", "asset-inverter")}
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
			if !ok || result.RetainParent != !test.withParent || slices.Contains(result.MissingElements, current) != test.wantLoss {
				t.Fatalf("PV string result %+v", result)
			}
		})
	}
}

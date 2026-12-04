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

func TestPVStringCutRequiresQualifiedArrayPath(t *testing.T) {
	const inverter, otherInverter, array, pvString = "inverter", "other-inverter", "array", "string"
	ref := cutRef("qualified-array-path", graph.CutComplete)
	resources := []graph.LensResource{
		lensResource(inverter, "resource.inverter", "asset-inverter"),
		lensResource(otherInverter, "resource.inverter", "asset-other-inverter"),
		lensResource(array, "resource.pv_array", "asset-array"),
		lensResource(pvString, "resource.pv_string", "asset-string"),
	}
	pack := semreg.PackRef{ID: "helianthus.pack.pv", Version: "1.0.0"}
	inverterEdge := qualifiedRelation("pv.relation.inverter_array", inverter, array, "asset-inverter", graph.CoreSupplies)
	inverterEdge.Definition = semreg.PackElement(semreg.DefinitionRef{Pack: pack, ID: "pv.relation.inverter_array", Version: "1.0.0"})
	inverterEdge.Orientation = graph.OrientationInverse
	stringEdge := qualifiedRelation("pv.relation.array_string", array, pvString, "asset-array", graph.CoreContains)
	stringEdge.Definition = semreg.PackElement(semreg.DefinitionRef{Pack: pack, ID: "pv.relation.array_string", Version: "1.0.0"})
	stringEdge.Orientation = graph.OrientationAsCore
	for _, tc := range []struct {
		name      string
		mutate    func(*graph.LensRelation)
		competing bool
		parent    string
	}{
		{name: "both edges", parent: inverter},
		{name: "competing inverters", competing: true},
		{name: "owner kind", mutate: func(r *graph.LensRelation) { r.Definition.Owner.Kind = semreg.OwnerCore }},
		{name: "pack ID", mutate: func(r *graph.LensRelation) { r.Definition.Owner.Pack.ID = "helianthus.pack.storage" }},
		{name: "pack version", mutate: func(r *graph.LensRelation) { r.Definition.Owner.Pack.Version = "2.0.0" }},
		{name: "extra core owner", mutate: func(r *graph.LensRelation) { r.Definition.Owner.Contract = semreg.ContractKernelV1 }},
		{name: "extra native owner", mutate: func(r *graph.LensRelation) { r.Definition.Owner.Repository = "synthetic" }},
		{name: "definition ID", mutate: func(r *graph.LensRelation) { r.Definition.ID = "pv.relation.inverter_input" }},
		{name: "definition version", mutate: func(r *graph.LensRelation) { r.Definition.Version = "2.0.0" }},
		{name: "wrong source", mutate: func(r *graph.LensRelation) { r.From = otherInverter }},
		{name: "wrong target", mutate: func(r *graph.LensRelation) { r.To = otherInverter }},
		{name: "core type", mutate: func(r *graph.LensRelation) { r.CoreType = graph.CoreGroups }},
		{name: "orientation", mutate: func(r *graph.LensRelation) { r.Orientation = graph.OrientationInverse }},
		{name: "outside plane", mutate: func(r *graph.LensRelation) { r.InPlane = false }},
		{name: "candidate", mutate: func(r *graph.LensRelation) { r.State = semreg.LinkCandidate }},
		{name: "incoherent", mutate: func(r *graph.LensRelation) { r.Coherence = graph.CoherenceOutsideCut }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			physical := stringEdge
			if tc.mutate != nil {
				tc.mutate(&physical)
			}
			energy := []graph.LensRelation{inverterEdge}
			if tc.competing {
				second := inverterEdge
				second.From, second.AssetID = otherInverter, "asset-other-inverter"
				energy = append(energy, second)
			}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref, Resources: resources})
			script.setLens(ref, lensComposition, graph.LensResult{Cut: ref, Resources: resources, Relations: []graph.LensRelation{physical}})
			script.setLens(ref, lensEnergy, graph.LensResult{Cut: ref, Resources: resources, Relations: energy})
			prepared := mustPrepare(t, script, ref, true)
			result, ok := resultByID(prepared.results, pvString)
			if !ok || result.ParentResourceID != tc.parent || result.ContainsCited != (tc.parent != "") {
				t.Fatalf("PV string parent = %q, cited %t, resource present %t", result.ParentResourceID, result.ContainsCited, ok)
			}
			if tc.competing && prepared.grouping[pvString] != "ambiguous" {
				t.Fatalf("competing parent grouping = %q", prepared.grouping[pvString])
			}
		})
	}
}

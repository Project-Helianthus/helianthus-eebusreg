package base

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestHeatingTemperatureCutOnlyClearsCompleteAbsence(t *testing.T) {
	const element = "thermal.measurement.dhw_temperature"
	for _, test := range []struct {
		name      string
		cut       graph.Completeness
		withValue bool
		omitted   bool
		missing   bool
	}{
		{"complete with value", graph.CutComplete, true, false, false},
		{"complete without value", graph.CutComplete, false, false, true},
		{"partial without value", graph.CutPartial, false, false, false},
		{"complete with omitted sources", graph.CutComplete, false, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref := cutRef(test.name, test.cut)
			if test.omitted {
				ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-sensor", Reason: graph.NotIncludedSourceUnavailable}}
			}
			page := graph.LensResult{Cut: ref,
				Resources: []graph.LensResource{lensResource("dhw", "resource.domestic_hot_water", "asset-dhw")},
			}
			if test.withValue {
				fact := powerFact("dhw", "", "0", "1.0.0")
				fact.Definition.ID = element
				fact.Key.FactID = element
				fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.dhw", Value: textValue("dhw")}}
				fact.AssetID = "asset-dhw"
				fact.Candidates[0].Value = quantityPointer("32315", -2, "unit.kelvin")
				page.Facts = []graph.LensFact{fact}
			}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
			prepared := mustPrepare(t, script, ref, true)
			result, ok := resultByID(prepared.results, "dhw")
			if !ok || slices.Contains(result.MissingElements, element) != test.missing || len(result.Facts) != 0 && !test.withValue {
				t.Fatalf("prepared DHW result %+v", result)
			}
			if test.withValue && (len(result.Facts) != 1 || result.Facts[0].Unit != "unit.kelvin") {
				t.Fatalf("prepared DHW readings %+v", result.Facts)
			}
		})
	}
}

func TestIncompleteHeatingEvidenceKeepsRoomWithoutCitedHierarchy(t *testing.T) {
	for _, completeness := range []graph.Completeness{graph.CutPartial, graph.CutComplete} {
		t.Run(string(completeness), func(t *testing.T) {
			ref := cutRef("missing-room-parent", completeness)
			if completeness == graph.CutComplete {
				ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-relation", Reason: graph.NotIncludedSourceUnavailable}}
			}
			page := graph.LensResult{Cut: ref,
				Resources: []graph.LensResource{lensResource("room", "resource.room", "asset-room")},
			}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
			prepared := mustPrepare(t, script, ref, true)
			if _, keep := prepared.seen["room"]; !keep {
				t.Fatal("omitted relation source did not retain the existing room")
			}
			if result, present := resultByID(prepared.results, "room"); present {
				t.Fatalf("omitted relation source would reparent a room without its cited heating parent: %+v", result)
			}
		})
	}
}

func TestIncompleteRoomHierarchyKeepsExplicitTemperatureInvalidation(t *testing.T) {
	const element = "thermal.room.measurement_air_temperature"
	ref := cutRef("missing-room-parent-with-temperature", graph.CutPartial)
	fact := powerFact("room", "", "0", "1.0.0")
	fact.Definition.ID = element
	fact.Key.FactID = element
	fact.AssetID = "asset-room"
	fact.Candidates = nil
	script := newFeedScript(ref)
	script.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref,
		Resources: []graph.LensResource{lensResource("room", "resource.room", "asset-room")},
		Facts:     []graph.LensFact{fact},
	})
	script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	prepared := mustPrepare(t, script, ref, true)
	result, ok := resultByID(prepared.results, "room")
	if !ok || !result.RetainParent || !slices.Contains(result.MissingElements, element) {
		t.Fatalf("explicit temperature invalidation lost with omitted room parent: %+v", prepared)
	}
}

func TestOutdoorTemperatureKeepsItsResourceWhenAReadingSourceIsOmitted(t *testing.T) {
	ref := cutRef("omitted-outdoor-source", graph.CutComplete)
	ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-sensor", Reason: graph.NotIncludedSourceUnavailable}}
	page := graph.LensResult{Cut: ref,
		Resources: []graph.LensResource{lensResource("thermal", "resource.thermal_system", "asset-thermal")},
	}
	script := newFeedScript(ref)
	script.setLens(ref, lensHierarchy, page)
	script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	prepared := mustPrepare(t, script, ref, true)
	if _, keep := prepared.seen["thermal"]; !keep {
		t.Fatal("omitted reading source would withdraw the existing outdoor sensor")
	}
	if result, present := resultByID(prepared.results, "thermal"); present {
		t.Fatalf("omitted reading source would announce a new outdoor sensor: %+v", result)
	}
}

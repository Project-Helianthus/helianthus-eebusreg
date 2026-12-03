package base

import (
	"context"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestThermalOmissionRetainsPreviouslyPublishedHeatPump(t *testing.T) {
	const resource = "heat-pump"
	const asset = "asset-heat-pump"
	node := openFeedNode(t, 4782, feedTokenB)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	session := newOutputSession(nil)
	initial := cutRef("cut-heat-pump", graph.CutComplete)
	script := newFeedScript(initial)
	classification := powerFact(resource, "a", "0", "1.0.0")
	classification.Definition.ID = "thermal.configuration.ac_type"
	classification.Key.FactID = classification.Definition.ID
	classification.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.terminal_unit", Value: textValue(resource)}}
	classification.Candidates[0].Value = &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
		Namespace: classification.Definition.ID, Token: "thermal.configuration.ac_type.heat_pump_inverter", Known: true,
	}}
	apply := func(cut graph.CutRef, thermal graph.LensResult) {
		t.Helper()
		resourcePage := graph.LensResult{Cut: cut, Resources: []graph.LensResource{lensResource(resource, "resource.terminal_unit", asset)}}
		script.setLens(cut, lensHierarchy, resourcePage)
		script.setLens(cut, lensComposition, resourcePage)
		script.setLens(cut, lensThermal, thermal)
		if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: cut}, session, false); err != nil {
			t.Fatal(err)
		}
	}
	apply(initial, graph.LensResult{Cut: initial, Facts: []graph.LensFact{classification}})
	address := binding.EntityAddress(resource)
	if address == "" || !node.EntityOnDevice(address) {
		t.Fatal("initial heat pump was not published")
	}

	missing := cutRef("cut-heat-pump-unavailable", graph.CutComplete)
	thermal := missing
	thermal.NotIncluded = oneGap(asset, graph.NotIncludedSourceUnavailable)
	apply(missing, graph.LensResult{Cut: thermal, Facts: []graph.LensFact{classification}})
	if !node.EntityOnDevice(address) || binding.EntityAddress(resource) != address {
		t.Error("thermal omission withdrew the previously published heat pump")
	}
	if !gapReason(output.Reason(), asset, "source_unavailable") || withdrawn(output.Reason(), resource) {
		t.Errorf("thermal omission was not retained: %+v", output.Reason())
	}

	removed := cutRef("cut-heat-pump-classification-removed", graph.CutComplete)
	apply(removed, graph.LensResult{Cut: removed})
	if node.EntityOnDevice(address) || !withdrawn(output.Reason(), resource) {
		t.Fatal("complete cut without a classification or omission retained the former heat pump")
	}
}

func TestThermalOmissionWithholdsVehiclePhaseFromSameCut(t *testing.T) {
	script, ref := mixedScript()
	topology := mixedTopology(ref)
	topology.Resources = append(topology.Resources, lensResource("heat-pump", "resource.terminal_unit", "asset-heat-pump"))
	script.setLens(ref, lensHierarchy, topology)
	script.setLens(ref, lensComposition, topology)
	thermal := ref
	thermal.NotIncluded = oneGap("asset-phase-a", graph.NotIncludedSourceUnavailable)
	script.setLens(ref, lensThermal, graph.LensResult{Cut: thermal})

	prepared := mustPrepare(t, script, ref, true)
	vehicle, present := resultByID(prepared.results, "vehicle-1")
	if !present || len(vehicle.Facts) != 1 || vehicle.Facts[0].Phase != "b" {
		t.Fatalf("vehicle facts must keep only the available phase b: %+v", vehicle.Facts)
	}
}

package base

import (
	"context"
	"errors"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestOutputResumesFromNewCaptureAfterExpiredHistory(t *testing.T) {
	ref := graph.CutRef{CutID: "sha256:d51a287db0fd8a4708e90c0079b74e4a0f4e3e1f9802f1e1495c67b3a24bbbaf", Completeness: graph.CutComplete}
	base := newFeedScript(ref)
	base.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref})
	base.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	input := &resynchronizedFeed{feedScript: base}
	err := New(nil, true, nil).StartOutput(context.Background(), input, nil)
	if !errors.Is(err, errResumeBaselineObserved) || input.resumeCalls != 2 {
		t.Fatalf("output did not resume from the new capture baseline: calls %d, error %v", input.resumeCalls, err)
	}
}

var errResumeBaselineObserved = errors.New("observed resume baseline")

type resynchronizedFeed struct {
	*feedScript
	resumeCalls int
}

func (feed *resynchronizedFeed) Resume(_ context.Context, cursor semdriver.Cursor, _ semdriver.Filter) (semdriver.Changes, error) {
	feed.resumeCalls++
	if cursor != (semdriver.Cursor{}) {
		return semdriver.Changes{}, errors.New("used expired cursor after recapture")
	}
	if feed.resumeCalls == 1 {
		return semdriver.Changes{Cursor: semdriver.Cursor{Incarnation: "offline", Position: "1"}, Resync: true}, nil
	}
	return semdriver.Changes{}, errResumeBaselineObserved
}

// lateGapFeed reports an omission only in the energy lens read of one meter.
type lateGapFeed struct {
	*feedScript
	gaps []graph.NotIncludedAsset
}

func (feed lateGapFeed) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	page, err := feed.feedScript.RetrieveLens(ctx, ref, request)
	if request.Entry.Resource == "reader" {
		page.Cut.NotIncluded = feed.gaps
	}
	return page, err
}

func TestOmissionSeenOnlyByALaterLensKeepsTheHierarchy(t *testing.T) {
	const element = "thermal.room.measurement_air_temperature"
	fact := powerFact("room", "", "1", "1.0.0")
	fact.Definition.ID, fact.Key.FactID = element, element
	fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue("room")}}
	fact.Candidates[0].Value = quantityPointer("29315", -2, "unit.kelvin")
	coupling := func(definition semreg.ElementRef, to, asset string, orientation graph.Orientation) graph.LensRelation {
		relation := qualifiedRelation(string(definition.ID), "inverter", to, asset, graph.CoreSupplies)
		relation.Definition, relation.Orientation = definition, orientation
		return relation
	}
	for _, tc := range []struct {
		name  string
		facts []graph.LensFact
		late  bool
	}{
		{"room measured", []graph.LensFact{fact}, true},
		{"room not measured", nil, true},
		{"nothing omitted", []graph.LensFact{fact}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := openFeedNode(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			output := New(binding, true, nil)
			session := newOutputSession(nil)
			resources := []graph.LensResource{
				lensResource("circuit", "resource.thermal_circuit", "asset-circuit"), lensResource("room", "resource.room", "asset-room"),
				lensResource("inverter", "resource.inverter", "asset-inverter"), lensResource("array", "resource.pv_array", "asset-inverter"),
				lensResource("battery", "resource.battery", "asset-battery"), lensResource("reader", "resource.meter", "asset-reader"),
			}
			apply := func(name string, facts []graph.LensFact, linked bool, gaps []graph.NotIncludedAsset) {
				t.Helper()
				ref := cutRef(name, graph.CutComplete)
				page := graph.LensResult{Cut: ref, Resources: resources, Facts: facts}
				energy := graph.LensResult{Cut: ref, Resources: resources}
				if linked {
					page.Relations = []graph.LensRelation{namedRelation(relationCircuitRoom, "circuit", "room", "asset-link")}
					energy.Relations = []graph.LensRelation{coupling(inverterArray, "array", "asset-link", graph.OrientationInverse),
						coupling(storageCoupling, "battery", "asset-link", graph.OrientationAsCore)}
				}
				script := newFeedScript(ref)
				script.setLens(ref, lensHierarchy, page)
				script.setLens(ref, lensEnergy, energy)
				if err := output.applyCut(context.Background(), lateGapFeed{script, gaps}, semdriver.SemanticCut{Ref: ref}, session, true); err != nil {
					t.Fatal(err)
				}
			}
			below := func(child, parent string) bool {
				return binding.EntityPresent(child) && binding.EntityPresent(parent) && binding.ParentAddress(child) == binding.EntityAddress(parent)
			}
			placed := func() []bool {
				return []bool{below("room", "circuit"), below("inverter", hybridPrefix+"inverter"), below("battery", "inverter")}
			}
			apply("published", []graph.LensFact{fact}, true, nil)
			if got := placed(); !got[0] || !got[1] || !got[2] {
				t.Fatalf("published hierarchy %v", got)
			}
			var gaps []graph.NotIncludedAsset
			if tc.late {
				gaps = oneGap("asset-link", graph.NotIncludedSourceUnavailable)
			}
			apply("changed", tc.facts, false, gaps)
			if got := placed(); got[0] != tc.late || got[1] != tc.late || got[2] != tc.late {
				t.Errorf("hierarchy kept %v, want %v", got, tc.late)
			}
		})
	}
}

func TestEqualReadingsFollowTheSupplierThatTheCutSelected(t *testing.T) {
	definition := outputEnergyFacts["resource.meter"]
	imported := func(meter, asset string) graph.LensFact {
		fact := powerFact(meter, "", "1", "1.0.0")
		fact.AssetID = semreg.AssetID(asset)
		fact.Definition = semreg.DefinitionRef{Pack: definition.pack, ID: definition.element, Version: definition.pack.Version}
		fact.Key = semreg.FactKey{PackID: definition.pack.ID, PackVersion: definition.pack.Version, FactID: definition.element,
			Dimensions: []semreg.Dimension{{ID: definition.dimension, Value: textValue(meter)}}}
		fact.Candidates[0].Value = quantityPointer("72", 5, "unit.joule")
		return fact
	}
	const hierarchy, energy = "asset-hierarchy", "asset-energy"
	type step struct {
		name          string
		hierarchy     bool   // the hierarchy lens gives its reading
		energy        bool   // the energy lens gives its reading
		omitted       string // an asset that the whole cut omits
		late          string // an asset that only the energy lens omits
		served        bool
		snapshotOnly  string
		energyVersion semreg.SemanticVersion
		meterOmitted  bool
	}
	published := step{name: "published", hierarchy: true, energy: true, served: true}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"energy supplier ended, hierarchy supplier omitted", []step{{name: "ended", omitted: hierarchy}}},
		{"hierarchy supplier ended, energy supplier omitted", []step{{name: "omitted", omitted: energy, served: true}, {name: "ended", omitted: hierarchy}}},
		{"hierarchy supplier ended alone", []step{{name: "still energy", energy: true, omitted: "asset-unrelated", served: true}, {name: "ended", omitted: hierarchy}}},
		{"hierarchy supplier shown next", []step{{name: "hierarchy", hierarchy: true, omitted: energy, served: true},
			{name: "energy ended", omitted: hierarchy, served: true}, {name: "both ended", omitted: "asset-unrelated"}}},
		{"both suppliers ended", []step{{name: "ended"}}},
		{"supplier omitted only by the energy lens", []step{{name: "late", hierarchy: true, late: hierarchy, served: true}, {name: "ended", omitted: energy}}},
		{"selected supplier holds an unsupported pack version", []step{
			{name: "unsupported", energy: true, energyVersion: "2.0.0", omitted: "asset-unrelated"}}},
		{"equal value takes over from the ended supplier", []step{
			{name: "held", snapshotOnly: hierarchy, omitted: "asset-unrelated", served: true},
			{name: "replacement ended", omitted: energy}}},
		{"equal value takes over while the meter is omitted", []step{
			{name: "held", snapshotOnly: hierarchy, omitted: "asset-meter", meterOmitted: true, served: true},
			{name: "replacement ended", omitted: energy}}},
	} {
		for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
			t.Run(tc.name+"/"+string(completeness), func(t *testing.T) {
				node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
				binding := newFeedBinding(t, t.TempDir(), node)
				output := New(binding, true, nil)
				session := newOutputSession(nil)
				resources := []graph.LensResource{lensResource("meter", "resource.meter", "asset-meter"), lensResource("sibling", "resource.meter", "asset-sibling")}
				for _, step := range append([]step{published}, tc.steps...) {
					ref := cutRef(step.name, completeness)
					if step.name == "published" {
						ref.Completeness = graph.CutComplete
					}
					if step.omitted != "" {
						ref.NotIncluded = oneGap(step.omitted, graph.NotIncludedSourceUnavailable)
					}
					sibling := imported("sibling", "asset-sibling")
					page := graph.LensResult{Cut: ref, Resources: resources, Facts: []graph.LensFact{sibling}}
					reading := graph.LensResult{Cut: ref, Resources: resources, Facts: []graph.LensFact{sibling}}
					if step.meterOmitted {
						page.Resources, reading.Resources = resources[1:], resources[1:]
					}
					cut := semdriver.SemanticCut{Ref: ref}
					for _, source := range []struct {
						asset string
						held  bool
						page  *graph.LensResult
					}{{hierarchy, step.hierarchy, &page}, {energy, step.energy, &reading}, {"asset-sibling", true, nil}} {
						if source.asset == step.omitted {
							continue
						}
						snapshot := semreg.Snapshot{AssetID: semreg.AssetID(source.asset)}
						if fact := imported("meter", source.asset); source.held && source.page != nil || source.asset == step.snapshotOnly {
							if source.asset == energy && step.energyVersion != "" {
								fact.Definition.Pack.Version = step.energyVersion
								fact.Definition.Version = step.energyVersion
								fact.Key.PackVersion = step.energyVersion
							}
							if source.page != nil && source.held {
								source.page.Facts = append(source.page.Facts, fact)
							}
							snapshot.Facts = []semreg.FactEnvelope{{AssetID: fact.AssetID, Key: fact.Key, Candidates: fact.Candidates}}
						}
						cut.Snapshots = append(cut.Snapshots, snapshot)
					}
					if step.late != "" {
						reading.Cut.NotIncluded = oneGap(step.late, graph.NotIncludedSourceUnavailable)
					}
					script := newFeedScript(ref)
					script.setLens(ref, lensHierarchy, page)
					script.setLens(ref, lensEnergy, reading)
					if err := output.applyCut(context.Background(), script, cut, session, true); err != nil {
						t.Fatal(err)
					}
					for meter, served := range map[string]bool{"meter": step.served, "sibling": true} {
						server := publicationEntity(t, device, binding.EntityAddress(meter)).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
						values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
						if values == nil || len(values.MeasurementData) != 1 {
							t.Fatalf("%s: measurements of %s %+v", step.name, meter, values)
						}
						if got := values.MeasurementData[0].Value; (got != nil) != served || served && got.GetValue() != 2000 {
							t.Errorf("%s: %s serves %v, want a value: %v", step.name, meter, got, served)
						}
					}
				}
			})
		}
	}
}

func TestEndedInverterTemperatureStaysEndedWhenItsSystemMoves(t *testing.T) {
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	session := newOutputSession(nil)
	measured := func(element, asset, coefficient, unit string, exponent int32) graph.LensFact {
		fact := powerFact("inverter", "", "1", "1.0.0")
		fact.AssetID = semreg.AssetID(asset)
		fact.Definition = semreg.DefinitionRef{Pack: inverterArray.Owner.Pack, ID: semreg.DefinitionID(element), Version: "1.0.0"}
		fact.Key = semreg.FactKey{PackID: fact.Definition.Pack.ID, PackVersion: "1.0.0", FactID: fact.Definition.ID,
			Dimensions: []semreg.Dimension{{ID: "pv.dimension.inverter", Value: textValue("inverter")}}}
		fact.Candidates[0].Value = quantityPointer(coefficient, exponent, unit)
		return fact
	}
	temperature := measured("pv.temperature.inverter", "asset-separate", "29865", "unit.kelvin", -2)
	apply := func(name, storage string, present bool) {
		t.Helper()
		ref := cutRef(name, graph.CutComplete)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{lensResource("system", "resource.pv_system", "asset-system"),
			lensResource("first", "resource.storage_system", "asset-first"), lensResource("second", "resource.storage_system", "asset-second")},
			Relations: []graph.LensRelation{containsRelation(storage, "system", "asset-system")}}
		source := semreg.Snapshot{AssetID: "asset-separate"}
		if present {
			page.Resources = append(page.Resources, lensResource("inverter", "resource.inverter", "asset-inverter"))
			page.Relations = append(page.Relations, containsRelation("system", "inverter", "asset-inverter"))
			page.Facts = []graph.LensFact{temperature, measured("pv.ac.frequency", "asset-inverter", "5", "unit.hertz", 1)}
			source.Facts = []semreg.FactEnvelope{{AssetID: "asset-separate", Key: temperature.Key, Candidates: temperature.Candidates}}
		} else {
			page.Cut.NotIncluded = oneGap("asset-inverter", graph.NotIncludedSourceUnavailable)
		}
		script := newFeedScript(ref)
		script.setLens(ref, lensHierarchy, page)
		script.setLens(ref, lensEnergy, graph.LensResult{Cut: page.Cut, Resources: page.Resources, Facts: page.Facts})
		if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: page.Cut, Snapshots: []semreg.Snapshot{source}}, session, true); err != nil {
			t.Fatal(err)
		}
	}
	require := func(step string, want ...float64) {
		t.Helper()
		server := publicationEntity(t, device, binding.EntityAddress("inverter")).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
		values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
		var got []float64
		for _, row := range values.MeasurementData {
			if row.Value != nil {
				got = append(got, row.Value.GetValue())
			}
		}
		slices.Sort(got)
		if len(values.MeasurementData) != 2 || !slices.Equal(got, want) {
			t.Fatalf("%s: served values %v of %d measurements, want %v", step, got, len(values.MeasurementData), want)
		}
	}
	apply("published", "first", true)
	require("published", 25.5, 50)
	apply("ended", "first", false)
	require("ended", 50)
	apply("moved", "second", false)
	if binding.ParentAddress("system") != binding.EntityAddress("second") {
		t.Fatal("system did not move")
	}
	require("moved", 50)
	apply("measured again", "second", true)
	require("measured again", 25.5, 50)
}

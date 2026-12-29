package base

import (
	"cmp"
	"context"
	"errors"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestReadingRetiresOnlyWhenItsOwnSourceEndedIt(t *testing.T) {
	type held struct {
		asset, resource, element, phase, connector string
		unqualified                                bool
		coefficient                                string
	}
	own := held{asset: "asset-a", resource: "inverter", element: "pv.ac.current", phase: "a", connector: "left"}
	vary := func(change func(*held)) held {
		row := own
		change(&row)
		return row
	}
	other := vary(func(r *held) { r.asset, r.resource = "asset-b", "elsewhere" })
	for _, tc := range []struct {
		name        string
		sources     []held
		second      bool
		now         []held
		captured    []string
		omitted     []AssetGap
		unavailable []held
		missing     []string
		cleared     bool
		complete    bool
		retired     bool
	}{
		{name: "source still holds it", now: []held{own}, captured: []string{"asset-a"}},
		{name: "source holds another element", now: []held{vary(func(r *held) { r.element = "pv.ac.voltage" })}, captured: []string{"asset-a"}, retired: true},
		{name: "source holds another phase", now: []held{vary(func(r *held) { r.phase = "b" })}, captured: []string{"asset-a"}, retired: true},
		{name: "source holds another connector", now: []held{vary(func(r *held) { r.connector = "right" })}, captured: []string{"asset-a"}, retired: true},
		{name: "source holds another resource", now: []held{vary(func(r *held) { r.resource = "second" })}, captured: []string{"asset-a"}, retired: true},
		{name: "another asset holds it now", now: []held{vary(func(r *held) { r.asset = "asset-b" })}, captured: []string{"asset-a", "asset-b"}},
		{name: "source not captured", now: []held{other}, captured: []string{"asset-b"}},
		{name: "source omitted", captured: []string{"asset-a"}, omitted: []AssetGap{{Asset: "asset-a"}}},
		{name: "one of two sources not captured", second: true, sources: []held{own, vary(func(r *held) { r.asset, r.coefficient = "asset-b", "9" })}, captured: []string{"asset-a"}},
		{name: "both sources ended it", sources: []held{own, vary(func(r *held) { r.asset = "asset-b" })}, captured: []string{"asset-a", "asset-b"}, retired: true},
		{name: "unselected source omitted", sources: []held{own, vary(func(r *held) { r.asset, r.coefficient = "asset-b", "9" })},
			captured: []string{"asset-a"}, omitted: []AssetGap{{Asset: "asset-b"}}, retired: true},
		{name: "unselected source of the same value omitted", sources: []held{own, vary(func(r *held) { r.asset = "asset-b" })},
			captured: []string{"asset-a"}, omitted: []AssetGap{{Asset: "asset-b"}}, retired: true},
		{name: "unselected source holds another value", sources: []held{own, vary(func(r *held) { r.asset, r.coefficient = "asset-b", "9" })},
			now: []held{vary(func(r *held) { r.asset, r.coefficient = "asset-b", "9" })}, captured: []string{"asset-a", "asset-b"}, retired: true},
		{name: "selected source holds another value", now: []held{vary(func(r *held) { r.coefficient = "9" })}, captured: []string{"asset-a"}},
		{name: "selected source omitted and the other ended", sources: []held{own, vary(func(r *held) { r.asset, r.coefficient = "asset-b", "9" })},
			captured: []string{"asset-b"}, omitted: []AssetGap{{Asset: "asset-a"}}},
		{name: "selected source omitted and the other unavailable", captured: []string{"asset-b"}, omitted: []AssetGap{{Asset: "asset-a"}},
			missing: []string{own.element}, unavailable: []held{own}},
		{name: "selected source omitted and the other clears it", captured: []string{"asset-b"}, omitted: []AssetGap{{Asset: "asset-a"}},
			unavailable: []held{own}, cleared: true},
		{name: "omitted asset held only an unqualified envelope", sources: []held{own, vary(func(r *held) { r.asset, r.unqualified = "asset-b", true })},
			captured: []string{"asset-a"}, omitted: []AssetGap{{Asset: "asset-b"}}, retired: true},
		{name: "source never identified", sources: []held{other}, captured: []string{"asset-a", "asset-b"}},
		{name: "lens reports it unavailable", unavailable: []held{own}, retired: true},
		{name: "lens reports another element unavailable", unavailable: []held{vary(func(r *held) { r.element = "pv.ac.voltage" })}},
		{name: "lens reports another phase unavailable", unavailable: []held{vary(func(r *held) { r.phase = "b" })}},
		{name: "lens reports another connector unavailable", unavailable: []held{vary(func(r *held) { r.connector = "right" })}},
		{name: "lens reports another resource unavailable", unavailable: []held{vary(func(r *held) { r.resource = "second" })}},
		{name: "element missing in this scope", missing: []string{own.element}, unavailable: []held{own}, retired: true},
		{name: "element missing in another phase", missing: []string{own.element}, unavailable: []held{vary(func(r *held) { r.phase = "b" })}},
		{name: "element missing in another connector", missing: []string{own.element}, unavailable: []held{vary(func(r *held) { r.connector = "right" })}},
		{name: "another element missing", missing: []string{"pv.ac.voltage"}},
		{name: "complete cut", complete: true, retired: true},
		{name: "result already clears it", cleared: true, complete: true, retired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cutOf := func(assets []string, rows []held) semdriver.SemanticCut {
				var cut semdriver.SemanticCut
				for _, asset := range assets {
					snapshot := semreg.Snapshot{AssetID: semreg.AssetID(asset)}
					for _, row := range rows {
						if row.asset != asset {
							continue
						}
						quality := promotedQuality()
						if row.unqualified {
							quality.Qualification = semreg.QualificationCandidate
						}
						snapshot.Facts = append(snapshot.Facts, semreg.FactEnvelope{
							Key: semreg.FactKey{FactID: semreg.DefinitionID(row.element), Dimensions: []semreg.Dimension{
								{ID: "pv.dimension.inverter", Value: textValue(row.resource)},
								{ID: dimensionPhase, Value: textValue(row.phase)}, {ID: dimensionConnector, Value: textValue(row.connector)},
							}},
							Candidates: []semreg.FactCandidate{{Value: quantityPointer(cmp.Or(row.coefficient, "7"), 0, "unit.ampere"), Quality: quality}},
						})
					}
					cut.Snapshots = append(cut.Snapshots, snapshot)
				}
				return cut
			}
			scopeFor := func(row held) readingScope { return readingScope{row.element, row.phase, row.connector} }
			sources := tc.sources
			if sources == nil {
				sources = []held{own}
			}
			first := eebusruntime.LensResult{ResourceID: own.resource, Facts: []eebusruntime.LensFact{{
				Element: own.element, Phase: own.phase, Connector: own.connector, Value: eebusruntime.LensValue{Kind: "quantity", Coefficient: "7"}, Unit: "unit.ampere",
			}}}
			if tc.second {
				first.Facts = append(first.Facts, first.Facts[0])
				first.Facts[1].Value.Coefficient = "9"
			}
			published := captureFacts(cutOf([]string{"asset-a", "asset-b"}, sources), nil, nil)
			for _, row := range sources[:len(first.Facts)] {
				published.suppliers = map[string][]string{own.resource: append(published.suppliers[own.resource], row.asset)}
			}
			served := retireResult(&first, nil, published, true)
			unavailable := map[resourceReading]struct{}{}
			for _, row := range tc.unavailable {
				unavailable[resourceReading{row.resource, scopeFor(row)}] = struct{}{}
			}
			next := eebusruntime.LensResult{ResourceID: own.resource, MissingElements: tc.missing}
			if tc.cleared {
				next.Facts = []eebusruntime.LensFact{{Element: own.element, Phase: own.phase, Connector: own.connector}}
			}
			kept := retireResult(&next, served, captureFacts(cutOf(tc.captured, tc.now), tc.omitted, unavailable), tc.complete)
			if _, known := kept[scopeFor(own)]; !known || len(kept) != 1 {
				t.Fatalf("known readings %+v", kept)
			}
			if !tc.retired {
				if len(next.Facts) != 0 {
					t.Fatalf("retained reading was cleared: %+v", next.Facts)
				}
				return
			}
			if len(next.Facts) != 1 || next.Facts[0].Value.Kind != "" ||
				(readingScope{next.Facts[0].Element, next.Facts[0].Phase, next.Facts[0].Connector}) != scopeFor(own) {
				t.Fatalf("cleared readings %+v", next.Facts)
			}
		})
	}
}

func TestUnavailableCaptureIsNotAnEmptyCut(t *testing.T) {
	start := cutRef("start", graph.CutComplete)
	for _, tc := range []struct {
		name  string
		serve func(*publicationFeed) semdriver.Changes
		kept  bool
		ends  bool
	}{
		{"capture fails", func(*publicationFeed) semdriver.Changes { return semdriver.Changes{Resync: true} }, true, true},
		{"lens read fails", func(feed *publicationFeed) semdriver.Changes {
			ref := cutRef("mismatched", graph.CutComplete)
			feed.setLens(ref, lensHierarchy, graph.LensResult{Cut: cutRef("mismatched", graph.CutPartial)})
			return semdriver.Changes{Commits: []semdriver.SemanticCut{{Ref: ref}}}
		}, true, false},
		{"empty cut", func(*publicationFeed) semdriver.Changes {
			return semdriver.Changes{Commits: []semdriver.SemanticCut{{Ref: cutRef("empty", graph.CutComplete)}}}
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := &publicationFeed{feedScript: newFeedScript(start), entered: make(chan struct{}), next: make(chan semdriver.Changes)}
			setPublicationPage(feed, start, "49", "51")
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- New(binding, true, nil).StartOutput(ctx, &failedRecapture{publicationFeed: feed}, nil) }()
			await := func() {
				t.Helper()
				select {
				case <-feed.entered:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			await()
			server := publicationEntity(t, device, binding.EntityAddress("inverter")).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
			requirePublicationData(t, server, 49)
			feed.next <- tc.serve(feed)
			if tc.ends {
				if err := <-done; !errors.Is(err, errRecapture) {
					t.Fatalf("output ended with %v", err)
				}
			} else {
				await()
			}
			if present := device.Entity(server.Address().Entity) != nil; present != tc.kept {
				t.Fatalf("inverter served %v, want %v", present, tc.kept)
			}
			if tc.kept {
				requirePublicationData(t, server, 49)
			}
		})
	}
}

var errRecapture = errors.New("capture is unavailable")

type failedRecapture struct {
	*publicationFeed
	captured bool
}

func (feed *failedRecapture) Capture(ctx context.Context, filter semdriver.Filter) (capturedCut, error) {
	if feed.captured {
		return semdriver.SemanticCut{}, errRecapture
	}
	feed.captured = true
	return feed.publicationFeed.Capture(ctx, filter)
}

func TestRetirementNotifiesOnceAndKeepsUnreachedReadings(t *testing.T) {
	const element = "thermal.measurement.outdoor_air_temperature"
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	session := newOutputSession(nil)
	fact := powerFact("thermal", "", "1", "1.0.0")
	fact.Definition.ID, fact.Key.FactID = element, element
	fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.system", Value: textValue("thermal")}}
	fact.Candidates[0].Value = quantityPointer("29315", -2, "unit.kelvin")
	apply := func(name string, reached, held bool) {
		t.Helper()
		ref := cutRef(name, graph.CutComplete)
		if name != "published" {
			ref.NotIncluded = oneGap("asset-unrelated", graph.NotIncludedSourceUnavailable)
		}
		resource := lensResource("thermal", "resource.thermal_system", "asset-thermal")
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{resource}}
		snapshot := semreg.Snapshot{AssetID: "asset-thermal", Resources: []semreg.Resource{resource.Resource}}
		if reached {
			page.Facts = []graph.LensFact{fact}
		}
		if held {
			snapshot.Facts = []semreg.FactEnvelope{{AssetID: "asset-thermal", Key: fact.Key, Candidates: fact.Candidates}}
		}
		script := newFeedScript(ref)
		script.setLens(ref, lensHierarchy, page)
		if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{snapshot}}, session, true); err != nil {
			t.Fatal(err)
		}
	}
	apply("published", true, true)
	entity := publicationEntity(t, device, binding.EntityAddress("thermal"))
	sensor := func() spineapi.FeatureLocalInterface {
		return entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	}
	server := sensor()
	wire := subscribePublication(t, device, server)
	apply("unreached", false, true)
	requirePublicationData(t, server, 20)
	wire.requireFunctions(t)
	apply("ended", false, false)
	requireOneClearing := func() {
		t.Helper()
		if len(wire.commands) != 1 || wire.commands[0].MeasurementListData == nil ||
			len(wire.commands[0].MeasurementListData.MeasurementData) != 1 || wire.commands[0].MeasurementListData.MeasurementData[0].Value != nil {
			t.Fatalf("retirement notifications %+v", wire.commands)
		}
	}
	requireOneClearing()
	values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
	if values == nil || len(values.MeasurementData) != 1 || values.MeasurementData[0].Value != nil || sensor() != nil {
		t.Fatalf("ended outdoor temperature is still served: %+v", values)
	}
	apply("ended again", false, false)
	requireOneClearing()
	if device.Entity(entity.Address().Entity) != entity {
		t.Fatal("retired reading removed its sensor")
	}
	apply("measured again", true, true)
	if restored := sensor(); restored == nil {
		t.Fatal("new outdoor temperature is not served")
	} else {
		requirePublicationData(t, restored, 20)
	}
}

func TestEnergyLensOmissionKeepsTheServedReading(t *testing.T) {
	for _, tc := range []struct {
		name, kind, element, dimension, coefficient, unit string
		exponent                                          int32
		want                                              float64
		source                                            string
		leaves                                            bool
	}{
		{"meter import", "resource.meter", "infrastructure.energy.import", "infrastructure.dimension.meter", "72", "unit.joule", 5, 2000, "asset-target", false},
		{"hot water temperature", "resource.domestic_hot_water", "thermal.measurement.dhw_temperature", "thermal.dimension.dhw", "32315", "unit.kelvin", -2, 50, "asset-target", false},
		{"outdoor temperature from a separate source", "resource.thermal_system", "thermal.measurement.outdoor_air_temperature", "thermal.dimension.system", "29315", "unit.kelvin", -2, 20, "asset-source", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			output := New(binding, true, nil)
			session := newOutputSession(nil)
			fact := powerFact("target", "", "1", "1.0.0")
			fact.AssetID = semreg.AssetID(tc.source)
			fact.Definition.ID = semreg.DefinitionID(tc.element)
			fact.Key.FactID = fact.Definition.ID
			fact.Key.Dimensions = []semreg.Dimension{{ID: semreg.DefinitionID(tc.dimension), Value: textValue("target")}}
			fact.Candidates[0].Value = quantityPointer(tc.coefficient, tc.exponent, tc.unit)
			target := lensResource("target", tc.kind, "asset-target")
			apply := func(name string, measured bool, gaps []graph.NotIncludedAsset) {
				t.Helper()
				ref := cutRef(name, graph.CutComplete)
				page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{target, lensResource("reader", "resource.meter", "asset-reader")}}
				if measured {
					page.Facts = []graph.LensFact{fact}
				}
				energy := graph.LensResult{Cut: ref}
				energy.Cut.NotIncluded = gaps
				script := newFeedScript(ref)
				script.setLens(ref, lensHierarchy, page)
				script.setLens(ref, lensEnergy, energy)
				if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: ref}, session, true); err != nil {
					t.Fatal(err)
				}
			}
			apply("published", true, nil)
			entity := publicationEntity(t, device, binding.EntityAddress("target"))
			server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
			requirePublicationData(t, server, tc.want)
			apply("energy source unavailable", false, oneGap(tc.source, graph.NotIncludedSourceUnavailable))
			if device.Entity(entity.Address().Entity) != entity || entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer) != server {
				t.Fatal("energy omission removed the served address")
			}
			requirePublicationData(t, server, tc.want)
			if !gapReason(output.Reason(), tc.source, "source_unavailable") {
				t.Fatalf("energy omission is not reported: %+v", output.Reason().Omissions)
			}
			apply("ended", false, nil)
			if tc.leaves {
				if device.Entity(entity.Address().Entity) != nil || !binding.EntityPresent("reader") {
					t.Fatal("ended sensor is still served or took the meter with it")
				}
				return
			}
			values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
			if values == nil || len(values.MeasurementData) != 1 || values.MeasurementData[0].Value != nil {
				t.Fatalf("ended reading is still served: %+v", values)
			}
		})
	}
}

func TestEndedCircuitTakesOnlyTheRoomStillBelowIt(t *testing.T) {
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	session := newOutputSession(nil)
	const element = "thermal.room.measurement_air_temperature"
	fact := powerFact("room", "", "1", "1.0.0")
	fact.Definition.ID, fact.Key.FactID = element, element
	fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue("room")}}
	fact.Candidates[0].Value = quantityPointer("29315", -2, "unit.kelvin")
	apply := func(name string, completeness graph.Completeness, parent string) {
		t.Helper()
		ref := cutRef(name, completeness)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{lensResource("room", "resource.room", "asset-room")}, Facts: []graph.LensFact{fact}}
		source := semreg.Snapshot{AssetID: "asset-circuit"}
		if parent != "" {
			circuit := lensResource(parent, "resource.thermal_circuit", "asset-circuit")
			page.Resources = append(page.Resources, circuit)
			page.Relations = []graph.LensRelation{namedRelation(relationCircuitRoom, parent, "room", "asset-circuit")}
			source.Resources = []semreg.Resource{circuit.Resource}
		}
		script := newFeedScript(ref)
		script.setLens(ref, lensHierarchy, page)
		if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{source}}, session, true); err != nil {
			t.Fatal(err)
		}
	}
	requireBelow := func(circuit string) {
		t.Helper()
		if !binding.EntityPresent(circuit) || !binding.EntityPresent("room") || binding.ParentAddress("room") != binding.EntityAddress(circuit) {
			t.Fatalf("room is not below %s", circuit)
		}
		server := publicationEntity(t, device, binding.EntityAddress("room")).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
		requirePublicationData(t, server, 20)
	}
	apply("published", graph.CutComplete, "circuit")
	requireBelow("circuit")
	apply("circuit replaced", graph.CutPartial, "replacement")
	requireBelow("replacement")
	if binding.EntityPresent("circuit") {
		t.Fatal("ended circuit is still served")
	}
	apply("replacement ended", graph.CutPartial, "")
	if binding.EntityPresent("replacement") || binding.EntityPresent("room") {
		t.Fatalf("replacement present %v, room present %v", binding.EntityPresent("replacement"), binding.EntityPresent("room"))
	}
	for _, line := range output.Reason().Resources {
		if line.ResourceID == "room" && line.Announced {
			t.Fatalf("withdrawn room is reported as announced: %+v", line)
		}
	}
}

func TestBatteryChargeRetiresWithTheFactOfItsPack(t *testing.T) {
	charge := func(pack, coefficient string) graph.LensFact {
		fact := powerFact(pack, "", "1", "1.1.0")
		fact.Definition = semreg.DefinitionRef{Pack: storagePack, ID: "storage.state.soc", Version: storagePack.Version}
		fact.Key = semreg.FactKey{PackID: storagePack.ID, PackVersion: storagePack.Version, FactID: fact.Definition.ID,
			Dimensions: []semreg.Dimension{{ID: "storage.dimension.pack", Value: textValue(pack)}}}
		fact.Candidates[0].Value = quantityPointer(coefficient, -1, "unit.ratio")
		return fact
	}
	otherVersion := func(asset string, measured bool) *graph.LensFact {
		fact := charge("pack", "9")
		fact.AssetID, fact.Definition.Version, fact.Definition.Pack.Version, fact.Key.PackVersion = semreg.AssetID(asset), "1.0.0", "1.0.0", "1.0.0"
		if !measured {
			fact.Candidates = nil
		}
		return &fact
	}
	link := func(battery, pack string) graph.LensRelation {
		relation := containsRelation(battery, pack, "asset-link-"+pack)
		relation.Definition, relation.Orientation = batteryPack, graph.OrientationAsCore
		return relation
	}
	resources := []graph.LensResource{
		lensResource("storage", "resource.storage_system", "asset-storage"), lensResource("inverter", "resource.inverter", "asset-inverter"),
		lensResource("battery", "resource.battery", "asset-battery"), lensResource("sibling", "resource.battery", "asset-sibling"),
		lensResource("pack", "resource.battery_pack", "asset-pack"), lensResource("sibling-pack", "resource.battery_pack", "asset-sibling-pack"),
	}
	for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
		for _, tc := range []struct {
			name     string
			omitted  string
			captured bool
			held     bool
			other    *graph.LensFact
			want     *float64
		}{
			{"pack captured without its charge", "asset-unrelated", true, false, nil, nil},
			{"pack captured without its charge and link omitted", "asset-link-pack", true, false, nil, nil},
			{"pack still holds its charge and link omitted", "asset-link-pack", true, true, nil, valuePointer(50)},
			{"pack not captured", "asset-pack", false, false, nil, valuePointer(50)},
			{"pack not captured and another version unavailable", "asset-pack", false, false, otherVersion("asset-battery", false), valuePointer(50)},
			{"link omitted and another version unavailable", "asset-link-pack", true, true, otherVersion("asset-pack", false), valuePointer(50)},
			{"pack holds only another version", "asset-link-pack", true, false, otherVersion("asset-pack", true), nil},
		} {
			t.Run(string(completeness)+"/"+tc.name, func(t *testing.T) {
				node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
				binding := newFeedBinding(t, t.TempDir(), node)
				output := New(binding, true, nil)
				session := newOutputSession(nil)
				apply := func(ref graph.CutRef, packCaptured bool, facts ...graph.LensFact) {
					t.Helper()
					script := newFeedScript(ref)
					script.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref, Resources: resources, Relations: []graph.LensRelation{
						containsRelation("storage", "inverter", "asset-storage"), containsRelation("inverter", "battery", "asset-inverter"),
						containsRelation("inverter", "sibling", "asset-inverter"), link("battery", "pack"), link("sibling", "sibling-pack"),
					}})
					script.setLens(ref, lensEnergy, graph.LensResult{Cut: ref, Resources: resources, Facts: facts})
					cut := semdriver.SemanticCut{Ref: ref}
					for _, resource := range resources {
						if resource.AssetID == "asset-pack" && !packCaptured {
							continue
						}
						snapshot := semreg.Snapshot{AssetID: resource.AssetID, Resources: []semreg.Resource{resource.Resource}}
						for _, fact := range facts {
							if fact.AssetID == resource.AssetID {
								snapshot.Facts = append(snapshot.Facts, semreg.FactEnvelope{AssetID: fact.AssetID, Key: fact.Key, Candidates: fact.Candidates})
							}
						}
						cut.Snapshots = append(cut.Snapshots, snapshot)
					}
					if err := output.applyCut(context.Background(), script, cut, session, true); err != nil {
						t.Fatal(err)
					}
				}
				require := func(step, battery string, want *float64) {
					t.Helper()
					server := publicationEntity(t, device, binding.EntityAddress(battery)).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
					values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
					if values == nil || len(values.MeasurementData) != 1 {
						t.Fatalf("%s: measurements of %s %+v", step, battery, values)
					}
					if want != nil {
						requirePublishedValue(t, values, *want)
					} else if got := values.MeasurementData[0].Value; got != nil {
						t.Fatalf("%s: %s still serves %g", step, battery, got.GetValue())
					}
				}
				apply(cutRef("published", graph.CutComplete), true, charge("pack", "5"), charge("sibling-pack", "7"))
				require("published", "battery", valuePointer(50))
				require("published", "sibling", valuePointer(70))

				ref := cutRef("changed", completeness)
				ref.NotIncluded = oneGap(tc.omitted, graph.NotIncludedSourceUnavailable)
				facts := []graph.LensFact{charge("sibling-pack", "7")}
				if tc.held {
					facts = append(facts, charge("pack", "5"))
				}
				if tc.other != nil {
					facts = append(facts, *tc.other)
				}
				apply(ref, tc.captured, facts...)
				require("changed", "battery", tc.want)
				require("changed", "sibling", valuePointer(70))

				ref = cutRef("measured again", completeness)
				ref.NotIncluded = oneGap("asset-unrelated", graph.NotIncludedSourceUnavailable)
				apply(ref, true, charge("sibling-pack", "7"), charge("pack", "6"))
				require("measured again", "battery", valuePointer(60))
				require("measured again", "sibling", valuePointer(70))
			})
		}
	}
}

func TestEndedHybridInverterTakesItsParentWithIt(t *testing.T) {
	coupling := func(definition semreg.ElementRef, to string, orientation graph.Orientation) graph.LensRelation {
		relation := qualifiedRelation(string(definition.ID), "inverter", to, "asset-inverter", graph.CoreSupplies)
		relation.Definition, relation.Orientation = definition, orientation
		return relation
	}
	sibling := lensResource("sibling", "resource.inverter", "asset-sibling")
	hybrid := []graph.LensResource{lensResource("inverter", "resource.inverter", "asset-inverter"),
		lensResource("array", "resource.pv_array", "asset-inverter"), lensResource("battery", "resource.battery", "asset-battery"), sibling}
	for _, tc := range []struct {
		name     string
		captured bool
	}{{"inverter ended", true}, {"inverter not captured", false}} {
		t.Run(tc.name, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			output := New(binding, true, nil)
			session := newOutputSession(nil)
			apply := func(ref graph.CutRef, resources []graph.LensResource, relations []graph.LensRelation, snapshots ...semreg.Snapshot) {
				t.Helper()
				script := newFeedScript(ref)
				script.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref, Resources: resources})
				script.setLens(ref, lensEnergy, graph.LensResult{Cut: ref, Resources: resources, Relations: relations})
				if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: ref, Snapshots: snapshots}, session, true); err != nil {
					t.Fatal(err)
				}
			}
			apply(cutRef("published", graph.CutComplete), hybrid, []graph.LensRelation{
				coupling(inverterArray, "array", graph.OrientationInverse), coupling(storageCoupling, "battery", graph.OrientationAsCore),
			}, semreg.Snapshot{AssetID: "asset-inverter", Resources: []semreg.Resource{hybrid[0].Resource, hybrid[1].Resource}})
			inverter := publicationEntity(t, device, binding.EntityAddress("inverter")).Address().Entity
			parent := publicationEntity(t, device, binding.EntityAddress(hybridPrefix+"inverter"))
			if parent.EntityType() != model.EntityTypeTypePVESHybrid || binding.ParentAddress("inverter") != binding.EntityAddress(hybridPrefix+"inverter") {
				t.Fatalf("inverter is not below a hybrid: %v", parent.EntityType())
			}

			ref := cutRef("ended", graph.CutPartial)
			var snapshots []semreg.Snapshot
			if tc.captured {
				ref.NotIncluded = oneGap("asset-battery", graph.NotIncludedSourceUnavailable)
				snapshots = []semreg.Snapshot{{AssetID: "asset-inverter"}}
			} else {
				ref.NotIncluded = oneGap("asset-inverter", graph.NotIncludedSourceUnavailable)
			}
			apply(ref, []graph.LensResource{sibling}, nil, snapshots...)
			for name, address := range map[string][]model.AddressEntityType{"inverter": inverter, "hybrid": parent.Address().Entity} {
				if served := device.Entity(address) != nil; served == tc.captured {
					t.Errorf("%s address served %v", name, served)
				}
			}
			if !binding.EntityPresent("sibling") {
				t.Error("sibling inverter left the output")
			}
		})
	}
}

func TestEndedRoomTemperatureStaysEndedWhenItsZoneMoves(t *testing.T) {
	const element = "thermal.room.measurement_air_temperature"
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	session := newOutputSession(nil)
	fact := powerFact("room", "", "1", "1.0.0")
	fact.Definition.ID, fact.Key.FactID = element, element
	fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue("room")}}
	fact.Candidates[0].Value = quantityPointer("29315", -2, "unit.kelvin")
	room := lensResource("room", "resource.room", "asset-room")
	apply := func(name, circuit string, measured bool, omitted ...semreg.AssetID) {
		t.Helper()
		ref := cutRef(name, graph.CutComplete)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{room, lensResource("zone", "resource.zone", "asset-zone"),
			lensResource("first", "resource.thermal_circuit", "asset-first"), lensResource("second", "resource.thermal_circuit", "asset-second")},
			Relations: []graph.LensRelation{namedRelation(relationCircuitZone, circuit, "zone", "asset-zone")}}
		snapshot := semreg.Snapshot{AssetID: "asset-room", Resources: []semreg.Resource{room.Resource}}
		if measured {
			page.Facts = []graph.LensFact{fact}
			page.Relations = append(page.Relations, namedRelation(relationZoneRoom, "zone", "room", "asset-link"))
			snapshot.Facts = []semreg.FactEnvelope{{AssetID: "asset-room", Key: fact.Key, Candidates: fact.Candidates}}
		} else {
			for _, asset := range omitted {
				page.Cut.NotIncluded = append(page.Cut.NotIncluded, graph.NotIncludedAsset{AssetID: asset, Reason: graph.NotIncludedSourceUnavailable})
			}
		}
		script := newFeedScript(ref)
		script.setLens(ref, lensHierarchy, page)
		if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: page.Cut, Snapshots: []semreg.Snapshot{snapshot}}, session, true); err != nil {
			t.Fatal(err)
		}
	}
	served := func() bool {
		server := publicationEntity(t, device, binding.EntityAddress("room")).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
		if server == nil {
			return false
		}
		values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
		return values != nil && len(values.MeasurementData) != 0 && values.MeasurementData[0].Value != nil
	}
	apply("published", "first", true)
	if !served() {
		t.Fatal("room temperature is not served")
	}
	apply("ended", "first", false, "asset-link")
	if served() {
		t.Fatal("ended room temperature is still served")
	}
	apply("moved while the room is not captured", "second", false, "asset-link", "asset-room")
	if binding.ParentAddress("zone") != binding.EntityAddress("second") || !binding.EntityPresent("room") {
		t.Fatal("zone did not move with its room")
	}
	if served() {
		t.Fatal("moving the zone served the ended room temperature again")
	}
}

func valuePointer(value float64) *float64 { return &value }

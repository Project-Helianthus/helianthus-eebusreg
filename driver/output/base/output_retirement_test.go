package base

import (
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
	type held struct{ asset, resource, element, phase, connector string }
	own := held{"asset-a", "inverter", "pv.ac.current", "a", "left"}
	vary := func(change func(*held)) held {
		row := own
		change(&row)
		return row
	}
	other := held{"asset-b", "elsewhere", "pv.ac.current", "a", "left"}
	for _, tc := range []struct {
		name        string
		sources     []held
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
		{name: "one of two sources not captured", sources: []held{own, vary(func(r *held) { r.asset = "asset-b" })}, captured: []string{"asset-a"}},
		{name: "both sources ended it", sources: []held{own, vary(func(r *held) { r.asset = "asset-b" })}, captured: []string{"asset-a", "asset-b"}, retired: true},
		{name: "source never identified", sources: []held{other}, captured: []string{"asset-a", "asset-b"}},
		{name: "lens reports it unavailable", unavailable: []held{own}, retired: true},
		{name: "lens reports another element unavailable", unavailable: []held{vary(func(r *held) { r.element = "pv.ac.voltage" })}},
		{name: "lens reports another phase unavailable", unavailable: []held{vary(func(r *held) { r.phase = "b" })}},
		{name: "lens reports another connector unavailable", unavailable: []held{vary(func(r *held) { r.connector = "right" })}},
		{name: "lens reports another resource unavailable", unavailable: []held{vary(func(r *held) { r.resource = "second" })}},
		{name: "element missing", missing: []string{own.element}, retired: true},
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
						snapshot.Facts = append(snapshot.Facts, semreg.FactEnvelope{
							Key: semreg.FactKey{FactID: semreg.DefinitionID(row.element), Dimensions: []semreg.Dimension{
								{ID: "pv.dimension.inverter", Value: textValue(row.resource)},
								{ID: dimensionPhase, Value: textValue(row.phase)}, {ID: dimensionConnector, Value: textValue(row.connector)},
							}},
							Candidates: []semreg.FactCandidate{{Value: quantityPointer("7", 0, "unit.ampere"), Quality: promotedQuality()}},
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
				Element: own.element, Phase: own.phase, Connector: own.connector, Value: eebusruntime.LensValue{Kind: "quantity", Coefficient: "7"},
			}}}
			served := retireResult(&first, nil, captureFacts(cutOf([]string{"asset-a", "asset-b"}, sources), nil, nil), true)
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

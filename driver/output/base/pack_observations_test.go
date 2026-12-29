package base

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
)

type packValue struct {
	element, unit string
	coefficient   string
	exponent      int32
	unstated      bool
	expired       bool
}

type packShape struct {
	asset  string
	id     string
	values []packValue
}

type packReading struct {
	scope, unit string
	value       float64
	unknown     bool
}

const (
	packCurrent = "storage.pack.current"
	packVoltage = "storage.pack.voltage"
	packPower   = "storage.pack.power"
	packSOC     = "storage.state.soc"
)

// packTransports has one synthetic source for each storage transport. The
// linked source reports two modules, each with a pack of its own, and states no
// direction for the current of the second. The readings are what a peer gets.
func packTransports() ([]packShape, map[string][]packReading) {
	amps, volts := "unit.ampere", "unit.volt"
	return []packShape{
			{asset: "asset:rs485", id: "resource:pack-rs485", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "-1"},
				{element: packVoltage, unit: volts, coefficient: "52"},
				{element: packSOC, unit: "unit.ratio", coefficient: "75", exponent: -2},
				{element: "storage.temperature.pack", unit: "unit.kelvin", coefficient: "29815", exponent: -2},
			}},
			{asset: "asset:can", id: "resource:pack-can", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "7"},
				{element: packVoltage, unit: volts, coefficient: "512", exponent: -1},
				{element: packPower, unit: "unit.watt", coefficient: "3584", exponent: -1},
				{element: "storage.state.soh", unit: "unit.ratio", coefficient: "97", exponent: -2},
			}},
			{asset: "asset:pcs-can", id: "resource:pack-pcs-can", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "-125", exponent: -1},
				{element: packVoltage, unit: volts, coefficient: "531", exponent: -1},
				{element: "storage.state.cycle_count", unit: "unit.one", coefficient: "41"},
			}},
			{asset: "asset:linked-can", id: "resource:pack-linked-can-a", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "32", exponent: -1},
				{element: packVoltage, unit: volts, coefficient: "505", exponent: -1},
			}},
			{asset: "asset:linked-can", id: "resource:pack-linked-can-b", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "-9", unstated: true},
				{element: packVoltage, unit: volts, coefficient: "497", exponent: -1},
			}},
		}, map[string][]packReading{
			"resource:pack-rs485": {
				{scope: "stateOfCharge", unit: "pct", value: 75}, {scope: "dcCurrent", unit: "A", value: -1},
				{scope: "dcVoltage", unit: "V", value: 52}, {scope: "componentTemperature", unit: "degC", value: 25},
			},
			"resource:pack-can": {
				{scope: "stateOfHealth", unit: "pct", value: 97}, {scope: "dcPower", unit: "W", value: 358.4},
				{scope: "dcCurrent", unit: "A", value: 7}, {scope: "dcVoltage", unit: "V", value: 51.2},
			},
			"resource:pack-pcs-can": {
				{scope: "dcCurrent", unit: "A", value: -12.5}, {scope: "dcVoltage", unit: "V", value: 53.1},
				{scope: "loadCycleCount", unit: "1", value: 41},
			},
			"resource:pack-linked-can-a": {
				{scope: "dcCurrent", unit: "A", value: 3.2}, {scope: "dcVoltage", unit: "V", value: 50.5},
			},
			"resource:pack-linked-can-b": {
				{scope: "dcCurrent", unit: "A", unknown: true}, {scope: "dcVoltage", unit: "V", value: 49.7},
			},
		}
}

// packReadFailure answers the energy lens of one pack with an error or a page.
type packReadFailure struct {
	*feedScript
	pack string
	page *graph.LensResult
	err  error
}

func (input *packReadFailure) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	if request.Lens != lensEnergy || string(request.Entry.Resource) != input.pack || (input.page == nil && input.err == nil) {
		return input.feedScript.RetrieveLens(ctx, ref, request)
	}
	if input.err != nil {
		return graph.LensResult{}, input.err
	}
	return *input.page, nil
}

// An unavailable energy lens preserves prior energy readings while the peer
// can still read new composition temperatures. Every cut keeps the sibling
// pack and room setting independent of that failure.
func TestPackReadFailureKeepsUnrelatedSettings(t *testing.T) {
	const failing, sibling, unread = "resource:pack-a", "resource:pack-b", "battery pack lens read failed"
	thermal := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	setTemperature := semreg.DefinitionRef{Pack: thermal, ID: "thermal.room.operation_set_temperature", Version: "1.0.0"}
	setpoint := []semreg.TypedField{{ID: "thermal.room.setpoint_temperature_setpoint", Value: quantityValue("294", 0, "unit.kelvin")}}
	snapshot := settingSnapshot("room", "11", "12", "13", "14", thermal)
	feed := newPackFeed(t)
	input := &packReadFailure{feedScript: newFeedScript(graph.CutRef{}), pack: failing}
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	output := New(newFeedBinding(t, t.TempDir(), node), true, nil)
	t.Cleanup(output.dropState)
	port := &settingPort{}
	session := newOutputSession(port)
	peer := newPackPeer(device)
	// Each reply replaces the resources of the failing pack's complete energy
	// page. The page still has a reading for the pack.
	withoutPack := []graph.LensResource{lensResource(sibling, batteryPackKind, "asset-b")}
	otherKind := []graph.LensResource{lensResource(failing, "resource.battery_module", "asset-a")}
	notCurrent := []graph.LensResource{lensResource(failing, batteryPackKind, "asset-a")}
	notCurrent[0].Resource.State = "superseded"
	address := ""
	for index, step := range []struct {
		name, current, note string
		cut                 semreg.Digest
		reply               []graph.LensResource
		err                 error
		failing, sibling    float64
		silent, unlisted    bool
		captured            bool
		withdrawn           bool
		temperature         int
		wantTemperature     int
		unknownCurrent      bool
	}{
		{name: "first reply without the pack", current: "3", reply: withoutPack, note: unread, sibling: 3},
		{name: "read", current: "4", failing: 4, sibling: 4, temperature: 24, wantTemperature: 24, captured: true},
		{name: "read error", current: "5", err: errors.New("synthetic pack read failure"), note: unread, failing: 4, sibling: 5, temperature: 25, wantTemperature: 25, captured: true},
		{name: "read again", current: "6", failing: 6, sibling: 6, temperature: 26, wantTemperature: 26},
		{name: "page of another cut", current: "7", cut: cutRef("pack-other", graph.CutComplete).CutID, note: unread, failing: 6, sibling: 7, wantTemperature: 26},
		{name: "reply without the pack", current: "8", reply: withoutPack, note: unread, failing: 6, sibling: 8, temperature: 28, wantTemperature: 28},
		{name: "reply with a pack that is not current", current: "9", reply: notCurrent, note: unread, failing: 6, sibling: 9, wantTemperature: 28},
		{name: "reply with another kind", current: "11", reply: otherKind, note: unread, failing: 6, sibling: 11, wantTemperature: 28},
		{name: "reply without resources", current: "12", reply: []graph.LensResource{}, note: unread, failing: 6, sibling: 12, wantTemperature: 28},
		{name: "refreshed", current: "13", failing: 13, sibling: 13, temperature: 33, wantTemperature: 33},
		{name: "valid page omits current", current: "13", silent: true, sibling: 13, temperature: 34, wantTemperature: 34, unknownCurrent: true},
		{name: "pack without a reading", current: "14", silent: true, sibling: 14, withdrawn: true},
		{name: "reading returned", current: "15", failing: 15, sibling: 15},
		{name: "pack no longer listed", current: "16", unlisted: true, sibling: 16, withdrawn: true},
		{name: "listed again", current: "17", failing: 17, sibling: 17},
		{name: "cancelled", current: "18", err: context.Canceled},
	} {
		ref := cutRef("pack-"+step.name, graph.CutComplete)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{
			lensResource(failing, batteryPackKind, "asset-a"), lensResource(sibling, batteryPackKind, "asset-b"),
			lensResource("room", "resource.room", string(snapshot.AssetID)),
		}}
		energy := page
		energy.Facts = []graph.LensFact{
			packLensFact(failing, packCurrent, step.current, 0, "unit.ampere"), packLensFact(sibling, packCurrent, step.current, 0, "unit.ampere"),
		}
		energy.Facts[0].AssetID = "asset-a"
		input.setLens(ref, lensEnergy, energy)
		if step.unlisted {
			page.Resources = page.Resources[1:]
		}
		input.setLens(ref, lensHierarchy, page)
		kelvin := strconv.Itoa(27315 + step.temperature*100)
		if step.temperature != 0 {
			temperature := packLensFact(failing, packTemperature, kelvin, -2, "unit.kelvin")
			temperature.AssetID = "asset-a"
			page.Facts = []graph.LensFact{temperature}
		}
		input.setLens(ref, lensComposition, page)
		input.page, input.err = nil, step.err
		if step.err == nil {
			input.page = &energy
		}
		if step.reply != nil {
			energy.Resources = step.reply
		}
		if step.cut != "" {
			energy.Cut.CutID = step.cut
		}
		if step.silent {
			energy.Facts = energy.Facts[1:]
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if errors.Is(step.err, context.Canceled) {
			cancel()
		}
		cut := semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{snapshot}}
		if step.captured {
			shape := packShape{id: failing, values: []packValue{
				{element: packTemperature, unit: "unit.kelvin", coefficient: kelvin, exponent: -2},
			}}
			if step.err == nil {
				shape.values = append(shape.values, packValue{element: packCurrent, unit: "unit.ampere", coefficient: step.current})
			}
			cut.Snapshots = append(cut.Snapshots, feed.publish(t, "asset-a", []packShape{shape}))
		}
		err := output.applyCut(ctx, input, cut, session, true)
		if !errors.Is(err, ctx.Err()) {
			t.Fatalf("%s: applying the cut returned %v, want %v", step.name, err, ctx.Err())
		}
		if ctx.Err() != nil {
			continue
		}
		_, _, write := session.settingFor("room")
		if write == nil {
			t.Fatalf("%s: the room has no admitted setting", step.name)
		}
		outcome, err := write(ctx, setTemperature, setpoint, operations.Budget{Timeout: time.Second}, "HVACController", "CRHT-sc1")
		if err != nil || outcome.Reply != operations.ReplyACK || len(port.requests) != index+1 {
			t.Fatalf("%s: room write %+v, error %v, %d requests", step.name, outcome, err, len(port.requests))
		}
		reason := output.Reason()
		if reason.Note != step.note || withdrawn(reason, failing) != step.withdrawn {
			t.Fatalf("%s: reason %+v, want note %q and withdrawal %t", step.name, reason, step.note, step.withdrawn)
		}
		want := map[string][]packReading{sibling: {{scope: "dcCurrent", unit: "A", value: step.sibling}}}
		present := output.binding.EntityPresent(failing)
		if present != (step.failing != 0 || step.wantTemperature != 0) {
			t.Fatalf("%s: pack is served: %t", step.name, present)
		}
		if present {
			if step.failing != 0 || step.unknownCurrent {
				want[failing] = append(want[failing], packReading{scope: "dcCurrent", unit: "A", value: step.failing, unknown: step.unknownCurrent})
			}
			if step.wantTemperature != 0 {
				want[failing] = append(want[failing], packReading{scope: "componentTemperature", unit: "degC", value: float64(step.wantTemperature)})
			}
			got := output.binding.EntityAddress(failing)
			if address == "" {
				address = got
			}
			if got != address {
				t.Fatalf("%s: pack moved from %s to %s", step.name, address, got)
			}
		}
		for id, readings := range want {
			entity := publicationEntity(t, device, output.binding.EntityAddress(id))
			requireReadings(t, step.name+" "+id, peer.readings(t, entity), readings)
		}
	}
}

func TestPackTemperatureOnlyWhenEnergyReadFails(t *testing.T) {
	const pack = "resource:temperature-only-pack"
	input := &packReadFailure{feedScript: newFeedScript(graph.CutRef{}), pack: pack}
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	t.Cleanup(output.dropState)
	session := newOutputSession(nil)
	peer := newPackPeer(device)
	for _, step := range []struct {
		name, kelvin string
		celsius      float64
		energy       bool
	}{
		{name: "discover during failure", kelvin: "29815", celsius: 25},
		{name: "refresh during failure", kelvin: "29915", celsius: 26},
		{name: "restore energy page", kelvin: "30015", celsius: 27, energy: true},
	} {
		ref := cutRef(step.name, graph.CutComplete)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{lensResource(pack, batteryPackKind, "asset-a")}}
		input.setLens(ref, lensHierarchy, page)
		energy := page
		energy.Facts = []graph.LensFact{packLensFact(pack, packCurrent, "4", 0, "unit.ampere")}
		input.setLens(ref, lensEnergy, energy)
		page.Facts = []graph.LensFact{packLensFact(pack, "storage.temperature.pack", step.kelvin, -2, "unit.kelvin")}
		input.setLens(ref, lensComposition, page)
		input.err = nil
		if !step.energy {
			input.err = errors.New("synthetic pack read failure")
		}
		if err := output.applyCut(context.Background(), input, semdriver.SemanticCut{Ref: ref}, session, true); err != nil {
			t.Fatalf("%s: applying the cut returned %v", step.name, err)
		}
		want := []packReading{{scope: "componentTemperature", unit: "degC", value: step.celsius}}
		if step.energy {
			want = append([]packReading{{scope: "dcCurrent", unit: "A", value: 4}}, want...)
		}
		requirePacks(t, &packRun{binding: binding, device: device}, peer, map[string][]packReading{pack: want})
	}
}

// Each case changes one part of the identity of the only observation. None of
// them may serve a value or an entity for the pack.
func TestPackObservationRequiresExactIdentity(t *testing.T) {
	const pack = "resource:pack-a"
	for _, tc := range []struct {
		name   string
		mutate func(*graph.LensResource, *graph.LensFact)
		served bool
	}{
		{name: "exact", served: true},
		{name: "resource kind", mutate: func(r *graph.LensResource, _ *graph.LensFact) { r.Resource.Kind = "resource.battery_module" }},
		{name: "resource state", mutate: func(r *graph.LensResource, _ *graph.LensFact) { r.Resource.State = "superseded" }},
		{name: "resource asset", mutate: func(r *graph.LensResource, _ *graph.LensFact) { r.AssetID = "asset-omitted" }},
		{name: "fact asset", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.AssetID = "asset-omitted" }},
		{name: "subject", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Subject = "resource:pack-b" }},
		{name: "definition pack", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.Pack.ID = "helianthus.pack.pv" }},
		{name: "definition pack version", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.Pack.Version = "1.0.0" }},
		{name: "definition element", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.ID = "storage.capacity.remaining" }},
		{name: "definition version", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.Version = "1.0.0" }},
		{name: "key pack", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.PackID = "helianthus.pack.pv" }},
		{name: "key pack version", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.PackVersion = "1.0.0" }},
		{name: "key element", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.FactID = packVoltage }},
		{name: "dimension", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.Dimensions[0].ID = "storage.dimension.module" }},
		{name: "dimension value", mutate: func(_ *graph.LensResource, f *graph.LensFact) {
			f.Key.Dimensions[0].Value = textValue("resource:pack-b")
		}},
		{name: "dimension kind", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.Dimensions[0].Value.Kind = semreg.ValueSymbol }},
		{name: "no dimension", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.Dimensions = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := cutRef("pack-identity", graph.CutComplete)
			ref.NotIncluded = oneGap("asset-omitted", graph.NotIncludedSourceUnavailable)
			resource := lensResource(pack, "resource.battery_pack", "asset-a")
			fact := packLensFact(pack, packCurrent, "4", 0, "unit.ampere")
			if tc.mutate != nil {
				tc.mutate(&resource, &fact)
			}
			page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{resource}}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, page)
			page.Facts = []graph.LensFact{fact}
			script.setLens(ref, lensEnergy, page)
			prepared := mustPrepare(t, script, ref, true)
			result, served := resultByID(prepared.results, pack)
			if served != tc.served {
				t.Fatalf("results = %+v, want served %t", prepared.results, tc.served)
			}
			if !tc.served {
				return
			}
			if result.Family != "battery" || result.ParentResourceID != "" || result.ContainsCited || len(result.Facts) != 1 {
				t.Fatalf("pack result %+v", result)
			}
			got := result.Facts[0]
			if got.Element != packCurrent || got.Pack != pack || got.Unit != "unit.ampere" || got.Value.Coefficient != "4" {
				t.Fatalf("pack observation %+v", got)
			}
			if prepared.assets[pack] != "asset-a" {
				t.Fatalf("pack source %q", prepared.assets[pack])
			}
		})
	}
}

func packLensFact(pack, element, coefficient string, exponent int32, unit string) graph.LensFact {
	fact := powerFact(pack, "", coefficient, "1.1.0")
	fact.AssetID = "asset-source"
	fact.Definition = semreg.DefinitionRef{Pack: storagePack, ID: semreg.DefinitionID(element), Version: storagePack.Version}
	fact.Key = semreg.FactKey{PackID: storagePack.ID, PackVersion: storagePack.Version, FactID: semreg.DefinitionID(element),
		Dimensions: []semreg.Dimension{{ID: "storage.dimension.pack", Value: textValue(pack)}}}
	fact.Candidates[0].Value = quantityPointer(coefficient, exponent, unit)
	return fact
}

// packFeed publishes through the SemReg kernel and answers from its own graph
// lenses, so relations, planes and freshness are the ones SemReg derives.
type packFeed struct {
	*publicationFeed
	store   *graph.CutStore
	catalog *graph.Catalog
	storage semreg.PackValidator
	members map[semreg.Digest][]semreg.Snapshot
}

type packRun struct {
	node    *eebusfacade.OutputNode
	binding *eebusruntime.OutputBinding
	output  *Output
	device  spineapi.DeviceLocalInterface
	feed    *publicationFeed
}

func newPackFeed(t *testing.T) *packFeed {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	feed := &packFeed{
		publicationFeed: &publicationFeed{
			feedScript: newFeedScript(graph.CutRef{}), entered: make(chan struct{}), next: make(chan semdriver.Changes),
		},
		store: graph.NewCutStore(nil), catalog: catalog, members: map[semreg.Digest][]semreg.Snapshot{},
	}
	for _, source := range graph.AcceptedPackMetadata() {
		if source.Validator.Pack() == storagePack {
			feed.storage = source.Validator
		}
	}
	if feed.storage == nil {
		t.Fatal("SemReg has no storage pack at the pinned version")
	}
	return feed
}

func (feed *packFeed) RetrieveLens(_ context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	request.CutID, request.Members, request.NotIncluded = &ref.CutID, feed.members[ref.CutID], ref.NotIncluded
	return graph.RetrieveLens(feed.store, feed.catalog, request, semreg.EvaluationContext{EvaluatedAt: packTime(2000), EvaluateMonotonic: packTick(2000)})
}

// commit publishes every shape from its own source and assembles one cut.
func (feed *packFeed) commit(t *testing.T, completeness graph.Completeness, shapes []packShape, omitted ...string) semdriver.SemanticCut {
	t.Helper()
	assets := map[string][]packShape{}
	for _, shape := range shapes {
		assets[shape.asset] = append(assets[shape.asset], shape)
	}
	var members []semreg.Snapshot
	for asset, owned := range assets {
		members = append(members, feed.publish(t, asset, owned))
	}
	slices.SortFunc(members, func(a, b semreg.Snapshot) int { return cmp.Compare(a.AssetID, b.AssetID) })
	cut, err := graph.AssembleCut(members, feed.catalog, completeness)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.store.Retain(cut, members, feed.catalog); err != nil {
		t.Fatal(err)
	}
	feed.members[cut.ID()] = members
	ref := graph.CutRef{CutID: cut.ID(), Completeness: completeness}
	for _, asset := range omitted {
		ref.NotIncluded = append(ref.NotIncluded, oneGap(asset, graph.NotIncludedSourceUnavailable)...)
	}
	return semdriver.SemanticCut{Ref: ref}
}

func (feed *packFeed) publish(t *testing.T, asset string, packs []packShape) semreg.Snapshot {
	t.Helper()
	source, epoch, generation := semreg.SourceID("source:"+asset), semreg.SourceEpochID("epoch:"+asset), semreg.Uint64("1")
	batch := semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1, BatchID: semreg.BatchID("batch:" + asset), AssetID: semreg.AssetID(asset),
		SourceID: source, SourceEpochID: epoch, DriverGeneration: generation, Sequence: "1", ExpectedSemanticRevision: "0",
		ObservedAt: packTime(1000),
		SourceUpserts: []semreg.SourceDescriptor{{
			SourceID: source, SourceEpochID: epoch, ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: packEvidence(asset), StartedAt: packTime(0), State: semreg.SourceCurrent, Revision: "1",
		}},
		SourceRetirements: []semreg.SourceEpochID{}, FactWithdrawals: []semreg.CandidateID{},
		ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{},
		GenerationFences: []semreg.GenerationFence{}, FactUpserts: []semreg.FactCandidate{},
	}
	class, _ := feed.catalog.ResourceKindClass("resource.battery_pack")
	for _, pack := range packs {
		id, slot, binding := semreg.ResourceID(pack.id), pack.id, semreg.NativeBindingID("binding:"+pack.id)
		batch.ResourceUpserts = append(batch.ResourceUpserts, semreg.Resource{
			ResourceID: id, Kind: "resource.battery_pack", State: semreg.ResourceCurrent, Revision: "1",
			Anchor: semreg.ResourceAnchor{Class: class, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{packEvidence(pack.id)}},
			Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + pack.id), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{packEvidence(pack.id)}},
		})
		batch.BindingUpserts = append(batch.BindingUpserts, semreg.NativeBinding{
			BindingID: binding, AssetID: batch.AssetID, SourceID: source, SourceEpochID: epoch, DriverGeneration: generation,
			NativeResource: packEvidence("native:" + pack.id), State: semreg.BindingCurrent, Revision: "1",
		})
		batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, semreg.IdentityLink{
			AssetID: batch.AssetID, BindingID: binding, State: semreg.LinkQualified,
			Basis: []semreg.EvidenceRef{packEvidence("link:" + pack.id)}, Revision: "1", Resource: &id,
		})
		for _, value := range pack.values {
			candidate := semreg.CandidateID("candidate:" + pack.id + ":" + value.element)
			lens := packLensFact(pack.id, value.element, value.coefficient, value.exponent, value.unit)
			quality := promotedQuality()
			quality.Reasons = []semreg.DefinitionID{}
			if value.unstated {
				quality.Reasons = append(quality.Reasons, semreg.ReasonDirectionUnstated)
			}
			policy := semreg.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000", RetainForNS: "100000", MaxWallUncertaintyNS: "0"}
			if value.expired {
				policy.FreshForNS, policy.RetainForNS = "100", "200"
			}
			batch.FactUpserts = append(batch.FactUpserts, semreg.FactCandidate{
				CandidateID: candidate, Key: lens.Key, Value: lens.Candidates[0].Value, Quality: quality, FreshnessPolicy: policy,
				Times:     semreg.Times{ReceivedAt: packTime(1000), ReceiptMonotonic: packTick(1000), EvaluatedAt: packTime(1000), EvaluateMonotonic: packTick(1000)},
				BindingID: &binding, SourceEpochID: &epoch, DriverGeneration: &generation, Revision: "1",
				Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + string(candidate)), Kind: semreg.OriginNativeObservation,
					SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []semreg.EvidenceRef{packEvidence("origin:" + string(candidate))}},
				Evidence: []semreg.EvidenceRef{packEvidence(string(candidate))},
			})
		}
	}
	slices.SortFunc(batch.FactUpserts, func(a, b semreg.FactCandidate) int { return cmp.Compare(a.CandidateID, b.CandidateID) })
	kernel, err := semreg.NewGraphPublicationKernel(batch.AssetID, feed.catalog, feed.storage)
	if err != nil {
		t.Fatal(err)
	}
	if batch.BatchDigest, err = batch.ComputedDigest(); err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := kernel.Apply(batch, packTick(1000))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func packTime(offset int64) semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(1700000000000000000+offset, 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
}

func packTick(offset int64) semreg.MonotonicPoint {
	return semreg.MonotonicPoint{ClockEpochID: "clock-epoch:synthetic", Nanoseconds: semreg.Uint64(strconv.FormatInt(offset, 10))}
}

func packEvidence(label string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte("pack-observation:" + label))
	return semreg.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone}
}

func (feed *packFeed) start(t *testing.T, cut semdriver.SemanticCut) *packRun {
	t.Helper()
	feed.current = cut
	return startPacks(t, feed, feed.publicationFeed)
}

func startPacks(t *testing.T, input semdriver.SemanticInput, feed *publicationFeed) *packRun {
	t.Helper()
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	run := &packRun{node: node, binding: binding, output: New(binding, true, nil), device: device, feed: feed}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run.output.StartOutput(ctx, input, nil) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	run.settled(t)
	return run
}

func (run *packRun) settled(t *testing.T) {
	t.Helper()
	select {
	case <-run.feed.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("output did not settle the cut")
	}
	if note := run.output.Reason().Note; note != "" {
		t.Fatalf("output note %q", note)
	}
}

func (run *packRun) advance(t *testing.T, cut semdriver.SemanticCut) {
	t.Helper()
	select {
	case run.feed.next <- semdriver.Changes{Commits: []semdriver.SemanticCut{cut}}:
	case <-time.After(10 * time.Second):
		t.Fatal("output did not take the cut")
	}
	run.settled(t)
}

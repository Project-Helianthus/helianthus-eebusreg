//go:build vehicle_peer_fixture && !release

package eebusruntime_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// vehicleFixtureStep limits the start, the stop and each wait for native traffic
// or a publication. The limit starts again only after the step before it has been
// observed to finish, so a missing observation still ends the test.
const vehicleFixtureStep = 55 * time.Second

func TestVehiclePeerFixtureOrdinaryFactory(t *testing.T) {
	factory := driver.NewFactory()
	fixture, err := factory.AttachVehiclePeerFixture("observer")
	if err != nil {
		t.Fatal(err)
	}
	vehicles := []vehicleFixtureAssociation{
		{"resource:vehicle:first", "energy_guard", "EnergyGuard", "overloadProtectionByEvChargingCurrentCurtailment", strings.Repeat("a", 40), []uint{7}, 12, []uint{2, 3}},
		{"resource:vehicle:second", "energy_broker", "EnergyBroker", "coordinatedEvCharging", strings.Repeat("b", 40), []uint{9}, 13, []uint{6, 8}},
		{"resource:vehicle:ungranted", "energy_guard", "EnergyGuard", "overloadProtectionByEvChargingCurrentCurtailment", strings.Repeat("c", 40), []uint{11}, 14, []uint{2, 3}},
	}
	var peers []eebusruntime.OutputVehiclePeer
	for _, v := range vehicles {
		peers = append(peers, eebusruntime.OutputVehiclePeer{Vehicle: v.resource, Role: v.role, RemoteSKI: v.ski, RemoteEntity: v.path})
	}
	raw, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: filepath.Join(t.TempDir(), "state"), Interface: "offline",
		ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"), PairingPolicy: eebusruntime.PairingPolicyClosed,
		OutputVehiclePeers: peers,
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := vehicleFixtureOwner{test: t, batch: vehicleFixtureOwnerBatch(t, vehicles), sessions: make(chan semdriver.Session, 1)}
	observer := vehicleFixtureObserver{Factory: factory, test: t}
	ownerRef := life.Ref{Driver: vehicleFixtureOwnerKind, Instance: "vehicles"}
	observerRef := life.Ref{Driver: driver.Kind, Instance: "observer"}
	grants := make([]runtime.ObservationGrant, 0, 2)
	for _, v := range vehicles[:2] {
		grants = append(grants, runtime.ObservationGrant{
			Owner: ownerRef, Observer: observerRef, Resource: v.resource, Keys: v.keys(), Priority: 10,
			Freshness: semreg.FreshnessPolicy{
				PolicyID: "fresh.fixture", Version: "1.0.0", FreshForNS: "60000000000",
				RetainForNS: "120000000000", MaxWallUncertaintyNS: "1000000000",
			},
		})
	}
	// The synthetic catalog and batch above are built before the limit starts.
	ctx, cancel := context.WithTimeout(context.Background(), vehicleFixtureStep)
	t.Cleanup(cancel)
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "vehicle-peer-fixture", BridgeID: "bridge.vehicle", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{
			{Kind: ownerRef.Driver, Instance: ownerRef.Instance, Enabled: true},
			{Kind: observerRef.Driver, Instance: observerRef.Instance, Enabled: true, Options: raw},
		},
		ObservationGrants: grants,
	}, owner, observer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []life.Ref{ownerRef, observerRef} {
		status, err := site.Snapshot(ref)
		if err != nil || status.ObservedState != life.ObservedRunning {
			t.Fatalf("fixture instance %v did not start: %+v (%v)", ref, status, err)
		}
	}
	feed := newVehicleFixtureFeed(t, ctx, <-owner.sessions)
	first, second, ungranted := vehicles[0], vehicles[1], vehicles[2]
	wrongRole := first
	wrongRole.actor = "EnergyBroker"
	broker := attachVehicleFixturePeer(t, fixture, second)
	brokerReads := waitVehicleFixtureReads(t, broker, second)

	wrongEntity := first
	wrongEntity.path = []uint{8}
	entityPeer := attachVehicleFixturePeer(t, fixture, wrongEntity)
	wrongSKI := first
	wrongSKI.ski = strings.Repeat("d", 40)
	skiPeer := attachVehicleFixturePeer(t, fixture, wrongSKI)
	withoutGrant := attachVehicleFixturePeer(t, fixture, ungranted)
	ungrantedReads := waitVehicleFixtureReads(t, withoutGrant, ungranted)
	assertVehicleFixtureNoTraffic(t, entityPeer)
	assertVehicleFixtureNoTraffic(t, skiPeer)
	disconnectedVehicleFixturePeer(t, entityPeer)
	disconnectedVehicleFixturePeer(t, skiPeer)

	guard := attachVehicleFixturePeer(t, fixture, first)
	guardReads := waitVehicleFixtureReads(t, guard, first)
	if slices.Equal(guardReads[diagnosisHeartbeat].SourceEntity, brokerReads[diagnosisHeartbeat].SourceEntity) {
		t.Fatal("two vehicle associations share the same diagnosis client entity")
	}
	if err := guard.Reply(guardReads[diagnosisHeartbeat].Counter+100, vehicleFixtureHeartbeat(99, "PT4S")); err == nil {
		t.Fatal("reply accepted an uncaptured counter")
	}
	replyVehicleFixture(t, guard, guardReads, 21, "PT4S", "guard-first")
	replyVehicleFixture(t, broker, brokerReads, 31, "PT60S", "broker-first")
	replyVehicleFixture(t, withoutGrant, ungrantedReads, 41, "PT4S", "no-grant")
	feed.waitFacts(t,
		vehicleFixtureWant{first.resource, first.role, "21", "4", "guard-first"},
		vehicleFixtureWant{second.resource, second.role, "31", "60", "broker-first"},
	)

	assertVehicleFixtureNativeEvidence(t, feed.cut, first, 21, "PT4S", "guard-first")
	assertVehicleFixtureNativeEvidence(t, feed.cut, second, 31, "PT60S", "broker-first")

	if err := guard.Notify(broker, brokerReads[diagnosisState].Counter, vehicleFixtureState("wrong-vehicle")); err != nil {
		t.Fatal(err)
	}
	if err := broker.Notify(broker, brokerReads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(32, "PT59S")); err != nil {
		t.Fatal(err)
	}
	feed.waitFacts(t,
		vehicleFixtureWant{first.resource, first.role, "21", "4", "guard-first"},
		vehicleFixtureWant{second.resource, second.role, "32", "59", "broker-first"},
	)

	disconnectedVehicleFixturePeer(t, guard)
	feed.waitFacts(t,
		vehicleFixtureWant{second.resource, second.role, "32", "59", "broker-first"},
	)
	rolePeer := attachVehicleFixturePeer(t, fixture, wrongRole)
	if err := rolePeer.Notify(guard, guardReads[diagnosisState].Counter, vehicleFixtureState("wrong-role")); err != nil {
		t.Fatal(err)
	}
	if err := broker.Notify(broker, brokerReads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(33, "PT58S")); err != nil {
		t.Fatal(err)
	}
	feed.waitFacts(t, vehicleFixtureWant{second.resource, second.role, "33", "58", "broker-first"})
	// Native events are handled in order: the broker's value follows the
	// attachment of the peer with the wrong role.
	assertVehicleFixtureNoTraffic(t, rolePeer)
	disconnectedVehicleFixturePeer(t, rolePeer)

	replacement := attachVehicleFixturePeer(t, fixture, first)
	replacementReads := waitVehicleFixtureReads(t, replacement, first)
	replyVehicleFixture(t, replacement, replacementReads, 51, "PT4S", "guard-replacement")
	feed.waitFacts(t,
		vehicleFixtureWant{first.resource, first.role, "51", "4", "guard-replacement"},
		vehicleFixtureWant{second.resource, second.role, "33", "58", "broker-first"},
	)

	if err := guard.Notify(replacement, replacementReads[diagnosisState].Counter, vehicleFixtureState("stale-generation")); err != nil {
		t.Fatal(err)
	}
	disconnectedVehicleFixturePeer(t, guard)
	if err := replacement.Notify(replacement, replacementReads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(52, "PT3S")); err != nil {
		t.Fatal(err)
	}
	held := []vehicleFixtureWant{
		{first.resource, first.role, "52", "3", "guard-replacement"},
		{second.resource, second.role, "33", "58", "broker-first"},
	}
	feed.waitFacts(t, held...)
	// The broker's next value follows every earlier native event, so a late
	// withdrawal of the replacement is seen before it.
	if err := broker.Notify(broker, brokerReads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(34, "PT57S")); err != nil {
		t.Fatal(err)
	}
	feed.holdFacts(t, held, []vehicleFixtureWant{held[0], {second.resource, second.role, "34", "57", "broker-first"}})
	if got, _, _ := replacement.Traffic(); got != 1 {
		t.Fatalf("replacement subscriptions = %d, want 1", got)
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), vehicleFixtureStep)
	defer cancelClose()
	if err := site.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if err := replacement.Notify(replacement, replacementReads[diagnosisState].Counter, vehicleFixtureState("after-close")); err == nil {
		t.Fatal("fixture accepted traffic after its host stopped")
	}
}

func TestVehiclePeerFixtureFeedRejectsLaterWithdrawal(t *testing.T) {
	first := vehicleFixtureAssociation{resource: "resource:vehicle:first", role: "energy_guard"}
	second := vehicleFixtureAssociation{resource: "resource:vehicle:second", role: "energy_broker"}
	resources := vehicleFixtureOwnerBatch(t, []vehicleFixtureAssociation{first, second, {resource: "resource:vehicle:ungranted"}}).ResourceUpserts
	replacement := vehicleFixtureWant{first.resource, first.role, "52", "3", "guard-replacement"}
	held := []vehicleFixtureWant{replacement, {second.resource, second.role, "33", "58", "broker-first"}}
	want := []vehicleFixtureWant{replacement, {second.resource, second.role, "34", "57", "broker-first"}}
	cut := func(wants ...vehicleFixtureWant) semdriver.SemanticCut {
		snapshot := semreg.Snapshot{Resources: resources}
		for _, published := range wants {
			snapshot.Facts = append(snapshot.Facts, vehicleFixturePublishedFacts(published)...)
		}
		return semdriver.SemanticCut{Snapshots: []semreg.Snapshot{snapshot}}
	}
	for name, tc := range map[string]struct {
		commits []semdriver.SemanticCut
		holds   bool
	}{
		"retained":                       {[]semdriver.SemanticCut{cut(held...), cut(held...), cut(want...)}, true},
		"withdrawn":                      {[]semdriver.SemanticCut{cut(held...), cut(held[1]), cut(want[1])}, false},
		"withdrawn and restored":         {[]semdriver.SemanticCut{cut(held...), cut(held[1]), cut(want...)}, false},
		"withdrawn after the last value": {[]semdriver.SemanticCut{cut(held...), cut(want...), cut(want[1])}, false},
	} {
		t.Run(name, func(t *testing.T) {
			feed := &vehicleFixtureFeed{cut: vehicleFixtureCutOf(cut()), pending: tc.commits}
			feed.before = feed.cut.resources
			feed.waitFacts(t, held...)
			ctx, cancel := context.WithTimeout(context.Background(), vehicleFixtureStep)
			defer cancel()
			if err := feed.followHeldFacts(t, ctx, held, want); (err == nil) != tc.holds {
				t.Fatalf("held facts accepted = %t, want %t: %v", err == nil, tc.holds, err)
			}
		})
	}
}

// A fact or an owned resource can be withdrawn and restored in commits the replay
// no longer has. The latest capture then shows both and proves nothing about them.
func TestVehiclePeerFixtureFeedRejectsReplayGap(t *testing.T) {
	first := vehicleFixtureAssociation{resource: "resource:vehicle:first", role: "energy_guard"}
	second := vehicleFixtureAssociation{resource: "resource:vehicle:second", role: "energy_broker"}
	resources := vehicleFixtureOwnerBatch(t, []vehicleFixtureAssociation{first, second, {resource: "resource:vehicle:ungranted"}}).ResourceUpserts
	held := []vehicleFixtureWant{{first.resource, first.role, "52", "3", "guard-replacement"}}
	want := []vehicleFixtureWant{{first.resource, first.role, "53", "3", "guard-replacement"}}
	cut := func(wants ...vehicleFixtureWant) semdriver.SemanticCut {
		snapshot := semreg.Snapshot{Resources: resources}
		for _, published := range wants {
			snapshot.Facts = append(snapshot.Facts, vehicleFixturePublishedFacts(published)...)
		}
		return semdriver.SemanticCut{Snapshots: []semreg.Snapshot{snapshot}}
	}
	for name, follow := range map[string]func(*testing.T, *vehicleFixtureFeed, context.Context) error{
		"wait": func(t *testing.T, feed *vehicleFixtureFeed, ctx context.Context) error {
			return feed.followFacts(t, ctx, want)
		},
		"hold": func(t *testing.T, feed *vehicleFixtureFeed, ctx context.Context) error {
			return feed.followHeldFacts(t, ctx, held, want)
		},
	} {
		t.Run(name, func(t *testing.T) {
			feed := &vehicleFixtureFeed{input: &vehicleFixtureGapInput{latest: cut(want...)}, cut: vehicleFixtureCutOf(cut(held...))}
			feed.before = feed.cut.resources
			ctx, cancel := context.WithTimeout(context.Background(), vehicleFixtureStep)
			defer cancel()
			if err := follow(t, feed, ctx); !errors.Is(err, errVehicleFixtureReplayGap) {
				t.Fatalf("facts across a replay gap = %v, want %v", err, errVehicleFixtureReplayGap)
			}
		})
	}
}

// vehicleFixtureGapInput has lost every commit before its latest capture.
type vehicleFixtureGapInput struct {
	semdriver.SemanticInput
	latest semdriver.SemanticCut
}

func (input *vehicleFixtureGapInput) Capture(context.Context, semdriver.Filter) (hostCut, error) {
	return input.latest, nil
}

func (*vehicleFixtureGapInput) Resume(context.Context, semdriver.Cursor, semdriver.Filter) (semdriver.Changes, error) {
	return semdriver.Changes{Resync: true}, nil
}

// vehicleFixturePublishedFacts builds the five diagnosis facts of one association.
func vehicleFixturePublishedFacts(want vehicleFixtureWant) []semreg.FactEnvelope {
	binding := semreg.NativeBindingID("binding:" + string(want.vehicle))
	quantity := func(value, unit string) semreg.Value {
		return semreg.Value{Quantity: &semreg.Quantity{Number: fixtureDecimal(value), Unit: semreg.DefinitionID(unit)}}
	}
	values := []semreg.Value{
		quantity(want.counter, "unit.one"), quantity(want.timeout, "unit.second"),
		{Time: &semreg.TimePoint{ClockID: "clock.utc", UnixNanoseconds: "946684821000000000"}},
		{Symbol: &semreg.Symbol{Token: "failure"}}, {Text: &want.code},
	}
	var facts []semreg.FactEnvelope
	for i, key := range (vehicleFixtureAssociation{resource: want.vehicle, role: want.role}).keys() {
		facts = append(facts, semreg.FactEnvelope{Key: key, Candidates: []semreg.FactCandidate{{
			Key: key, Value: &values[i], BindingID: &binding, Evidence: []semreg.EvidenceRef{{}},
			Quality: semreg.Quality{
				Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted,
			},
		}}})
	}
	return facts
}

type vehicleFixtureAssociation struct {
	resource                  semreg.ResourceID
	role, actor, useCase, ski string
	path                      []uint
	feature                   uint
	scenarios                 []uint
}

func (v vehicleFixtureAssociation) keys() []semreg.FactKey {
	const role = "evse.dimension.coordination_peer_role"
	subject := string(v.resource)
	var keys []semreg.FactKey
	for _, field := range []string{"counter", "timeout", "timestamp", "operating_state", "last_error_code"} {
		keys = append(keys, semreg.FactKey{
			PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: semreg.DefinitionID("evse.coordination.peer." + field),
			Dimensions: []semreg.Dimension{
				{ID: role, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: role, Token: v.role, Known: true}}},
				{ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}},
			},
		})
	}
	return keys
}

const vehicleFixtureOwnerKind semdriver.DriverKind = "fixture.vehicle"

const (
	diagnosisHeartbeat = "deviceDiagnosisHeartbeatData"
	diagnosisState     = "deviceDiagnosisStateData"
)

type vehicleFixtureOwner struct {
	test     *testing.T
	batch    semreg.PublicationBatch
	sessions chan semdriver.Session
}

func (vehicleFixtureOwner) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{vehicleFixtureOwnerKind}}
}
func (vehicleFixtureOwner) Plan(c semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: vehicleFixtureOwnerKind, Instance: semdriver.InstanceKey(c.Instance)}}, nil
}
func (owner vehicleFixtureOwner) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return owner, nil
}
func (owner vehicleFixtureOwner) Start(ctx context.Context, session semdriver.Session) (startErr error) {
	defer func() {
		if startErr != nil {
			owner.test.Logf("publish synthetic resources: %v", startErr)
		}
	}()
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Abort(ctx) }()
	if err := tx.Stage(owner.batch); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	owner.sessions <- session
	return nil
}
func (vehicleFixtureOwner) FenceWithdrawal() {}
func (vehicleFixtureOwner) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}

func vehicleFixtureOwnerBatch(t *testing.T, vehicles []vehicleFixtureAssociation) semreg.PublicationBatch {
	t.Helper()
	proof := semreg.EvidenceRef{
		Owner: "owner.test", Kind: "evidence.test", Contract: "test.evidence/v1",
		Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("synthetic vehicles")))),
		Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	resource := func(id, kind string, parent *semreg.ResourceID) semreg.Resource {
		class, ok := catalog.ResourceKindClass(semreg.DefinitionID(kind))
		if !ok {
			t.Fatalf("no class for %s", kind)
		}
		if class == semreg.AnchorEquipment {
			parent = nil
		}
		return semreg.Resource{
			ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind), State: semreg.ResourceCurrent, Revision: "1",
			Anchor: semreg.ResourceAnchor{Class: class, Basis: semreg.AnchorOperatorSlot, Parent: parent, Slot: &id, Evidence: []semreg.EvidenceRef{proof}},
			Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + id), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{proof}},
		}
	}
	relation := func(id string, from, to semreg.ResourceID) semreg.RelationInstance {
		return semreg.RelationInstance{
			Definition: semreg.PackElement(semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}, ID: semreg.DefinitionID(id), Version: "1.0.0"}),
			From:       from, To: to, State: semreg.LinkQualified, Revision: "1", BasisClass: semreg.RelationConfiguration,
			Basis: []semreg.EvidenceRef{proof}, Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + string(from)), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{proof}},
		}
	}
	batch := semreg.PublicationBatch{SourceUpserts: []semreg.SourceDescriptor{{
		ProtocolID: "protocol.fixture", ProfileID: "profile.fixture", ProfileVersion: "1.0.0", State: semreg.SourceCurrent,
		RegistryEvidence: proof, StartedAt: semreg.TimePoint{ClockID: "clock.utc", UnixNanoseconds: "946684800000000000", UncertaintyNS: "0"}, Revision: "1",
	}}}
	station := semreg.ResourceID("resource:station")
	batch.ResourceUpserts = append(batch.ResourceUpserts, resource(string(station), "resource.charging_station", nil))
	for i, v := range vehicles {
		bay := semreg.ResourceID(fmt.Sprintf("resource:evse:%d", i))
		connector := semreg.ResourceID(fmt.Sprintf("resource:connector:%d", i))
		batch.ResourceUpserts = append(batch.ResourceUpserts,
			resource(string(bay), "resource.evse", &station), resource(string(connector), "resource.connector", &bay),
			resource(string(v.resource), "resource.vehicle", nil))
		batch.RelationUpserts = append(batch.RelationUpserts,
			relation("evse.relation.asset_evse", station, bay),
			relation("evse.relation.evse_connector", bay, connector),
			relation("evse.relation.connector_vehicle", connector, v.resource))
	}
	slices.SortFunc(batch.ResourceUpserts, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	slices.SortFunc(batch.RelationUpserts, func(a, b semreg.RelationInstance) int {
		if order := cmp.Compare(a.Definition.ID, b.Definition.ID); order != 0 {
			return order
		}
		if order := cmp.Compare(a.From, b.From); order != 0 {
			return order
		}
		return cmp.Compare(a.To, b.To)
	})
	return batch
}

type vehicleFixtureObserver struct {
	*driver.Factory
	test *testing.T
}

func (adapter vehicleFixtureObserver) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	instance, err := adapter.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	return vehicleFixtureObservationInstance{Instance: instance, test: adapter.test}, nil
}

type vehicleFixtureObservationInstance struct {
	semdriver.Instance
	test *testing.T
}

func (i vehicleFixtureObservationInstance) Start(ctx context.Context, session semdriver.Session) error {
	err := i.Instance.Start(ctx, session)
	if err != nil {
		i.test.Logf("start ordinary eeBUS instance: %v", err)
	}
	return err
}

func attachVehicleFixturePeer(t *testing.T, f *driver.VehiclePeerFixture, v vehicleFixtureAssociation) *driver.VehiclePeerFixturePeer {
	t.Helper()
	p, err := f.Attach(v.ski, v.path, v.feature, v.actor, v.useCase, v.scenarios)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func disconnectedVehicleFixturePeer(t *testing.T, p *driver.VehiclePeerFixturePeer) {
	t.Helper()
	if err := p.Disconnect(); err != nil {
		t.Fatal(err)
	}
}

func waitVehicleFixtureReads(t *testing.T, p *driver.VehiclePeerFixturePeer, v vehicleFixtureAssociation) map[string]driver.VehiclePeerFixtureRead {
	t.Helper()
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), vehicleFixtureStep)
	defer cancel()
	wait := time.NewTicker(5 * time.Millisecond)
	defer wait.Stop()
	for {
		subscriptions, reads, writeBound := p.Traffic()
		if subscriptions == 1 && len(reads) == 2 {
			out := make(map[string]driver.VehiclePeerFixtureRead)
			for _, read := range reads {
				out[read.Function] = read
				if !slices.Equal(read.DestinationEntity, v.path) || read.DestinationFeature != v.feature ||
					len(read.SourceEntity) != 3 || read.SourceFeature == 0 || read.Counter == 0 {
					t.Fatalf("incorrect native diagnosis address or counter: %+v, peer %+v", read, v)
				}
			}
			if writeBound || out[diagnosisHeartbeat].Counter == out[diagnosisState].Counter ||
				!slices.Equal(out[diagnosisHeartbeat].SourceEntity, out[diagnosisState].SourceEntity) ||
				out[diagnosisHeartbeat].SourceFeature != out[diagnosisState].SourceFeature {
				t.Fatalf("mismatched diagnosis reads or existing write binding: %v, write binding %t", reads, writeBound)
			}
			t.Logf("%s diagnosis reads after %v", v.resource, time.Since(began))
			return out
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s diagnosis traffic after %v: %d subscriptions, %v reads, %v", v.resource, time.Since(began), subscriptions, reads, ctx.Err())
		case <-wait.C:
		}
	}
}

func assertVehicleFixtureNoTraffic(t *testing.T, peer *driver.VehiclePeerFixturePeer) {
	t.Helper()
	if subscriptions, reads, writeBound := peer.Traffic(); subscriptions != 0 || len(reads) != 0 || writeBound {
		t.Fatalf("unselected peer got diagnosis traffic: %d subscriptions, %v reads, write binding %t", subscriptions, reads, writeBound)
	}
}

func vehicleFixtureHeartbeat(counter uint64, timeout string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"timestamp":"2000-01-01T00:00:21Z","heartbeatCounter":%d,"heartbeatTimeout":%q}`, counter, timeout))
}
func vehicleFixtureState(code string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"operatingState":"failure","lastErrorCode":%q}`, code))
}

func replyVehicleFixture(t *testing.T, peer *driver.VehiclePeerFixturePeer, reads map[string]driver.VehiclePeerFixtureRead, counter uint64, timeout, code string) {
	t.Helper()
	if err := peer.Reply(reads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(counter, timeout)); err != nil {
		t.Fatal(err)
	}
	if err := peer.Reply(reads[diagnosisState].Counter, vehicleFixtureState(code)); err != nil {
		t.Fatal(err)
	}
}

type vehicleFixtureWant struct {
	vehicle                      semreg.ResourceID
	role, counter, timeout, code string
}

type vehicleFixtureCut struct {
	resources map[semreg.ResourceID]vehicleFixtureOwnedResource
	facts     map[semreg.ResourceID][]semreg.FactCandidate
}

type vehicleFixtureOwnedResource struct {
	asset    semreg.AssetID
	resource semreg.Resource
}

// vehicleFixtureFeed follows the committed cuts one by one. It reads through the
// session of the resource owner: the observer's driver resumes from the latest
// capture of its own session, which a capture by the test would move.
type vehicleFixtureFeed struct {
	input   semdriver.SemanticInput
	cursor  semdriver.Cursor
	pending []semdriver.SemanticCut
	before  map[semreg.ResourceID]vehicleFixtureOwnedResource
	cut     vehicleFixtureCut
}

func newVehicleFixtureFeed(t *testing.T, ctx context.Context, session semdriver.Session) *vehicleFixtureFeed {
	t.Helper()
	feed := &vehicleFixtureFeed{input: session.SemanticInput()}
	feed.capture(t, ctx)
	feed.before = feed.cut.resources
	return feed
}

func (feed *vehicleFixtureFeed) capture(t *testing.T, ctx context.Context) {
	t.Helper()
	cut, err := feed.input.Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	// The zero cursor resumes from the capture just taken.
	feed.cursor, feed.pending, feed.cut = semdriver.Cursor{}, nil, vehicleFixtureCutOf(cut)
}

var errVehicleFixtureReplayGap = errors.New("commits are missing from the replay")

// next waits for the following commit. It returns the end of ctx, or
// errVehicleFixtureReplayGap when the commits after the cursor are not available.
func (feed *vehicleFixtureFeed) next(t *testing.T, ctx context.Context) error {
	t.Helper()
	if len(feed.pending) == 0 {
		changes, err := feed.input.Resume(ctx, feed.cursor, semdriver.Filter{})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			t.Fatal(err)
		}
		if changes.Resync {
			return errVehicleFixtureReplayGap
		}
		feed.cursor, feed.pending = changes.Cursor, changes.Commits
	}
	feed.cut = vehicleFixtureCutOf(feed.pending[0])
	feed.pending = feed.pending[1:]
	return nil
}

func vehicleFixtureCutOf(cut semdriver.SemanticCut) vehicleFixtureCut {
	view := vehicleFixtureCut{resources: make(map[semreg.ResourceID]vehicleFixtureOwnedResource), facts: make(map[semreg.ResourceID][]semreg.FactCandidate)}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			switch resource.Kind {
			case "resource.charging_station", "resource.evse", "resource.connector", "resource.vehicle":
				view.resources[resource.ResourceID] = vehicleFixtureOwnedResource{asset: snapshot.AssetID, resource: resource}
			}
		}
		for _, envelope := range snapshot.Facts {
			if !strings.HasPrefix(string(envelope.Key.FactID), "evse.coordination.peer.") {
				continue
			}
			for _, entry := range envelope.Candidates {
				id := semreg.ResourceID(*entry.Key.Dimensions[1].Value.Text)
				view.facts[id] = append(view.facts[id], entry)
			}
		}
	}
	return view
}

func (feed *vehicleFixtureFeed) waitFacts(t *testing.T, want ...vehicleFixtureWant) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), vehicleFixtureStep)
	defer cancel()
	if err := feed.followFacts(t, ctx, want); err != nil {
		t.Fatal(err)
	}
}

// followFacts checks the ownership in every commit until the wanted facts appear.
// A replay gap is an error: an ownership change in the missing commits would go unseen.
func (feed *vehicleFixtureFeed) followFacts(t *testing.T, ctx context.Context, want []vehicleFixtureWant) error {
	t.Helper()
	began := time.Now()
	last := began
	for commits := 0; ; commits++ {
		feed.assertOwnership(t)
		if vehicleFixtureFactsMatch(t, feed.cut, want) {
			t.Logf("diagnosis cut %v after %d commits in %v", want, commits, time.Since(began))
			return nil
		}
		if err := feed.next(t, ctx); err != nil {
			return fmt.Errorf("diagnosis cut did not converge to %v: %w after %d commits in %v, the last one %v ago; got %s",
				want, err, commits, time.Since(began), time.Since(last), feed.cut)
		}
		last = time.Now()
	}
}

func (feed *vehicleFixtureFeed) assertOwnership(t *testing.T) {
	t.Helper()
	if !reflect.DeepEqual(feed.cut.resources, feed.before) || len(feed.before) != 10 {
		t.Fatalf("diagnosis changed resource ownership: before %d, after %d", len(feed.before), len(feed.cut.resources))
	}
}

func (feed *vehicleFixtureFeed) holdFacts(t *testing.T, held, want []vehicleFixtureWant) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), vehicleFixtureStep)
	defer cancel()
	if err := feed.followHeldFacts(t, ctx, held, want); err != nil {
		t.Fatal(err)
	}
}

// followHeldFacts requires the held facts in every commit until the wanted ones
// replace them, and the wanted ones in every commit already received after that.
// A replay gap is an error: a withdrawal in the missing commits would go unseen.
func (feed *vehicleFixtureFeed) followHeldFacts(t *testing.T, ctx context.Context, held, want []vehicleFixtureWant) error {
	t.Helper()
	reached := false
	for commits := 0; ; commits++ {
		feed.assertOwnership(t)
		if vehicleFixtureFactsMatch(t, feed.cut, want) {
			reached = true
		} else if reached || !vehicleFixtureFactsMatch(t, feed.cut, held) {
			return fmt.Errorf("diagnosis did not hold %v until %v after %d commits: got %s", held, want, commits, feed.cut)
		}
		if reached && len(feed.pending) == 0 {
			return nil
		}
		if err := feed.next(t, ctx); err != nil {
			return fmt.Errorf("diagnosis cut did not reach %v: %w after %d commits; got %s", want, err, commits, feed.cut)
		}
	}
}

// String lists each published diagnosis field with its value.
func (cut vehicleFixtureCut) String() string {
	var fields []string
	for vehicle, facts := range cut.facts {
		for _, fact := range facts {
			value, err := json.Marshal(fact.Value)
			if err != nil {
				value = []byte(err.Error())
			}
			fields = append(fields, fmt.Sprintf("%s %s=%s", vehicle, strings.TrimPrefix(string(fact.Key.FactID), "evse.coordination.peer."), value))
		}
	}
	slices.Sort(fields)
	return fmt.Sprintf("%d fields %v", len(fields), fields)
}

func vehicleFixtureFactsMatch(t *testing.T, cut vehicleFixtureCut, want []vehicleFixtureWant) bool {
	t.Helper()
	if len(cut.facts) != len(want) {
		return false
	}
	bindings := make(map[semreg.NativeBindingID]semreg.ResourceID)
	for _, expected := range want {
		facts := cut.facts[expected.vehicle]
		if len(facts) != 5 {
			return false
		}
		association := vehicleFixtureAssociation{resource: expected.vehicle, role: expected.role}
		keys := association.keys()
		actual := make(map[semreg.DefinitionID]semreg.Value)
		for _, fact := range facts {
			if !slices.ContainsFunc(keys, func(key semreg.FactKey) bool { return reflect.DeepEqual(key, fact.Key) }) ||
				fact.BindingID == nil || len(fact.Evidence) != 1 || fact.Quality.Assertion != semreg.AssertionObserved ||
				fact.Quality.Qualification != semreg.QualificationQualified || fact.Quality.Promotion != semreg.PromotionPromoted {
				t.Fatalf("diagnosis key, evidence or quality is incomplete: %+v", fact)
			}
			if id, exists := bindings[*fact.BindingID]; exists && id != expected.vehicle {
				t.Fatalf("two vehicles share native binding %s", *fact.BindingID)
			}
			bindings[*fact.BindingID] = expected.vehicle
			if fact.Value == nil {
				return false
			}
			actual[fact.Key.FactID] = *fact.Value
		}
		get := func(field string) semreg.Value { return actual[semreg.DefinitionID("evse.coordination.peer."+field)] }
		counter, timeout, timestamp, state, code := get("counter"), get("timeout"), get("timestamp"), get("operating_state"), get("last_error_code")
		if counter.Quantity == nil || counter.Quantity.Unit != "unit.one" || counter.Quantity.Number != (semreg.Decimal{Coefficient: expected.counter}) ||
			timeout.Quantity == nil || timeout.Quantity.Unit != "unit.second" || timeout.Quantity.Number != fixtureDecimal(expected.timeout) ||
			timestamp.Time == nil || timestamp.Time.ClockID != "clock.utc" || timestamp.Time.UnixNanoseconds != "946684821000000000" ||
			state.Symbol == nil || state.Symbol.Token != "failure" || code.Text == nil || *code.Text != expected.code {
			return false
		}
	}
	return true
}

func fixtureDecimal(value string) semreg.Decimal {
	if value == "60" {
		return semreg.Decimal{Coefficient: "6", Exponent10: 1}
	}
	return semreg.Decimal{Coefficient: value}
}

func assertVehicleFixtureNativeEvidence(t *testing.T, cut vehicleFixtureCut, v vehicleFixtureAssociation, counter uint64, timeout, code string) {
	t.Helper()
	digest := func(data json.RawMessage) semreg.Digest {
		wire, err := json.Marshal(struct {
			Route   string
			Partial bool
			Data    json.RawMessage
		}{Route: fmt.Sprintf("%s/%v/%d", v.ski, v.path, v.feature), Data: data})
		if err != nil {
			t.Fatal(err)
		}
		return semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256(wire)))
	}
	wants := map[semreg.DefinitionID]semreg.Digest{
		"evse.coordination.peer.counter":         digest(vehicleFixtureHeartbeat(counter, timeout)),
		"evse.coordination.peer.last_error_code": digest(vehicleFixtureState(code)),
	}
	for _, f := range cut.facts[v.resource] {
		if want, ok := wants[f.Key.FactID]; ok && f.Evidence[0].Digest != want {
			t.Fatalf("native payload evidence for %s/%s = %s, want %s", v.resource, f.Key.FactID, f.Evidence[0].Digest, want)
		}
	}
}

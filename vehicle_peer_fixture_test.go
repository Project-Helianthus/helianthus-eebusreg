//go:build vehicle_peer_fixture && !release

package eebusruntime_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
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

func TestVehiclePeerFixtureOrdinaryFactory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	t.Cleanup(cancel)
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
	owner := vehicleFixtureOwner{test: t, batch: vehicleFixtureOwnerBatch(t, vehicles)}
	observer := vehicleFixtureObserver{Factory: factory, test: t, sessions: make(chan semdriver.Session, 1)}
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
	session := <-observer.sessions
	before := vehicleFixtureCapture(t, ctx, session)
	first, second, ungranted := vehicles[0], vehicles[1], vehicles[2]
	wrongRole := first
	wrongRole.actor = "EnergyBroker"
	broker := attachVehicleFixturePeer(t, fixture, second)
	brokerReads := waitVehicleFixtureReads(t, ctx, broker, second)

	wrongEntity := first
	wrongEntity.path = []uint{8}
	entityPeer := attachVehicleFixturePeer(t, fixture, wrongEntity)
	wrongSKI := first
	wrongSKI.ski = strings.Repeat("d", 40)
	skiPeer := attachVehicleFixturePeer(t, fixture, wrongSKI)
	withoutGrant := attachVehicleFixturePeer(t, fixture, ungranted)
	ungrantedReads := waitVehicleFixtureReads(t, ctx, withoutGrant, ungranted)
	assertVehicleFixtureNoTraffic(t, entityPeer)
	assertVehicleFixtureNoTraffic(t, skiPeer)
	disconnectedVehicleFixturePeer(t, entityPeer)
	disconnectedVehicleFixturePeer(t, skiPeer)

	guard := attachVehicleFixturePeer(t, fixture, first)
	guardReads := waitVehicleFixtureReads(t, ctx, guard, first)
	if slices.Equal(guardReads[diagnosisHeartbeat].SourceEntity, brokerReads[diagnosisHeartbeat].SourceEntity) {
		t.Fatal("two vehicle associations share the same diagnosis client entity")
	}
	if err := guard.Reply(guardReads[diagnosisHeartbeat].Counter+100, vehicleFixtureHeartbeat(99, "PT4S")); err == nil {
		t.Fatal("reply accepted an uncaptured counter")
	}
	replyVehicleFixture(t, guard, guardReads, 21, "PT4S", "guard-first")
	replyVehicleFixture(t, broker, brokerReads, 31, "PT60S", "broker-first")
	replyVehicleFixture(t, withoutGrant, ungrantedReads, 41, "PT4S", "no-grant")
	assertVehicleFixtureFacts(t, ctx, session, before,
		vehicleFixtureWant{first.resource, first.role, "21", "4", "guard-first"},
		vehicleFixtureWant{second.resource, second.role, "31", "60", "broker-first"},
	)

	assertVehicleFixtureNativeEvidence(t, vehicleFixtureCapture(t, ctx, session), first, 21, "PT4S", "guard-first")
	assertVehicleFixtureNativeEvidence(t, vehicleFixtureCapture(t, ctx, session), second, 31, "PT60S", "broker-first")

	if err := guard.Notify(broker, brokerReads[diagnosisState].Counter, vehicleFixtureState("wrong-vehicle")); err != nil {
		t.Fatal(err)
	}
	if err := broker.Notify(broker, brokerReads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(32, "PT59S")); err != nil {
		t.Fatal(err)
	}
	assertVehicleFixtureFacts(t, ctx, session, before,
		vehicleFixtureWant{first.resource, first.role, "21", "4", "guard-first"},
		vehicleFixtureWant{second.resource, second.role, "32", "59", "broker-first"},
	)

	disconnectedVehicleFixturePeer(t, guard)
	assertVehicleFixtureFacts(t, ctx, session, before,
		vehicleFixtureWant{second.resource, second.role, "32", "59", "broker-first"},
	)
	rolePeer := attachVehicleFixturePeer(t, fixture, wrongRole)
	if err := rolePeer.Notify(guard, guardReads[diagnosisState].Counter, vehicleFixtureState("wrong-role")); err != nil {
		t.Fatal(err)
	}
	if err := broker.Notify(broker, brokerReads[diagnosisHeartbeat].Counter, vehicleFixtureHeartbeat(33, "PT58S")); err != nil {
		t.Fatal(err)
	}
	assertVehicleFixtureNoTraffic(t, rolePeer)
	assertVehicleFixtureFacts(t, ctx, session, before, vehicleFixtureWant{second.resource, second.role, "33", "58", "broker-first"})
	disconnectedVehicleFixturePeer(t, rolePeer)

	replacement := attachVehicleFixturePeer(t, fixture, first)
	replacementReads := waitVehicleFixtureReads(t, ctx, replacement, first)
	replyVehicleFixture(t, replacement, replacementReads, 51, "PT4S", "guard-replacement")
	assertVehicleFixtureFacts(t, ctx, session, before,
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
	assertVehicleFixtureFacts(t, ctx, session, before,
		vehicleFixtureWant{first.resource, first.role, "52", "3", "guard-replacement"},
		vehicleFixtureWant{second.resource, second.role, "33", "58", "broker-first"},
	)
	if got, _, _ := replacement.Traffic(); got != 1 {
		t.Fatalf("replacement subscriptions = %d, want 1", got)
	}
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replacement.Notify(replacement, replacementReads[diagnosisState].Counter, vehicleFixtureState("after-close")); err == nil {
		t.Fatal("fixture accepted traffic after its host stopped")
	}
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
	test  *testing.T
	batch semreg.PublicationBatch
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
	return tx.Commit(ctx)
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
	test     *testing.T
	sessions chan semdriver.Session
}

func (adapter vehicleFixtureObserver) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	instance, err := adapter.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	return vehicleFixtureObservationInstance{Instance: instance, test: adapter.test, sessions: adapter.sessions}, nil
}

type vehicleFixtureObservationInstance struct {
	semdriver.Instance
	test     *testing.T
	sessions chan semdriver.Session
}

func (i vehicleFixtureObservationInstance) Start(ctx context.Context, session semdriver.Session) error {
	if err := i.Instance.Start(ctx, session); err != nil {
		i.test.Logf("start ordinary eeBUS instance: %v", err)
		return err
	}
	i.sessions <- session
	return nil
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

func waitVehicleFixtureReads(t *testing.T, ctx context.Context, p *driver.VehiclePeerFixturePeer, v vehicleFixtureAssociation) map[string]driver.VehiclePeerFixtureRead {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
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
			return out
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s diagnosis traffic: %d subscriptions, %v reads, %v", v.resource, subscriptions, reads, ctx.Err())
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

func vehicleFixtureCapture(t *testing.T, ctx context.Context, session semdriver.Session) vehicleFixtureCut {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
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

func assertVehicleFixtureFacts(t *testing.T, ctx context.Context, session semdriver.Session, before vehicleFixtureCut, want ...vehicleFixtureWant) {
	t.Helper()
	limit := time.NewTimer(10 * time.Second)
	defer limit.Stop()
	check := time.NewTicker(5 * time.Millisecond)
	defer check.Stop()
	for {
		cut := vehicleFixtureCapture(t, ctx, session)
		if !reflect.DeepEqual(cut.resources, before.resources) || len(before.resources) != 10 {
			t.Fatalf("diagnosis changed resource ownership: before %d, after %d", len(before.resources), len(cut.resources))
		}
		if vehicleFixtureFactsMatch(t, cut, want) {
			return
		}
		select {
		case <-limit.C:
			t.Fatalf("diagnosis cut did not converge to %v: got %+v", want, cut.facts)
		case <-check.C:
		}
	}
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

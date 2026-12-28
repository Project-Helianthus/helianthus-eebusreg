package outputpeer

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestVehiclePeerDiagnosisPublishesThroughManagedHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const first semreg.ResourceID = "resource:vehicle:first"
	const second semreg.ResourceID = "resource:vehicle:second"
	session := openFixtureObserver(t, ctx, first, second)
	publisher := NewPublisher(session.(semdriver.ObservationSession))
	counterValue := func(value string) Value {
		return Value{Field: "counter", Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: value}, Unit: "unit.one"}}}
	}
	event := Observation{Role: "cem", Route: "fixture-peer/1/5", Values: []Value{counterValue("23")}, Payload: []byte(`{"heartbeatCounter":23}`)}
	event.Role = "energy_guard"
	if err := publisher.publish(ctx, second, event); err == nil {
		t.Fatal("second vehicle accepted an ungranted peer role")
	}
	event.Role = "cem"
	event.Connection = "connection-first"
	if err := publisher.publish(ctx, first, event); err != nil {
		t.Fatal(err)
	}
	state := Value{Field: "operating_state", Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: vehiclePeerElement + "operating_state", Token: "failure", Known: true}}}
	code := "fixture"
	event.Values = []Value{state, {Field: "last_error_code", Value: semreg.Value{Kind: semreg.ValueText, Text: &code}}}
	event.Payload = []byte(`{"operatingState":"failure","lastErrorCode":"fixture"}`)
	if err := publisher.publish(ctx, first, event); err != nil {
		t.Fatal(err)
	}
	event.Values = []Value{state}
	event.Payload = []byte(`{"operatingState":"failure"}`)
	event.Partial = true
	if err := publisher.publish(ctx, first, event); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 3})
	event.Partial = false
	event.Absent = []string{"last_error_code"}
	if err := publisher.publish(ctx, first, event); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 2})
	other := Observation{Role: "cem", Connection: "connection-second", Route: "fixture-peer/2/5", Values: []Value{counterValue("47")}, Payload: []byte(`{"heartbeatCounter":47}`)}
	if err := publisher.publish(ctx, second, other); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 2, second: 1})
	successor := Observation{
		Role: "cem", Connection: "successor-first", Route: "fixture-peer/1/5",
		Values: []Value{counterValue("67")}, Payload: []byte(`{"heartbeatCounter":67}`),
	}
	if err := publisher.publish(ctx, first, successor); err != nil {
		t.Fatal(err)
	}
	if err := publisher.publish(ctx, first, Observation{Role: "cem", Connection: "connection-first", Ended: true}); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 1, second: 1})
	if publisher.Current(first, "cem", "connection-first", successor.Route, "counter") ||
		publisher.Current(first, "cem", successor.Connection, successor.Route, "operating_state") ||
		!publisher.Current(first, "cem", successor.Connection, successor.Route, "counter") {
		t.Fatal("successor qualified a predecessor field or lost its own field")
	}
	if err := publisher.publish(ctx, first, Observation{Role: "cem", Connection: "successor-first", Ended: true}); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{second: 1})
	renewed := successor
	renewed.Connection = "connection-renewed"
	renewed.Route = "fixture-peer/1/9"
	if err := publisher.publish(ctx, first, renewed); err != nil {
		t.Fatal(err)
	}
	renewed.Route = successor.Route
	if err := publisher.publish(ctx, first, renewed); err != nil {
		t.Fatal(err)
	}
	renewed.Values = []Value{{Field: "last_error_code", Value: semreg.Value{Kind: semreg.ValueText, Text: &code}}}
	renewed.Payload = []byte(`{"lastErrorCode":"fixture"}`)
	if err := publisher.publish(ctx, first, renewed); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 2, second: 1})
	renewed.Values = []Value{
		{Field: "timestamp", Value: semreg.Value{Kind: semreg.ValueTime, Time: &semreg.TimePoint{ClockID: "clock.utc", UnixNanoseconds: "1767323045000000000", UncertaintyNS: "0"}}},
		{Field: "timeout", Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "4"}, Unit: "unit.second"}}},
	}
	renewed.Payload = []byte(`{"timestamp":"2026-01-02T03:04:05Z","heartbeatTimeout":"PT4S"}`)
	if err := publisher.publish(ctx, first, renewed); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 4, second: 1})
	renewed.Values = []Value{counterValue("68")}
	renewed.Absent = []string{"timestamp", "timeout"}
	renewed.Payload = []byte(`{"timestamp":"PT1S","heartbeatTimeout":"PT5S","heartbeatCounter":68}`)
	if err := publisher.publish(ctx, first, renewed); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 2, second: 1})
	if publisher.Current(first, "cem", renewed.Connection, renewed.Route, "timestamp", "counter", "timeout") {
		t.Fatal("unexpressible native values kept the previous qualified heartbeat")
	}
	empty := Observation{Role: "cem", Connection: renewed.Connection, Route: "fixture-peer/1/9", Partial: true, Payload: []byte(`{}`)}
	if err := publisher.publish(ctx, first, empty); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{second: 1})
	if err := publisher.publish(ctx, first, renewed); err != nil {
		t.Fatal(err)
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 1, second: 1})
}

func openFixtureObserver(t *testing.T, ctx context.Context, first, second semreg.ResourceID) semdriver.Session {
	t.Helper()
	return openGrantedFixtureObserver(t, ctx, map[semreg.ResourceID][]semreg.FactKey{
		first:  fixtureDiagnosisKeys(first, "cem", "counter", "operating_state", "last_error_code", "timestamp", "timeout"),
		second: fixtureDiagnosisKeys(second, "cem", "counter"),
	})
}

func fixtureDiagnosisKeys(resource semreg.ResourceID, role string, fields ...string) []semreg.FactKey {
	keys := make([]semreg.FactKey, 0, len(fields))
	subject := string(resource)
	const roleDimension = "evse.dimension.coordination_peer_role"
	for _, field := range fields {
		keys = append(keys, semreg.FactKey{
			PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: semreg.DefinitionID("evse.coordination.peer." + field),
			Dimensions: []semreg.Dimension{
				{ID: roleDimension, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: roleDimension, Token: role, Known: true}}},
				{ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}},
			},
		})
	}
	return keys
}

// openGrantedFixtureObserver can replace the observer's first publication of
// its own source.
func openGrantedFixtureObserver(t *testing.T, ctx context.Context, keys map[semreg.ResourceID][]semreg.FactKey,
	announce ...func(context.Context, semdriver.Session) error,
) semdriver.Session {
	t.Helper()
	resources := make([]semreg.ResourceID, 0, len(keys))
	var grants []runtime.ObservationGrant
	// Either fixture instance may start first. Keep each initial publication
	// intact while the host accepts ownership of the two sources.
	var initial sync.Mutex
	publishInitial := func(ctx context.Context, session semdriver.Session, ids ...semreg.ResourceID) error {
		initial.Lock()
		defer initial.Unlock()
		return publishFixtureVehicles(ctx, session, ids...)
	}
	owner := peerFixtureFactory{kind: "fixture.vehicle", start: func(ctx context.Context, session semdriver.Session) error {
		return publishInitial(ctx, session, resources...)
	}}
	sessions := make(chan semdriver.Session, 1)
	observer := peerFixtureFactory{kind: "fixture.observer", start: func(ctx context.Context, session semdriver.Session) error {
		if len(announce) > 0 {
			initial.Lock()
			defer initial.Unlock()
			if err := announce[0](ctx, session); err != nil {
				return err
			}
		} else if err := publishInitial(ctx, session); err != nil {
			return err
		}
		sessions <- session
		return nil
	}}

	policy := semreg.FreshnessPolicy{PolicyID: "fresh.fixture", Version: "1.0.0", FreshForNS: "60000000000", RetainForNS: "120000000000", MaxWallUncertaintyNS: "1000000000"}
	for resource, resourceKeys := range keys {
		resources = append(resources, resource)
		grants = append(grants, runtime.ObservationGrant{
			Owner: life.Ref{Driver: owner.kind, Instance: "vehicles"}, Observer: life.Ref{Driver: observer.kind, Instance: "peers"},
			Resource: resource, Keys: resourceKeys, Priority: 10, Freshness: policy,
		})
	}
	slices.Sort(resources)
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "vehicle-peer-fixture", BridgeID: "bridge.vehicle", StateDir: t.TempDir(),
		Instances:         []host.InstanceConfig{{Kind: owner.kind, Instance: "vehicles", Enabled: true}, {Kind: observer.kind, Instance: "peers", Enabled: true}},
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
	for _, ref := range []life.Ref{{Driver: owner.kind, Instance: "vehicles"}, {Driver: observer.kind, Instance: "peers"}} {
		status, err := site.Snapshot(ref)
		if err != nil || status.ObservedState != life.ObservedRunning {
			t.Fatalf("diagnosis fixture instance %v did not start: %+v (%v)", ref, status, err)
		}
	}

	var session semdriver.Session
	select {
	case session = <-sessions:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return session
}

type peerFixtureFactory struct {
	kind  semdriver.DriverKind
	start func(context.Context, semdriver.Session) error
}

func (f peerFixtureFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{f.kind}}
}
func (f peerFixtureFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: f.kind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}
func (f peerFixtureFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return f, nil
}
func (f peerFixtureFactory) Start(ctx context.Context, session semdriver.Session) error {
	return f.start(ctx, session)
}
func (peerFixtureFactory) FenceWithdrawal() {}
func (peerFixtureFactory) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}

func publishFixtureVehicles(ctx context.Context, session semdriver.Session, ids ...semreg.ResourceID) error {
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Abort(ctx) }()
	proof, err := peerDiagnosisEvidence("synthetic vehicles")
	if err != nil {
		return err
	}
	batch := semreg.PublicationBatch{SourceUpserts: []semreg.SourceDescriptor{{
		ProtocolID: "protocol.fixture", ProfileID: "profile.fixture", ProfileVersion: "1.0.0", State: semreg.SourceCurrent,
		RegistryEvidence: proof, StartedAt: semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(time.Now().UnixNano(), 10)), ClockID: "clock.utc", UncertaintyNS: "0"}, Revision: "1",
	}}}
	for _, id := range ids {
		slot := string(id)
		batch.ResourceUpserts = append(batch.ResourceUpserts, semreg.Resource{
			ResourceID: id, Kind: "resource.vehicle", State: semreg.ResourceCurrent, Revision: "1",
			Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{proof}},
			Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + slot), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{proof}},
		})
	}
	if err := tx.Stage(batch); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func assertFixturePeerFacts(t *testing.T, ctx context.Context, session semdriver.Session, want map[semreg.ResourceID]int) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	count := make(map[semreg.ResourceID]int)
	for _, snapshot := range cut.Snapshots {
		for _, fact := range snapshot.Facts {
			scope := fact.Key.Dimensions[1].Value.Text
			if scope == nil {
				t.Fatalf("unscoped peer fact: %+v", fact.Key)
			}
			count[semreg.ResourceID(*scope)]++
		}
	}
	if !maps.Equal(count, want) {
		t.Fatalf("got %v published peer fields, want %v", count, want)
	}
}

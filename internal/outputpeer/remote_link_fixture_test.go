package outputpeer_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	linkFixtureNative = "device.native"
	linkFixtureUnit   = "device.unit"
)

var linkFixtureSKI = strings.Repeat("c", 40)

func linkFixtureRemote(device, ski, current string) inbound.Remote {
	reading := func(field, text, unit, phase string) inbound.Reading {
		return inbound.Reading{Field: field, Phase: phase, Text: text, Unit: unit, Rank: "producer", Carrier: "notify", Generation: 4, ObservedUnix: time.Now().UnixNano()}
	}
	return inbound.Remote{
		Device: device, SKI: ski, Ready: true, Generation: 4,
		Entities: []inbound.Entity{{Type: "EVSE", Address: []uint64{1}, Readings: []inbound.Reading{
			reading("deviceName", "synthetic-"+device, "", ""),
			reading("operatingState", "normalOperation", "", ""),
			reading("currentPerPhase", current, "A", "a"),
			reading("powerPerPhase", current+"00", "W", "a"),
		}}},
	}
}

type linkFixtureInstance struct {
	publisher *inbound.Publisher
	session   semdriver.Session
	err       error // why the instance did not start
}

type linkFixtureFactory struct {
	kind     semdriver.DriverKind
	remote   inbound.Remote
	links    []inbound.Link
	recorder *linkRecorder
	initial  *sync.Mutex
	started  chan linkFixtureInstance
}

func (f linkFixtureFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{f.kind}}
}

func (f linkFixtureFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: f.kind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (f linkFixtureFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return f, nil
}

func (f linkFixtureFactory) Start(ctx context.Context, session semdriver.Session) error {
	identity := fixtureIdentity{session.(semdriver.ResourceIdentitySession).ResourceIdentity()}
	scope := identity.Scope()
	if observer, ok := session.(semdriver.ObservationSession); ok {
		session = fixtureObservationSession{observer, identity}
	}
	publisher, err := inbound.New(inbound.Scope{Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge)})
	if err != nil {
		f.started <- linkFixtureInstance{err: err}
		return err
	}
	publisher.SetLinks(f.links, nil, func(ctx context.Context, publication semdriver.ObservationPublication, root semdriver.NodeRef,
		resource semreg.ResourceID, batch semreg.PublicationBatch, declare *semreg.NativeBinding,
	) error {
		return eebusfacade.CommitObservation(ctx, recordingPublication{publication, f.recorder}, root, resource, batch, declare)
	})
	if f.kind == "fixture.charger" {
		session = recordingSession{session, identity, f.recorder}
	}
	f.initial.Lock()
	defer f.initial.Unlock()
	_, err = publisher.Apply(ctx, session, []inbound.Remote{f.remote})
	// Never blocks: a host can start a failed instance again after the test has
	// stopped waiting.
	select {
	case f.started <- linkFixtureInstance{publisher: publisher, session: session, err: err}:
	default:
	}
	return err
}

func (linkFixtureFactory) FenceWithdrawal() {}

func (linkFixtureFactory) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}

type linkFixtureSite struct {
	t            *testing.T
	ctx          context.Context
	site         *host.Site
	native, unit linkFixtureInstance
	natives      <-chan linkFixtureInstance
	recorder     *linkRecorder
}

// openLinkFixture takes the paired unit's observation; without one the unit is
// not plugged in.
func openLinkFixture(t *testing.T, stateDir string, links []inbound.Link, grants []runtime.ObservationGrant, observed ...inbound.Remote) *linkFixtureSite {
	t.Helper()
	return openLinkFixtureWithClock(t, stateDir, links, grants, nil, observed...)
}

type linkFixtureClock struct {
	now atomic.Int64
}

func (c *linkFixtureClock) Now() time.Time                       { return time.Unix(0, c.now.Load()) }
func (*linkFixtureClock) Sample() (uint64, error)                { return 1, nil }
func (*linkFixtureClock) Anchor(uint64) ([]byte, error)          { return []byte{1}, nil }
func (*linkFixtureClock) Elapsed([]byte, uint64) (uint64, error) { return 0, nil }

func openLinkFixtureWithClock(t *testing.T, stateDir string, links []inbound.Link, grants []runtime.ObservationGrant, clock *linkFixtureClock, observed ...inbound.Remote) *linkFixtureSite {
	t.Helper()
	remote := linkFixtureRemote(linkFixtureUnit, linkFixtureSKI, "11")
	if len(observed) > 0 {
		remote = observed[0]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	initial, recorder := new(sync.Mutex), &linkRecorder{}
	native := linkFixtureFactory{kind: "fixture.charger", recorder: recorder, remote: linkFixtureRemote(linkFixtureNative, "synthetic-native", "10"), initial: initial, started: make(chan linkFixtureInstance, 1)}
	unit := linkFixtureFactory{kind: "fixture.unit", recorder: recorder, remote: remote, links: links, initial: initial, started: make(chan linkFixtureInstance, 1)}
	config := host.Config{
		InstallationKey: "remote-link-fixture", BridgeID: "bridge.link", StateDir: stateDir,
		Instances:         []host.InstanceConfig{{Kind: native.kind, Instance: "wallbox", Enabled: true}, {Kind: unit.kind, Instance: "paired", Enabled: true}},
		ObservationGrants: grants,
	}
	if clock != nil {
		config.Clock = clock
	}
	site, err := host.Open(ctx, config, native, unit)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &linkFixtureSite{t: t, ctx: ctx, site: site, recorder: recorder, natives: native.started}
	t.Cleanup(fixture.close)
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	for _, wait := range []struct {
		from chan linkFixtureInstance
		to   *linkFixtureInstance
	}{{native.started, &fixture.native}, {unit.started, &fixture.unit}} {
		select {
		case *wait.to = <-wait.from:
			if wait.to.err != nil {
				t.Fatalf("a fixture instance did not start: %v", wait.to.err)
			}
		case <-ctx.Done():
			t.Fatal("a fixture instance did not start")
		}
	}
	fixture.unit.publisher.SyncLinks(ctx, fixture.unit.session)
	return fixture
}

func (f *linkFixtureSite) close() {
	if f.site == nil {
		return
	}
	if err := f.site.Close(context.Background()); err != nil {
		f.t.Error(err)
	}
	f.site = nil
}

type linkFixtureGraph struct {
	resources map[semreg.ResourceID]semreg.Resource
	facts     []semreg.FactEnvelope
}

func (f *linkFixtureSite) graph() linkFixtureGraph {
	f.t.Helper()
	cut, err := f.site.Tree().SemanticInput(semdriver.Filter{}).Capture(f.ctx, semdriver.Filter{})
	if err != nil {
		f.t.Fatal(err)
	}
	graph := linkFixtureGraph{resources: map[semreg.ResourceID]semreg.Resource{}}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if resource.State == semreg.ResourceCurrent {
				graph.resources[resource.ResourceID] = resource
			}
		}
		graph.facts = append(graph.facts, snapshot.Facts...)
	}
	return graph
}

func (g linkFixtureGraph) device(device string) []semreg.ResourceID {
	var out []semreg.ResourceID
	for id, resource := range g.resources {
		if slot := resource.Anchor.Slot; slot != nil && (*slot == "device/"+device || strings.HasPrefix(*slot, "device/"+device+"/")) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (g linkFixtureGraph) observed() []semreg.ResourceID {
	var out []semreg.ResourceID
	for id, resource := range g.resources {
		if resource.Anchor.Basis == semreg.AnchorNativeSlot {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (g linkFixtureGraph) resource(t *testing.T, device, kind string) semreg.ResourceID {
	t.Helper()
	for _, id := range g.device(device) {
		if string(g.resources[id].Kind) == kind {
			return id
		}
	}
	t.Fatalf("no %s of %s", kind, device)
	return ""
}

func linkFactSubject(key semreg.FactKey) semreg.ResourceID {
	for _, dimension := range key.Dimensions {
		if dimension.Value.Text != nil {
			return semreg.ResourceID(*dimension.Value.Text)
		}
	}
	return ""
}

func (g linkFixtureGraph) keys(resource semreg.ResourceID) []semreg.FactKey {
	var keys []semreg.FactKey
	for _, envelope := range g.facts {
		if linkFactSubject(envelope.Key) == resource {
			keys = append(keys, envelope.Key)
		}
	}
	return keys
}

func (g linkFixtureGraph) values(resource semreg.ResourceID, fact semreg.DefinitionID) []string {
	var values []string
	for _, envelope := range g.facts {
		if envelope.Key.FactID != fact || linkFactSubject(envelope.Key) != resource {
			continue
		}
		for _, candidate := range envelope.Candidates {
			switch {
			case candidate.Value == nil:
			case candidate.Value.Quantity != nil:
				values = append(values, candidate.Value.Quantity.Number.Coefficient+"e"+string(rune('0'+candidate.Value.Quantity.Number.Exponent10)))
			case candidate.Value.Text != nil:
				values = append(values, *candidate.Value.Text)
			case candidate.Value.Symbol != nil:
				values = append(values, candidate.Value.Symbol.Token)
			}
		}
	}
	slices.Sort(values)
	return values
}

func linkFixtureGrant(resource semreg.ResourceID, priority int32, keys []semreg.FactKey) runtime.ObservationGrant {
	return runtime.ObservationGrant{
		Owner: life.Ref{Driver: "fixture.charger", Instance: "wallbox"}, Observer: life.Ref{Driver: "fixture.unit", Instance: "paired"},
		Resource: resource, Keys: keys, Priority: priority,
		Freshness: semreg.FreshnessPolicy{PolicyID: "fresh.link", Version: "1.0.0", FreshForNS: "60000000000", RetainForNS: "120000000000", MaxWallUncertaintyNS: "1000000000"},
	}
}

func linkStates(statuses []inbound.LinkStatus) map[string]string {
	states := map[string]string{}
	for _, status := range statuses {
		key := status.Resource
		if key == "" {
			key = status.Level + "/" + status.Phase
		}
		states[key] = status.State
	}
	return states
}

type linkFixtureWorld struct {
	stateDir                          string
	station, evse, connector, phaseID semreg.ResourceID
	links                             []inbound.Link
	grants                            []runtime.ObservationGrant
	native, own                       []semreg.ResourceID
}

func newLinkWorld(t *testing.T, priority int32) linkFixtureWorld {
	t.Helper()
	world := linkFixtureWorld{stateDir: t.TempDir()}
	fixture := openLinkFixture(t, t.TempDir(), nil, nil)
	graph := fixture.graph()
	fixture.close()
	world.station = graph.resource(t, linkFixtureNative, "resource.charging_station")
	world.evse = graph.resource(t, linkFixtureNative, "resource.evse")
	world.connector = graph.resource(t, linkFixtureNative, "resource.connector")
	world.phaseID = graph.resource(t, linkFixtureNative, "resource.phase")
	for resource, phase := range map[semreg.ResourceID]string{world.evse: "", world.connector: "", world.phaseID: "a"} {
		world.links = append(world.links, inbound.Link{SKI: linkFixtureSKI, Entity: []uint64{1}, Phase: phase, Resource: resource})
		keys := graph.keys(resource)
		if len(keys) == 0 {
			t.Fatalf("the native fixture has no fact on %s", resource)
		}
		world.grants = append(world.grants, linkFixtureGrant(resource, priority, keys))
	}
	world.native, world.own = graph.device(linkFixtureNative), graph.device(linkFixtureUnit)
	if len(world.native) != 4 || len(world.own) != 4 {
		t.Fatalf("unlinked resources: native %v, paired %v", world.native, world.own)
	}
	return world
}

type linkRecorder struct {
	mu      sync.Mutex
	sources []semdriver.Source
}

func (r *linkRecorder) add(source semdriver.Source) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sources = append(r.sources, source)
}

func (r *linkRecorder) of(subject semreg.ResourceID, fact semreg.DefinitionID) []semdriver.Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	latest := map[semdriver.NodeRef]semdriver.Source{}
	for _, source := range r.sources {
		if source.For.Subject.ID == subject && source.For.Key.FactID == fact {
			latest[source.Producer] = source
		}
	}
	var out []semdriver.Source
	for _, source := range latest {
		out = append(out, source)
	}
	return out
}

// fixtureIdentity allocates for the fixture's own driver kind: the publisher
// names the eeBUS kind in its node keys.
type fixtureIdentity struct{ semdriver.ResourceIdentity }

func (f fixtureIdentity) Allocate(key semdriver.NodeKey) (semreg.ResourceID, error) {
	key.Driver = f.Scope().Driver
	return f.ResourceIdentity.Allocate(key)
}

type fixtureObservationSession struct {
	semdriver.ObservationSession
	identity fixtureIdentity
}

func (s fixtureObservationSession) ResourceIdentity() semdriver.ResourceIdentity { return s.identity }

type recordingSession struct {
	semdriver.Session
	identity fixtureIdentity
	recorder *linkRecorder
}

func (s recordingSession) ResourceIdentity() semdriver.ResourceIdentity { return s.identity }

func (s recordingSession) Publisher() semdriver.Publisher {
	return recordingPublisher{s.Session.Publisher(), s.recorder}
}

type recordingPublisher struct {
	semdriver.Publisher
	recorder *linkRecorder
}

func (p recordingPublisher) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.Publisher.Begin(ctx)
	return recordingTransaction{tx, p.recorder}, err
}

type recordingPublication struct {
	semdriver.ObservationPublication
	recorder *linkRecorder
}

func (p recordingPublication) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.ObservationPublication.Begin(ctx)
	return recordingTransaction{tx, p.recorder}, err
}

type recordingTransaction struct {
	semdriver.PublicationTransaction
	recorder *linkRecorder
}

func (t recordingTransaction) DeclareSource(source semdriver.Source) error {
	t.recorder.add(source)
	return t.PublicationTransaction.DeclareSource(source)
}

func linkWinner(t *testing.T, declared []semdriver.Source) semdriver.Source {
	t.Helper()
	table, err := sources.NewTable(func() semreg.MonotonicPoint {
		return semreg.MonotonicPoint{ClockEpochID: "epoch.test", Nanoseconds: "1"}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range declared {
		if err := table.Declare(source); err != nil {
			t.Fatal(err)
		}
	}
	winner := table.Resolve(declared[0].For, nil).Winner
	if winner == nil {
		t.Fatal("no source leads the element")
	}
	for _, source := range declared {
		if source.Producer == winner.Producer {
			return source
		}
	}
	t.Fatal("the leading source was not declared")
	return semdriver.Source{}
}

func (g linkFixtureGraph) candidates() map[string]int {
	out := map[string]int{}
	for _, envelope := range g.facts {
		out[string(envelope.Key.FactID)+" on "+string(linkFactSubject(envelope.Key))] += len(envelope.Candidates)
	}
	return out
}

func (g linkFixtureGraph) on(resources []semreg.ResourceID) map[string]int {
	out := map[string]int{}
	for _, envelope := range g.facts {
		if slices.Contains(resources, linkFactSubject(envelope.Key)) {
			out[string(envelope.Key.FactID)+" on "+string(linkFactSubject(envelope.Key))] += len(envelope.Candidates)
		}
	}
	return out
}

func requireCandidates(t *testing.T, got map[string]int, want int) {
	t.Helper()
	if len(got) == 0 {
		t.Fatal("no facts")
	}
	for element, count := range got {
		if count != want {
			t.Fatalf("%s has %d sources, want %d", element, count, want)
		}
	}
}

func (w linkFixtureWorld) nativeValues(t *testing.T, graph linkFixtureGraph) {
	t.Helper()
	if got := graph.values(w.phaseID, "evse.ac.current"); !slices.Equal(got, []string{"1e1"}) {
		t.Fatalf("native phase current = %v", got)
	}
}

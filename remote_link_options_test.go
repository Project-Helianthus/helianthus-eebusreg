package eebusruntime

import (
	"context"
	"net/netip"
	"path/filepath"
	"reflect"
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

func TestRemoteLinksConfiguration(t *testing.T) {
	upper := strings.Repeat("AB", 20)
	link := RemoteLink{Resource: "resource:charger:one", RemoteSKI: " " + upper + " ", RemoteEntity: []uint{1, 1}, Phase: "a"}
	valid := Config{Enabled: true, StateRoot: filepath.Join(t.TempDir(), "state"), PairingPolicy: PairingPolicyClosed, Interface: "en0", ListenAddress: netip.MustParseAddrPort("192.0.2.10:4711"), RemoteLinks: []RemoteLink{link}}
	got, err := normalizeRuntimeConfig(valid)
	if err != nil {
		t.Fatal(err)
	}
	want := []RemoteLink{{Resource: link.Resource, RemoteSKI: strings.ToLower(upper), RemoteEntity: []uint{1, 1}, Phase: "a"}}
	if !reflect.DeepEqual(got.RemoteLinks, want) {
		t.Fatalf("remote links = %+v, want %+v", got.RemoteLinks, want)
	}
	cloned := cloneRuntimeConfig(got)
	cloned.RemoteLinks[0].RemoteEntity[0] = 9
	if got.RemoteLinks[0].RemoteEntity[0] != 1 || link.RemoteSKI == got.RemoteLinks[0].RemoteSKI {
		t.Fatal("a remote link shares its entity address")
	}

	for name, change := range map[string]func(*RemoteLink){
		"resource": func(link *RemoteLink) { link.Resource = "" },
		"ski":      func(link *RemoteLink) { link.RemoteSKI = "abc" },
		"entity":   func(link *RemoteLink) { link.RemoteEntity = nil },
		"phase":    func(link *RemoteLink) { link.Phase = "d" },
	} {
		broken := link
		change(&broken)
		config := valid
		config.RemoteLinks = []RemoteLink{broken}
		if _, err := normalizeRuntimeConfig(config); err == nil || !strings.Contains(err.Error(), "remote link 0") {
			t.Fatalf("invalid %s error = %v", name, err)
		}
	}
	twice := valid
	other := link
	other.RemoteEntity = []uint{2}
	twice.RemoteLinks = []RemoteLink{link, other}
	if _, err := normalizeRuntimeConfig(twice); err == nil || !strings.Contains(err.Error(), "already linked") {
		t.Fatalf("one resource linked twice: %v", err)
	}
}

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

func TestRemoteLinkGivesOneResourceWithTwoSources(t *testing.T) {
	for name, priority := range map[string]int32{"grant above the native source": 10, "grant below the native source": 1} {
		t.Run(name, func(t *testing.T) {
			world := newLinkWorld(t, priority)
			fixture := openLinkFixture(t, world.stateDir, world.links, world.grants)
			graph := fixture.graph()
			if got := graph.device(linkFixtureUnit); len(got) != 0 {
				t.Fatalf("the linked unit kept own resources: %v", got)
			}
			if got := graph.observed(); !slices.Equal(got, world.native) {
				t.Fatalf("resources = %v, want the native %v", graph.resources, world.native)
			}
			for _, envelope := range graph.facts {
				if len(envelope.Candidates) != 2 {
					t.Fatalf("%s on %s has %d sources", envelope.Key.FactID, linkFactSubject(envelope.Key), len(envelope.Candidates))
				}
			}
			if got := graph.values(world.phaseID, "evse.ac.current"); !slices.Equal(got, []string{"11e0", "1e1"}) {
				t.Fatalf("phase current = %v", got)
			}
			states := linkStates(fixture.unit.publisher.LinkStatus())
			for _, resource := range []semreg.ResourceID{world.evse, world.connector, world.phaseID} {
				if states[string(resource)] != "linked" {
					t.Fatalf("status of %s = %v", resource, states)
				}
			}
			declared := fixture.recorder.of(world.phaseID, "evse.ac.current")
			if len(declared) != 2 {
				t.Fatalf("declared sources = %+v", declared)
			}
			observed := linkWinner(t, declared).Priority == priority
			if observed != (priority > inbound.PriorityProducer) {
				t.Fatalf("grant priority %d against %d: the observer leads = %v", priority, inbound.PriorityProducer, observed)
			}
		})
	}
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

func TestRemoteLinkRemovedAfterRestartRestoresTheOwnResources(t *testing.T) {
	world := newLinkWorld(t, 10)
	fixture := openLinkFixture(t, world.stateDir, world.links, world.grants)
	requireCandidates(t, fixture.graph().candidates(), 2)
	fixture.close()

	fixture = openLinkFixture(t, world.stateDir, nil, world.grants)
	graph := fixture.graph()
	want := append(slices.Clone(world.native), world.own...)
	slices.Sort(want)
	if got := graph.observed(); !slices.Equal(got, want) {
		t.Fatalf("resources = %v, want %v", got, want)
	}
	requireCandidates(t, graph.candidates(), 1)
	world.nativeValues(t, graph)
	if got := graph.values(graph.resource(t, linkFixtureUnit, "resource.phase"), "evse.ac.current"); !slices.Equal(got, []string{"11e0"}) {
		t.Fatalf("own phase current = %v", got)
	}
	fixture.close()

	fixture = openLinkFixture(t, world.stateDir, world.links, world.grants)
	graph = fixture.graph()
	if got := graph.observed(); !slices.Equal(got, world.native) {
		t.Fatalf("linked after own resources were published, resources = %v, want %v", got, world.native)
	}
	requireCandidates(t, graph.candidates(), 2)
	fixture.close()

	for range 2 {
		fixture = openLinkFixture(t, world.stateDir, nil, world.grants)
		graph = fixture.graph()
		if got := graph.observed(); !slices.Equal(got, want) {
			t.Fatalf("resources after the link is gone = %v, want %v", got, want)
		}
		requireCandidates(t, graph.candidates(), 1)
		world.nativeValues(t, graph)
		fixture.close()
	}
}

// A charging session's slot names its observation time, so a restarted host
// never sees the retained session's slot again. The second case also no longer
// reports the linked entity itself.
func TestRemoteLinkWithdrawsRetainedChildrenThatAreNotReportedAgain(t *testing.T) {
	for _, reported := range []uint64{1, 2} {
		world := newLinkWorld(t, 10)
		// Two sessions, a second apart and both before the host's time.
		first := time.Now().Add(-time.Minute).UnixNano()
		remote := linkFixtureRemote(linkFixtureUnit, linkFixtureSKI, "11")
		remote.Entities[0].Readings = append(remote.Entities[0].Readings, inbound.Reading{
			Field: "connected", Text: "true", Rank: "producer", Carrier: "notify", Generation: 4, ObservedUnix: first,
		})
		fixture := openLinkFixture(t, world.stateDir, nil, nil, remote)
		session := fixture.graph().resource(t, linkFixtureUnit, "resource.charging_session")
		fixture.close()

		remote.Entities[0].Address = []uint64{reported}
		remote.Entities[0].Readings[len(remote.Entities[0].Readings)-1].ObservedUnix = first + int64(time.Second)
		for range 2 {
			fixture = openLinkFixture(t, world.stateDir, world.links, world.grants, remote)
			graph := fixture.graph()
			if _, current := graph.resources[session]; current {
				t.Fatalf("entity %d reported: the retained session of the linked entity is still current", reported)
			}
			for _, id := range graph.device(linkFixtureUnit) {
				if slot := *graph.resources[id].Anchor.Slot; strings.HasSuffix(slot, "/entity/1") || strings.Contains(slot, "/entity/1/") {
					t.Fatalf("entity %d reported: own resource of the linked entity is still current: %s", reported, slot)
				}
			}
			fixture.close()
		}
	}
}

// The host's clock can be set back while the driver keeps observation times from
// before, so a reading can be later than the host's time.
func TestRemoteLinkObservationAheadOfTheHostClockIsPublished(t *testing.T) {
	ahead := time.Now().Add(24 * time.Hour).UnixNano()
	remote := linkFixtureRemote(linkFixtureUnit, linkFixtureSKI, "11")
	for index := range remote.Entities[0].Readings {
		remote.Entities[0].Readings[index].ObservedUnix = ahead
	}
	remote.Entities[0].Readings = append(remote.Entities[0].Readings, inbound.Reading{
		Field: "connected", Text: "true", Rank: "producer", Carrier: "notify", Generation: 4, ObservedUnix: ahead,
	})
	for _, linked := range []bool{false, true} {
		world := newLinkWorld(t, 10)
		links, grants, want := world.links, world.grants, 2
		if !linked {
			links, grants, want = nil, nil, 1
		}
		for range 2 {
			fixture := openLinkFixture(t, world.stateDir, links, grants, remote)
			// A repeated publication of the same readings changes no record.
			for range 2 {
				if _, err := fixture.unit.publisher.Apply(fixture.ctx, fixture.unit.session, []inbound.Remote{remote}); err != nil {
					t.Fatalf("linked %t: %v", linked, err)
				}
			}
			graph := fixture.graph()
			requireCandidates(t, graph.on([]semreg.ResourceID{graph.resource(t, linkFixtureNative, "resource.phase")}), want)
			if own := graph.device(linkFixtureUnit); (len(own) == 0) != linked {
				t.Fatalf("linked %t: own resources of the unit = %v", linked, own)
			}
			fixture.close()
		}
	}
}

func TestRemoteLinkCapturesHeldFactAfterHostClockRollback(t *testing.T) {
	for _, mode := range []string{"linked", "own"} {
		t.Run(mode, func(t *testing.T) {
			world := newLinkWorld(t, 10)
			now := time.Now()
			clock := &linkFixtureClock{}
			clock.now.Store(now.Add(3 * time.Minute).UnixNano())
			remote := linkFixtureRemote(linkFixtureUnit, linkFixtureSKI, "11")
			readings := remote.Entities[0].Readings
			readings[2].ObservedUnix = now.Add(2 * time.Minute).UnixNano()
			readings[3].ObservedUnix = readings[2].ObservedUnix
			links, grants, device := world.links, world.grants, linkFixtureNative
			wantCurrent, wantPower := []string{"12e0", "1e1"}, []string{"11e2", "1e3"}
			if mode == "own" {
				links, grants, device = nil, nil, linkFixtureUnit
				wantCurrent, wantPower = []string{"12e0"}, []string{"11e2"}
			}
			fixture := openLinkFixtureWithClock(t, world.stateDir, links, grants, clock, remote)
			initial := fixture.graph()
			phase := initial.resource(t, device, "resource.phase")
			requireCandidates(t, initial.on([]semreg.ResourceID{phase}), len(wantCurrent))

			clock.now.Store(now.Add(time.Minute).UnixNano())
			// The snapshot still reports power with its original value and time.
			readings[2].Text = "12"
			readings[2].ObservedUnix = clock.now.Load()
			if _, err := fixture.unit.publisher.Apply(fixture.ctx, fixture.unit.session, []inbound.Remote{remote}); err != nil {
				t.Fatal(err)
			}
			graph := fixture.graph()
			if got := graph.values(phase, "evse.ac.current"); !slices.Equal(got, wantCurrent) {
				t.Fatalf("phase current after rollback = %v, want %v", got, wantCurrent)
			}
			if got := graph.values(phase, "evse.ac.active_power"); !slices.Equal(got, wantPower) {
				t.Fatalf("held phase power after rollback = %v, want %v", got, wantPower)
			}
		})
	}
}

func TestRemoteLinkDisconnectWithdrawsTheContributionOnly(t *testing.T) {
	world := newLinkWorld(t, 10)
	fixture := openLinkFixture(t, world.stateDir, world.links, world.grants)
	requireCandidates(t, fixture.graph().candidates(), 2)
	if _, err := fixture.unit.publisher.StopGeneration(fixture.ctx, fixture.unit.session, linkFixtureSKI, 4); err != nil {
		t.Fatal(err)
	}
	graph := fixture.graph()
	requireCandidates(t, graph.candidates(), 1)
	world.nativeValues(t, graph)
	if got := graph.observed(); !slices.Equal(got, world.native) {
		t.Fatalf("resources after disconnect = %v", got)
	}

	remote := linkFixtureRemote(linkFixtureUnit, linkFixtureSKI, "12")
	remote.Generation = 5
	for index := range remote.Entities[0].Readings {
		remote.Entities[0].Readings[index].Generation = 5
	}
	if _, err := fixture.unit.publisher.Apply(fixture.ctx, fixture.unit.session, []inbound.Remote{remote}); err != nil {
		t.Fatal(err)
	}
	graph = fixture.graph()
	requireCandidates(t, graph.candidates(), 2)
	if got := graph.values(world.phaseID, "evse.ac.current"); !slices.Equal(got, []string{"12e0", "1e1"}) {
		t.Fatalf("phase current after reconnect = %v", got)
	}
}

func TestRemoteLinkSuppliesAgainAfterTheOwnerRestarts(t *testing.T) {
	world := newLinkWorld(t, 10)
	fixture := openLinkFixture(t, world.stateDir, world.links, world.grants)
	requireCandidates(t, fixture.graph().candidates(), 2)
	owner := life.Ref{Driver: "fixture.charger", Instance: "wallbox"}
	for restart := range 2 {
		status, err := fixture.site.Snapshot(owner)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.site.SetDesired(fixture.ctx, owner, life.MethodRestart, status.DesiredRevision); err != nil {
			t.Fatal(err)
		}
		select {
		case fixture.native = <-fixture.natives:
			if fixture.native.err != nil {
				t.Fatalf("the owner did not restart: %v", fixture.native.err)
			}
		case <-fixture.ctx.Done():
			t.Fatal("the owner did not restart")
		}
		fixture.unit.publisher.SyncLinks(fixture.ctx, fixture.unit.session)
		graph := fixture.graph()
		requireCandidates(t, graph.candidates(), 2)
		if got := graph.observed(); !slices.Equal(got, world.native) {
			t.Fatalf("restart %d: resources = %v, want %v", restart, got, world.native)
		}
		if got := graph.values(world.phaseID, "evse.ac.current"); !slices.Equal(got, []string{"11e0", "1e1"}) {
			t.Fatalf("restart %d: phase current = %v", restart, got)
		}
		for _, status := range fixture.unit.publisher.LinkStatus() {
			if status.Level != "resource.charging_station" && (status.State != "linked" || status.Reason != "") {
				t.Fatalf("restart %d: status = %+v", restart, status)
			}
		}
	}
}

func TestRemoteLinkNeedsBothTheLinkAndTheGrant(t *testing.T) {
	world := newLinkWorld(t, 10)
	together := append(slices.Clone(world.native), world.own...)
	slices.Sort(together)
	for name, test := range map[string]struct {
		links  []inbound.Link
		grants []runtime.ObservationGrant
		states map[semreg.ResourceID]string
	}{
		"link without grant": {links: world.links, states: map[semreg.ResourceID]string{world.evse: "not_granted", world.connector: "not_granted", world.phaseID: "not_granted"}},
		"grant without link": {grants: world.grants, states: map[semreg.ResourceID]string{world.evse: "not_linked", world.connector: "not_linked", world.phaseID: "not_linked"}},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := openLinkFixture(t, t.TempDir(), test.links, test.grants)
			graph := fixture.graph()
			if got := graph.observed(); !slices.Equal(got, together) {
				t.Fatalf("resources = %v, want %v", got, together)
			}
			requireCandidates(t, graph.candidates(), 1)
			statuses := fixture.unit.publisher.LinkStatus()
			states := linkStates(statuses)
			for resource, state := range test.states {
				if states[string(resource)] != state {
					t.Fatalf("status = %+v", statuses)
				}
			}
			for _, status := range statuses {
				if status.Reason == "" {
					t.Fatalf("status without a reason: %+v", status)
				}
			}
		})
	}
	t.Run("one link of the entity without grant", func(t *testing.T) {
		fixture := openLinkFixture(t, t.TempDir(), world.links, world.grants[1:])
		graph := fixture.graph()
		if got := graph.observed(); !slices.Equal(got, together) {
			t.Fatalf("resources = %v, want %v", got, together)
		}
		requireCandidates(t, graph.candidates(), 1)
		states := linkStates(fixture.unit.publisher.LinkStatus())
		ungranted := world.grants[0].Resource
		for _, link := range world.links {
			want := "not_linked"
			if link.Resource == ungranted {
				want = "not_granted"
			}
			if states[string(link.Resource)] != want {
				t.Fatalf("status = %v", states)
			}
		}
	})
}

func TestRemoteLinkPublishesGrantedFactsOnly(t *testing.T) {
	world := newLinkWorld(t, 10)
	grants := slices.Clone(world.grants)
	for index, grant := range grants {
		if grant.Resource == world.phaseID {
			grants[index].Keys = slices.DeleteFunc(slices.Clone(grant.Keys), func(key semreg.FactKey) bool { return key.FactID != "evse.ac.current" })
		}
	}
	fixture := openLinkFixture(t, world.stateDir, world.links, grants)
	graph := fixture.graph()
	counts := graph.candidates()
	if counts["evse.ac.current on "+string(world.phaseID)] != 2 || counts["evse.ac.active_power on "+string(world.phaseID)] != 1 {
		t.Fatalf("sources = %v", counts)
	}
	if got := graph.observed(); !slices.Equal(got, world.native) {
		t.Fatalf("resources = %v", got)
	}
	for _, status := range fixture.unit.publisher.LinkStatus() {
		if status.Resource == string(world.phaseID) && (status.State != "linked" || status.Reason == "") {
			t.Fatalf("status = %+v", status)
		}
	}
}

func TestRemoteLinkLevelsNeedTheirOwnLink(t *testing.T) {
	world := newLinkWorld(t, 10)
	var links []inbound.Link
	var grants []runtime.ObservationGrant
	for index, link := range world.links {
		if link.Resource == world.connector {
			links = append(links, link)
		}
		if world.grants[index].Resource == world.connector {
			grants = append(grants, world.grants[index])
		}
	}
	fixture := openLinkFixture(t, world.stateDir, links, grants)
	graph := fixture.graph()
	if got := graph.observed(); !slices.Equal(got, world.native) {
		t.Fatalf("resources = %v", got)
	}
	requireCandidates(t, graph.on([]semreg.ResourceID{world.connector}), 2)
	requireCandidates(t, graph.on([]semreg.ResourceID{world.evse, world.phaseID}), 1)
	states := linkStates(fixture.unit.publisher.LinkStatus())
	for _, level := range []string{"resource.charging_station/", "resource.evse/", "resource.phase/a"} {
		if states[level] != "level_not_linked" {
			t.Fatalf("status = %v", states)
		}
	}
}

func TestRemoteLinkNamesOneEntityOfOneDevice(t *testing.T) {
	world := newLinkWorld(t, 10)
	together := append(slices.Clone(world.native), world.own...)
	slices.Sort(together)
	for name, change := range map[string]func(*inbound.Link){
		"ski":    func(link *inbound.Link) { link.SKI = strings.Repeat("d", 40) },
		"entity": func(link *inbound.Link) { link.Entity = []uint64{2} },
	} {
		t.Run(name, func(t *testing.T) {
			links := slices.Clone(world.links)
			for index := range links {
				change(&links[index])
			}
			fixture := openLinkFixture(t, t.TempDir(), links, world.grants)
			graph := fixture.graph()
			if got := graph.observed(); !slices.Equal(got, together) {
				t.Fatalf("resources = %v, want %v", got, together)
			}
			requireCandidates(t, graph.candidates(), 1)
		})
	}
	t.Run("phase", func(t *testing.T) {
		links := slices.Clone(world.links)
		for index := range links {
			if links[index].Resource == world.phaseID {
				links[index].Phase = "b"
			}
		}
		fixture := openLinkFixture(t, t.TempDir(), links, world.grants)
		graph := fixture.graph()
		requireCandidates(t, graph.on([]semreg.ResourceID{world.phaseID}), 1)
		requireCandidates(t, graph.on([]semreg.ResourceID{world.connector}), 2)
		if states := linkStates(fixture.unit.publisher.LinkStatus()); states[string(world.phaseID)] != "waiting" {
			t.Fatalf("status = %v", states)
		}
	})
	t.Run("resource", func(t *testing.T) {
		const absent semreg.ResourceID = "resource.absent"
		links, grants := slices.Clone(world.links), slices.Clone(world.grants)
		for index := range links {
			if links[index].Resource == world.phaseID {
				links[index].Resource = absent
			}
			if grants[index].Resource == world.phaseID {
				grants[index].Resource = absent
				grants[index].Keys = slices.Clone(grants[index].Keys)
				for key := range grants[index].Keys {
					grants[index].Keys[key].Dimensions = slices.Clone(grants[index].Keys[key].Dimensions)
					for dimension := range grants[index].Keys[key].Dimensions {
						text := string(absent)
						grants[index].Keys[key].Dimensions[dimension].Value.Text = &text
					}
				}
			}
		}
		fixture := openLinkFixture(t, t.TempDir(), links, grants)
		graph := fixture.graph()
		if got := graph.observed(); !slices.Equal(got, world.native) {
			t.Fatalf("resources = %v", got)
		}
		requireCandidates(t, graph.on([]semreg.ResourceID{world.phaseID}), 1)
		requireCandidates(t, graph.on([]semreg.ResourceID{world.evse, world.connector}), 2)
		if states := linkStates(fixture.unit.publisher.LinkStatus()); states[string(absent)] != "waiting" {
			t.Fatalf("status = %v", states)
		}
	})
}

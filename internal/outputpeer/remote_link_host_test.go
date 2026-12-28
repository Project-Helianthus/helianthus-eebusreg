package outputpeer_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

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

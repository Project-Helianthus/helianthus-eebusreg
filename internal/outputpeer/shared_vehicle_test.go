package outputpeer

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	sharedVehicle semreg.ResourceID   = "resource:vehicle:shared"
	healthFact    semreg.DefinitionID = "evse.vehicle.state_of_health"
	counterFact   semreg.DefinitionID = vehiclePeerElement + "counter"
)

// lockedLog is written by both publishers.
type lockedLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedLog) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(line)
}

func (l *lockedLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := l.text.String()
	l.text.Reset()
	return text
}

// fixtureIdentity allocates for the fixture's own driver kind: the inbound
// publisher names the eeBUS kind in its node keys.
type fixtureIdentity struct{ semdriver.ResourceIdentity }

func (f fixtureIdentity) Allocate(key semdriver.NodeKey) (semreg.ResourceID, error) {
	key.Driver = f.Scope().Driver
	return f.ResourceIdentity.Allocate(key)
}

type fixtureLinkSession struct {
	semdriver.ObservationSession
	identity fixtureIdentity
}

func (s fixtureLinkSession) ResourceIdentity() semdriver.ResourceIdentity { return s.identity }

// sharedRun is one observer session on which a remote link and a vehicle peer
// publish the same granted vehicle.
type sharedRun struct {
	t       *testing.T
	ctx     context.Context
	session semdriver.Session
	link    *inbound.Publisher
	peer    *Publisher
	log     *lockedLog
}

func newSharedRun(t *testing.T, ctx context.Context, log *lockedLog) sharedRun {
	t.Helper()
	subject := string(sharedVehicle)
	health := semreg.FactKey{PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: healthFact,
		Dimensions: []semreg.Dimension{{ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}}}}
	var link *inbound.Publisher
	var session semdriver.Session
	// The observer starts with the inbound publisher, which declares the
	// profile of its own source. The vehicle is not connected yet.
	start := func(ctx context.Context, opened semdriver.Session) (err error) {
		identity := fixtureIdentity{opened.(semdriver.ResourceIdentitySession).ResourceIdentity()}
		scope := identity.Scope()
		session = fixtureLinkSession{opened.(semdriver.ObservationSession), identity}
		link, err = inbound.New(inbound.Scope{Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge)})
		if err != nil {
			return err
		}
		link.SetLinks([]inbound.Link{{SKI: strings.Repeat("c", 40), Entity: []uint64{2}, Resource: sharedVehicle}}, nil, eebusfacade.CommitObservation)
		return publishUnit(ctx, link, session, "", 4)
	}
	openGrantedFixtureObserver(t, ctx, map[semreg.ResourceID][]semreg.FactKey{
		sharedVehicle: append(fixtureDiagnosisKeys(sharedVehicle, "cem", "counter"), health),
	}, start)
	return sharedRun{t, ctx, session, link, NewPublisher(session.(semdriver.ObservationSession)), log}
}

// publishUnit publishes the paired unit: a charger that keeps its own resources
// and, with a health value, the linked vehicle.
func publishUnit(ctx context.Context, link *inbound.Publisher, session semdriver.Session, health string, generation uint64) error {
	reading := func(field, text, unit string) inbound.Reading {
		return inbound.Reading{Field: field, Text: text, Unit: unit, Rank: "producer", Carrier: "notify", Generation: generation, ObservedUnix: time.Now().UnixNano()}
	}
	entities := []inbound.Entity{{Type: "EVSE", Address: []uint64{1}, Readings: []inbound.Reading{reading("deviceName", "synthetic-unit", "")}}}
	if health != "" {
		entities = append(entities, inbound.Entity{Type: "EV", Address: []uint64{2}, Readings: []inbound.Reading{
			reading("connected", "true", ""), reading("stateOfHealth", health, "%"),
		}})
	}
	_, err := link.Apply(ctx, session, []inbound.Remote{{
		Device: "device.unit", SKI: strings.Repeat("c", 40), Ready: true, Generation: generation, Entities: entities,
	}})
	return err
}

func (r sharedRun) apply(health string, generation uint64) {
	r.t.Helper()
	if err := publishUnit(r.ctx, r.link, r.session, health, generation); err != nil {
		r.t.Fatal(err)
	}
}

func (r sharedRun) observe(resource semreg.ResourceID, role, counter string) {
	r.peer.Observe(resource, Observation{
		Role: role, Connection: "connection", Route: "fixture-peer/1/5", Payload: []byte(`{"heartbeatCounter":` + counter + `}`),
		Values: []Value{{Field: "counter", Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: counter}, Unit: "unit.one"}}}},
	})
}

// require checks the values of both contributions, the link's status and that
// nothing was refused.
func (r sharedRun) require(step, health, counter string) {
	r.t.Helper()
	cut, err := r.session.SemanticInput().Capture(r.ctx, semdriver.Filter{})
	if err != nil {
		r.t.Fatal(err)
	}
	got := map[semreg.DefinitionID][]string{}
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			if envelope.Key.FactID != healthFact && envelope.Key.FactID != counterFact {
				continue
			}
			for _, candidate := range envelope.Candidates {
				number := candidate.Value.Quantity.Number
				got[envelope.Key.FactID] = append(got[envelope.Key.FactID], number.Coefficient+"e"+strconv.Itoa(int(number.Exponent10)))
			}
		}
	}
	for fact, want := range map[semreg.DefinitionID]string{healthFact: health, counterFact: counter} {
		if values := strings.Join(got[fact], ","); values != want {
			r.t.Fatalf("%s: %s = %q, want %q (link %+v, log %q)", step, fact, values, want, r.link.LinkStatus(), r.log.take())
		}
	}
	states := r.link.LinkStatus()
	if !slices.ContainsFunc(states, func(status inbound.LinkStatus) bool {
		return status.Resource == string(sharedVehicle) && status.State == "linked" && status.Reason == ""
	}) {
		r.t.Fatalf("%s: status = %+v", step, states)
	}
	if text := r.log.take(); text != "" {
		r.t.Fatalf("%s: log = %s", step, text)
	}
}

func TestRemoteLinkAndVehiclePeerShareOneVehicle(t *testing.T) {
	log, previous := &lockedLog{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, order := range []string{"link first", "vehicle peer first"} {
		t.Run(order, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			run := newSharedRun(t, ctx, log)
			if order == "link first" {
				run.apply("80", 4)
				run.observe(sharedVehicle, "cem", "23")
			} else {
				run.observe(sharedVehicle, "cem", "23")
				run.apply("80", 4)
			}
			run.require("both", "8e-1", "23e0")
			run.observe(sharedVehicle, "cem", "24")
			run.apply("70", 4)
			run.require("changed", "7e-1", "24e0")

			// Each contribution leaves the shared vehicle alone.
			if _, err := run.link.StopGeneration(ctx, run.session, strings.Repeat("c", 40), 4); err != nil {
				t.Fatal(err)
			}
			run.require("link gone", "", "24e0")
			run.apply("80", 5)
			run.require("link back", "8e-1", "24e0")
			run.peer.Observe(sharedVehicle, Observation{Role: "cem", Connection: "connection", Ended: true})
			run.require("vehicle peer gone", "8e-1", "")
			run.observe(sharedVehicle, "cem", "41")
			run.require("vehicle peer back", "8e-1", "41e0")

			for resource, role := range map[semreg.ResourceID]string{"resource:vehicle:ungranted": "cem", sharedVehicle: "energy_guard"} {
				run.observe(resource, role, "42")
				if text := log.take(); !strings.Contains(text, "eeBUS vehicle peer observation was not published") {
					t.Fatalf("refused observation of %s as %s: log = %q", resource, role, text)
				}
			}
			run.require("ungranted", "8e-1", "41e0")
		})
	}
}

// Both publishers commit through one session, which holds one transaction and
// one sequence.
func TestRemoteLinkAndVehiclePeerCommitTogether(t *testing.T) {
	log, previous := &lockedLog{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	run := newSharedRun(t, ctx, log)
	run.apply("80", 4)

	// A batch stays committable when the other publisher of the source commits
	// after it was prepared.
	publication, err := run.session.(semdriver.ObservationSession).OpenObservation(sharedVehicle)
	if err != nil {
		t.Fatal(err)
	}
	held, err := publication.Prepare(nil)
	if err != nil {
		t.Fatal(err)
	}
	run.observe(sharedVehicle, "cem", "25")
	if err := eebusfacade.CommitObservation(ctx, publication, run.session.Native().Root(), sharedVehicle, held, nil); err != nil {
		t.Fatalf("overtaken batch: %v", err)
	}

	observed := make(chan struct{})
	go func() {
		defer close(observed)
		for _, counter := range []string{"31", "32", "33"} {
			run.observe(sharedVehicle, "cem", counter)
		}
	}()
	for _, health := range []string{"61", "62", "63"} {
		run.apply(health, 4)
	}
	<-observed
	run.require("concurrent", "63e-2", "33e0")
}

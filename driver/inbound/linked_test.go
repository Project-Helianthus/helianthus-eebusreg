package inbound

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const linkedPhase = semreg.ResourceID("resource.native-phase")

var linkedSKI = strings.Repeat("c", 40)

type unavailableStore struct{}

func (unavailableStore) Error() string { return "life: UNAVAILABLE: pre-commit write failure" }

// linkedHost is a session with one granted phase. It keeps the observations as
// the semantic kernel does, and can fail a commit before or after applying it.
type linkedHost struct {
	*host

	held                                  map[semreg.CandidateID]semreg.FactCandidate
	failUpserts, failWithdrawals, applied bool
}

func (h *linkedHost) OpenObservation(semreg.ResourceID) (driver.ObservationPublication, error) {
	return h, nil
}

func (h *linkedHost) Priority() int32 { return 1 }

func (h *linkedHost) FreshnessPolicy() semreg.FreshnessPolicy { return semreg.FreshnessPolicy{} }

func (h *linkedHost) commit(_ context.Context, _ driver.ObservationPublication, _ driver.NodeRef, _ semreg.ResourceID,
	batch semreg.PublicationBatch, _ *semreg.NativeBinding,
) error {
	failing := h.failUpserts && len(batch.FactUpserts) > 0 || h.failWithdrawals && len(batch.FactWithdrawals) > 0
	if failing && !h.applied {
		return unavailableStore{}
	}
	for _, id := range batch.FactWithdrawals {
		if _, ok := h.held[id]; !ok {
			return errors.New("runtime: observation withdrawal is outside the grant")
		}
	}
	for _, next := range batch.FactUpserts {
		old, ok := h.held[next.CandidateID]
		if !ok || reflect.DeepEqual(old, next) {
			continue
		}
		if revisionOf(next) != revisionOf(old)+1 {
			return &semreg.Error{ID: semreg.RevisionConflict, Detail: "object revision"}
		}
	}
	for _, id := range batch.FactWithdrawals {
		delete(h.held, id)
	}
	for _, next := range batch.FactUpserts {
		h.held[next.CandidateID] = next
	}
	if failing {
		return unavailableStore{}
	}
	return nil
}

func linkedRemote(current string) Remote {
	reading := func(field, value, unit string) Reading {
		return Reading{Field: field, Phase: "a", Text: value, Unit: unit, Rank: "producer", Carrier: "notify", Generation: 4, ObservedUnix: time.Now().UnixNano()}
	}
	return Remote{
		Device: "device.unit", SKI: linkedSKI, Ready: true, Generation: 4,
		Entities: []Entity{{Type: "EVSE", Address: []uint64{1}, Readings: []Reading{
			reading("currentPerPhase", current, "A"), reading("powerPerPhase", current+"00", "W"),
		}}},
	}
}

type linkedRun struct {
	t         *testing.T
	host      *linkedHost
	publisher *Publisher
}

func newLinkedRun(t *testing.T) linkedRun {
	t.Helper()
	publisher, err := New(Scope{Installation: "installation.synthetic", Instance: "instance.synthetic", Bridge: "bridge.heating"})
	if err != nil {
		t.Fatal(err)
	}
	session := &linkedHost{host: newHost(), held: map[semreg.CandidateID]semreg.FactCandidate{}}
	publisher.SetLinks([]Link{{SKI: linkedSKI, Entity: []uint64{1}, Phase: "a", Resource: linkedPhase}}, nil, session.commit)
	// The host offers no capture, so the kind of the linked resource is set here.
	publisher.linking.kinds[linkedPhase] = phaseKind
	return linkedRun{t, session, publisher}
}

func (r linkedRun) apply(current string) {
	r.t.Helper()
	if _, err := r.publisher.Apply(context.Background(), r.host, []Remote{linkedRemote(current)}); err != nil {
		r.t.Fatal(err)
	}
}

func (r linkedRun) disconnect() {
	r.t.Helper()
	if _, err := r.publisher.StopGeneration(context.Background(), r.host, linkedSKI, 4); err != nil {
		r.t.Fatal(err)
	}
}

// requireLink checks the status of the link and the values the host holds.
func (r linkedRun) requireLink(state, reason string, values ...string) {
	r.t.Helper()
	status := r.publisher.LinkStatus()[0]
	if status.State != state || status.Reason != reason {
		r.t.Fatalf("status = %+v, want %s %q", status, state, reason)
	}
	var held []string
	for _, candidate := range r.host.held {
		held = append(held, candidate.Value.Quantity.Number.Coefficient)
	}
	slices.Sort(held)
	if !slices.Equal(held, values) {
		r.t.Fatalf("held values = %v, want %v", held, values)
	}
}

const notAccepted = "the host did not accept the observation"

func TestLinkedEntityDoesNotRegisterNativeWrites(t *testing.T) {
	run := newLinkedRun(t)
	remote := linkedRemote("11")
	reading := &remote.Entities[0].Readings[0]
	reading.Writable = true
	reading.Feature = "feature.current"
	calls := 0
	remote.Command = func(string, string, string, string, string) error {
		calls++
		return nil
	}
	ctx := context.Background()
	if _, err := run.publisher.Apply(ctx, run.host, []Remote{remote}); err != nil {
		t.Fatal(err)
	}
	run.requireLink(linkStateLinked, "", "11", "11")
	for key, method := range run.host.methodFns {
		_, err := method(ctx, []byte("12"))
		t.Errorf("linked entity registered %q, call error = %v", key, err)
	}
	// A registry can retain a handler that was registered before the grant
	// took effect, so check the handler against the linked publication too.
	if len(run.publisher.world.writes) != 1 {
		t.Fatal("expected one writable native reading")
	}
	for _, call := range run.publisher.world.writes {
		method := run.publisher.writeMethod(call.slot, "write."+call.field)
		if _, err := method(ctx, []byte("12")); err == nil {
			t.Error("retained method accepted a write")
		}
	}
	if calls != 0 {
		t.Fatalf("linked entity sent %d native commands", calls)
	}
}

func TestLinkedWithdrawalThatFailedIsRetried(t *testing.T) {
	for name, applied := range map[string]bool{"not applied": false, "applied": true} {
		t.Run(name, func(t *testing.T) {
			run := newLinkedRun(t)
			run.apply("11")
			run.requireLink(linkStateLinked, "", "11", "11")
			run.host.failWithdrawals, run.host.applied = true, applied
			run.disconnect()
			if got := run.publisher.LinkStatus()[0]; got.State != linkStateWaiting || got.Reason != notAccepted {
				t.Fatalf("status = %+v", got)
			}
			run.host.failWithdrawals = false
			run.publisher.SyncLinks(context.Background(), run.host)
			run.requireLink(linkStateLinked, "")
		})
	}
}

func TestLinkedUpsertThatFailedIsRetried(t *testing.T) {
	for name, applied := range map[string]bool{"not applied": false, "applied": true} {
		t.Run(name, func(t *testing.T) {
			run := newLinkedRun(t)
			run.host.failUpserts, run.host.applied = true, applied
			run.apply("11")
			if got := run.publisher.LinkStatus()[0]; got.State != linkStateWaiting || got.Reason != notAccepted {
				t.Fatalf("status = %+v", got)
			}
			run.host.failUpserts = false
			run.apply("12")
			run.requireLink(linkStateLinked, "", "12", "12")
			run.apply("13")
			run.requireLink(linkStateLinked, "", "13", "13")
		})
	}
	t.Run("applied then disconnected", func(t *testing.T) {
		run := newLinkedRun(t)
		run.host.failUpserts, run.host.applied = true, true
		run.apply("11")
		run.host.failUpserts = false
		run.disconnect()
		run.requireLink(linkStateLinked, "")
	})
}

func TestRemoteLinkObservationRevisesItsPublicationTimeWhenTheClockIsSetBack(t *testing.T) {
	observed := func(at int64) *world {
		next := freshWorld()
		next.facts["kept"] = placedFact{observed: 100, revision: 1}
		next.facts["late"] = placedFact{observed: at, revision: 1}
		return next
	}
	first := observed(300)
	first.settleObservationTimes(freshWorld(), timePoint(200))
	// The clock is set back to before both times; one reading is new.
	second := observed(400)
	second.settleObservationTimes(first, timePoint(50))
	for path, want := range map[string]int64{"kept": 50, "late": 50} {
		if got := second.timed(second.facts[path]).observed; got != want {
			t.Fatalf("%s is published at %d, want %d", path, got, want)
		}
	}
	if kept := second.facts["kept"]; kept.observed != 100 || kept.revision != 2 {
		t.Fatalf("held observation changed to %d at revision %d", kept.observed, kept.revision)
	}
	// A repeated reading keeps its replaced time after the clock advances.
	third := observed(300)
	third.settleObservationTimes(first, timePoint(500))
	if got := third.timed(third.facts["late"]).observed; got != 200 {
		t.Fatalf("the repeated reading is published at %d, want 200", got)
	}
}

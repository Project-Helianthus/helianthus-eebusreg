package driver

import (
	"context"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestGridCurtailmentSourcePreservesNativeCarrierAndRank(t *testing.T) {
	for _, test := range []struct{ entity, rank string }{
		{entity: "GridConnectionPointOfPremises"},
		{entity: "CEM", rank: "relayed"},
	} {
		source := eebusfacade.QualifiedConfigurationValue{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint", EntityType: test.entity,
			Field: "powerLimitationFactor", Generation: 1, ObservedAt: time.Unix(1, 0), Unit: "%",
		}
		native := configurationRemote("fixture", 1, []eebusfacade.QualifiedConfigurationValue{source})
		if len(native.Entities) != 1 || native.Entities[0].Type != test.entity || native.Entities[0].Readings[0].Rank != test.rank {
			t.Fatalf("configuration provenance = %+v, want %s and rank %q", native.Entities, test.entity, test.rank)
		}
	}
}

type roomSetpointSession struct {
	pairingSession
	routes  []semdriver.SettingRoute
	batch   semreg.PublicationBatch
	passes  int
	samples []semdriver.Sample
}

func (session *roomSetpointSession) ResourceIdentity() semdriver.ResourceIdentity { return session }
func (session *roomSetpointSession) Scope() semdriver.ResourceScope {
	return semdriver.ResourceScope{Installation: "installation.synthetic", Instance: "instance.room", Bridge: session.root.Bridge}
}
func (session *roomSetpointSession) Allocate(semdriver.NodeKey) (semreg.ResourceID, error) {
	return session.root.ID, nil
}
func (session *roomSetpointSession) Publisher() semdriver.Publisher { return session }
func (session *roomSetpointSession) Begin(context.Context) (semdriver.PublicationTransaction, error) {
	session.passes++
	session.routes = nil
	return session, nil
}
func (session *roomSetpointSession) Prepare(mutate func(*semreg.PublicationBatch)) (semreg.PublicationBatch, error) {
	batch := semreg.PublicationBatch{}
	mutate(&batch)
	return batch, nil
}
func (session *roomSetpointSession) Stage(batch semreg.PublicationBatch) error {
	session.batch = batch
	return nil
}
func (session *roomSetpointSession) DeclareSettingRoute(route semdriver.SettingRoute) error {
	session.routes = append(session.routes, route)
	return nil
}

func TestManagedRoomSetpointDriverHandoff(t *testing.T) {
	session := &roomSetpointSession{}
	session.root = semdriver.NodeRef{Bridge: "bridge.room", ID: "resource.room-driver"}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	monitoring := &peerMonitoring{}
	notice := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: strings.Repeat("a", 40), Generation: 4,
		RoomSetpoints: []eebusfacade.QualifiedRoomSetpoint{roomSetpointFixture()},
	}
	deliver := func(n eebusfacade.RemoteSourceNotice) {
		t.Helper()
		if err := monitoring.source(n); err != nil {
			t.Fatal(err)
		}
	}
	deliver(notice)
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	expectFact := func(availability semreg.Availability, freshness semreg.Freshness) {
		t.Helper()
		for _, fact := range session.batch.FactUpserts {
			if fact.Key.FactID != "thermal.room.setpoint_temperature_setpoint" {
				continue
			}
			if fact.Value == nil || fact.Value.Quantity == nil ||
				fact.Value.Quantity.Number != (semreg.Decimal{Coefficient: "29465", Exponent10: -2}) ||
				fact.Quality.Availability != availability || fact.Quality.Freshness != freshness {
				t.Fatalf("wrong published setpoint: %+v", fact)
			}
			return
		}
		t.Fatalf("missing published setpoint: %+v", session.batch.FactUpserts)
	}
	expectFact(semreg.AvailabilityAvailable, semreg.FreshnessFresh)
	if len(session.routes) != 1 || session.routes[0].Operation.ID != "thermal.room.operation_set_temperature" ||
		session.routes[0].Route.DriverGeneration != "4" || !strings.Contains(session.routes[0].Owner.PathKey, "/entity/7.3/") {
		t.Fatalf("wrong managed route: %+v", session.routes)
	}

	limits := session.routes[0].Limits
	if limits == nil || limits.Origin != semdriver.LimitDeviceQuery || len(limits.Evidence) != 1 {
		t.Fatalf("missing source-backed limits: %+v", limits)
	}
	for _, bound := range []struct {
		got  *semreg.Quantity
		want semreg.Decimal
	}{
		{limits.Min, semreg.Decimal{Coefficient: "28915", Exponent10: -2}},
		{limits.Max, semreg.Decimal{Coefficient: "30115", Exponent10: -2}},
		{limits.Step, semreg.Decimal{Coefficient: "5", Exponent10: -1}},
	} {
		if bound.got == nil || bound.got.Unit != "unit.kelvin" || bound.got.Number != bound.want {
			t.Fatalf("limit = %+v, want %v kelvin", bound.got, bound.want)
		}
	}

	readOnly := notice
	readOnly.RoomSetpoints = []eebusfacade.QualifiedRoomSetpoint{roomSetpointFixture()}
	readOnly.RoomSetpoints[0].Limits = nil
	deliver(readOnly)
	expectFact(semreg.AvailabilityAvailable, semreg.FreshnessFresh)
	if len(session.routes) != 0 {
		t.Fatalf("read-only notice declared a route: %+v", session.routes)
	}
	deliver(notice)
	deliver(eebusfacade.RemoteSourceNotice{Kind: notice.Kind, SKI: notice.SKI, Generation: notice.Generation})
	expectFact(semreg.AvailabilityUnavailable, semreg.FreshnessFresh)
	deliver(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: notice.SKI, Generation: notice.Generation})
	expectFact(semreg.AvailabilityUnavailable, semreg.FreshnessStale)
	passes := session.passes
	deliver(notice)
	deliver(eebusfacade.RemoteSourceNotice{Kind: notice.Kind, SKI: notice.SKI, Generation: 5})
	deliver(notice)
	if session.passes != passes {
		t.Fatalf("stopped generation was republished: got %d passes, want %d", session.passes, passes)
	}
}

func (session *roomSetpointSession) StageSample(sample semdriver.Sample) error {
	session.samples = append(session.samples, sample)
	return nil
}

func TestManagedBatterySOCPublishesExactPackOwner(t *testing.T) {
	session := &roomSetpointSession{}
	session.root = semdriver.NodeRef{Bridge: "bridge.storage", ID: "resource.storage-driver"}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	monitoring := &peerMonitoring{}
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	ski := strings.Repeat("a", 40)
	notice := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 1,
		BatterySOC: []eebusfacade.QualifiedBatterySOC{{
			Device: "peer-mob-soc", Entity: []uint64{3}, Feature: 7, Measurement: 47,
			Generation: 1, ObservedAt: time.Unix(1, 0), Carrier: "notify", Coefficient: 6739, Scale: -2,
		}},
		AggregateEnergy: []eebusfacade.QualifiedAggregateEnergy{{
			Device: "peer-mob-soc", Entity: []uint64{4}, EntityType: "BatterySystem", Actor: "BatterySystem",
			Field: "energyDischarged", Unit: "Wh", Carrier: "notify", ObservedAt: time.Unix(1, 0),
			Direction: eebusfacade.AggregateDirection{Session: 1, PositiveDirection: "consume", Coefficient: -3},
		}},
	}
	if err := monitoring.source(notice); err != nil {
		t.Fatal(err)
	}
	pack := map[semreg.ResourceID]bool{}
	for _, resource := range session.batch.ResourceUpserts {
		if resource.Kind == "resource.battery_pack" {
			pack[resource.ResourceID] = true
		}
	}
	found := 0
	for _, sample := range session.samples {
		fact := sample.Candidate
		if fact.Key.FactID != "storage.state.soc" {
			continue
		}
		found++
		if !pack[sample.From.For.Subject.ID] || !strings.Contains(sample.From.PathKey, "/entity/3/") ||
			!strings.Contains(sample.From.PathKey, "/measurement/7/value/47") || !strings.Contains(sample.From.PathKey, ski) ||
			len(fact.Key.Dimensions) != 1 || fact.Key.Dimensions[0].ID != "storage.dimension.pack" ||
			fact.Key.Dimensions[0].Value.Text == nil || *fact.Key.Dimensions[0].Value.Text != string(sample.From.For.Subject.ID) ||
			fact.Value == nil || fact.Value.Quantity == nil || fact.Value.Quantity.Unit != "unit.ratio" ||
			fact.Value.Quantity.Number != (semreg.Decimal{Coefficient: "6739", Exponent10: -4}) ||
			fact.Quality.Qualification != semreg.QualificationQualified || fact.Quality.Freshness != semreg.FreshnessFresh ||
			len(fact.Evidence) != 1 || fact.DriverGeneration == nil || *fact.DriverGeneration != "1" {
			t.Fatalf("managed MOB-021 witness = %+v from %+v", fact, sample.From)
		}
	}
	if found != 1 || len(pack) != 1 || len(session.routes) != 0 {
		t.Fatalf("pack SOC samples = %d, packs = %v, routes = %v", found, pack, session.routes)
	}
}

package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/manifestresult"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestManagedMonitoringReadmitsOnlyNewPairingLineage(t *testing.T) {
	ctx := context.Background()
	monitoring := newManagedMonitoringTest(t)
	makeNotice := managedConfigurationNotice
	const ski, otherSKI = "synthetic-peer", "synthetic-other-peer"
	const device, otherDevice = "synthetic-grid", "synthetic-other-grid"
	send := func(notice eebusfacade.RemoteSourceNotice) {
		t.Helper()
		if err := monitoring.source(notice); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantFirst, wantOther string, firstWithdrawn bool) {
		t.Helper()
		result, err := monitoring.publisher.Apply(ctx, monitoring.session, nil)
		if err != nil {
			t.Fatal(err)
		}
		first, other := managedConfigurationFact(result, device, 3, 5, 7), managedConfigurationFact(result, otherDevice, 3, 5, 7)
		if first.Native != wantFirst || first.Withdrawn != firstWithdrawn || first.Authoritative == firstWithdrawn ||
			(!firstWithdrawn && (first.Availability != "available" || first.Freshness != "fresh")) ||
			other.Native != wantOther || other.Withdrawn || !other.Authoritative || other.Freshness != "fresh" {
			t.Fatalf("managed pairing state: first=%+v other=%+v", first, other)
		}
	}
	send(makeNotice(ski, device, 1, 4, 35))
	send(makeNotice(otherSKI, otherDevice, 1, 4, 20))
	send(makeNotice(ski, device, 2, 5, 99))
	check("35e0", "20e0", false)

	if err := monitoring.revoke(ctx, ski); err != nil {
		t.Fatal(err)
	}
	send(makeNotice(ski, device, 1, 4, 99))
	send(makeNotice(ski, device, 1, 8, 99))
	send(makeNotice(ski, device, 0, 8, 99))
	send(makeNotice(ski, device, 2, 4, 99))
	check("35e0", "20e0", true)

	successor := makeNotice(ski, device, 2, 5, 40)
	handoff := successor
	handoff.Configuration = nil
	send(handoff)
	send(makeNotice(ski, device, 1, 5, 99))
	check("35e0", "20e0", true)
	lateValue := makeNotice(ski, device, 1, 4, 99).Configuration[0]
	successor.Configuration = append(successor.Configuration, lateValue)
	send(successor)
	send(makeNotice(ski, device, 1, 5, 99))
	send(makeNotice(ski, device, 2, 4, 99))
	send(makeNotice(ski, device, 0, 5, 99))
	send(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 4})
	send(makeNotice(otherSKI, otherDevice, 1, 5, 25))
	check("40e0", "25e0", false)

	if err := monitoring.revoke(ctx, ski); err != nil {
		t.Fatal(err)
	}
	send(makeNotice(ski, device, 1, 9, 99))
	check("40e0", "25e0", true)
}

func TestManagedMonitoringSelectsOneCurrentAddress(t *testing.T) {
	ctx := context.Background()
	for _, field := range []string{"feature", "key"} {
		t.Run(field, func(t *testing.T) {
			monitoring := newManagedMonitoringTest(t)
			const ski, device = "synthetic-peer", "synthetic-grid"
			first := managedConfigurationNotice(ski, device, 1, 4, 35)
			if err := monitoring.source(first); err != nil {
				t.Fatal(err)
			}
			successor := managedConfigurationNotice(ski, device, 1, 5, 40)
			handoff := successor
			handoff.Configuration = nil
			for range 2 {
				if err := monitoring.source(handoff); err != nil {
					t.Fatal(err)
				}
			}
			retained, err := monitoring.publisher.Apply(ctx, monitoring.session, nil)
			if err != nil {
				t.Fatal(err)
			}
			old := managedConfigurationFact(retained, device, 3, 5, 7)
			if old.Native != "35e0" || old.Generation != 4 || old.Freshness != "stale" || old.Availability != "available" || !old.Authoritative {
				t.Fatalf("lineage-only handoff changed the retained reading: %+v", old)
			}
			if field == "feature" {
				successor.Configuration[0].Feature++
			} else {
				successor.Configuration[0].Key++
			}
			if err := monitoring.source(successor); err != nil {
				t.Fatalf("address replacement: %v", err)
			}
			alternative := first.Configuration[0]
			alternative.Generation = successor.Generation
			alternative.Coefficient = 99
			ambiguous := successor
			ambiguous.Configuration = append([]eebusfacade.QualifiedConfigurationValue{alternative}, successor.Configuration...)
			if err := monitoring.source(ambiguous); err == nil || !strings.Contains(err.Error(), "same priority") {
				t.Fatalf("competing current %s: %v", field, err)
			}
			result, err := monitoring.publisher.Apply(ctx, monitoring.session, nil)
			if err != nil {
				t.Fatal(err)
			}
			old = managedConfigurationFact(result, device, 3, 5, 7)
			address := successor.Configuration[0]
			current := managedConfigurationFact(result, device, 3, address.Feature, address.Key)
			if old.Native != "35e0" || old.Generation != 4 || old.Freshness != "stale" || !old.Withdrawn || old.Authoritative ||
				current.Native != "40e0" || current.Generation != 5 || current.Freshness != "fresh" || current.Withdrawn || !current.Authoritative {
				t.Fatalf("address history and authority: old=%+v current=%+v", old, current)
			}
		})
	}
}

func newManagedMonitoringTest(t *testing.T) *peerMonitoring {
	t.Helper()
	session := hostsession.Open(t, Kind, "monitoring", NewFactory().Descriptor())
	monitoring := new(peerMonitoring)
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(monitoring.close)
	return monitoring
}

func managedConfigurationNotice(ski, device string, lineage byte, generation uint64, value int64) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: generation, PairingLineage: [32]byte{lineage},
		Configuration: []eebusfacade.QualifiedConfigurationValue{{
			Device: device, Entity: []uint64{3}, Actor: "GridConnectionPoint", EntityType: "GridConnectionPointOfPremises",
			Feature: 5, Key: 7, Field: "powerLimitationFactor", Unit: "%", Generation: generation,
			ObservedAt: time.Unix(int64(generation), 0), Carrier: "reply", Coefficient: value,
		}},
	}
}

func managedConfigurationFact(result inbound.Result, device string, entity, feature, key uint64) inbound.FactView {
	suffix := fmt.Sprintf("/device/%s/entity/%d/fact/infrastructure.limit.pv_curtailment_factor/feature/device_configuration/%d/key/%d", device, entity, feature, key)
	for _, fact := range result.Facts {
		if strings.HasSuffix(fact.Path, suffix) {
			return fact
		}
	}
	return inbound.FactView{}
}

func TestGridCurtailmentSourcePreservesNativeCarrierAndRank(t *testing.T) {
	for _, test := range []struct{ entity, rank string }{
		{entity: "GridConnectionPointOfPremises"},
		{entity: "CEM", rank: "relayed"},
	} {
		source := eebusfacade.QualifiedConfigurationValue{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint", EntityType: test.entity,
			Field: "powerLimitationFactor", Generation: 1, ObservedAt: time.Unix(1, 0), Unit: "%", Coefficient: 35,
		}
		native := configurationRemote("fixture", 1, []eebusfacade.QualifiedConfigurationValue{source})
		if len(native.Entities) != 1 || native.Entities[0].Type != test.entity || len(native.Entities[0].Readings) != 1 {
			t.Fatalf("configuration carrier = %+v, want one reading on %s", native.Entities, test.entity)
		}
		entity := native.Entities[0]
		reading := entity.Readings[0]
		if reading.Rank != test.rank || reading.Text != "35e0" || reading.Unit != "%" {
			t.Fatalf("configuration provenance = %+v, want %s and rank %q", native.Entities, test.entity, test.rank)
		}
		if os.Getenv("MANIFEST_CASE") == "mgcp" {
			prefix := "carrier_" + strings.ToLower(test.entity)
			data, err := json.Marshal(map[string]any{
				"scenario": prefix,
				"raw":      map[string]any{"field": source.Field, "generation": source.Generation, "unit": source.Unit},
				"state":    map[string]any{"actor": source.Actor, "entity": source.Entity, "entity_type": source.EntityType},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Log("MANIFEST_MONITORING_INPUT " + string(data))

			t.Logf("MANIFEST_FIELD field=%s.entity_type expected=%s observed=%s", prefix, test.entity, entity.Type)
			t.Logf("MANIFEST_FIELD field=%s.rank expected=%s observed=%s", prefix, test.rank, reading.Rank)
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
	if mutate != nil {
		mutate(&batch)
	}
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
	var published semreg.CandidateID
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
			published = fact.CandidateID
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
	if !slices.Contains(session.batch.FactWithdrawals, published) {
		t.Fatalf("stopped setpoint %q was not withdrawn: %+v", published, session.batch)
	}
	passes := session.passes
	deliver(notice)
	deliver(eebusfacade.RemoteSourceNotice{Kind: notice.Kind, SKI: notice.SKI, Generation: 5})
	deliver(notice)
	if session.passes != passes {
		t.Fatalf("stopped generation was republished: got %d passes, want %d", session.passes, passes)
	}
}

type gridMonitoringSession struct {
	roomSetpointSession
}

func (session *gridMonitoringSession) ResourceIdentity() semdriver.ResourceIdentity { return session }
func (session *gridMonitoringSession) Publisher() semdriver.Publisher               { return session }
func (session *gridMonitoringSession) Allocate(key semdriver.NodeKey) (semreg.ResourceID, error) {
	return semreg.ResourceID("resource.grid-driver/" + string(key.Kind)), nil
}

func TestManagedGridFeedInDriverHandoff(t *testing.T) {
	session := &gridMonitoringSession{}
	session.root = semdriver.NodeRef{Bridge: "bridge.grid", ID: "resource.grid-driver"}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	monitoring := &peerMonitoring{}
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	notice := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: strings.Repeat("a", 40), Generation: 4,
		AggregateEnergy: []eebusfacade.QualifiedAggregateEnergy{{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint",
			EntityType: "GridConnectionPointOfPremises", Field: "energyFeedIn", Unit: "Wh",
			ObservedAt: time.Now(), Carrier: "reply",
			Direction: eebusfacade.AggregateDirection{
				Session: 4, MeasurementFeature: 7, MeasurementID: 4, ElectricalFeature: 8,
				ConnectionID: 2, ParameterID: 9, Coefficient: -2, PositiveDirection: "consume",
			},
		}},
	}
	expect := func(availability semreg.Availability) {
		t.Helper()
		var meter semreg.ResourceID
		for _, resource := range session.batch.ResourceUpserts {
			if resource.Kind == "resource.meter" {
				meter = resource.ResourceID
			}
		}
		for _, candidate := range session.batch.FactUpserts {
			if candidate.Key.FactID != "infrastructure.energy.export" {
				continue
			}
			dimensions := candidate.Key.Dimensions
			if meter == "" || len(dimensions) != 1 || dimensions[0].Value.Text == nil ||
				*dimensions[0].Value.Text != string(meter) {
				t.Fatalf("managed export owner = %+v, want meter %s", candidate.Key, meter)
			}
			if candidate.Value == nil || candidate.Value.Quantity == nil ||
				candidate.Value.Quantity.Unit != "unit.joule" ||
				candidate.Value.Quantity.Number != (semreg.Decimal{Coefficient: "72", Exponent10: 2}) ||
				candidate.Quality.Availability != availability {
				t.Fatalf("managed export = %+v, want 7200 J with availability %s", candidate, availability)
			}
			return
		}
		t.Fatal("managed export missing")
	}
	if err := monitoring.source(notice); err != nil {
		t.Fatal(err)
	}
	expect(semreg.AvailabilityAvailable)
	notice.AggregateEnergy[0].Direction.Session = 3
	if err := monitoring.source(notice); err != nil {
		t.Fatal(err)
	}
	expect(semreg.AvailabilityUnavailable)
}

func TestManagedChargingCommandDriverHandoff(t *testing.T) {
	session := &gridMonitoringSession{}
	session.root = semdriver.NodeRef{Bridge: "bridge.charging", ID: "resource.charging-driver"}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	monitoring := &peerMonitoring{}
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	slot := uint64(3)
	calls := 0
	execute := func(context.Context, []semreg.TypedField) (bool, *uint) { calls++; return false, nil }
	notice := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: "synthetic-ev", Generation: 4,
		Commands: []eebusfacade.QualifiedInboundCommand{
			{Device: "synthetic-station", Entity: []uint64{2}, EntityType: "EV", Connector: []uint64{1},
				Operation: "evse.operation.set_allocated_current_phase", Feature: "LoadControl/4/7/a", Phase: "a",
				Current: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "12"}, Unit: "unit.ampere"}, Execute: execute},
			{Device: "synthetic-station", Entity: []uint64{2}, EntityType: "EV", Connector: []uint64{1},
				Operation: "energy.operation.modify_series_slot", Feature: "TimeSeries/5/7/3", Slot: &slot, Execute: execute},
		},
	}
	if err := monitoring.source(notice); err != nil {
		t.Fatal(err)
	}
	if len(session.routes) != 2 || calls != 0 {
		t.Fatalf("managed command handoff routes = %+v, calls = %d", session.routes, calls)
	}
	for _, route := range session.routes {
		switch route.Operation.ID {
		case "evse.operation.set_allocated_current_phase":
			if route.For.Key.FactID != "evse.limit.allocated_current_phase" || len(route.For.Key.Dimensions) != 1 {
				t.Fatalf("phase route = %+v", route)
			}
		case "energy.operation.modify_series_slot":
			if route.For.Key.FactID != "energy.series.slot_power_maximum" || len(route.For.Key.Dimensions) != 3 {
				t.Fatalf("series route = %+v", route)
			}
		default:
			t.Fatalf("unexpected route = %+v", route)
		}
	}
	if err := monitoring.source(eebusfacade.RemoteSourceNotice{Kind: notice.Kind, SKI: notice.SKI, Generation: notice.Generation}); err != nil {
		t.Fatal(err)
	}
	if len(session.routes) != 0 || calls != 0 {
		t.Fatalf("unqualified notice left routes %+v or sent a command", session.routes)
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
	// Replay the qualified notice checked by TestManagedBatterySOCQualifiesPairedMeasurement.
	const measurement, coefficient, scale = 47, 6739, -2
	notice := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 1,
		BatterySOC: []eebusfacade.QualifiedBatterySOC{{
			Device: "peer-mob-soc", Entity: []uint64{3}, Feature: 7, Measurement: measurement,
			Generation: 1, ObservedAt: time.Unix(1, 0), Carrier: "notify", Coefficient: coefficient, Scale: scale,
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
	var published semreg.Quantity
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
		published = *fact.Value.Quantity
	}
	if found != 1 || len(pack) != 1 || len(session.routes) != 0 {
		t.Fatalf("pack SOC samples = %d, packs = %v, routes = %v", found, pack, session.routes)
	}

	native := configurationRemote(notice.SKI, notice.Generation, notice.Configuration)
	appendBatterySOC(&native, notice.BatterySOC)
	if len(native.Entities) != 1 || len(native.Entities[0].Readings) != 1 {
		t.Fatalf("native pack readings = %+v", native.Entities)
	}
	reading := native.Entities[0].Readings[0]
	percent, err := strconv.ParseFloat(reading.Text, 64)
	if err != nil {
		t.Fatal(err)
	}
	if reading.Field != "stateOfCharge" || reading.Unit != "pct" || percent != 67.39 {
		t.Fatalf("native pack state of charge = %+v", reading)
	}

	raw := fmt.Sprintf(`{"measurementDescriptionListData":[{"commodityType":"electricity","measurementId":%d,"measurementType":"percentage","scopeType":"stateOfCharge","unit":"pct"}],"measurementListData":[{"measurementId":%d,"value":{"number":%d,"scale":%d},"valueType":"value"}]}`,
		measurement, measurement, coefficient, scale)
	receipt := manifestresult.New("mob-021")
	t.Log("MANIFEST_RESULT case=mob-021 row=eebus.mob.soc assertion=mob-021")
	t.Logf(`MANIFEST_INPUT raw=%s state={"partial_read_supported":true,"scenario":2}`, raw)
	receipt.Logf(t, "MANIFEST_FIELD field=native.stateOfCharge.value expected=67.39 observed=%g", percent)
	receipt.Logf(t, "MANIFEST_FIELD field=native.stateOfCharge.unit expected=pct observed=%s", reading.Unit)
	receipt.Logf(t, "MANIFEST_FIELD field=storage.state.soc.coefficient expected=6739 observed=%s", published.Number.Coefficient)
	receipt.Logf(t, "MANIFEST_FIELD field=storage.state.soc.exponent expected=-4 observed=%d", published.Number.Exponent10)
	receipt.Logf(t, "MANIFEST_FIELD field=storage.state.soc.unit expected=unit.ratio observed=%s", published.Unit)
	receipt.Record(t)
}

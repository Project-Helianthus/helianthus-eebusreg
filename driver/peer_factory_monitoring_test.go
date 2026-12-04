package driver

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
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
	routes []semdriver.SettingRoute
	batch  semreg.PublicationBatch
	passes int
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

type gridMonitoringFactory struct {
	*Factory
	instance *peerInstance
}

func (factory gridMonitoringFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: Kind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (factory gridMonitoringFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return factory.instance, nil
}

func TestManagedGridFeedInDriverHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runtime := &pairingRuntime{}
	const instanceKey = "instance.grid"
	created, err := New(instanceKey, eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := created.(*peerInstance)
	instance.runtime = runtime
	instance.admin = &pairingAdmin{}
	factory := gridMonitoringFactory{Factory: NewFactory(), instance: instance}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.grid", BridgeID: "bridge.grid", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: Kind, Instance: instanceKey, Enabled: true}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := site.Close(ctx); err != nil {
			t.Errorf("close synthetic host: %v", err)
		}
	}()
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	if runtime.sourceNotice == nil {
		t.Fatal("managed runtime source callback missing")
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
		cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, snapshot := range cut.Snapshots {
			var meter semreg.ResourceID
			for _, resource := range snapshot.Resources {
				if resource.Kind == "resource.meter" {
					meter = resource.ResourceID
				}
			}
			for _, fact := range snapshot.Facts {
				if fact.Key.FactID != "infrastructure.energy.export" {
					continue
				}
				if meter == "" || len(fact.Candidates) != 1 || len(fact.Key.Dimensions) != 1 ||
					fact.Key.Dimensions[0].Value.Text == nil || *fact.Key.Dimensions[0].Value.Text != string(meter) {
					t.Fatalf("managed export owner = %+v, want meter %s", fact.Key, meter)
				}
				candidate := fact.Candidates[0]
				if candidate.Value == nil || candidate.Value.Quantity == nil || candidate.Value.Quantity.Unit != "unit.joule" ||
					candidate.Value.Quantity.Number != (semreg.Decimal{Coefficient: "72", Exponent10: 2}) ||
					candidate.Quality.Availability != availability {
					t.Fatalf("managed export = %+v, want 7200 J with availability %s", candidate, availability)
				}
				return
			}
		}
		t.Fatal("managed export missing")
	}
	runtime.sourceNotice(notice)
	expect(semreg.AvailabilityAvailable)
	notice.AggregateEnergy[0].Direction.Session = 3
	runtime.sourceNotice(notice)
	expect(semreg.AvailabilityUnavailable)
}

//go:build eebusreg_second_host

package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type startupMonitoringRuntime struct {
	eebusruntime.Runtime
	source       eebusfacade.RemoteSourceNotice
	sourceNotice eebusfacade.RemoteSourceFunc
}

func (runtime *startupMonitoringRuntime) Start(ctx context.Context) error {
	runtime.sourceNotice = eebusfacade.RemoteSourceFrom(ctx)
	runtime.sourceNotice(runtime.source)
	return nil
}

func (*startupMonitoringRuntime) Shutdown() error { return nil }

func (*startupMonitoringRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

func (*startupMonitoringRuntime) OutputNode() (*eebusfacade.OutputNode, error) {
	return nil, nil
}

type monitoredPeerFactory struct {
	*eebusdriver.Factory
	instance semdriver.Instance
}

func (factory *monitoredPeerFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return factory.instance, nil
}

type monitoringStartupWithoutRegistry struct {
	semdriver.Session
}

func (monitoringStartupWithoutRegistry) Native() semdriver.NativeRegistry { return nil }

const monitoredFactorID = "infrastructure.limit.pv_curtailment_factor"

func monitoringFacts(t *testing.T, ctx context.Context, site *host.Site) map[semreg.DefinitionID]semreg.FactCandidate {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[semreg.DefinitionID]semreg.FactCandidate)
	for _, snapshot := range cut.Snapshots {
		for _, fact := range snapshot.Facts {
			if len(fact.Candidates) == 1 {
				out[fact.Key.FactID] = fact.Candidates[0]
			}
		}
	}
	return out
}

func TestManagedPeerPublishesQualifiedConfiguration(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		testManagedPeerPublishesQualifiedConfiguration(t, "GridConnectionPointOfPremises")
	})
	t.Run("cem surrogate", func(t *testing.T) {
		testManagedPeerPublishesQualifiedConfiguration(t, "CEM")
	})
}

func testManagedPeerPublishesQualifiedConfiguration(t *testing.T, entityType string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Second + 123456789*time.Nanosecond)
	ski := strings.Repeat("a", 40)
	source := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 1,
		Configuration: []eebusfacade.QualifiedConfigurationValue{{
			Device: "test-grid-device", Entity: []uint64{3}, EntityType: entityType, Actor: "GridConnectionPoint", Feature: 5, Key: 3,
			Field: "powerLimitationFactor", Unit: "%", Generation: 1, ObservedAt: at, Carrier: "reply",
			Coefficient: 123456789012345678, Scale: -16,
		}},
	}
	config := eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	}
	options, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := eebusdriver.New("registered-peer", config)
	if err != nil {
		t.Fatal(err)
	}
	source.AggregateEnergy = []eebusfacade.QualifiedAggregateEnergy{{
		Device: "test-grid-device", Entity: []uint64{4}, EntityType: "PVSystem", Actor: "PVSystem",
		Field: "yieldTotal", Unit: "Wh", ObservedAt: at, Carrier: "reply",
		Direction: eebusfacade.AggregateDirection{Session: 1, PositiveDirection: "consume", Coefficient: -2,
			MeasurementFeature: 7, MeasurementID: 4, ElectricalFeature: 8, ConnectionID: 2, ParameterID: 5},
	}, {
		Device: "test-grid-device", Entity: []uint64{5}, EntityType: "BatterySystem", Actor: "BatterySystem",
		Field: "energyDischarged", Unit: "Wh", ObservedAt: at, Carrier: "reply",
		Direction: eebusfacade.AggregateDirection{Session: 1, PositiveDirection: "consume", Coefficient: -3,
			MeasurementFeature: 7, MeasurementID: 4, ElectricalFeature: 8, ConnectionID: 2, ParameterID: 5},
	}}
	runtime := &startupMonitoringRuntime{source: source}
	// Keep the ordinary driver and host; replace only the native I/O fixture.
	field := reflect.ValueOf(instance).Elem().FieldByName("runtime")
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(runtime))
	if err := instance.Start(ctx, monitoringStartupWithoutRegistry{}); err == nil {
		t.Fatal("startup without the pairing namespace unexpectedly succeeded")
	}
	retiredCallback := runtime.sourceNotice
	factory := &monitoredPeerFactory{Factory: eebusdriver.NewFactory(), instance: instance}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.monitor", BridgeID: "bridge.monitor", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: "registered-peer", Enabled: true, Options: options}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancelClose()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	if runtime.sourceNotice == nil {
		t.Fatal("native source callback is not installed")
	}
	facts := monitoringFacts(t, ctx, site)
	factor := facts[monitoredFactorID]
	if factor.Value == nil || factor.Value.Quantity == nil {
		t.Fatalf("managed observation has no quantity: %+v", factor)
	}
	magnitude := factor.Value.Quantity.Number
	if magnitude.Coefficient != "123456789012345678" || magnitude.Exponent10 != -18 ||
		factor.Times.SourceAt == nil || factor.Times.SourceAt.UnixNanoseconds != semreg.Int64(fmt.Sprint(at.UnixNano())) {
		t.Fatalf("ratio or original source time changed: %+v, %+v", magnitude, factor.Times.SourceAt)
	}
	assertManagedAggregateEnergy(t, facts, semreg.AvailabilityAvailable, semreg.FreshnessFresh)
	source.AggregateEnergy[0].Direction.PositiveDirection = "produce"
	runtime.sourceNotice(source)
	facts = monitoringFacts(t, ctx, site)
	yield := facts["pv.energy.generated"]
	if yield.Quality.Availability != semreg.AvailabilityUnavailable || facts[monitoredFactorID].Quality.Availability != semreg.AvailabilityAvailable {
		t.Fatalf("direction withdrawal did not isolate the aggregate: %+v", yield)
	}
	source.AggregateEnergy[0].Direction.PositiveDirection = "consume"
	runtime.sourceNotice(source)
	retiredCallback(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 1})
	if current := monitoringFacts(t, ctx, site)[monitoredFactorID]; current.Quality.Freshness == semreg.FreshnessStale {
		t.Fatal("an aborted attempt retired the current publication")
	}
	runtime.sourceNotice(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 1})
	source.Configuration[0].Coefficient = 25
	runtime.sourceNotice(source)
	facts = monitoringFacts(t, ctx, site)
	assertManagedAggregateEnergy(t, facts, semreg.AvailabilityAvailable, semreg.FreshnessStale)
	stale := facts[monitoredFactorID]
	if stale.Value == nil || stale.Value.Quantity == nil || stale.Value.Quantity.Number != magnitude || stale.Quality.Freshness != semreg.FreshnessStale {
		t.Fatalf("retired generation altered the retained observation: %+v", stale)
	}
	source.Generation = 2
	source.Configuration[0].Generation = 2
	source.Configuration[0].Carrier = "notify"
	source.Configuration[0].ObservedAt = at.Add(1)
	source.Configuration[0].Scale = 0
	runtime.sourceNotice(source)
	runtime.sourceNotice(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 1})
	successor := monitoringFacts(t, ctx, site)[monitoredFactorID]
	if successor.Value == nil || successor.Value.Quantity == nil || successor.Value.Quantity.Number.Coefficient != "25" ||
		successor.Quality.Freshness == semreg.FreshnessStale {
		t.Fatalf("the old connection retirement affected the new connection: %+v", successor)
	}
	source.Configuration = nil
	runtime.sourceNotice(source)
	omitted := monitoringFacts(t, ctx, site)[monitoredFactorID]
	if omitted.Value == nil || omitted.Value.Quantity == nil || omitted.Value.Quantity.Number != successor.Value.Quantity.Number ||
		omitted.Quality.Availability != semreg.AvailabilityUnavailable {
		t.Fatalf("the observed omission did not hold the value as unavailable: %+v", omitted)
	}
}

func assertManagedAggregateEnergy(t *testing.T, facts map[semreg.DefinitionID]semreg.FactCandidate, availability semreg.Availability, freshness semreg.Freshness) {
	t.Helper()
	for _, expected := range []struct {
		id          semreg.DefinitionID
		coefficient string
	}{
		{"pv.energy.generated", "72"},
		{"storage.system.energy_discharged", "108"},
	} {
		fact := facts[expected.id]
		if fact.Quality.Availability != availability || fact.Quality.Freshness != freshness ||
			fact.Value == nil || fact.Value.Quantity == nil || fact.Value.Quantity.Unit != "unit.joule" ||
			fact.Value.Quantity.Number.Coefficient != expected.coefficient || fact.Value.Quantity.Number.Exponent10 != 2 {
			t.Fatalf("managed aggregate %s lost value or lifecycle: %+v", expected.id, fact)
		}
	}
}

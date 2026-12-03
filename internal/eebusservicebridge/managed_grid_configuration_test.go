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

func monitoringFactor(t *testing.T, ctx context.Context, site *host.Site) semreg.FactCandidate {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range cut.Snapshots {
		for _, fact := range snapshot.Facts {
			if fact.Key.FactID == "infrastructure.limit.pv_curtailment_factor" && len(fact.Candidates) == 1 {
				return fact.Candidates[0]
			}
		}
	}
	t.Fatal("paired configuration did not reach the ordinary SemReg host")
	return semreg.FactCandidate{}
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
		Kind: eebusfacade.RemoteSourceQualifiedConfiguration, SKI: ski, Generation: 1,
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
	factor := monitoringFactor(t, ctx, site)
	if factor.Value == nil || factor.Value.Quantity == nil {
		t.Fatalf("managed observation has no quantity: %+v", factor)
	}
	magnitude := factor.Value.Quantity.Number
	if magnitude.Coefficient != "123456789012345678" || magnitude.Exponent10 != -18 ||
		factor.Times.SourceAt == nil || factor.Times.SourceAt.UnixNanoseconds != semreg.Int64(fmt.Sprint(at.UnixNano())) {
		t.Fatalf("ratio or original source time changed: %+v, %+v", magnitude, factor.Times.SourceAt)
	}
	retiredCallback(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 1})
	if current := monitoringFactor(t, ctx, site); current.Quality.Freshness == semreg.FreshnessStale {
		t.Fatal("an aborted attempt retired the current publication")
	}
	runtime.sourceNotice(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 1})
	source.Configuration[0].Coefficient = 25
	runtime.sourceNotice(source)
	stale := monitoringFactor(t, ctx, site)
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
	successor := monitoringFactor(t, ctx, site)
	if successor.Value == nil || successor.Value.Quantity == nil || successor.Value.Quantity.Number.Coefficient != "25" ||
		successor.Quality.Freshness == semreg.FreshnessStale {
		t.Fatalf("the old connection retirement affected the new connection: %+v", successor)
	}
	source.Configuration = nil
	runtime.sourceNotice(source)
	omitted := monitoringFactor(t, ctx, site)
	if omitted.Value == nil || omitted.Value.Quantity == nil || omitted.Value.Quantity.Number != successor.Value.Quantity.Number ||
		omitted.Quality.Availability != semreg.AvailabilityUnavailable {
		t.Fatalf("the observed omission did not hold the value as unavailable: %+v", omitted)
	}
}

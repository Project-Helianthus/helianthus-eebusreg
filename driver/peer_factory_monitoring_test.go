package driver

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type startupMonitoringRuntime struct {
	pairingRuntime
	source eebusfacade.RemoteSourceNotice
}

func (runtime *startupMonitoringRuntime) Start(ctx context.Context) error {
	if err := runtime.pairingRuntime.Start(ctx); err != nil {
		return err
	}
	runtime.sourceNotice(runtime.source)
	return nil
}

type monitoredPeerFactory struct {
	*Factory
	runtime  *startupMonitoringRuntime
	instance *peerInstance
}

func (factory *monitoredPeerFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: Kind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (factory *monitoredPeerFactory) Construct(_ context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	if factory.instance == nil {
		factory.instance = &peerInstance{
			key: plan.Instance, config: eebusruntime.Config{Enabled: true}, runtime: factory.runtime,
			admin: &pairingAdmin{},
		}
	}
	return factory.instance, nil
}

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
		testManagedPeerPublishesQualifiedConfiguration(t, "GridConnectionPointOfPremises", "")
	})
	t.Run("cem surrogate", func(t *testing.T) {
		testManagedPeerPublishesQualifiedConfiguration(t, "CEM", "relayed")
	})
}

func testManagedPeerPublishesQualifiedConfiguration(t *testing.T, entityType, rank string) {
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
			Coefficient: 123456789012345678, Exponent10: -16,
		}},
	}
	native := configurationRemote(ski, 1, source.Configuration)
	if len(native.Entities) != 1 || native.Entities[0].Type != entityType || native.Entities[0].Readings[0].Rank != rank {
		t.Fatalf("configuration provenance = %+v, want %s and rank %q", native.Entities, entityType, rank)
	}
	runtime := &startupMonitoringRuntime{source: source}
	factory := &monitoredPeerFactory{Factory: NewFactory(), runtime: runtime}
	retry, err := factory.Construct(ctx, semdriver.InstancePlan{Instance: "registered-peer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := retry.Start(ctx, &pairingSession{}); err == nil {
		t.Fatal("startup without the pairing namespace unexpectedly succeeded")
	}
	retiredCallback := runtime.sourceNotice
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.monitor", BridgeID: "bridge.monitor", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: Kind, Instance: "registered-peer", Enabled: true}},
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
	if factory.instance.monitoring.session == nil {
		t.Fatal("management monitoring did not receive a host publication session")
	}
	if current := factory.instance.monitoring.active[ski]; !current.published {
		t.Fatalf("managed callback did not publish: %+v", current)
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
	source.Configuration[0].Exponent10 = 0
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

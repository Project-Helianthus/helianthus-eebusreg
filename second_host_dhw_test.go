package eebusruntime_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestSecondHostDHWRoutesExactTemperatureSetting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	owners := eebusruntime.NewSecondHostDHWOwnerFactory(t, false)
	factory, startup := startSecondHostDHW(t, ctx, owners)
	wire := factory.runtime.GridGuard(t)
	circuits := []string{"circuit-a", "circuit-b"}
	for _, name := range circuits {
		resource := "resource:" + name
		waitSecondHostDHWTemperature(t, ctx, factory.runtime, startup.binding, resource)
		native := secondHostNativeEntity(t, wire, startup.binding, resource)
		expiry := make(chan time.Time, 1)
		write := native.SetpointWrite(t, func(deadline time.Time) { expiry <- deadline })
		if result := write(ctx, 2, 52, true); result != offlinepeer.Accepted {
			t.Fatalf("native write for %s returned %d (approval observed: %t, owner calls: %d)", name, result, len(expiry) > 0, len(owners.PeerDispatches(semdriver.InstanceKey(name))))
		}
		dispatches := owners.PeerDispatches(semdriver.InstanceKey(name))
		if len(dispatches) != 1 {
			t.Fatalf("%s owner dispatches: %v", name, dispatches)
		}
		got := dispatches[0]
		select {
		case original := <-expiry:
			if original.IsZero() || !got.Deadline.Equal(original) || got.Dispatch.Request.Timeout <= 0 {
				t.Fatalf("owner deadline %v differs from native %v", got.Deadline, original)
			}
		case <-ctx.Done():
			t.Fatal("native invocation did not expose its original deadline")
		}
		request := got.Dispatch.Request
		if request.Operation.ID != "thermal.dhw.operation_set_temperature_setpoint" || len(request.Arguments) != 2 {
			t.Fatalf("wrong owner setting for %s: %+v", name, request)
		}
		dimensions := got.Dispatch.ExpectedEffect.Fact.Dimensions
		if len(dimensions) != 2 || dimensions[0].ID != "thermal.dimension.dhw" ||
			dimensions[0].Value.Text == nil || *dimensions[0].Value.Text != resource ||
			dimensions[1].ID != "thermal.dimension.dhw_setpoint" || dimensions[1].Value.Quantity == nil ||
			dimensions[1].Value.Quantity.Number != (semreg.Decimal{Coefficient: "2"}) {
			t.Fatalf("wrong circuit or setpoint in the expected effect: %+v", dimensions)
		}
		assertSecondHostQuantity(t, request.Arguments[0], "thermal.dhw.key_temperature_setpoint", "unit.one", semreg.Decimal{Coefficient: "2"})
		assertSecondHostQuantity(t, request.Arguments[1], "thermal.dhw.setpoint_temperature_value", "unit.kelvin", semreg.Decimal{Coefficient: "32515", Exponent10: -2})
	}
	for _, name := range circuits {
		if dispatches := owners.PeerDispatches(semdriver.InstanceKey(name)); len(dispatches) != 1 {
			t.Fatalf("peer writes did not remain isolated to the selected circuit %s: %v", name, dispatches)
		}
	}
}

func waitSecondHostDHWTemperature(t *testing.T, ctx context.Context, runtime *offlinepeer.Runtime, binding *eebusruntime.OutputBinding, resource string) {
	t.Helper()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		address := binding.EntityAddress(resource)
		if address != "" && runtime.HasDHWTemperatureConfiguration(address) {
			return
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("ordinary host did not announce the addressed DHW temperature configuration for %s: %v", resource, ctx.Err())
		}
	}
}

func TestSecondHostDHWRoutesExactMode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	owners := eebusruntime.NewSecondHostDHWOwnerFactory(t, true)
	factory, startup := startSecondHostDHW(t, ctx, owners)
	wire := factory.runtime.GridGuard(t)
	circuits := []string{"circuit-a", "circuit-b"}
	for _, name := range circuits {
		waitSecondHostDHWSystemFunction(t, ctx, factory.runtime, startup.binding, "resource:"+name, 1)
	}
	for _, name := range circuits {
		resource := "resource:" + name
		native := secondHostNativeEntity(t, wire, startup.binding, resource)
		expiry := make(chan time.Time, 3)
		write := native.ModeWrite(t, func(deadline time.Time) { expiry <- deadline })
		if result := write(ctx, 1, 1); result != offlinepeer.Accepted {
			t.Fatalf("native mode write for %s returned %d after %d approvals and %d owner calls", name, result, len(expiry), len(owners.PeerDispatches(semdriver.InstanceKey(name))))
		}
		dispatches := owners.PeerDispatches(semdriver.InstanceKey(name))
		if len(dispatches) != 1 {
			t.Fatalf("%s owner dispatches: %v", name, dispatches)
		}
		dispatch := dispatches[0]
		select {
		case original := <-expiry:
			if original.IsZero() || !dispatch.Deadline.Equal(original) || dispatch.Dispatch.Request.Timeout <= 0 {
				t.Fatalf("owner deadline %v differs from native %v", dispatch.Deadline, original)
			}
		case <-ctx.Done():
			t.Fatal("native invocation did not expose its original deadline")
		}
		request := dispatch.Dispatch.Request
		dimensions := dispatch.Dispatch.ExpectedEffect.Fact.Dimensions
		if request.Operation.ID != "thermal.operation.set_dhw_mode" || len(request.Arguments) != 1 ||
			request.Arguments[0].ID != "thermal.mode.dhw" || request.Arguments[0].Value.Symbol == nil ||
			request.Arguments[0].Value.Symbol.Token != "auto" || len(dimensions) != 1 ||
			dimensions[0].ID != "thermal.dimension.dhw" || dimensions[0].Value.Text == nil ||
			*dimensions[0].Value.Text != resource {
			t.Fatalf("wrong mode request or expected effect: %+v", dispatch)
		}
		if result := write(ctx, 1, 3); result == offlinepeer.Accepted {
			t.Fatal("unobserved mode accepted")
		}
	}
	for _, name := range []string{"circuit-a", "circuit-b"} {
		if dispatches := owners.PeerDispatches(semdriver.InstanceKey(name)); len(dispatches) != 1 {
			t.Fatalf("independent owner dispatches for %s: %v", name, dispatches)
		}
	}
}

func waitSecondHostDHWSystemFunction(t *testing.T, ctx context.Context, runtime *offlinepeer.Runtime,
	binding *eebusruntime.OutputBinding, resource string, scenario uint,
) {
	t.Helper()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		address := binding.EntityAddress(resource)
		if address != "" && runtime.HasDHWSystemFunctionConfiguration(address, scenario) {
			return
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("ordinary host did not announce DHW system-function scenario %d for %s: %v", scenario, resource, ctx.Err())
		}
	}
}

func startSecondHostDHW(t *testing.T, ctx context.Context, owners *eebusruntime.SecondHostPowerOwnerFactory) (*secondHostPeerFactory, secondHostPeerStartup) {
	t.Helper()
	factory := newSecondHostPeerFactory(t)
	ownersReady := make(chan struct{})
	factory.wrapSession = offlinepeer.WaitForInitialPublication(ownersReady)
	raw, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	instances := []host.InstanceConfig{
		{Kind: owners.Kind(), Instance: "circuit-a", Enabled: true},
		{Kind: owners.Kind(), Instance: "circuit-b", Enabled: true},
		{Kind: eebusdriver.Kind, Instance: "dhw", Enabled: true, Options: raw},
	}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "offline-setpoint-fixture", BridgeID: "bridge.limit", StateDir: t.TempDir(), Instances: instances,
	}, factory, owners)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close second host: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var startup secondHostPeerStartup
	select {
	case startup = <-factory.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if startup.err != nil || startup.binding == nil {
		t.Fatalf("ordinary peer startup: %+v", startup)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	close(ownersReady)
	return factory, startup
}

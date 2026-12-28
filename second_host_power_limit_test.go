package eebusruntime_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

// secondHostStep bounds one step of the fixture. A step starts when the one
// before it has been observed to finish, so a slow step leaves the next its
// whole limit and a missing observation still ends the step that waits for it.
func secondHostStep(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestSecondHostPowerLimitRoutesAddressedWrites(t *testing.T) {
	factory := newSecondHostPeerFactory(t)
	owners := eebusruntime.NewSecondHostPowerOwnerFactory(t)
	config := eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"),
		PairingPolicy: eebusruntime.PairingPolicyClosed,
		OutputPowerLimitFallbacks: []eebusruntime.OutputPowerLimitFallback{
			secondHostFallback("resource:evse:01", eebusruntime.PowerLimitDirectionConsumption),
			secondHostFallback("resource:inverter:solar", eebusruntime.PowerLimitDirectionProduction),
		},
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	instances := append(owners.Configs(), host.InstanceConfig{
		Kind: eebusdriver.Kind, Instance: "limits", Enabled: true, Options: raw,
	})
	// The synthetic owners above are built before the first limit starts.
	began, ctx := time.Now(), secondHostStep(t)
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "offline-limit-fixture", BridgeID: "bridge.limit", StateDir: t.TempDir(), Instances: instances,
	}, factory, owners)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(secondHostStep(t)); err != nil {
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
		t.Fatalf("ordinary peer did not start: %v", ctx.Err())
	}
	if startup.err != nil || startup.binding == nil {
		t.Fatalf("ordinary peer startup: %+v", startup)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatalf("initial publications: %v", err)
	}
	t.Logf("second host ready after %v", time.Since(began))
	wire := factory.runtime.GridGuard(t)
	inverter, evse := secondHostPowerCases()
	t.Run("inverter", func(t *testing.T) {
		ctx := secondHostStep(t)
		admitSecondHostInverter(t, ctx, factory.runtime, startup.binding, owners, inverter)
		assertSecondHostPeerLimit(t, ctx, factory, startup.binding, owners, wire, inverter)
	})
	t.Run("heat pump", func(t *testing.T) {
		ctx := secondHostStep(t)
		assertSecondHostHeatPump(t, ctx, factory, startup.binding, owners, wire)
	})
	t.Run("evse", func(t *testing.T) {
		ctx := secondHostStep(t)
		assertSecondHostPeerLimit(t, ctx, factory, startup.binding, owners, wire, evse)
		assertSecondHostRetiredOwner(t, ctx, site, startup, owners, wire, evse)
	})
}

func deviceFixtureService(fixture *eebusruntime.DevicePowerLimitFixture) *eebusservicebridge.Service {
	runtime := vehicleFixtureField(fixture, "runtime").Interface()
	node := vehicleFixtureField(runtime, "node").Interface()
	return vehicleFixtureField(node, "service").Interface().(*eebusservicebridge.Service)
}

func TestPowerLimitLateDeviceValueKeepsThePeerFeatures(t *testing.T) {
	configured := eebusruntime.DeviceValue{Fact: "evse.limit.configured_current", Value: "16", Unit: "unit.ampere"}
	duration := eebusruntime.DeviceValue{Fact: "energy.limit.consumption_failsafe_duration_minimum", Value: "10800", Unit: "unit.second"}
	fixture := eebusruntime.NewDevicePowerLimitFixture(t, t.TempDir())
	fixture.ApplyCharger(t, false, configured)
	service := deviceFixtureService(fixture)
	peer := newVehicleReader(t, service)
	entity := peer.discover(t)["EVSE"][0]
	before := peer.discovery(t)
	fixture.ApplyCharger(t, false, configured, duration,
		eebusruntime.DeviceValue{Fact: "energy.limit.consumption_failsafe_power", Value: "4000", Unit: "unit.watt"})
	if after := peer.discovery(t); !reflect.DeepEqual(after.FeatureInformation, before.FeatureInformation) {
		t.Fatalf("features moved: %+v, before %+v", after.FeatureInformation, before.FeatureInformation)
	}
	server := before.server(t, entity, "DeviceConfiguration")
	requireFamilyLimit(t, peer, server, "failsafeConsumptionActivePowerLimit", 4000)
	var values json.RawMessage
	peer.read(t, server, "deviceConfigurationKeyValueListData", &values)
	if !strings.Contains(string(values), "PT3H") {
		t.Fatalf("duration was not published: %s", values)
	}
}

func TestPowerLimitPeerReadsTheDeviceFailsafe(t *testing.T) {
	configured := eebusruntime.DeviceValue{Fact: "evse.limit.configured_current", Value: "16", Unit: "unit.ampere"}
	for _, test := range []struct {
		name, entity, key string
		watts             float64
		apply             func(*testing.T, *eebusruntime.DevicePowerLimitFixture)
	}{
		{"configured current", "EVSE", "failsafeConsumptionActivePowerLimit", 11040, func(t *testing.T, fixture *eebusruntime.DevicePowerLimitFixture) {
			fixture.ApplyCharger(t, false, configured)
		}},
		{"late device failsafe", "EVSE", "failsafeConsumptionActivePowerLimit", 4000, func(t *testing.T, fixture *eebusruntime.DevicePowerLimitFixture) {
			fixture.ApplyCharger(t, false, configured)
			fixture.ApplyCharger(t, false, configured, eebusruntime.DeviceValue{Fact: "energy.limit.consumption_failsafe_power", Value: "4", Unit: "unit.watt"})
			fixture.ApplyCharger(t, false, configured, eebusruntime.DeviceValue{Fact: "energy.limit.consumption_failsafe_power", Value: "4000", Unit: "unit.watt"})
		}},
		{"inverter nominal maximum", "Inverter", "failsafeProductionActivePowerLimit", 6500, func(t *testing.T, fixture *eebusruntime.DevicePowerLimitFixture) {
			fixture.ApplyInverter(t, eebusruntime.DeviceValue{Fact: "pv.nameplate.production_nominal_maximum", Value: "6500", Unit: "unit.watt"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := eebusruntime.NewDevicePowerLimitFixture(t, t.TempDir())
			test.apply(t, fixture)
			service := deviceFixtureService(fixture)
			peer := newVehicleReader(t, service)
			entities := peer.discover(t)[test.entity]
			if len(entities) != 1 {
				t.Fatalf("%s entities = %v", test.entity, entities)
			}
			server := peer.discovery(t).server(t, entities[0], "DeviceConfiguration")
			requireFamilyLimit(t, peer, server, test.key, test.watts)
		})
	}
}

func TestPowerLimitPeerFailsafeWriteOverlappingAReapplyIsAccepted(t *testing.T) {
	fixture := eebusruntime.NewDevicePowerLimitFixture(t, t.TempDir())
	fixture.ApplyCharger(t, false, eebusruntime.DeviceValue{Fact: "evse.limit.configured_current", Value: "16", Unit: "unit.ampere"})
	peer := newVehicleReader(t, deviceFixtureService(fixture))
	entity := peer.discover(t)["EVSE"][0]
	client := peer.installSettingClient(t, "CEM", []string{"DeviceConfiguration"})[0]
	server := peer.discovery(t).server(t, entity, "DeviceConfiguration")
	bindFamilyBatteryFeature(t, peer, client, server, "DeviceConfiguration")
	id := requireFamilyLimit(t, peer, server, "failsafeConsumptionActivePowerLimit", 11040)
	stored := fixture.ReapplyDuringFailsafeWrite(t)
	peer.sendSetting(t, client, server, "write", "deviceConfigurationKeyValueListData", map[string]any{
		"deviceConfigurationKeyValueData": []any{map[string]any{
			"keyId": id, "value": map[string]any{"scaledNumber": map[string]int{"number": 7755, "scale": 0}},
		}},
	}, true, json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
	if watts, overlaps := stored(); watts != 7755 || overlaps != 1 {
		t.Fatalf("stored %d W after %d overlapping re-applies", watts, overlaps)
	}
	requireFamilyLimit(t, peer, server, "failsafeConsumptionActivePowerLimit", 7755)
}

type secondHostPowerCase struct {
	instance                  semdriver.InstanceKey
	resource, target          string
	direction                 eebusruntime.PowerLimitDirection
	watts                     float64
	operation, argument, unit semreg.DefinitionID
	number                    semreg.Decimal
}

func secondHostPowerCases() (inverter, evse secondHostPowerCase) {
	inverter = secondHostPowerCase{"inverter", "resource:inverter:solar", "resource:inverter:solar", eebusruntime.PowerLimitDirectionProduction, -5000, "pv.operation.set_active_power_limit", "pv.limit.active_power", "unit.watt", semreg.Decimal{Coefficient: "5", Exponent10: 3}}
	evse = secondHostPowerCase{"evse", "resource:evse:01", "resource:connector:01", eebusruntime.PowerLimitDirectionConsumption, 11000, "evse.operation.set_allocated_current", "evse.limit.allocated_current", "unit.ampere", semreg.Decimal{Coefficient: "15"}}
	return inverter, evse
}

func assertSecondHostHeatPump(t *testing.T, ctx context.Context, factory *secondHostPeerFactory, binding *eebusruntime.OutputBinding, owners *eebusruntime.SecondHostPowerOwnerFactory, wire *offlinepeer.Peer) {
	t.Helper()
	const resource = "resource:heat-pump:01"
	address := waitSecondHostEntity(t, ctx, binding, resource)
	if !factory.runtime.HasPowerLimit(address, eebusruntime.PowerLimitDirectionConsumption) {
		t.Fatalf("heat pump missing addressed LPC: %v", binding.MonitoringLoss(resource))
	}
	entity := secondHostNativeEntity(t, wire, binding, resource)
	if !entity.IsHeatPump() {
		t.Fatal("the heating target is not a heat-pump entity")
	}
	target := wire.Bind(t, entity, eebusruntime.PowerLimitDirectionConsumption)
	for _, active := range []bool{true, false} {
		before := len(owners.PeerDispatches("heat-pump"))
		code, original := wire.Write(t, ctx, target, 2473.5, active)
		calls := owners.PeerDispatches("heat-pump")
		if code != offlinepeer.Accepted || len(calls) != before+1 {
			t.Fatalf("heating LPC active=%t, result=%d, owner calls=%d, want code 0 and %d calls", active, code, len(calls), before+1)
		}
		call := calls[before]
		assertSecondHostDeadline(t, call, original)
		dispatch := call.Dispatch
		arguments, dimensions := dispatch.Request.Arguments, dispatch.ExpectedEffect.Fact.Dimensions
		if dispatch.Request.Operation.ID != "energy.operation.set_consumption_limit" || len(dimensions) != 1 || dimensions[0].Value.Text == nil || *dimensions[0].Value.Text != resource {
			t.Fatalf("wrong heat-pump operation target: %+v", dispatch)
		}
		if len(arguments) != 3 || arguments[0].ID != "energy.limit.consumption_active" || arguments[0].Value.Boolean == nil || *arguments[0].Value.Boolean != active {
			t.Fatalf("wrong heat-pump active argument: %+v", arguments)
		}
		assertSecondHostQuantity(t, arguments[1], "energy.limit.consumption_active_power", "unit.watt", semreg.Decimal{Coefficient: "24735", Exponent10: -1})
		assertSecondHostQuantity(t, arguments[2], "energy.limit.consumption_duration", "unit.second", semreg.Decimal{Coefficient: "3", Exponent10: 1})
	}
}

func assertSecondHostQuantity(t *testing.T, argument semreg.TypedField, id, unit semreg.DefinitionID, number semreg.Decimal) {
	t.Helper()
	if value := argument.Value; argument.ID != id || value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != unit || value.Quantity.Number != number {
		t.Fatalf("unexpected %s quantity: %+v", id, value.Quantity)
	}
}

func admitSecondHostInverter(t *testing.T, ctx context.Context, node *offlinepeer.Runtime, binding *eebusruntime.OutputBinding, owners *eebusruntime.SecondHostPowerOwnerFactory, test secondHostPowerCase) {
	t.Helper()
	address := waitSecondHostEntity(t, ctx, binding, test.resource)
	served := func() bool {
		return node.HasPowerLimit(address, test.direction)
	}
	if served() || len(owners.PeerDispatches(test.instance)) != 0 {
		t.Fatal("an unqualified inverter route exposed an LPC/LPP control")
	}
	initial := binding.MonitoringLoss(test.resource)
	gaps := []string{"heartbeat", "failsafe production active power limit", "failsafe duration minimum"}
	for _, gap := range gaps {
		if !slices.Contains(initial, gap) {
			t.Fatalf("unserved %s missing initial gap %q: %v", test.resource, gap, initial)
		}
	}
	if err := owners.PublishDeferredRoute(ctx, test.instance); err != nil {
		t.Fatal(err)
	}
	waitSecondHost(t, ctx, "the qualified inverter route to expose its power limit", served)
	after := binding.MonitoringLoss(test.resource)
	for _, gap := range gaps {
		if slices.Contains(after, gap) {
			t.Fatalf("served LPP retained gap %q: %v", gap, after)
		}
	}
	if !slices.Contains(initial, "device classification") || !slices.Contains(after, "device classification") {
		t.Fatalf("LPP changed unrelated device classification loss: %v → %v", initial, after)
	}
}

func waitSecondHost(t *testing.T, ctx context.Context, what string, reached func() bool) {
	t.Helper()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for !reached() {
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", what, ctx.Err())
		}
	}
}

func assertSecondHostPeerLimit(t *testing.T, ctx context.Context, factory *secondHostPeerFactory, binding *eebusruntime.OutputBinding, owners *eebusruntime.SecondHostPowerOwnerFactory, wire *offlinepeer.Peer, test secondHostPowerCase) {
	t.Helper()
	address := waitSecondHostEntity(t, ctx, binding, test.resource)
	if !factory.runtime.HasPowerLimit(address, test.direction) {
		t.Fatalf("%s has no %s power limit (%v)", test.resource, test.direction, binding.MonitoringLoss(test.resource))
	}
	entity := secondHostNativeEntity(t, wire, binding, test.resource)
	target := wire.Bind(t, entity, test.direction)
	if test.direction == eebusruntime.PowerLimitDirectionProduction {
		code, _ := wire.Write(t, ctx, target, test.watts, true)
		if code != offlinepeer.CommandRejected || len(owners.PeerDispatches(test.instance)) != 0 {
			t.Fatalf("inverter write before the first heartbeat reached the owner or returned %d", code)
		}
	}
	publishAndWaitForSecondHostHeartbeat(t, ctx, binding, wire, entity, test.resource)
	var acceptedRoute operation.Route
	for _, vote := range []struct {
		refuse, active bool
		want           int
	}{
		{false, true, offlinepeer.Accepted},
		{true, true, offlinepeer.CommandRejected},
		{false, false, offlinepeer.Accepted},
	} {
		before := len(owners.PeerDispatches(test.instance))
		if vote.refuse {
			owners.RefuseNextPeerWrite(test.instance)
		}
		code, deadline := wire.Write(t, ctx, target, test.watts, vote.active)
		calls := owners.PeerDispatches(test.instance)
		if code != vote.want || len(calls) != before+1 {
			t.Fatalf("%s active=%t refusal=%t, result=%d owner calls=%d, want %d/%d", test.resource, vote.active, vote.refuse, code, len(calls), vote.want, before+1)
		}
		assertSecondHostDispatch(t, calls[before], deadline, test, vote.active)
		// Boolean release has no effect fact, so the exact scoped route
		// is the common resource identity across active and release writes.
		if acceptedRoute == (operation.Route{}) {
			acceptedRoute = calls[before].Dispatch.Route
		} else if calls[before].Dispatch.Route != acceptedRoute {
			t.Fatalf("peer write changed the addressed setting route: %+v, want %+v", calls[before].Dispatch.Route, acceptedRoute)
		}
	}
}

func assertSecondHostRetiredOwner(t *testing.T, ctx context.Context, site *host.Site, startup secondHostPeerStartup, owners *eebusruntime.SecondHostPowerOwnerFactory, wire *offlinepeer.Peer, test secondHostPowerCase) {
	t.Helper()
	ref := life.Ref{Driver: owners.Kind(), Instance: test.instance}
	status, err := site.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	epoch, generation := status.Epoch, status.Generation
	originalOwner := eebusruntime.SecondHostBoundPowerOwner(startup.binding, test.resource)
	if originalOwner == "" {
		t.Fatal("no original bound owner")
	}
	calls := owners.PeerDispatches(test.instance)
	original := calls[0].Dispatch
	if _, err := site.SetDesired(ctx, ref, life.MethodRestart, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	waitSecondHost(t, ctx, "the restarted owner to run", func() bool {
		status, err = site.Snapshot(ref)
		return err == nil && status.ObservedState == life.ObservedRunning && (status.Epoch != epoch || status.Generation > generation)
	})
	result, err := startup.session.ScopedOperations().Invoke(ctx, original.Request)
	if err != nil || result.Delivery != operation.DeliveryNotSent || result.Reason != call.ReasonNoRoute {
		t.Fatalf("retired generation request: %+v, %v", result, err)
	}
	if got := len(owners.PeerDispatches(test.instance)); got != len(calls) {
		t.Fatalf("retired route reached an executor: calls %d, want %d", got, len(calls))
	}
	// The production output binding must converge on the live generation.
	waitSecondHost(t, ctx, "the output binding to take the live owner", func() bool {
		owner := eebusruntime.SecondHostBoundPowerOwner(startup.binding, test.resource)
		return owner != "" && owner != originalOwner
	})
	entity := secondHostNativeEntity(t, wire, startup.binding, test.resource)
	target := wire.Bind(t, entity, test.direction)
	publishAndWaitForSecondHostHeartbeat(t, ctx, startup.binding, wire, entity, test.resource)
	code, deadline := wire.Write(t, ctx, target, test.watts, true)
	wantCalls := len(calls) + 1
	calls = owners.PeerDispatches(test.instance)
	if code != offlinepeer.Accepted || len(calls) != wantCalls {
		t.Fatalf("successor route result %d, peer calls %d", code, len(calls))
	}
	successor := calls[len(calls)-1]
	assertSecondHostDispatch(t, successor, deadline, test, true)
	if successor.Dispatch.Route == original.Route {
		t.Fatalf("successor reused the retired route: %+v", original.Route)
	}
}

func publishAndWaitForSecondHostHeartbeat(t *testing.T, ctx context.Context, binding *eebusruntime.OutputBinding, wire *offlinepeer.Peer, entity offlinepeer.Entity, resource string) {
	t.Helper()
	wire.Heartbeat(entity)
	waitSecondHost(t, ctx, "the peer heartbeat of "+resource, func() bool {
		return eebusruntime.SecondHostPowerHeartbeatObserved(binding, resource)
	})
}

func assertSecondHostDispatch(t *testing.T, observed eebusruntime.SecondHostPowerDispatch, original <-chan time.Time, test secondHostPowerCase, active bool) {
	t.Helper()
	dispatch := observed.Dispatch
	if dispatch.Request.Operation.ID != test.operation {
		t.Fatalf("operation or timeout: %+v, deadline %v", dispatch.Request, observed.Deadline)
	}
	assertSecondHostDeadline(t, observed, original)
	arguments, dimensions := dispatch.Request.Arguments, dispatch.ExpectedEffect.Fact.Dimensions
	if len(arguments) != 1 || arguments[0].ID != test.argument {
		t.Fatalf("unexpected operation resource or argument for %s: %+v", test.resource, dispatch)
	}
	value := arguments[0].Value
	if active {
		if len(dimensions) != 1 || dimensions[0].Value.Text == nil || *dimensions[0].Value.Text != test.target {
			t.Fatalf("operation targeted the wrong resource: %+v", dimensions)
		}
		if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != test.unit || value.Quantity.Number != test.number {
			t.Fatalf("unexpected active quantity: %+v", value.Quantity)
		}
	} else if value.Kind != semreg.ValueBoolean || value.Boolean == nil || *value.Boolean || value.Quantity != nil {
		t.Fatalf("inactive value did not carry typed release: %+v", value)
	}
}

func assertSecondHostDeadline(t *testing.T, observed eebusruntime.SecondHostPowerDispatch, native <-chan time.Time) {
	t.Helper()
	if request := observed.Dispatch.Request; request.Timeout <= 0 || request.Timeout > offlinepeer.ApprovalTimeout || observed.Deadline.IsZero() {
		t.Fatalf("invalid owner budget %v, deadline %v", request.Timeout, observed.Deadline)
	}
	var original time.Time
	select {
	case original = <-native:
	case <-time.After(offlinepeer.ApprovalTimeout):
		t.Fatal("native approval did not deliver an original deadline")
	}
	if original.IsZero() || !observed.Deadline.Equal(original) {
		t.Fatalf("owner deadline %v differs from native deadline %v", observed.Deadline, original)
	}
}

func secondHostFallback(resource string, direction eebusruntime.PowerLimitDirection) eebusruntime.OutputPowerLimitFallback {
	return eebusruntime.OutputPowerLimitFallback{
		Resource: semreg.ResourceID(resource), Direction: direction,
		Power: semreg.Quantity{Number: semreg.Decimal{Coefficient: "1", Exponent10: 3}, Unit: "unit.watt"},
	}
}

func waitSecondHostEntity(t *testing.T, ctx context.Context, binding *eebusruntime.OutputBinding, resource string) string {
	t.Helper()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		if address := binding.EntityAddress(resource); address != "" {
			return address
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("ordinary host did not publish %s: %v", resource, ctx.Err())
		}
	}
}

type secondHostPeerFactory struct {
	*eebusdriver.Factory
	runtime     *offlinepeer.Runtime
	started     chan secondHostPeerStartup
	wrapSession func(semdriver.Session) semdriver.Session
}

type secondHostPeerStartup struct {
	binding *eebusruntime.OutputBinding
	session semdriver.Session
	err     error
}

type secondHostPeerInstance struct {
	semdriver.Instance
	started     chan secondHostPeerStartup
	wrapSession func(semdriver.Session) semdriver.Session
}

func newSecondHostPeerFactory(t *testing.T) *secondHostPeerFactory {
	t.Helper()
	return &secondHostPeerFactory{
		Factory: eebusdriver.NewFactory(), runtime: offlinepeer.NewRuntime(t),
		started: make(chan secondHostPeerStartup, 1),
	}
}

func secondHostNativeEntity(t *testing.T, wire *offlinepeer.Peer, binding *eebusruntime.OutputBinding, resource string) offlinepeer.Entity {
	t.Helper()
	return wire.Entity(t, binding.ParentAddress(resource), binding.EntityAddress(resource))
}

func (factory *secondHostPeerFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	instance, err := factory.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	// The production factory still owns startup. Only its network transport
	// is replaced to keep the addressed SPINE fixture offline.
	runtime := secondHostInstanceField(instance, "runtime")
	runtime.Set(reflect.ValueOf(factory.runtime))
	return &secondHostPeerInstance{Instance: instance, started: factory.started, wrapSession: factory.wrapSession}, nil
}

func (instance *secondHostPeerInstance) Start(ctx context.Context, session semdriver.Session) error {
	if instance.wrapSession != nil {
		session = instance.wrapSession(session)
	}
	err := instance.Instance.Start(ctx, session)
	binding, _ := secondHostInstanceField(instance.Instance, "binding").Interface().(*eebusruntime.OutputBinding)
	instance.started <- secondHostPeerStartup{binding: binding, session: session, err: err}
	return err
}

func secondHostInstanceField(instance semdriver.Instance, name string) reflect.Value {
	field := reflect.ValueOf(instance).Elem().FieldByName(name)
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

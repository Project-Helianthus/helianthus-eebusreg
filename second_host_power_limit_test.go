package eebusruntime_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

func TestSecondHostPowerLimitRoutesAddressedWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "offline-limit-fixture", BridgeID: "bridge.limit", StateDir: t.TempDir(), Instances: instances,
	}, factory, owners)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelClose()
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
	wire := newSecondHostWire(t, factory.local)
	inverter, evse := secondHostPowerCases()
	t.Run("inverter", func(t *testing.T) {
		admitSecondHostInverter(t, ctx, factory.node, startup.binding, owners, inverter)
		assertSecondHostPeerLimit(t, ctx, factory, startup.binding, owners, &wire, inverter)
	})
	t.Run("heat pump", func(t *testing.T) {
		assertSecondHostHeatPump(t, ctx, factory, startup.binding, owners, &wire)
	})
	t.Run("evse", func(t *testing.T) {
		assertSecondHostPeerLimit(t, ctx, factory, startup.binding, owners, &wire, evse)
		assertSecondHostRetiredOwner(t, ctx, site, startup, owners, &wire, evse)
	})
}

type secondHostPowerCase struct {
	instance                  semdriver.InstanceKey
	resource, target          string
	kind                      spinemodel.UseCaseNameType
	direction                 spinemodel.EnergyDirectionType
	watts                     float64
	operation, argument, unit semreg.DefinitionID
	number                    semreg.Decimal
}

func secondHostPowerCases() (inverter, evse secondHostPowerCase) {
	inverter = secondHostPowerCase{"inverter", "resource:inverter:solar", "resource:inverter:solar", spinemodel.UseCaseNameTypeLimitationOfPowerProduction,
		spinemodel.EnergyDirectionTypeProduce, -5000, "pv.operation.set_active_power_limit", "pv.limit.active_power", "unit.watt", semreg.Decimal{Coefficient: "5", Exponent10: 3}}
	evse = secondHostPowerCase{"evse", "resource:evse:01", "resource:connector:01", spinemodel.UseCaseNameTypeLimitationOfPowerConsumption,
		spinemodel.EnergyDirectionTypeConsume, 11000, "evse.operation.set_allocated_current", "evse.limit.allocated_current", "unit.ampere", semreg.Decimal{Coefficient: "15"}}
	return inverter, evse
}

func assertSecondHostHeatPump(t *testing.T, ctx context.Context, factory *secondHostPeerFactory, binding *eebusruntime.OutputBinding, owners *eebusruntime.SecondHostPowerOwnerFactory, wire *secondHostWire) {
	t.Helper()
	const resource = "resource:heat-pump:01"
	address := waitSecondHostEntity(t, ctx, binding, resource)
	if !factory.node.HasUseCaseSupport(address, spinemodel.UseCaseActorTypeControllableSystem, spinemodel.UseCaseNameTypeLimitationOfPowerConsumption) {
		t.Fatalf("heat pump missing addressed LPC: %v", binding.MonitoringLoss(resource))
	}
	entity := secondHostNativeEntity(t, factory.local, binding, resource)
	if entity.EntityType() != spinemodel.EntityTypeTypeHeatPumpAppliance {
		t.Fatalf("heat pump bound to %s", entity.EntityType())
	}
	target := wire.bind(t, entity, spinemodel.EnergyDirectionTypeConsume)
	for _, active := range []bool{true, false} {
		before := len(owners.PeerDispatches("heat-pump"))
		code, original := wire.write(t, ctx, target, 2473.5, active)
		calls := owners.PeerDispatches("heat-pump")
		if code != spinemodel.ErrorNumberTypeNoError || len(calls) != before+1 {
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

func admitSecondHostInverter(t *testing.T, ctx context.Context, node *eebusfacade.OutputNode, binding *eebusruntime.OutputBinding, owners *eebusruntime.SecondHostPowerOwnerFactory, test secondHostPowerCase) {
	t.Helper()
	address := waitSecondHostEntity(t, ctx, binding, test.resource)
	served := func() bool {
		return node.HasUseCaseSupport(address, spinemodel.UseCaseActorTypeControllableSystem, test.kind)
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
	waitSecondHost(t, ctx, served)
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

func waitSecondHost(t *testing.T, ctx context.Context, reached func() bool) {
	t.Helper()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for !reached() {
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func assertSecondHostPeerLimit(t *testing.T, ctx context.Context, factory *secondHostPeerFactory, binding *eebusruntime.OutputBinding, owners *eebusruntime.SecondHostPowerOwnerFactory, wire *secondHostWire, test secondHostPowerCase) {
	t.Helper()
	address := waitSecondHostEntity(t, ctx, binding, test.resource)
	if !factory.node.HasUseCaseSupport(address, spinemodel.UseCaseActorTypeControllableSystem, test.kind) {
		t.Fatalf("%s is not served for %s (%v)", test.resource, test.kind, binding.MonitoringLoss(test.resource))
	}
	entity := secondHostNativeEntity(t, factory.local, binding, test.resource)
	target := wire.bind(t, entity, test.direction)
	wire.heartbeat(entity)
	var acceptedRoute operation.Route
	for _, vote := range []struct {
		refuse, active bool
		want           spinemodel.ErrorNumberType
	}{
		{false, true, spinemodel.ErrorNumberTypeNoError},
		{true, true, spinemodel.ErrorNumberTypeCommandRejected},
		{false, false, spinemodel.ErrorNumberTypeNoError},
	} {
		before := len(owners.PeerDispatches(test.instance))
		if vote.refuse {
			owners.RefuseNextPeerWrite(test.instance)
		}
		code, deadline := wire.write(t, ctx, target, test.watts, vote.active)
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

func assertSecondHostRetiredOwner(t *testing.T, ctx context.Context, site *host.Site, startup secondHostPeerStartup, owners *eebusruntime.SecondHostPowerOwnerFactory, wire *secondHostWire, test secondHostPowerCase) {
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
	waitSecondHost(t, ctx, func() bool {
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
	waitSecondHost(t, ctx, func() bool {
		owner := eebusruntime.SecondHostBoundPowerOwner(startup.binding, test.resource)
		return owner != "" && owner != originalOwner
	})
	entity := secondHostNativeEntity(t, wire.local, startup.binding, test.resource)
	target := wire.bind(t, entity, test.direction)
	wire.heartbeat(entity)
	code, deadline := wire.write(t, ctx, target, test.watts, true)
	wantCalls := len(calls) + 1
	calls = owners.PeerDispatches(test.instance)
	if code != spinemodel.ErrorNumberTypeNoError || len(calls) != wantCalls {
		t.Fatalf("successor route result %d, peer calls %d", code, len(calls))
	}
	successor := calls[len(calls)-1]
	assertSecondHostDispatch(t, successor, deadline, test, true)
	if successor.Dispatch.Route == original.Route {
		t.Fatalf("successor reused the retired route: %+v", original.Route)
	}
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
	if request := observed.Dispatch.Request; request.Timeout <= 0 || request.Timeout > secondHostApprovalTimeout || observed.Deadline.IsZero() {
		t.Fatalf("invalid owner budget %v, deadline %v", request.Timeout, observed.Deadline)
	}
	var original time.Time
	select {
	case original = <-native:
	case <-time.After(secondHostApprovalTimeout):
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
	node    *eebusfacade.OutputNode
	local   spineapi.DeviceLocalInterface
	started chan secondHostPeerStartup
}

type secondHostPeerStartup struct {
	binding *eebusruntime.OutputBinding
	session semdriver.Session
	err     error
}

type secondHostPeerInstance struct {
	semdriver.Instance
	started chan secondHostPeerStartup
}

type secondHostPreparedRuntime struct {
	eebusruntime.Runtime
	node *eebusfacade.OutputNode
}

func newSecondHostPeerFactory(t *testing.T) *secondHostPeerFactory {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "offline-peer", ListenAddress: netip.MustParseAddrPort("127.0.0.1:4814"), ListenPort: 4814,
	}, "00112233445566778899aabbccddee31")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	return &secondHostPeerFactory{Factory: eebusdriver.NewFactory(), node: node, local: service.LocalDevice(), started: make(chan secondHostPeerStartup, 1)}
}

func (factory *secondHostPeerFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	instance, err := factory.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	// The production factory still owns startup. Only its network transport
	// is replaced to keep the addressed SPINE fixture offline.
	runtime := secondHostInstanceField(instance, "runtime")
	runtime.Set(reflect.ValueOf(&secondHostPreparedRuntime{node: factory.node}))
	return &secondHostPeerInstance{Instance: instance, started: factory.started}, nil
}

func (instance *secondHostPeerInstance) Start(ctx context.Context, session semdriver.Session) error {
	err := instance.Instance.Start(ctx, session)
	binding, _ := secondHostInstanceField(instance.Instance, "binding").Interface().(*eebusruntime.OutputBinding)
	instance.started <- secondHostPeerStartup{binding: binding, session: session, err: err}
	return err
}

func secondHostInstanceField(instance semdriver.Instance, name string) reflect.Value {
	field := reflect.ValueOf(instance).Elem().FieldByName(name)
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

func (*secondHostPreparedRuntime) Start(context.Context) error { return nil }
func (*secondHostPreparedRuntime) Shutdown() error             { return nil }

func (runtime *secondHostPreparedRuntime) OutputNode() (*eebusfacade.OutputNode, error) {
	return runtime.node, nil
}

func (*secondHostPreparedRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

type secondHostWire struct {
	local             spineapi.DeviceLocalInterface
	counter           spinemodel.MsgCounterType
	remote            spineapi.DeviceRemoteInterface
	client            *spinemodel.FeatureAddressType
	replies           secondHostWireSink
	observedApprovals map[spineapi.FeatureLocalInterface]*sync.Map
}

type secondHostWireSink chan []byte

func (s secondHostWireSink) WriteShipMessageWithPayload(message []byte) {
	s <- append([]byte(nil), message...)
}

func newSecondHostWire(t *testing.T, local spineapi.DeviceLocalInterface) secondHostWire {
	t.Helper()
	replies := make(secondHostWireSink, 20)
	remote := spine.NewDeviceRemote(local, "0102030405060708091011121314151617181920", spine.NewSender(replies))
	device := spinemodel.AddressDeviceType("offline-grid-guard")
	addr := spinemodel.EntityAddressType{Device: &device, Entity: []spinemodel.AddressEntityType{1}}
	client := spinemodel.FeatureAddressType{Device: &device, Entity: addr.Entity, Feature: spineutil.Ptr(spinemodel.AddressFeatureType(1))}
	discovery := &spinemodel.NodeManagementDetailedDiscoveryDataType{
		DeviceInformation: &spinemodel.NodeManagementDetailedDiscoveryDeviceInformationType{
			Description: &spinemodel.NetworkManagementDeviceDescriptionDataType{DeviceAddress: &spinemodel.DeviceAddressType{Device: &device}},
		},
		EntityInformation: []spinemodel.NodeManagementDetailedDiscoveryEntityInformationType{{
			Description: &spinemodel.NetworkManagementEntityDescriptionDataType{
				EntityAddress: &addr, EntityType: spineutil.Ptr(spinemodel.EntityTypeTypeGridGuard),
			},
		}},
		FeatureInformation: []spinemodel.NodeManagementDetailedDiscoveryFeatureInformationType{{
			Description: &spinemodel.NetworkManagementFeatureDescriptionDataType{
				FeatureAddress: &client, FeatureType: spineutil.Ptr(spinemodel.FeatureTypeTypeLoadControl), Role: spineutil.Ptr(spinemodel.RoleTypeClient),
			},
		}},
	}
	entities, err := remote.AddEntityAndFeatures(true, discovery)
	if err != nil || len(entities) != 1 {
		t.Fatalf("discover offline grid guard: %v", err)
	}
	remote.UpdateDevice(discovery.DeviceInformation.Description)
	entities[0].UpdateDeviceAddress(*remote.Address())
	local.AddRemoteDeviceForSki(remote.Ski(), remote)
	return secondHostWire{local: local, remote: remote, client: &client, replies: replies, observedApprovals: make(map[spineapi.FeatureLocalInterface]*sync.Map)}
}

func secondHostNativeEntity(t *testing.T, local spineapi.DeviceLocalInterface, binding *eebusruntime.OutputBinding, resource string) spineapi.EntityLocalInterface {
	t.Helper()
	var addresses []spinemodel.AddressEntityType
	for _, letter := range []string{binding.ParentAddress(resource), binding.EntityAddress(resource)} {
		if letter != "" {
			var value spinemodel.AddressEntityType
			for _, r := range letter {
				value = value*26 + spinemodel.AddressEntityType(r-'a') + 1
			}
			addresses = append(addresses, value+1)
		}
	}
	for _, candidate := range local.Entities() {
		if addr := candidate.Address(); addr != nil && reflect.DeepEqual(addr.Entity, addresses) {
			return candidate
		}
	}
	t.Fatalf("missing addressed SPINE entity for %s at %v", resource, addresses)
	return nil
}

func (wire *secondHostWire) heartbeat(entity spineapi.EntityLocalInterface) {
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	classifier := spinemodel.CmdClassifierTypeNotify
	spine.Events.Publish(spineapi.EventPayload{
		Ski: wire.remote.Ski(), EventType: spineapi.EventTypeDataChange, ChangeType: spineapi.ElementChangeUpdate,
		Device: wire.remote, Entity: wire.remote.Entity(wire.client.Entity), LocalFeature: feature,
		Function: spinemodel.FunctionTypeDeviceDiagnosisHeartbeatData, CmdClassifier: &classifier,
		Data: &spinemodel.DeviceDiagnosisHeartbeatDataType{},
	})
}

const secondHostApprovalTimeout = 5 * time.Second

type secondHostWireTarget struct {
	feature   spineapi.FeatureLocalInterface
	id        *spinemodel.LoadControlLimitIdType
	approvals *sync.Map
}

func (wire *secondHostWire) bind(t *testing.T, entity spineapi.EntityLocalInterface, direction spinemodel.EnergyDirectionType) secondHostWireTarget {
	t.Helper()
	load, err := server.NewLoadControl(entity)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := load.GetLimitDescriptionsForFilter(spinemodel.LoadControlLimitDescriptionDataType{
		LimitDirection: &direction, ScopeType: spineutil.Ptr(spinemodel.ScopeTypeTypeActivePowerLimit),
	})
	if err != nil || len(rows) != 1 || rows[0].LimitId == nil {
		t.Fatalf("read addressed limit description: %v, %d rows", err, len(rows))
	}
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	binding := spine.NewNodeManagementBindingRequestCallType(wire.client, feature.Address(), spinemodel.FeatureTypeTypeLoadControl)
	if err := wire.local.BindingManager().AddBinding(wire.remote, *binding.BindingRequest); err != nil {
		t.Fatal(err)
	}
	approvals := wire.observedApprovals[feature]
	if approvals == nil {
		approvals = observeSecondHostApprovals(t, feature)
		wire.observedApprovals[feature] = approvals
	}
	return secondHostWireTarget{feature: feature, id: rows[0].LimitId, approvals: approvals}
}

func observeSecondHostApprovals(t *testing.T, feature spineapi.FeatureLocalInterface) *sync.Map {
	t.Helper()
	feature.SetWriteApprovalTimeout(secondHostApprovalTimeout)
	approvals := &sync.Map{}
	if err := feature.AddWriteApprovalCallback(func(msg *spineapi.Message) {
		if counter := msg.RequestHeader.MsgCounter; counter != nil {
			if observer, ok := approvals.LoadAndDelete(*counter); ok {
				observer.(chan time.Time) <- msg.WriteApprovalDeadline
			}
		}
		feature.ApproveOrDenyWrite(msg, spinemodel.ErrorType{ErrorNumber: spinemodel.ErrorNumberTypeNoError})
	}); err != nil {
		t.Fatal(err)
	}
	return approvals
}

func (wire *secondHostWire) write(t *testing.T, ctx context.Context, target secondHostWireTarget, watts float64, active bool) (spinemodel.ErrorNumberType, <-chan time.Time) {
	t.Helper()
	wire.counter++
	counter := wire.counter
	deadline := make(chan time.Time, 1)
	target.approvals.Store(counter, deadline)
	payload := spinemodel.Datagram{Datagram: spinemodel.DatagramType{
		Header: spinemodel.HeaderType{AddressSource: wire.client, AddressDestination: target.feature.Address(), MsgCounter: &counter, CmdClassifier: spineutil.Ptr(spinemodel.CmdClassifierTypeWrite), AckRequest: spineutil.Ptr(true)},
		Payload: spinemodel.PayloadType{Cmd: []spinemodel.CmdType{{LoadControlLimitListData: &spinemodel.LoadControlLimitListDataType{
			LoadControlLimitData: []spinemodel.LoadControlLimitDataType{{LimitId: target.id, IsLimitActive: &active, IsLimitChangeable: spineutil.Ptr(true), Value: spinemodel.NewScaledNumberType(watts), TimePeriod: &spinemodel.TimePeriodType{EndTime: spinemodel.NewAbsoluteOrRelativeTimeTypeFromDuration(30 * time.Second)}}},
		}}}},
	}}
	message, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wire.remote.HandleSpineMesssage(message); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case response := <-wire.replies:
			var reply spinemodel.Datagram
			if err := json.Unmarshal(response, &reply); err != nil {
				t.Fatal(err)
			}
			if ref := reply.Datagram.Header.MsgCounterReference; ref == nil || *ref != counter {
				continue
			}
			for _, command := range reply.Datagram.Payload.Cmd {
				if result := command.ResultData; result != nil && result.ErrorNumber != nil {
					return *result.ErrorNumber, deadline
				}
			}
		case <-ctx.Done():
			t.Fatalf("addressed write response: %v", ctx.Err())
		}
	}
}

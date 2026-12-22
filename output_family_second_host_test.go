package eebusruntime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestBatteryMonitoringRetainsSOCWhenInverterReparents(t *testing.T) {
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-battery", ListenPort: 4711, ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
	}, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.OpenOutputNode(eebusfacade.NewOutputServiceBackend(service))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := eebusruntime.NewOutputBinding(&vehicleOfflineRuntime{node: node}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apply := func(family, resource, parent string, facts ...eebusruntime.LensFact) {
		t.Helper()
		result := eebusruntime.LensResult{
			Family: family, ResourceID: resource, ParentResourceID: parent, ContainsCited: parent != "",
			LensAdmitted: true, RuntimeEnabled: true, Facts: facts,
		}
		if losses := binding.Apply(result); len(losses) != 0 {
			t.Fatalf("apply %s: %v", resource, losses)
		}
	}
	apply("electrical storage", "storage", "")
	apply("pv storage hybrid", "hybrid", "")
	apply("inverter", "inverter", "storage")
	const battery = "resource:hybrid-battery"
	apply("battery", battery, "inverter", pvStringFact("storage.state.soc", "unit.ratio", "5", -1))
	apply("battery", battery, "inverter", pvStringFact("storage.state.soh", "unit.ratio", "9", -1))
	peer := newVehicleReader(t, service)
	readBattery := func() []uint {
		t.Helper()
		paths := peer.discover(t)["Battery"]
		if len(paths) != 1 || len(paths[0]) != 3 {
			t.Fatalf("battery discovery paths %v", paths)
		}
		readback := assertFamilyMeasurements(t, peer, map[string]familyPlacement{battery: {wire: paths[0]}})
		if len(readback) != 1 {
			t.Fatalf("battery measurement readback %+v", readback)
		}
		return paths[0]
	}
	before := readBattery()
	apply("inverter", "inverter", "hybrid")
	after := readBattery()
	if before[0] == after[0] || !slices.Equal(before[1:], after[1:]) {
		t.Fatalf("inverter did not move its battery to the new parent: %v -> %v", before, after)
	}
}

// familyPhaseTimeout bounds one phase of the family proof. Startup alone takes
// about 25 s under the race detector on a loaded machine.
const familyPhaseTimeout = 90 * time.Second

func TestFamilySecondHostReadinessRequiresPublication(t *testing.T) {
	firstResume := make(chan struct{})
	close(firstResume)
	ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancel()
	if err := waitFamilyOutputReady(ctx, firstResume, func(string) bool { return true }); err != nil {
		t.Fatalf("complete publication: %v", err)
	}
	for _, entity := range familyEntities {
		t.Run(entity.resource, func(t *testing.T) {
			err := waitFamilyOutputReady(ctx, firstResume, func(resource string) bool {
				return resource != entity.resource
			})
			want := fmt.Sprintf("initial family output is missing entity %q", entity.resource)
			if err == nil || err.Error() != want {
				t.Fatalf("readiness with one unpublished entity: got %v, want %q", err, want)
			}
		})
	}
}

func TestFamilySecondHost(t *testing.T) {
	var before map[string]familyPlacement
	var beforeWire map[string][][]uint
	var beforeRooms map[string]familyRoomReadback
	var beforeMeasurements []familyMeasurementReadback
	stateRoot := t.TempDir()
	for _, lifecycle := range []string{"initial", "restart"} {
		t.Run(lifecycle, func(t *testing.T) {
			startupCtx, cancelStartup := context.WithTimeout(context.Background(), familyPhaseTimeout)
			defer cancelStartup()
			clock := eebusruntime.NewFamilyRoomClock()
			factory, startup, owners := startSecondHostFamiliesWithClock(t, startupCtx, stateRoot, true, clock)
			cancelStartup()
			peer := familyPeer(t, factory)
			wire := peer.discover(t)
			current := readFamilyPlacements(t, peer, startup.binding)
			if before == nil {
				before = current
				beforeWire = wire
			} else if !reflect.DeepEqual(before, current) || !reflect.DeepEqual(beforeWire, wire) {
				t.Errorf("resource placements changed between lifecycles: %v, %v", before, current)
			} else {
				t.Logf("matched %d binding placements and %d discovered entity kinds across lifecycles", len(current), len(wire))
			}
			t.Logf("peer resource placements: %v", current)
			t.Run("committed_cut", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
				defer cancel()
				assertFamilyCut(t, ctx, startup.session, clock.Now())
			})
			var rooms map[string]familyRoomReadback
			t.Run("room_settings", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
				defer cancel()
				defer func() {
					keyed := offlinepeer.FamilyKeyedRoomWrites(startup.session)
					t.Logf("room settings: %d scoped keyed writes, %d owner dispatches", len(keyed), len(owners.PeerDispatches("rooms")))
					for _, write := range keyed {
						t.Log(write)
					}
				}()
				rooms = assertFamilyRoomSettings(t, ctx, peer, current, owners, startup.session, true)
			})
			t.Run("heat_pump", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
				defer cancel()
				assertSecondHostHeatPump(t, ctx, factory, startup.binding, owners, factory.runtime.GridGuard(t))
			})
			t.Run("battery_control", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
				defer cancel()
				clients := peer.installSettingClient(t, "CEM", []string{"Setpoint", "DeviceConfiguration"})
				t.Run("hybrid", func(t *testing.T) {
					assertFamilyBatteryControl(t, ctx, peer, clients, current["resource:hybrid-inverter"].wire, owners, startup.session, false)
				})
				t.Run("ac_storage", func(t *testing.T) {
					assertFamilyBatteryControl(t, ctx, peer, clients, current["resource:family-ac-inverter"].wire, owners, startup.session, true)
				})
			})
			var measurements []familyMeasurementReadback
			t.Run("measurements", func(t *testing.T) {
				measurements = assertFamilyMeasurements(t, peer, current)
			})
			if lifecycle == "initial" {
				beforeRooms, beforeMeasurements = rooms, measurements
				return
			}
			for resource, initial := range beforeRooms {
				if restarted, exists := rooms[resource]; !exists || !reflect.DeepEqual(initial, restarted) {
					t.Errorf("room %s readback changed between lifecycles: %+v, %+v", resource, initial, restarted)
				}
			}
			if !slices.Equal(beforeMeasurements, measurements) {
				t.Errorf("measurement readback changed between lifecycles: %+v, %+v", beforeMeasurements, measurements)
			}
			if !t.Failed() {
				t.Logf("matched %d measurement mappings and %d room setpoint and mode readbacks across lifecycles", len(measurements), len(rooms))
			}
		})
	}
}

func assertFamilyCut(t *testing.T, ctx context.Context, session semdriver.Session, observedAt time.Time) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	logFamilyRoomObservationAges(t, cut, observedAt)
	for _, field := range []semreg.DefinitionID{
		"pv.ac.frequency", "pv.temperature.inverter", "pv.string.power", "pv.string.current", "pv.string.voltage", "storage.state.soc",
		"infrastructure.ac.frequency", "infrastructure.energy.import", "evse.vehicle.state_of_charge",
	} {
		if !slices.ContainsFunc(cut.Snapshots, func(snapshot semreg.Snapshot) bool {
			return slices.ContainsFunc(snapshot.Facts, func(fact semreg.FactEnvelope) bool {
				return fact.Key.FactID == field && slices.ContainsFunc(fact.Candidates, func(candidate semreg.FactCandidate) bool {
					return candidate.Value != nil && candidate.Value.Quantity != nil && candidate.Quality.Promotion == semreg.PromotionPromoted
				})
			})
		}) {
			t.Errorf("ordinary Session cut missing promoted %s", field)
		}
	}
	for _, edge := range []struct {
		definition semreg.DefinitionID
		from, to   semreg.ResourceID
	}{
		{"pv.relation.inverter_array", "resource:hybrid-inverter", "resource:hybrid-array"},
		{"pv.relation.system_inverter", "resource:hybrid-pv", "resource:family-pv-inverter"},
		{"pv.relation.array_string", "resource:hybrid-array", "resource:family-string"},
		{"relation.storage_system_inverter", "resource:family-ac-storage", "resource:family-ac-inverter"},
		{"relation.storage_coupling", "resource:family-ac-inverter", "resource:family-ac-interface"},
		{"evse.relation.evse_connector", "resource:evse:01", "resource:connector:01"},
		{"evse.relation.connector_vehicle", "resource:connector:01", "resource:family-vehicle"},
	} {
		if !slices.ContainsFunc(cut.Snapshots, func(snapshot semreg.Snapshot) bool {
			return slices.ContainsFunc(snapshot.Relations, func(relation semreg.RelationInstance) bool {
				return relation.Definition.ID == edge.definition && relation.From == edge.from &&
					relation.To == edge.to && relation.State == semreg.LinkQualified
			})
		}) {
			t.Errorf("ordinary Session cut missing qualified %s %s → %s", edge.definition, edge.from, edge.to)
		}
	}
}

func logFamilyRoomObservationAges(t *testing.T, cut semdriver.SemanticCut, observedAt time.Time) {
	t.Helper()
	for _, route := range cut.SettingRoutes {
		if route.Operation.ID != "thermal.room.operation_set_heating_setpoint" {
			continue
		}
		for _, snapshot := range cut.Snapshots {
			for _, fact := range snapshot.Facts {
				if !reflect.DeepEqual(fact.Key, route.For.Key) {
					continue
				}
				for _, candidate := range fact.Candidates {
					if candidate.BindingID == nil || *candidate.BindingID != route.Route.BindingID {
						continue
					}
					receipt, err := strconv.ParseInt(string(candidate.Times.ReceivedAt.UnixNanoseconds), 10, 64)
					if err != nil {
						t.Fatal(err)
					}
					t.Logf("keyed room %s binding %s candidate %s age at admission clock %s, freshness limit %sns",
						route.For.Subject.ID, *candidate.BindingID, candidate.CandidateID,
						observedAt.Sub(time.Unix(0, receipt)), candidate.FreshnessPolicy.FreshForNS)
				}
			}
		}
	}
}

func TestManagedScalarRoomSetpointRefusesMissingOwner(t *testing.T) {
	assertFamilyScalarOwnerRefusal(t, false)
}

func TestManagedScalarRoomSetpointRefusesStaleOwner(t *testing.T) {
	assertFamilyScalarOwnerRefusal(t, true, (*eebusruntime.SecondHostPowerOwnerFactory).StaleFamilyScalarObservation)
}

func assertFamilyScalarOwnerRefusal(t *testing.T, stale bool, configure ...func(*eebusruntime.SecondHostPowerOwnerFactory)) {
	t.Helper()
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancelStartup()
	clock := eebusruntime.NewFamilyRoomClock()
	factory, startup, owners := startSecondHostFamiliesWithClock(t, startupCtx, t.TempDir(), stale, clock, configure...)
	cancelStartup()
	ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancel()
	if stale {
		cut, err := startup.session.SemanticInput().Capture(ctx, semdriver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(cut.SettingRoutes, func(route semdriver.SettingRoute) bool {
			return route.For.Subject.ID == "resource:family-room-b" && route.Operation.ID == "thermal.room.operation_set_temperature"
		}) {
			t.Fatal("stale observation test requires a declared scalar setting route")
		}
	}
	peer := familyPeer(t, factory)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 || len(rooms[0]) != 2 || len(rooms[1]) != 3 {
		t.Fatalf("unexpected room hierarchy: %v", rooms)
	}
	assertFamilyRoomSettings(t, ctx, peer, map[string]familyPlacement{
		"resource:family-room-a": {wire: rooms[0]}, "resource:family-room-b": {wire: rooms[1]},
	}, owners, startup.session, false)
}

func TestFamilySecondHostGeneralBatteryLimits(t *testing.T) {
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancelStartup()
	factory, startup, owners := startSecondHostFamilies(t, startupCtx, t.TempDir(), true,
		(*eebusruntime.SecondHostPowerOwnerFactory).OfferOnlyGeneralFamilyBatteryLimits)
	cancelStartup()
	ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancel()
	peer := familyPeer(t, factory)
	placements := readFamilyPlacements(t, peer, startup.binding)
	client := peer.installSettingClient(t, "CEM", []string{"DeviceConfiguration"})[0]
	cut, err := startup.session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	scoped := offlinepeer.FamilyScopedResults(startup.session)
	for _, inverter := range []struct {
		entity              string
		instance            semdriver.InstanceKey
		resource            semreg.ResourceID
		charge, discharge   string
		charging, releasing float64
	}{
		{"resource:hybrid-inverter", "storage-interface", "resource:storage-interface", "maxDcChargePower", "maxDcDischargePower", 831, 947},
		{"resource:family-ac-inverter", "ac-storage-interface", "resource:family-ac-interface", "maxAcChargePower", "maxAcDischargePower", 151, 152},
	} {
		t.Run(inverter.entity, func(t *testing.T) {
			server := peer.discovery(t).server(t, placements[inverter.entity].wire, "DeviceConfiguration")
			bindFamilyBatteryFeature(t, peer, client, server, "DeviceConfiguration")
			for _, limit := range []struct {
				key, name, field string
				published        float64
				watts            int
			}{
				{inverter.charge, "set_charge_limit", "storage.limit.charge_power", inverter.charging, 181},
				{inverter.discharge, "set_discharge_limit", "storage.limit.discharge_power", inverter.releasing, 193},
			} {
				id := requireFamilyLimit(t, peer, server, limit.key, limit.published)
				write := func(watts int) error {
					request := peer.settingRequest(t, client, server, "write", "deviceConfigurationKeyValueListData", map[string]any{
						"deviceConfigurationKeyValueData": []any{map[string]any{
							"keyId": id, "value": map[string]any{"scaledNumber": map[string]int{"number": watts, "scale": 0}},
						}},
					}, json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
					// The native approval window can outlast a shorter wait.
					return sendFamilySetting(t, peer, request, familyPhaseTimeout)
				}
				before := len(owners.PeerDispatches(inverter.instance))
				if err := write(limit.watts); err != nil {
					t.Fatalf("%s write: %v", limit.key, err)
				}
				calls := owners.PeerDispatches(inverter.instance)
				if len(calls) != before+1 {
					t.Fatalf("%s reached the owner %d times, want once", limit.key, len(calls)-before)
				}
				assertFamilyBatteryDispatch(t, cut, calls[before], inverter.resource, limit.name,
					[]semreg.TypedField{familyBatteryQuantity(limit.field, limit.watts, "unit.watt")})

				invokes := len(scoped())
				err := write(5001)
				results := scoped()[invokes:]
				if err == nil || len(results) != 1 || results[0].Delivery != operation.DeliveryNotSent ||
					len(owners.PeerDispatches(inverter.instance)) != before+1 {
					t.Fatalf("%s refusal = %v, scoped results %+v", limit.key, err, results)
				}
				t.Logf("%s refused by its owner: %s %s", limit.key, results[0].Status, results[0].Reason)
			}
		})
	}
}

// requireFamilyLimit requires one writable key of that name with the published value.
func requireFamilyLimit(t *testing.T, peer *vehicleReader, server vehicleWireAddress, name string, watts float64) uint {
	t.Helper()
	var descriptions struct {
		DeviceConfigurationKeyValueDescriptionData []struct {
			KeyID   uint `json:"keyId"`
			KeyName string
		}
	}
	peer.read(t, server, "deviceConfigurationKeyValueDescriptionListData", &descriptions)
	var ids []uint
	for _, row := range descriptions.DeviceConfigurationKeyValueDescriptionData {
		if row.KeyName == name {
			ids = append(ids, row.KeyID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("%s is described %d times: %+v", name, len(ids), descriptions)
	}
	var values struct {
		DeviceConfigurationKeyValueData []struct {
			KeyID             uint `json:"keyId"`
			IsValueChangeable bool
			Value             struct {
				ScaledNumber *struct {
					Number float64
					Scale  int
				}
			}
		}
	}
	peer.read(t, server, "deviceConfigurationKeyValueListData", &values)
	for _, row := range values.DeviceConfigurationKeyValueData {
		if row.KeyID == ids[0] && row.IsValueChangeable && row.Value.ScaledNumber != nil &&
			row.Value.ScaledNumber.Number*math.Pow10(row.Value.ScaledNumber.Scale) == watts {
			return ids[0]
		}
	}
	t.Fatalf("%s is not writable at %v W: %+v", name, watts, values)
	return 0
}

func familyPeer(t *testing.T, factory *secondHostPeerFactory) *vehicleReader {
	t.Helper()
	node, err := factory.runtime.OutputNode()
	if err != nil {
		t.Fatal(err)
	}
	service := vehicleFixtureField(node, "service").Interface().(*eebusservicebridge.Service)
	return newVehicleReader(t, service)
}

func startSecondHostFamilies(t *testing.T, ctx context.Context, stateRoot string, withScalar bool,
	configure ...func(*eebusruntime.SecondHostPowerOwnerFactory),
) (*secondHostPeerFactory, secondHostPeerStartup, *eebusruntime.SecondHostPowerOwnerFactory) {
	t.Helper()
	return startSecondHostFamiliesWithClock(t, ctx, stateRoot, withScalar, nil, configure...)
}

func startSecondHostFamiliesWithClock(t *testing.T, ctx context.Context, stateRoot string, withScalar bool,
	clock *eebusruntime.FamilyRoomClock, configure ...func(*eebusruntime.SecondHostPowerOwnerFactory),
) (*secondHostPeerFactory, secondHostPeerStartup, *eebusruntime.SecondHostPowerOwnerFactory) {
	t.Helper()
	begin := time.Now()
	var phaseMu sync.Mutex
	phases := make(map[string]time.Duration)
	mark := func(phase string) {
		phaseMu.Lock()
		defer phaseMu.Unlock()
		phases[phase] = time.Since(begin).Round(time.Millisecond)
	}
	factory := newSecondHostPeerFactory(t)
	owners := eebusruntime.NewSecondHostFamilyOwners(t, withScalar)
	for _, configureOwner := range configure {
		configureOwner(owners)
	}
	ownersReady := make(chan struct{})
	firstResume := make(chan struct{})
	factory.wrapSession = offlinepeer.CaptureFamilySession(ownersReady, firstResume, mark)
	raw, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: stateRoot, Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	instances := []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: "family-output", Enabled: true, Options: raw}}
	for _, owner := range []semdriver.InstanceKey{"storage-interface", "ac-storage-interface", "rooms", "heat-pump", "evse"} {
		instances = append(instances, host.InstanceConfig{Kind: owners.Kind(), Instance: owner, Enabled: true})
	}
	hostConfig := host.Config{
		InstallationKey: "offline-family-fixture", BridgeID: "bridge.family", StateDir: t.TempDir(), Instances: instances,
	}
	if clock != nil {
		hostConfig.Clock = clock
	}
	site, err := host.Open(ctx, hostConfig, factory, owners)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, done := context.WithTimeout(context.Background(), familyPhaseTimeout)
		defer done()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close family host: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case startup := <-factory.started:
		if startup.err != nil || startup.binding == nil {
			t.Fatalf("ordinary output startup: %+v", startup)
		}
		if err := site.WaitInitial(ctx); err != nil {
			t.Fatal(err)
		}
		if clock != nil {
			clock.Hold()
		}
		mark("owners ready")
		close(ownersReady)
		if err := waitFamilyOutputReady(ctx, firstResume, startup.binding.EntityPresent); err != nil {
			phaseMu.Lock()
			t.Logf("family startup elapsed markers: %v", phases)
			phaseMu.Unlock()
			if ctx.Err() != nil {
				logFamilyOutputAtTimeout(t, startup.binding)
			}
			t.Fatal(err)
		}
		return factory, startup, owners
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil, secondHostPeerStartup{}, nil
	}
}

func waitFamilyOutputReady(ctx context.Context, firstResume <-chan struct{}, entityPresent func(string) bool) error {
	select {
	case <-firstResume:
	case <-ctx.Done():
		return fmt.Errorf("output did not settle the initial cut: %w", ctx.Err())
	}
	for _, entity := range familyEntities {
		if !entityPresent(entity.resource) {
			return fmt.Errorf("initial family output is missing entity %q", entity.resource)
		}
	}
	return nil
}

func logFamilyOutputAtTimeout(t *testing.T, binding *eebusruntime.OutputBinding) {
	t.Helper()
	published := make(chan int, 1)
	go func() {
		count := 0
		for _, entity := range familyEntities {
			if binding.EntityPresent(entity.resource) {
				count++
			}
		}
		published <- count
	}()
	// A stuck output may hold the binding lock. Limit the wait for diagnostics
	// independently of the already-expired startup deadline.
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case count := <-published:
		t.Logf("family output after timeout: %d/%d expected entities present", count, len(familyEntities))
	case <-timer.C:
		t.Log("family output after timeout: binding state read timed out")
	}
}

package eebusruntime_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"slices"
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

func TestFamilySecondHost(t *testing.T) {
	const phaseTimeout = 20 * time.Second
	var before map[string]familyPlacement
	var beforeWire map[string][][]uint
	var beforeRooms map[string]familyRoomReadback
	var beforeMeasurements []familyMeasurementReadback
	stateRoot := t.TempDir()
	for _, lifecycle := range []string{"initial", "restart"} {
		t.Run(lifecycle, func(t *testing.T) {
			startupCtx, cancelStartup := context.WithTimeout(context.Background(), phaseTimeout)
			defer cancelStartup()
			factory, startup, owners := startSecondHostFamilies(t, startupCtx, stateRoot, true)
			cancelStartup()
			peer, service := familyPeer(t, factory)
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
				ctx, cancel := context.WithTimeout(context.Background(), phaseTimeout)
				defer cancel()
				assertFamilyCut(t, ctx, startup.session)
			})
			var rooms map[string]familyRoomReadback
			t.Run("room_settings", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), phaseTimeout)
				defer cancel()
				rooms = assertFamilyRoomSettings(t, ctx, peer, service, current, owners, startup.session, true)
			})
			t.Run("heat_pump", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), phaseTimeout)
				defer cancel()
				assertSecondHostHeatPump(t, ctx, factory, startup.binding, owners, factory.runtime.GridGuard(t))
			})
			t.Run("battery_control", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), phaseTimeout)
				defer cancel()
				assertFamilyBatteryControl(t, ctx, peer, current["resource:hybrid-inverter"].wire, owners, startup.session)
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

func assertFamilyCut(t *testing.T, ctx context.Context, session semdriver.Session) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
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

func TestManagedScalarRoomSetpointRefusesMissingOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	factory, startup, owners := startSecondHostFamilies(t, ctx, t.TempDir(), false)
	peer, service := familyPeer(t, factory)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 || len(rooms[0]) != 2 || len(rooms[1]) != 3 {
		t.Fatalf("unexpected room hierarchy: %v", rooms)
	}
	assertFamilyRoomSettings(t, ctx, peer, service, map[string]familyPlacement{
		"resource:family-room-a": {wire: rooms[0]}, "resource:family-room-b": {wire: rooms[1]},
	}, owners, startup.session, false)
}

func familyPeer(t *testing.T, factory *secondHostPeerFactory) (*vehicleReader, *eebusservicebridge.Service) {
	t.Helper()
	node, err := factory.runtime.OutputNode()
	if err != nil {
		t.Fatal(err)
	}
	service := vehicleFixtureField(node, "service").Interface().(*eebusservicebridge.Service)
	return newVehicleReader(t, service), service
}

func startSecondHostFamilies(t *testing.T, ctx context.Context, stateRoot string, withScalar bool,
	configure ...func(*eebusruntime.SecondHostPowerOwnerFactory),
) (*secondHostPeerFactory, secondHostPeerStartup, *eebusruntime.SecondHostPowerOwnerFactory) {
	t.Helper()
	factory := newSecondHostPeerFactory(t)
	owners := eebusruntime.NewSecondHostFamilyOwners(t, withScalar)
	for _, configureOwner := range configure {
		configureOwner(owners)
	}
	ready := make(chan struct{})
	settled := make(chan struct{})
	factory.wrapSession = offlinepeer.CaptureFamilySession(ready, settled)
	raw, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: stateRoot, Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	instances := []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: "family-output", Enabled: true, Options: raw}}
	for _, owner := range []semdriver.InstanceKey{"storage-interface", "rooms", "heat-pump", "evse"} {
		instances = append(instances, host.InstanceConfig{Kind: owners.Kind(), Instance: owner, Enabled: true})
	}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "offline-family-fixture", BridgeID: "bridge.family", StateDir: t.TempDir(), Instances: instances,
	}, factory, owners)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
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
		close(ready)
		select {
		case <-settled:
		case <-ctx.Done():
			t.Fatal("output did not settle the initial cut", ctx.Err())
		}
		return factory, startup, owners
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil, secondHostPeerStartup{}, nil
	}
}

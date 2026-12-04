package eebusruntime_test

import (
	"context"
	"encoding/json"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type familyPlacement struct {
	address, parent string
	wire            []uint
}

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

type familyEntity struct {
	resource, parent, kind, actor, useCase string
}

var familyEntities = []familyEntity{
	{"~pves-hybrid:resource:hybrid-inverter", "", "PVESHybrid", "", ""},
	{"resource:hybrid-inverter", "~pves-hybrid:resource:hybrid-inverter", "Inverter", "Inverter", "monitoringOfInverter"},
	{"resource:hybrid-battery", "resource:hybrid-inverter", "Battery", "Battery", "monitoringOfBattery"},
	{"resource:family-string", "resource:hybrid-inverter", "PVString", "PVString", "monitoringOfPvString"},
	{"resource:family-grid", "", "GridConnectionPointOfPremises", "GridConnectionPoint", "monitoringOfGridConnectionPoint"},
	{"resource:family-meter", "", "SubMeterElectricity", "MonitoredUnit", "monitoringOfPowerConsumption"},
	{"resource:family-circuit", "", "HeatingCircuit", "", ""},
	{"resource:family-zone", "resource:family-circuit", "HeatingZone", "", ""},
	{"resource:family-room-a", "resource:family-circuit", "HVACRoom", "HVACRoom", "configurationOfRoomHeatingTemperature"},
	{"resource:family-room-b", "resource:family-zone", "HVACRoom", "HVACRoom", "configurationOfRoomHeatingTemperature"},
	{"resource:family-dhw", "", "DHWCircuit", "DHWCircuit", "monitoringOfDhwTemperature"},
	{"resource:family-thermal", "", "TemperatureSensor", "OutdoorTemperatureSensor", "monitoringOfOutdoorTemperature"},
	{"resource:heat-pump:01", "", "HeatPumpAppliance", "ControllableSystem", "limitationOfPowerConsumption"},
	{"resource:station:01", "", "EVSE", "", ""},
	{"resource:evse:01", "resource:station:01", "EVSE", "", ""},
	{"resource:family-vehicle", "resource:evse:01", "EV", "EV", "evStateOfCharge"},
}

func TestFamilySecondHost(t *testing.T) {
	var before map[string]familyPlacement
	var beforeWire map[string][][]uint
	var beforeRooms map[string]familyRoomReadback
	var beforeMeasurements []familyMeasurementReadback
	stateRoot := t.TempDir()
	for _, lifecycle := range []string{"initial", "restart"} {
		t.Run(lifecycle, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			factory, startup, owners := startSecondHostFamilies(t, ctx, stateRoot, true)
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
				assertFamilyCut(t, ctx, startup.session)
			})
			var rooms map[string]familyRoomReadback
			t.Run("room_settings", func(t *testing.T) {
				rooms = assertFamilyRoomSettings(t, ctx, peer, service, current, owners, startup.session, true)
			})
			t.Run("heat_pump", func(t *testing.T) {
				assertSecondHostHeatPump(t, ctx, factory, startup.binding, owners, factory.runtime.GridGuard(t))
			})
			t.Run("battery_control", func(t *testing.T) {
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

func assertFamilyBatteryControl(t *testing.T, ctx context.Context, peer *vehicleReader, inverter []uint,
	owners *eebusruntime.SecondHostPowerOwnerFactory, session semdriver.Session,
) {
	t.Helper()
	if !heatingUseCaseAvailable(t, peer, inverter, "Inverter", "controlOfBattery") {
		t.Fatal("addressed hybrid inverter does not announce Control of Battery")
	}
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	clients := peer.installSettingClient(t, "CEM", []string{"Setpoint", "DeviceConfiguration"})
	discovery := peer.discovery(t)
	setpoint := discovery.server(t, inverter, "Setpoint")
	config := discovery.server(t, inverter, "DeviceConfiguration")
	bindFamilyBatteryFeature(t, peer, clients[0], setpoint, "Setpoint")
	bindFamilyBatteryFeature(t, peer, clients[1], config, "DeviceConfiguration")
	scoped := session.(familySession).calls
	run := func(t *testing.T, name string, args []semreg.TypedField, write func(bool)) {
		t.Helper()
		before := len(owners.PeerDispatches("storage-interface"))
		write(true)
		calls := owners.PeerDispatches("storage-interface")
		if len(calls) != before+1 {
			t.Fatalf("%s produced %d owner calls, want 1", name, len(calls)-before)
		}
		assertFamilyBatteryDispatch(t, cut, calls[before], name, args)
	}
	for _, row := range []struct {
		name, primary string
		id, watts     int
	}{
		{"set_dc_power", "storage.setpoint.dc_power", 2, -149},
		{"set_pcc_power", "storage.setpoint.pcc_power", 3, 237},
	} {
		for _, duration := range []int{-1, 27, 0} {
			t.Run(row.name+"/duration_"+strconv.Itoa(duration), func(t *testing.T) {
				active := duration != 27
				power := familyBatteryQuantity(row.primary, row.watts, "unit.watt")
				args := []semreg.TypedField{{
					ID: "storage.setpoint.active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &active},
				}, power}
				if duration >= 0 {
					args = append(args, familyBatteryQuantity("storage.setpoint.duration", duration, "unit.second"))
				}
				slices.SortFunc(args, func(a, b semreg.TypedField) int { return strings.Compare(string(a.ID), string(b.ID)) })
				run(t, row.name, args, func(accepted bool) {
					writeFamilyBatterySetpoint(t, peer, clients[0], setpoint, row.id, row.watts, active, duration, accepted)
				})
			})
		}
	}
	assertFamilyBatteryConfiguration(t, peer, clients[1], config, owners, scoped, run)
	calls, invokes := len(owners.PeerDispatches("storage-interface")), len(scoped.snapshot())
	owners.RemoveFamilyBatteryExecutors()
	writeFamilyBatterySetpoint(t, peer, clients[0], setpoint, 2, -149, true, -1, false)
	results := scoped.snapshot()[invokes:]
	if len(owners.PeerDispatches("storage-interface")) != calls || len(results) != 1 ||
		results[0].Status != "failed" || results[0].KernelOutcome != operation.OutcomeRejected || results[0].Delivery != operation.DeliveryNotSent ||
		results[0].Reason != "semantic.operation.reason.executor_missing" {
		t.Fatalf("missing executor refusal = %+v after %d owner calls", results, calls)
	}
	t.Logf("missing executor: %s %s %s, zero owner calls", results[0].Status, results[0].Delivery, results[0].Reason)
}

func TestFamilySecondHostBatteryAdmissionRefusals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	factory, startup, owners := startSecondHostFamilies(t, ctx, t.TempDir(), true, (*eebusruntime.SecondHostPowerOwnerFactory).WithholdFamilyBatteryAdmission)
	peer, _ := familyPeer(t, factory)
	inverters := peer.discover(t)["Inverter"]
	if len(inverters) != 1 {
		t.Fatalf("unexpected inverter placements %v", inverters)
	}
	clients := peer.installSettingClient(t, "CEM", []string{"Setpoint", "DeviceConfiguration"})
	discovery := peer.discovery(t)
	setpoint := discovery.server(t, inverters[0], "Setpoint")
	config := discovery.server(t, inverters[0], "DeviceConfiguration")
	bindFamilyBatteryFeature(t, peer, clients[0], setpoint, "Setpoint")
	bindFamilyBatteryFeature(t, peer, clients[1], config, "DeviceConfiguration")
	var descriptions model.DeviceConfigurationKeyValueDescriptionListDataType
	var values model.DeviceConfigurationKeyValueListDataType
	peer.read(t, config, "deviceConfigurationKeyValueDescriptionListData", &descriptions)
	peer.read(t, config, "deviceConfigurationKeyValueListData", &values)
	id, _ := readFamilyBatteryKey(t, descriptions, values, "failsafePccPowerSetpoint")
	scoped := startup.session.(familySession).calls
	before := len(scoped.snapshot())
	write := peer.settingRequest(t, clients[1], config, "write", "deviceConfigurationKeyValueListData", map[string]any{
		"deviceConfigurationKeyValueData": []any{map[string]any{
			"keyId": id, "value": map[string]any{"scaledNumber": map[string]int{"number": 365, "scale": 0}},
		}},
	}, json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
	if err := sendFamilySetting(t, peer, write); err == nil || !strings.Contains(err.Error(), "storage.operation.set_failsafe_pcc_power: capability instance") ||
		len(scoped.snapshot()) != before {
		t.Fatalf("missing capability must refuse locally, got %v, scoped %v", err, scoped.snapshot()[before:])
	}
	writeFamilyBatterySetpoint(t, peer, clients[0], setpoint, 3, 237, true, -1, false)
	results := scoped.snapshot()[before:]
	if len(results) != 1 || results[0].Status != "failed" || results[0].KernelOutcome != operation.OutcomeRejected ||
		results[0].Delivery != operation.DeliveryNotSent || results[0].Reason != "semantic.operation.reason.no_route" ||
		len(owners.PeerDispatches("storage-interface")) != 0 {
		t.Fatalf("missing route refusal = %+v, want no_route and zero owner calls", results)
	}
	t.Log("missing capability refused before Invoke, missing route failed with no_route, both sent zero owner calls")
}

func bindFamilyBatteryFeature(t *testing.T, peer *vehicleReader, client, server vehicleWireAddress, feature string) {
	t.Helper()
	management := vehicleNodeManagement()
	management.Device = client.Device
	peer.sendSetting(t, management, vehicleNodeManagement(), "call", "nodeManagementBindingRequestCall", map[string]any{
		"bindingRequest": map[string]any{"clientAddress": client, "serverAddress": server, "serverFeatureType": feature},
	}, true)
}

func writeFamilyBatterySetpoint(t *testing.T, peer *vehicleReader, client, server vehicleWireAddress, id, watts int, active bool, duration int, accepted bool) {
	t.Helper()
	entry := map[string]any{"setpointId": id, "value": map[string]int{"number": watts, "scale": 0}, "isSetpointActive": active}
	if duration >= 0 {
		entry["timePeriod"] = map[string]string{"endTime": "PT" + strconv.Itoa(duration) + "S"}
	}
	peer.sendSetting(t, client, server, "write", "setpointListData", map[string]any{"setpointData": []any{entry}}, accepted,
		json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
}

func assertFamilyBatteryConfiguration(t *testing.T, peer *vehicleReader, client, server vehicleWireAddress,
	owners *eebusruntime.SecondHostPowerOwnerFactory, scoped *familyScopedCalls,
	run func(*testing.T, string, []semreg.TypedField, func(bool)),
) {
	t.Helper()
	var descriptions model.DeviceConfigurationKeyValueDescriptionListDataType
	var values model.DeviceConfigurationKeyValueListDataType
	peer.read(t, server, "deviceConfigurationKeyValueDescriptionListData", &descriptions)
	peer.read(t, server, "deviceConfigurationKeyValueListData", &values)
	for _, row := range []struct {
		key, name, field string
		number           int
		wire, unit       string
		readOnly         bool
	}{
		{"maxDcChargePower", "set_dc_charge_power_limit", "storage.limit.dc_charge_power", 621, "", "unit.watt", false},
		{"maxDcDischargePower", "set_dc_discharge_power_limit", "storage.limit.dc_discharge_power", 743, "", "unit.watt", false},
		{"batteryActiveControlMode", "set_control_mode", "storage.configuration.control_mode", 0, "pcc", "", false},
		{"defaultDcPower", "set_default_dc_power", "storage.configuration.default_dc_power", -189, "", "unit.watt", true},
		{"defaultPccPower", "set_default_pcc_power", "storage.configuration.default_pcc_power", 216, "", "unit.watt", true},
		{"failsafeDcPowerSetpoint", "set_failsafe_dc_power", "storage.configuration.failsafe_dc_power", -246, "", "unit.watt", false},
		{"failsafePccPowerSetpoint", "set_failsafe_pcc_power", "storage.configuration.failsafe_pcc_power", 365, "", "unit.watt", false},
		{"failsafeDurationMinimum", "set_failsafe_duration_minimum", "storage.configuration.failsafe_duration_minimum", 10800, "PT3H", "unit.second", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			id, value := readFamilyBatteryKey(t, descriptions, values, row.key)
			wireKey, wireValue := "scaledNumber", any(map[string]int{"number": row.number, "scale": 0})
			expected := familyBatteryQuantity(row.field, row.number, row.unit)
			switch row.unit {
			case "":
				wireKey, wireValue = "string", row.wire
				expected.Value = semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
					Namespace: expected.ID, Token: row.wire, Known: true,
				}}
			case "unit.second":
				wireKey, wireValue = "duration", row.wire
			}
			write := func(value any, accepted bool) {
				filter, err := json.Marshal([]any{map[string]any{
					"cmdControl": map[string]any{"partial": struct{}{}},
					"deviceConfigurationKeyValueListDataSelectors": map[string]any{"keyId": id},
				}})
				if err != nil {
					t.Fatal(err)
				}
				request := peer.settingRequest(t, client, server, "write", "deviceConfigurationKeyValueListData", map[string]any{
					"deviceConfigurationKeyValueData": []any{map[string]any{"keyId": id, "value": map[string]any{wireKey: value}}},
				}, filter)
				err = sendFamilySetting(t, peer, request)
				if (err == nil) != accepted {
					t.Errorf("configuration %s accepted=%v, got %v", row.key, accepted, err)
				}
			}
			deny := func(value any) {
				before, invokes := len(owners.PeerDispatches("storage-interface")), len(scoped.snapshot())
				write(value, false)
				if len(owners.PeerDispatches("storage-interface")) != before || len(scoped.snapshot()) != invokes {
					t.Fatal("locally refused configuration write reached scoped admission")
				}
			}
			if row.readOnly {
				if value.IsValueChangeable == nil || *value.IsValueChangeable || value.Value == nil ||
					value.Value.ScaledNumber == nil || value.Value.ScaledNumber.GetValue() != float64(row.number) {
					t.Fatalf("unexpected default read %+v", value)
				}
				deny(map[string]int{"number": row.number + 1, "scale": 0})
				return
			}
			run(t, row.name, []semreg.TypedField{expected}, func(accepted bool) { write(wireValue, accepted) })
			if row.name == "set_control_mode" {
				deny("auto")
			}
		})
	}
	var after model.DeviceConfigurationKeyValueListDataType
	peer.read(t, server, "deviceConfigurationKeyValueListData", &after)
	for _, key := range []string{"defaultDcPower", "defaultPccPower"} {
		_, original := readFamilyBatteryKey(t, descriptions, values, key)
		_, current := readFamilyBatteryKey(t, descriptions, after, key)
		if !reflect.DeepEqual(original, current) {
			t.Errorf("read-only default %s changed after battery writes: before %+v, after %+v", key, original, current)
		}
	}
}

func sendFamilySetting(t *testing.T, peer *vehicleReader, request []byte) error {
	t.Helper()
	peer.waitResult = true
	defer func() { peer.waitResult = false }()
	peer.receiver.HandleShipPayloadMessage(request)
	select {
	case err := <-peer.results:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("addressed write produced no result")
		return nil
	}
}

func readFamilyBatteryKey(t *testing.T, descriptions model.DeviceConfigurationKeyValueDescriptionListDataType,
	values model.DeviceConfigurationKeyValueListDataType, name string,
) (model.DeviceConfigurationKeyIdType, model.DeviceConfigurationKeyValueDataType) {
	t.Helper()
	for _, description := range descriptions.DeviceConfigurationKeyValueDescriptionData {
		if description.KeyId == nil || description.KeyName == nil || string(*description.KeyName) != name {
			continue
		}
		for _, value := range values.DeviceConfigurationKeyValueData {
			if value.KeyId != nil && *value.KeyId == *description.KeyId {
				return *description.KeyId, value
			}
		}
	}
	t.Fatalf("missing configuration key %s", name)
	return 0, model.DeviceConfigurationKeyValueDataType{}
}

func familyBatteryQuantity(field string, number int, unit string) semreg.TypedField {
	for exponent := int32(0); ; exponent++ {
		if number == 0 || number%10 != 0 {
			return semreg.TypedField{ID: semreg.DefinitionID(field), Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
				Number: semreg.Decimal{Coefficient: strconv.Itoa(number), Exponent10: exponent}, Unit: semreg.DefinitionID(unit),
			}}}
		}
		number /= 10
	}
}

func assertFamilyBatteryDispatch(t *testing.T, cut semdriver.SemanticCut, call eebusruntime.SecondHostPowerDispatch,
	name string, args []semreg.TypedField,
) {
	t.Helper()
	const resource = "resource:storage-interface"
	request := call.Dispatch.Request
	ref := semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}, ID: semreg.DefinitionID("storage.operation." + name), Version: "1.1.0",
	}
	routeIndex := slices.IndexFunc(cut.SettingRoutes, func(route semdriver.SettingRoute) bool {
		return route.Operation == ref && route.For.Subject.ID == resource
	})
	if routeIndex < 0 {
		t.Fatalf("missing committed route for %s", ref.ID)
	}
	route := cut.SettingRoutes[routeIndex]
	snapshotIndex := slices.IndexFunc(cut.Snapshots, func(snapshot semreg.Snapshot) bool {
		return slices.ContainsFunc(snapshot.Capabilities, func(capability semreg.CapabilityInstance) bool {
			return capability.InstanceID == route.Route.CapabilityInstance && capability.ServiceInstance == route.Route.ServiceInstance
		})
	})
	if snapshotIndex < 0 {
		t.Fatalf("no committed storage capability for %s", ref.ID)
	}
	snapshot := cut.Snapshots[snapshotIndex]
	capabilityIndex := slices.IndexFunc(snapshot.Capabilities, func(capability semreg.CapabilityInstance) bool {
		return capability.InstanceID == route.Route.CapabilityInstance
	})
	capability := snapshot.Capabilities[capabilityIndex]
	if request.Operation != ref || request.AssetID != snapshot.AssetID || request.BindingID != route.Route.BindingID ||
		request.CapabilityInstanceID != route.Route.CapabilityInstance || request.ExpectedSourceEpochID != route.Route.SourceEpochID ||
		request.ExpectedDriverGeneration != route.Route.DriverGeneration || call.Dispatch.Route != route.Route ||
		request.ExpectedSemanticRevision != snapshot.Revisions.Semantic || request.ExpectedCapabilityRevision != snapshot.Revisions.Capabilities ||
		request.ExpectedCapabilityInstanceRevision != capability.Revision ||
		request.Timeout <= 0 || call.Deadline.IsZero() || !reflect.DeepEqual(request.Arguments, args) {
		t.Fatalf("unexpected request %+v, want arguments %+v and route %+v", request, args, route)
	}
	effect := call.Dispatch.ExpectedEffect
	primary := slices.IndexFunc(args, func(arg semreg.TypedField) bool { return arg.ID == route.For.Key.FactID })
	if primary < 0 || effect.Rule.ID != semreg.DefinitionID("storage.effect."+name) ||
		!reflect.DeepEqual(effect.Fact, route.For.Key) || !reflect.DeepEqual(effect.Expected, args[primary].Value) {
		t.Fatalf("unexpected primary effect %+v for %v", effect, request.Arguments)
	}
	t.Logf("%s reached the committed interface with %d ordered arguments", ref.ID, len(args))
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

func readFamilyPlacements(t *testing.T, peer *vehicleReader, binding *eebusruntime.OutputBinding) map[string]familyPlacement {
	t.Helper()
	discovered := peer.discover(t)
	placements := map[string]familyPlacement{}
	for _, entry := range familyEntities {
		parent := placements[entry.parent]
		address := binding.EntityAddress(entry.resource)
		link := binding.ParentAddress(entry.resource)
		wire := slices.IndexFunc(discovered[entry.kind], func(path []uint) bool {
			return len(path) == len(parent.wire)+1 && slices.Equal(path[:len(path)-1], parent.wire)
		})
		if address == "" || wire < 0 || link != parent.address || (entry.parent != "" && parent.address == "") {
			t.Errorf("%s (%s) expected parent %q, got address %q parent %q and peer paths %v",
				entry.resource, entry.kind, entry.parent, address, link, discovered[entry.kind])
			continue
		}
		path := discovered[entry.kind][wire]
		placements[entry.resource] = familyPlacement{address, link, path}
		if entry.useCase != "" && !heatingUseCaseAvailable(t, peer, path, entry.actor, entry.useCase) {
			t.Errorf("%s does not advertise %s on %v", entry.resource, entry.useCase, path)
		}
	}
	return placements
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
	gate := offlinepeer.WaitForInitialPublication(ready)
	factory.wrapSession = func(session semdriver.Session) semdriver.Session {
		session = gate(session)
		return familySession{
			familySessionPorts: session.(familySessionPorts), settled: settled, once: new(sync.Once),
			calls: &familyScopedCalls{},
		}
	}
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

type familySessionPorts interface {
	semdriver.ResourceIdentitySession
	semdriver.ObservationSession
}

type familySession struct {
	familySessionPorts
	settled chan struct{}
	once    *sync.Once
	calls   *familyScopedCalls
}

type familyScopedCalls struct {
	mu      sync.Mutex
	results []semdriver.OperationResult
}

func (log *familyScopedCalls) snapshot() []semdriver.OperationResult {
	log.mu.Lock()
	defer log.mu.Unlock()
	return slices.Clone(log.results)
}

func (s familySession) ScopedOperations() semdriver.ScopedOperations {
	return familyOperations{ScopedOperations: s.familySessionPorts.ScopedOperations(), calls: s.calls}
}

type familyOperations struct {
	semdriver.ScopedOperations
	calls *familyScopedCalls
}

func (ops familyOperations) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	result, err := ops.ScopedOperations.Invoke(ctx, request)
	ops.calls.mu.Lock()
	defer ops.calls.mu.Unlock()
	ops.calls.results = append(ops.calls.results, result)
	return result, err
}

func (s familySession) SemanticInput() semdriver.SemanticInput {
	return familyInput{SemanticInput: s.familySessionPorts.SemanticInput(), settled: s.settled, once: s.once}
}

type familyInput struct {
	semdriver.SemanticInput
	settled chan struct{}
	once    *sync.Once
}

func (input familyInput) Resume(ctx context.Context, cursor semdriver.Cursor, filter semdriver.Filter) (semdriver.Changes, error) {
	input.once.Do(func() { close(input.settled) })
	return input.SemanticInput.Resume(ctx, cursor, filter)
}

type familyMeasurementReadback struct {
	resource, scope, unit string
	feature, id           uint
	value                 float64
}

func assertFamilyMeasurements(t *testing.T, peer *vehicleReader, placements map[string]familyPlacement) []familyMeasurementReadback {
	t.Helper()
	var readback []familyMeasurementReadback
	for _, expected := range []struct {
		resource, scope, unit string
		value                 float64
	}{
		{"resource:hybrid-inverter", "acFrequency", "Hz", 50},
		{"resource:hybrid-inverter", "componentTemperature", "degC", 24.85},
		{"resource:hybrid-battery", "stateOfCharge", "pct", 50},
		{"resource:family-grid", "acFrequency", "Hz", 51},
		{"resource:family-meter", "acEnergyConsumed", "Wh", 1000},
		{"resource:family-string", "dcPower", "W", -600},
		{"resource:family-string", "dcCurrent", "A", -5},
		{"resource:family-string", "dcVoltage", "V", 120},
		{"resource:family-dhw", "dhwTemperature", "degC", 48.85},
		{"resource:family-thermal", "outsideAirTemperature", "degC", 4.85},
		{"resource:family-vehicle", "stateOfCharge", "pct", 50},
	} {
		path := placements[expected.resource].wire
		if len(path) == 0 {
			continue
		}
		address := peer.discovery(t).server(t, path, "Measurement")
		var descriptions struct {
			MeasurementDescriptionData []struct {
				MeasurementId   uint
				ScopeType, Unit string
			}
		}
		peer.read(t, address, "measurementDescriptionListData", &descriptions)
		index := slices.IndexFunc(descriptions.MeasurementDescriptionData, func(row struct {
			MeasurementId   uint
			ScopeType, Unit string
		}) bool {
			return row.ScopeType == expected.scope && row.Unit == expected.unit
		})
		if index < 0 {
			t.Errorf("%s missing %s in %s: %+v", expected.resource, expected.scope, expected.unit, descriptions)
			continue
		}
		description := descriptions.MeasurementDescriptionData[index]
		id := description.MeasurementId
		var measurements struct {
			MeasurementData []struct {
				MeasurementId uint
				Value         *struct {
					Number float64
					Scale  int
				}
			}
		}
		peer.read(t, address, "measurementListData", &measurements)
		for _, row := range measurements.MeasurementData {
			if row.MeasurementId != id || row.Value == nil {
				continue
			}
			value := row.Value.Number * math.Pow10(row.Value.Scale)
			if math.Abs(value-expected.value) < 1e-8 {
				readback = append(readback, familyMeasurementReadback{
					resource: expected.resource, scope: description.ScopeType, unit: description.Unit,
					feature: address.Feature, id: id, value: value,
				})
				id = 0
				break
			}
		}
		if id != 0 {
			t.Errorf("%s missing %g %s: %+v", expected.resource, expected.value, expected.unit, measurements)
		}
	}
	return readback
}

type familyRoomReadback struct {
	setpointFeature, modeFeature uint
	mode                         int
	setpoints                    offlinepeer.SetpointListData
}

func assertFamilyRoomSettings(t *testing.T, ctx context.Context, peer *vehicleReader, service *eebusservicebridge.Service,
	placements map[string]familyPlacement, owners *eebusruntime.SecondHostPowerOwnerFactory, session semdriver.Session, withScalar bool,
) map[string]familyRoomReadback {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	scoped := session.(familySession).calls
	readback := map[string]familyRoomReadback{}
	for _, room := range []struct {
		id                        string
		wireTemp, mode, writeTemp int
		kelvin, key               string
		scalarID, keyedID         uint
	}{
		{"resource:family-room-a", 1985, 2, 22, "29515", "2", 1, 2},
		{"resource:family-room-b", 2285, 3, 23, "29615", "1", 2, 1},
	} {
		path := placements[room.id].wire
		if len(path) == 0 {
			continue
		}
		address := peer.discovery(t).server(t, path, "Setpoint")
		hvac := peer.discovery(t).server(t, path, "HVAC")
		var modes struct {
			HvacSystemFunctionData []struct{ CurrentOperationModeID int }
		}
		peer.read(t, hvac, "hvacSystemFunctionListData", &modes)
		if len(modes.HvacSystemFunctionData) != 1 || modes.HvacSystemFunctionData[0].CurrentOperationModeID != room.mode {
			t.Errorf("%s changed mode: %+v", room.id, modes)
		}
		var observed offlinepeer.SetpointListData
		peer.read(t, address, "setpointListData", &observed)
		if len(modes.HvacSystemFunctionData) == 1 {
			readback[room.id] = familyRoomReadback{
				setpointFeature: address.Feature, modeFeature: hvac.Feature,
				mode: modes.HvacSystemFunctionData[0].CurrentOperationModeID, setpoints: observed,
			}
		}
		scalar := withScalar || room.id == "resource:family-room-a"
		id := offlinepeer.SetpointID(room.scalarID)
		found := false
		for _, row := range observed.SetpointData {
			if row.IsSetpointChangeable != nil && *row.IsSetpointChangeable && row.Value != nil &&
				row.SetpointId != nil && row.Value.Number != nil && row.Value.Scale != nil &&
				int(*row.Value.Number) == room.wireTemp && *row.Value.Scale == -2 {
				id = *row.SetpointId
				found = true
				break
			}
		}
		if found != scalar || (scalar && uint(id) != room.scalarID) {
			t.Errorf("%s scalar record id %d, published %t, want separate record %t", room.id, id, found, scalar)
		}
		write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), address.Entity, address.Feature, func(time.Time) {})
		before := len(owners.PeerDispatches("rooms"))
		invokes := len(scoped.snapshot())
		reply := write(ctx, uint(id), int64(room.writeTemp), true)
		calls := owners.PeerDispatches("rooms")
		if !scalar {
			if reply == offlinepeer.Accepted || len(calls) != before || len(scoped.snapshot()) != invokes {
				t.Errorf("%s without a scalar owner accepted or invoked an operation", room.id)
			}
		} else if reply != offlinepeer.Accepted || len(calls) != before+1 {
			t.Errorf("%s scalar write result %d, owner calls = %d, want %d, scoped results %v", room.id, reply, len(calls), before+1, scoped.snapshot()[invokes:])
		} else {
			assertFamilyRoomDispatch(t, cut, calls[before].Dispatch, room.id, "set_temperature", "thermal.room.setpoint_temperature_setpoint", "thermal.room.effect_set_temperature", room.kelvin, "")
			assertFamilyScalarRange(t, cut, room.id)
			invokes = len(scoped.snapshot())
			if code := write(ctx, uint(id), int64(room.writeTemp+1), true); code == offlinepeer.Accepted {
				t.Errorf("%s accepted a different in-range value with the pinned exact-value capability", room.id)
			}
			results := scoped.snapshot()[invokes:]
			if len(owners.PeerDispatches("rooms")) != len(calls) || len(results) != 1 ||
				results[0].Status != "failed" || results[0].KernelOutcome != operation.OutcomeRejected || results[0].Delivery != operation.DeliveryNotSent ||
				results[0].Reason != "semantic.operation.reason.admission:ambiguous_route" {
				t.Errorf("%s unexpected scoped refusal: %+v", room.id, results)
			} else {
				t.Logf("%s refused the different in-range scalar: %s %s %s", room.id, results[0].Status, results[0].Delivery, results[0].Reason)
			}
		}
		before = len(calls)
		if reply := write(ctx, room.keyedID, int64(room.writeTemp), true); reply != offlinepeer.Accepted {
			t.Errorf("%s keyed write result %d", room.id, reply)
		} else if calls := owners.PeerDispatches("rooms"); len(calls) != before+1 {
			t.Errorf("%s keyed owner calls = %d, want %d", room.id, len(calls), before+1)
		} else {
			assertFamilyRoomDispatch(t, cut, calls[before].Dispatch, room.id, "set_heating_setpoint", "thermal.room.setpoint_heating_value", "thermal.room.effect_set_heating_setpoint", room.kelvin, room.key)
		}
		var after offlinepeer.SetpointListData
		peer.read(t, address, "setpointListData", &after)
		if !reflect.DeepEqual(observed, after) {
			t.Errorf("%s acknowledgements changed observed native readback", room.id)
		}
	}
	return readback
}

func assertFamilyScalarRange(t *testing.T, cut semdriver.SemanticCut, room string) {
	t.Helper()
	for _, route := range cut.SettingRoutes {
		if string(route.For.Subject.ID) == room && route.Operation.ID == "thermal.room.operation_set_temperature" {
			limits := route.Limits
			if limits != nil && limits.Origin == semdriver.LimitDeviceQuery && len(limits.Evidence) == 1 &&
				limits.Min != nil && limits.Max != nil && limits.Min.Unit == "unit.kelvin" && limits.Max.Unit == "unit.kelvin" &&
				limits.Min.Number == (semreg.Decimal{Coefficient: "28315", Exponent10: -2}) &&
				limits.Max.Number == (semreg.Decimal{Coefficient: "30315", Exponent10: -2}) {
				return
			}
		}
	}
	t.Fatalf("%s scalar did not retain the synthetic peer range 283.15–303.15 K", room)
}

func assertFamilyRoomDispatch(t *testing.T, cut semdriver.SemanticCut, dispatch semdriver.Dispatch, room, operation, field, effect, kelvin, key string) {
	t.Helper()
	request := dispatch.Request
	args := request.Arguments
	operationID := semreg.DefinitionID("thermal.room.operation_" + operation)
	index := slices.IndexFunc(cut.SettingRoutes, func(route semdriver.SettingRoute) bool {
		return route.For.Subject.ID == semreg.ResourceID(room) && route.Operation.ID == operationID
	})
	if index < 0 {
		t.Fatalf("%s missing exact route for %s", room, operationID)
	}
	route := cut.SettingRoutes[index]
	if request.Operation != route.Operation || dispatch.Route != route.Route ||
		request.BindingID != route.Route.BindingID || request.CapabilityInstanceID != route.Route.CapabilityInstance ||
		dispatch.ExpectedEffect.Rule.ID != semreg.DefinitionID(effect) || dispatch.ExpectedEffect.Fact.FactID != semreg.DefinitionID(field) ||
		!slices.ContainsFunc(dispatch.ExpectedEffect.Fact.Dimensions, func(d semreg.Dimension) bool {
			return d.ID == "thermal.dimension.room" && d.Value.Text != nil && *d.Value.Text == room
		}) {
		t.Fatalf("unexpected %s request or effect for %s", room, operationID)
	}
	if key != "" {
		if len(args) != 2 {
			t.Fatalf("keyed room arguments: %+v", args)
		}
		assertSecondHostQuantity(t, args[0], "thermal.room.key_heating_setpoint", "unit.one", semreg.Decimal{Coefficient: key})
		args = args[1:]
	}
	if len(args) != 1 {
		t.Fatalf("room value arguments: %+v", args)
	}
	assertSecondHostQuantity(t, args[0], semreg.DefinitionID(field), "unit.kelvin", semreg.Decimal{Coefficient: kelvin, Exponent10: -2})
	if !reflect.DeepEqual(dispatch.ExpectedEffect.Expected, args[0].Value) {
		t.Fatalf("%s effect differs from the requested value", operationID)
	}
}

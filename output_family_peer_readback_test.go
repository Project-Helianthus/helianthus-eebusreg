package eebusruntime_test

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type familyPlacement struct {
	address, parent string
	wire            []uint
}

type familyEntity struct {
	resource, parent, kind, actor, useCase string
}

var familyEntities = []familyEntity{
	{"~pves-hybrid:resource:hybrid-inverter", "", "PVESHybrid", "", ""},
	{"resource:hybrid-inverter", "~pves-hybrid:resource:hybrid-inverter", "Inverter", "Inverter", "monitoringOfInverter"},
	{"resource:hybrid-battery", "resource:hybrid-inverter", "Battery", "Battery", "monitoringOfBattery"},
	{"resource:family-string", "resource:hybrid-inverter", "PVString", "PVString", "monitoringOfPvString"},
	{"resource:hybrid-pv", "", "PV", "", ""},
	{"resource:family-pv-inverter", "resource:hybrid-pv", "Inverter", "Inverter", "monitoringOfInverter"},
	{"resource:family-ac-storage", "", "ElectricalStorage", "", ""},
	{"resource:family-ac-inverter", "resource:family-ac-storage", "Inverter", "Inverter", "monitoringOfInverter"},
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

func assertFamilyBatteryControl(t *testing.T, ctx context.Context, peer *vehicleReader, clients []vehicleWireAddress, inverter []uint,
	owners *eebusruntime.SecondHostPowerOwnerFactory, session semdriver.Session, ac bool,
) {
	t.Helper()
	if len(inverter) == 0 || !heatingUseCaseAvailable(t, peer, inverter, "Inverter", "controlOfBattery") {
		t.Fatal("addressed inverter does not announce Control of Battery")
	}
	instance, other := semdriver.InstanceKey("storage-interface"), semdriver.InstanceKey("ac-storage-interface")
	resource := semreg.ResourceID("resource:storage-interface")
	if ac {
		instance, other = other, instance
		resource = "resource:family-ac-interface"
	}
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	discovery := peer.discovery(t)
	setpoint := discovery.server(t, inverter, "Setpoint")
	config := discovery.server(t, inverter, "DeviceConfiguration")
	bindFamilyBatteryFeature(t, peer, clients[0], setpoint, "Setpoint")
	bindFamilyBatteryFeature(t, peer, clients[1], config, "DeviceConfiguration")
	scoped := offlinepeer.FamilyScopedResults(session)
	run := func(t *testing.T, name string, args []semreg.TypedField, write func(bool)) {
		t.Helper()
		before := len(owners.PeerDispatches(instance))
		otherBefore := len(owners.PeerDispatches(other))
		write(true)
		calls := owners.PeerDispatches(instance)
		if len(calls) != before+1 || len(owners.PeerDispatches(other)) != otherBefore {
			t.Fatalf("%s produced %d calls to %s and %d to %s", name, len(calls)-before, instance, len(owners.PeerDispatches(other))-otherBefore, other)
		}
		assertFamilyBatteryDispatch(t, cut, calls[before], resource, name, args)
	}
	var observed offlinepeer.SetpointListData
	peer.read(t, setpoint, "setpointListData", &observed)
	for _, row := range []struct {
		name, primary  string
		id, watts      int
		acOnly, dcOnly bool
	}{
		{"set_ac_power", "storage.setpoint.ac_power", 1, -148, true, false},
		{"set_dc_power", "storage.setpoint.dc_power", 2, -149, false, true},
		{"set_pcc_power", "storage.setpoint.pcc_power", 3, 237, false, false},
	} {
		if (row.acOnly && !ac) || (row.dcOnly && ac) {
			for _, item := range observed.SetpointData {
				if item.SetpointId != nil && int(*item.SetpointId) == row.id {
					t.Errorf("inverter advertises %s outside its parent scope", row.name)
				}
			}
			calls, invokes := len(owners.PeerDispatches(instance)), len(scoped())
			writeFamilyBatterySetpoint(t, peer, clients[0], setpoint, row.id, row.watts, true, -1, false)
			if len(owners.PeerDispatches(instance)) != calls || len(scoped()) != invokes {
				t.Fatalf("out-of-scope %s reached scoped admission", row.name)
			}
			continue
		}
		if ac && row.name == "set_pcc_power" {
			continue
		}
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
	assertFamilyBatteryConfiguration(t, peer, clients[1], config, owners, instance, scoped, run, ac)
	if ac {
		return
	}
	calls, invokes := len(owners.PeerDispatches("storage-interface")), len(scoped())
	owners.RemoveFamilyBatteryExecutors()
	writeFamilyBatterySetpoint(t, peer, clients[0], setpoint, 2, -149, true, -1, false)
	results := scoped()[invokes:]
	if len(owners.PeerDispatches("storage-interface")) != calls || len(results) != 1 ||
		results[0].Status != "failed" || results[0].KernelOutcome != operation.OutcomeRejected || results[0].Delivery != operation.DeliveryNotSent ||
		results[0].Reason != "semantic.operation.reason.executor_missing" {
		t.Fatalf("missing executor refusal = %+v after %d owner calls", results, calls)
	}
	t.Logf("missing executor: %s %s %s, zero owner calls", results[0].Status, results[0].Delivery, results[0].Reason)
}

func TestFamilySecondHostBatteryAdmissionRefusals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancel()
	factory, startup, owners := startSecondHostFamilies(t, ctx, t.TempDir(), true, (*eebusruntime.SecondHostPowerOwnerFactory).WithholdFamilyBatteryAdmission)
	peer := familyPeer(t, factory)
	inverters := peer.discover(t)["Inverter"]
	if len(inverters) != 3 {
		t.Fatalf("unexpected inverter placements %v", inverters)
	}
	inverter := readFamilyPlacements(t, peer, startup.binding)["resource:hybrid-inverter"].wire
	if len(inverter) == 0 {
		t.Fatal("missing hybrid inverter placement")
	}
	clients := peer.installSettingClient(t, "CEM", []string{"Setpoint", "DeviceConfiguration"})
	discovery := peer.discovery(t)
	setpoint := discovery.server(t, inverter, "Setpoint")
	config := discovery.server(t, inverter, "DeviceConfiguration")
	bindFamilyBatteryFeature(t, peer, clients[0], setpoint, "Setpoint")
	bindFamilyBatteryFeature(t, peer, clients[1], config, "DeviceConfiguration")
	configuration := offlinepeer.ReadFamilyConfiguration(func(function string, data any) {
		peer.read(t, config, function, data)
	})
	id, _ := configuration.Key(t, "failsafePccPowerSetpoint")
	scoped := offlinepeer.FamilyScopedResults(startup.session)
	before := len(scoped())
	write := peer.settingRequest(t, clients[1], config, "write", "deviceConfigurationKeyValueListData", map[string]any{
		"deviceConfigurationKeyValueData": []any{map[string]any{
			"keyId": id, "value": map[string]any{"scaledNumber": map[string]int{"number": 365, "scale": 0}},
		}},
	}, json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
	if err := sendFamilySetting(t, peer, write, familyPhaseTimeout); err == nil || !strings.Contains(err.Error(), "storage.operation.set_failsafe_pcc_power: capability instance") ||
		len(scoped()) != before {
		t.Fatalf("missing capability must refuse locally, got %v, scoped %v", err, scoped()[before:])
	}
	writeFamilyBatterySetpoint(t, peer, clients[0], setpoint, 3, 237, true, -1, false)
	results := scoped()[before:]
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
	owners *eebusruntime.SecondHostPowerOwnerFactory, instance semdriver.InstanceKey, scoped func() []semdriver.OperationResult,
	run func(*testing.T, string, []semreg.TypedField, func(bool)), ac bool,
) {
	t.Helper()
	read := func(function string, data any) { peer.read(t, server, function, data) }
	configuration := offlinepeer.ReadFamilyConfiguration(read)
	type configurationCase struct {
		key, name, field string
		number           int
		wire, unit       string
		readOnly         bool
	}
	rows := []configurationCase{
		{"maxDcChargePower", "set_dc_charge_power_limit", "storage.limit.dc_charge_power", 621, "", "unit.watt", false},
		{"maxDcDischargePower", "set_dc_discharge_power_limit", "storage.limit.dc_discharge_power", 743, "", "unit.watt", false},
		{"batteryActiveControlMode", "set_control_mode", "storage.configuration.control_mode", 0, "pcc", "", false},
		{"defaultDcPower", "set_default_dc_power", "storage.configuration.default_dc_power", -189, "", "unit.watt", true},
		{"defaultPccPower", "set_default_pcc_power", "storage.configuration.default_pcc_power", 216, "", "unit.watt", true},
		{"failsafeDcPowerSetpoint", "set_failsafe_dc_power", "storage.configuration.failsafe_dc_power", -246, "", "unit.watt", false},
		{"failsafePccPowerSetpoint", "set_failsafe_pcc_power", "storage.configuration.failsafe_pcc_power", 365, "", "unit.watt", false},
		{"failsafeDurationMinimum", "set_failsafe_duration_minimum", "storage.configuration.failsafe_duration_minimum", 10800, "PT3H", "unit.second", false},
	}
	if ac {
		rows = []configurationCase{
			{"maxAcChargePower", "set_ac_charge_power_limit", "storage.limit.ac_charge_power", 511, "", "unit.watt", false},
			{"maxAcDischargePower", "set_ac_discharge_power_limit", "storage.limit.ac_discharge_power", 637, "", "unit.watt", false},
			{"defaultAcPower", "set_default_ac_power", "storage.configuration.default_ac_power", -183, "", "unit.watt", true},
			{"failsafeAcPowerSetpoint", "set_failsafe_ac_power", "storage.configuration.failsafe_ac_power", -257, "", "unit.watt", false},
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			id, value := configuration.Key(t, row.key)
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
				err = sendFamilySetting(t, peer, request, familyPhaseTimeout)
				if (err == nil) != accepted {
					t.Errorf("configuration %s accepted=%v, got %v", row.key, accepted, err)
				}
			}
			deny := func(value any) {
				before, invokes := len(owners.PeerDispatches(instance)), len(scoped())
				write(value, false)
				if len(owners.PeerDispatches(instance)) != before || len(scoped()) != invokes {
					t.Fatal("locally refused configuration write reached scoped admission")
				}
			}
			if row.readOnly {
				if !value.IsReadOnlyNumber(float64(row.number)) {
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
	after := configuration.ReadValues(read)
	for _, row := range rows {
		if !row.readOnly {
			continue
		}
		_, original := configuration.Key(t, row.key)
		_, current := after.Key(t, row.key)
		if !reflect.DeepEqual(original, current) {
			t.Errorf("read-only default %s changed after battery writes: before %+v, after %+v", row.key, original, current)
		}
	}
}

func sendFamilySetting(t *testing.T, peer *vehicleReader, request []byte, wait time.Duration) error {
	t.Helper()
	results, stop := peer.expectResult(peer.counter)
	defer stop()
	peer.receiver.HandleShipPayloadMessage(request)
	select {
	case err := <-results:
		return err
	case <-time.After(wait):
		t.Fatalf("addressed write produced no result within %s", wait)
		return nil
	}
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
	resource semreg.ResourceID, name string, args []semreg.TypedField,
) {
	t.Helper()
	request := call.Dispatch.Request
	ref := familyStorageOperation(name)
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
		gotArgs, gotErr := json.Marshal(request.Arguments)
		wantArgs, wantErr := json.Marshal(args)
		if gotErr != nil || wantErr != nil {
			t.Fatalf("unexpected request %+v for route %+v, argument encoding errors: got %v, want %v", request, route, gotErr, wantErr)
		}
		t.Fatalf("unexpected request %+v, arguments %s, want arguments %s and route %+v", request, gotArgs, wantArgs, route)
	}
	effect := call.Dispatch.ExpectedEffect
	primary := slices.IndexFunc(args, func(arg semreg.TypedField) bool { return arg.ID == route.For.Key.FactID })
	if primary < 0 || effect.Rule.ID != semreg.DefinitionID("storage.effect."+name) ||
		!reflect.DeepEqual(effect.Fact, route.For.Key) || !reflect.DeepEqual(effect.Expected, args[primary].Value) {
		t.Fatalf("unexpected primary effect %+v for %v", effect, request.Arguments)
	}
	t.Logf("%s reached the committed interface with %d ordered arguments", ref.ID, len(args))
}

func familyStorageOperation(name string) semreg.DefinitionRef {
	const version = "1.1.0"
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: version},
		ID:   semreg.DefinitionID("storage.operation." + name), Version: version,
	}
}

func TestFamilySecondHostOrdinaryLimitPeerRelay(t *testing.T) {
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancelStartup()
	_, startup, owners := startSecondHostFamilies(t, startupCtx, t.TempDir(), true)
	cancelStartup()
	ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
	defer cancel()
	cut, err := startup.session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	const instance, resource = "ac-storage-interface", "resource:family-ac-interface"
	index := slices.IndexFunc(cut.Snapshots, func(snapshot semreg.Snapshot) bool {
		return slices.ContainsFunc(snapshot.Resources, func(candidate semreg.Resource) bool {
			return candidate.ResourceID == resource
		})
	})
	if index < 0 {
		t.Fatal("ordinary Session cut missing the storage owner")
	}
	relay := operations.NewRelay()
	capture := operations.Capture{Snapshot: cut.Snapshots[index]}
	port := startup.session.ScopedOperations()
	for _, row := range []struct {
		name, field, scenario string
		watts                 int
	}{
		{"set_charge_limit", "storage.limit.charge_power", "COB-022", 181},
		{"set_discharge_limit", "storage.limit.discharge_power", "COB-023", 193},
	} {
		t.Run(row.name, func(t *testing.T) {
			ref := familyStorageOperation(row.name)
			before := len(owners.PeerDispatches(instance))
			args := []semreg.TypedField{familyBatteryQuantity(row.field, row.watts, "unit.watt")}
			outcome, err := relay.PeerWrite(ctx, port, capture, ref, args, resource, operations.Budget{Timeout: familyPhaseTimeout}, "CEM", row.scenario)
			calls := owners.PeerDispatches(instance)
			if err != nil || outcome.Reply != operations.ReplyACK || outcome.Delivery != operation.DeliverySent || len(calls) != before+1 {
				t.Fatalf("%s result = %+v, error %v, owner calls = %d", ref.ID, outcome, err, len(calls)-before)
			}
			assertFamilyBatteryDispatch(t, cut, calls[before], resource, row.name, args)
			args[0] = familyBatteryQuantity(row.field, -1, "unit.watt")
			outcome, err = relay.PeerWrite(ctx, port, capture, ref, args, resource, operations.Budget{Timeout: familyPhaseTimeout}, "CEM", row.scenario)
			if err != nil || outcome.Reply != operations.ReplyNACK || outcome.Delivery != operation.DeliveryNotSent ||
				len(owners.PeerDispatches(instance)) != before+1 || len(owners.PeerDispatches("storage-interface")) != 0 {
				t.Fatalf("%s lower-bound refusal = %+v, error %v", ref.ID, outcome, err)
			}
		})
	}
}

type familyMeasurementReadback struct {
	resource, scope, unit string
	feature, id           uint
	value                 float64
}

func assertFamilyMeasurements(t *testing.T, peer *vehicleReader, placements map[string]familyPlacement) []familyMeasurementReadback {
	t.Helper()
	if path := placements["resource:family-string"].wire; len(path) != 0 {
		functions := advertisedFunctions(t, peer, path)
		if names := advertisedNames(functions); !slices.Equal(names, pvStringFunctions) {
			t.Errorf("family string advertises %v, want %v", names, pvStringFunctions)
		}
		for name, function := range functions {
			if !function.read || function.write {
				t.Errorf("family string advertises %s as %+v", name, function)
			}
		}
	}
	var readback []familyMeasurementReadback
	for _, expected := range []struct {
		resource, scope, unit string
		value                 float64
	}{
		{"resource:family-pv-inverter", "acFrequency", "Hz", 49},
		{"resource:hybrid-inverter", "acFrequency", "Hz", 50},
		{"resource:family-ac-inverter", "acFrequency", "Hz", 52},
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
		type measurementDescription struct {
			MeasurementID   uint `json:"measurementId"`
			ScopeType, Unit string
		}
		var descriptions struct {
			MeasurementDescriptionData []measurementDescription
		}
		peer.read(t, address, "measurementDescriptionListData", &descriptions)
		index := slices.IndexFunc(descriptions.MeasurementDescriptionData, func(row measurementDescription) bool {
			return row.ScopeType == expected.scope && row.Unit == expected.unit
		})
		if index < 0 {
			t.Errorf("%s missing %s in %s: %+v", expected.resource, expected.scope, expected.unit, descriptions)
			continue
		}
		description := descriptions.MeasurementDescriptionData[index]
		id := description.MeasurementID
		var measurements struct {
			MeasurementData []struct {
				MeasurementID uint `json:"measurementId"`
				Value         *struct {
					Number float64
					Scale  int
				}
			}
		}
		peer.read(t, address, "measurementListData", &measurements)
		for _, row := range measurements.MeasurementData {
			if row.MeasurementID != id || row.Value == nil {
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

func assertFamilyRoomSettings(t *testing.T, ctx context.Context, peer *vehicleReader,
	placements map[string]familyPlacement, owners *eebusruntime.SecondHostPowerOwnerFactory, session semdriver.Session, withScalar bool,
) map[string]familyRoomReadback {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	scoped := offlinepeer.FamilyScopedResults(session)
	client := peer.installVehicleClients(t, "Generic", 2, 1, []string{"Setpoint"})[0]
	readback := map[string]familyRoomReadback{}
	for _, room := range []struct {
		id                        string
		wireTemp, mode, writeTemp int
		kelvin, changed, min, key string
		scalarID, keyedID         uint
	}{
		{"resource:family-room-a", 1985, 2, 22, "29515", "29715", "28315", "2", 1, 2},
		{"resource:family-room-b", 2285, 3, 23, "29615", "29815", "28415", "1", 2, 1},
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
		write := func(id offlinepeer.SetpointID, celsius int) error {
			request := peer.settingRequest(t, client, address, "write", "setpointListData", map[string]any{
				"setpointData": []any{map[string]any{"setpointId": id, "value": map[string]int{"number": celsius, "scale": 0}}},
			}, json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
			// The native approval window can outlast the battery fixture's two-second wait.
			return sendFamilySetting(t, peer, request, familyPhaseTimeout)
		}
		before := len(owners.PeerDispatches("rooms"))
		invokes := len(scoped())
		reply := write(id, room.writeTemp)
		calls := owners.PeerDispatches("rooms")
		if !scalar {
			if reply == nil || len(calls) != before || len(scoped()) != invokes {
				t.Errorf("%s without a scalar owner accepted or invoked an operation", room.id)
			}
		} else if reply != nil || len(calls) != before+1 {
			t.Errorf("%s scalar write result %v, owner calls = %d, want %d, scoped results %v", room.id, reply, len(calls), before+1, scoped()[invokes:])
		} else {
			assertFamilyRoomDispatch(t, cut, calls[before].Dispatch, room.id, "set_temperature", "thermal.room.setpoint_temperature_setpoint", "thermal.room.effect_set_temperature", room.kelvin, "")
			assertFamilyScalarRange(t, cut, room.id, room.min)
			before, invokes = len(calls), len(scoped())
			reply := write(id, room.writeTemp+2)
			calls = owners.PeerDispatches("rooms")
			if reply != nil || len(calls) != before+1 {
				t.Fatalf("%s changed scalar result %v, owner calls = %d, want %d, scoped results %v", room.id, reply, len(calls), before+1, scoped()[invokes:])
			}
			assertFamilyRoomDispatch(t, cut, calls[before].Dispatch, room.id, "set_temperature", "thermal.room.setpoint_temperature_setpoint", "thermal.room.effect_set_temperature", room.changed, "")
			before, invokes = len(calls), len(scoped())
			reply = write(id, room.writeTemp+1)
			calls = owners.PeerDispatches("rooms")
			if reply != nil || len(calls) != before+1 {
				t.Fatalf("%s off-step scalar result %v, owner calls = %d, want %d, scoped results %v", room.id, reply, len(calls), before+1, scoped()[invokes:])
			}
			assertFamilyRoomDispatch(t, cut, calls[before].Dispatch, room.id, "set_temperature", "thermal.room.setpoint_temperature_setpoint", "thermal.room.effect_set_temperature", strconv.Itoa((room.writeTemp+1)*100+27315), "")
			for _, rejected := range []struct {
				celsius int
				reason  string
			}{{31, "max"}, {9, "min"}} {
				invokes = len(scoped())
				reply := write(id, rejected.celsius)
				results := scoped()[invokes:]
				if reply == nil || len(owners.PeerDispatches("rooms")) != len(calls) || len(results) != 1 ||
					results[0].KernelOutcome != operation.OutcomeRejected || results[0].Delivery != operation.DeliveryNotSent ||
					!strings.Contains(results[0].Reason, " "+rejected.reason+"=") {
					t.Errorf("%s scalar %d °C: reply %v, want %s refusal with zero sends, scoped %+v", room.id, rejected.celsius, reply, rejected.reason, results)
				}
			}
		}
		before = len(calls)
		invokes = len(scoped())
		if reply := write(offlinepeer.SetpointID(room.keyedID), room.writeTemp); reply != nil {
			t.Errorf("%s keyed write result %v, scoped results %+v", room.id, reply, scoped()[invokes:])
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

func assertFamilyScalarRange(t *testing.T, cut semdriver.SemanticCut, room, minimum string) {
	t.Helper()
	for _, route := range cut.SettingRoutes {
		if string(route.For.Subject.ID) == room && route.Operation.ID == "thermal.room.operation_set_temperature" {
			limits := route.Limits
			if limits != nil && limits.Origin == semdriver.LimitDeviceQuery && len(limits.Evidence) == 1 &&
				limits.Min != nil && limits.Max != nil && limits.Min.Unit == "unit.kelvin" && limits.Max.Unit == "unit.kelvin" &&
				limits.Min.Number == (semreg.Decimal{Coefficient: minimum, Exponent10: -2}) &&
				limits.Max.Number == (semreg.Decimal{Coefficient: "30315", Exponent10: -2}) &&
				limits.Step != nil && limits.Step.Unit == "unit.kelvin" && limits.Step.Number == (semreg.Decimal{Coefficient: "2"}) {
				return
			}
		}
	}
	t.Fatalf("%s scalar did not retain its qualified bounds and 2 K step", room)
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
		dispatch.ExpectedEffect.Rule.ID != semreg.DefinitionID(effect) || !reflect.DeepEqual(dispatch.ExpectedEffect.Fact, route.For.Key) ||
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

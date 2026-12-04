package eebusruntime_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	fixtureHeatingSetpoint = "thermal.room.setpoint_heating_value"
	fixtureHeatingSelector = "thermal.room.key_heating_setpoint"
	fixtureHeatingConfig   = "configurationOfRoomHeatingTemperature"
)

func TestManagedRoomHeatingSetpointsUseTheAddressedOwnerAndRetainObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := roomHeatingSetpointInput()
	owner := roomModeOwner{requests: make(chan roomModeRequest, 4)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	for i, room := range []string{"room-a", "room-b"} {
		if scenarios, ok := heatingUseCaseScenarios(t, peer, rooms[i], "HVACRoom", fixtureHeatingConfig); !ok || !slices.Equal(scenarios, []uint{1}) {
			t.Fatalf("room %s did not advertise CRHT: %v (%t)", room, scenarios, ok)
		}
		address := peer.discovery(t).server(t, rooms[i], "Setpoint")
		deadlines := make(chan time.Time, 3)
		write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), address.Entity, address.Feature, func(deadline time.Time) {
			deadlines <- deadline
		})
		if result := write(ctx, 2, 22, true); result != offlinepeer.Accepted {
			t.Fatalf("room %s native result: %d", room, result)
		}
		var ownerDeadline time.Time
		select {
		case call := <-owner.requests:
			assertRoomHeatingSetpointRequest(t, call, room)
			ownerDeadline = call.deadline
		case <-ctx.Done():
			t.Fatalf("room %s write did not reach its owner: %v", room, ctx.Err())
		}
		select {
		case nativeDeadline := <-deadlines:
			if !nativeDeadline.Equal(ownerDeadline) {
				t.Fatalf("room %s deadline changed from %s to %s", room, nativeDeadline, ownerDeadline)
			}
		case <-ctx.Done():
			t.Fatalf("room %s native deadline was not observed: %v", room, ctx.Err())
		}
		if result := write(ctx, 2, 22, false); result == offlinepeer.Accepted {
			t.Fatalf("room %s accepted a full-list write", room)
		}
		if result := write(ctx, 99, 22, true); result == offlinepeer.Accepted {
			t.Fatalf("room %s accepted unknown setpoint ID", room)
		}
		var observed offlinepeer.SetpointListData
		peer.read(t, address, "setpointListData", &observed)
		if len(observed.SetpointData) != 2 {
			t.Fatalf("room %s did not serve its two setpoints: %+v", room, observed)
		}
		for _, record := range observed.SetpointData {
			if *record.SetpointId == 2 && (*record.Value.Number != 21 || *record.Value.Scale != 0) {
				t.Fatalf("acknowledgement changed the observed room %s setpoint: %+v", room, record.Value)
			}
		}
		hvac := peer.discovery(t).server(t, rooms[i], "HVAC")
		var relations offlinepeer.HVACSetpointRelationListData
		peer.read(t, hvac, "hvacSystemFunctionSetpointRelationListData", &relations)
		expectedIDs := [][]offlinepeer.SetpointID{{1, 2}, {2, 10}}[i]
		if len(relations.HvacSystemFunctionSetpointRelationData) != 2 ||
			!slices.Equal(relations.HvacSystemFunctionSetpointRelationData[0].SetpointId, expectedIDs) ||
			!slices.Equal(relations.HvacSystemFunctionSetpointRelationData[1].SetpointId, []offlinepeer.SetpointID{2}) {
			t.Fatalf("room %s did not retain shared mode membership: %+v", room, relations)
		}
	}
	input.advance(t, "withdraw")
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", fixtureHeatingConfig); ok {
		t.Fatal("withdrawn room still announces CRHT")
	}
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[1], "HVACRoom", fixtureHeatingConfig); !ok {
		t.Fatal("withdrawal removed the other room's CRHT")
	}
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", "monitoringOfRoomHeatingSystemFunction"); !ok {
		t.Fatal("setpoint withdrawal took away valid heating mode monitoring")
	}
	if len(owner.requests) != 0 {
		t.Fatal("invalid or withdrawn write reached a setting owner")
	}
}

func TestManagedRoomHeatingSetpointsRequireCompleteCurrentOwnerEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		id     semreg.DefinitionID
		change func(*graph.LensFact)
	}{
		{"incomplete relation", "thermal.room.setpoint_heating_relation_complete", func(fact *graph.LensFact) {
			incomplete := false
			fact.Candidates[0].Value = &semreg.Value{Kind: semreg.ValueBoolean, Boolean: &incomplete}
		}},
		{"missing record field", fixtureHeatingSetpoint, func(fact *graph.LensFact) {
			fact.Candidates = nil
		}},
		{"stale record field", fixtureHeatingSetpoint, func(fact *graph.LensFact) {
			fact.Candidates[0].Quality.Freshness = semreg.FreshnessStale
		}},
		{"different record owner", fixtureHeatingSetpoint, func(fact *graph.LensFact) {
			different := semreg.NativeBindingID("binding:unrelated")
			fact.Candidates[0].BindingID = &different
		}},
		{"mismatched range", "thermal.room.setpoint_heating_minimum", func(fact *graph.LensFact) {
			value := roomSetpointQuantity("28015", -2, "unit.kelvin")
			fact.Candidates[0].Value = &value
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := roomHeatingSetpointInput()
			page := input.pages["bare"]
			for index := range page.Facts {
				fact := &page.Facts[index]
				if fact.Subject == "room-a" && fact.Key.FactID == test.id {
					test.change(fact)
					break
				}
			}
			owner := roomModeOwner{requests: make(chan roomModeRequest, 1)}
			service, _ := startOutputWithOperations(t, input, owner)
			input.settled(t)
			peer := newVehicleReader(t, service)
			rooms := peer.discover(t)["HVACRoom"]
			if len(rooms) != 2 {
				t.Fatalf("managed output rooms: %v", rooms)
			}
			if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", fixtureHeatingConfig); ok {
				t.Fatal("incomplete or unowned setpoint evidence advertised CRHT")
			}
			if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", "monitoringOfRoomHeatingSystemFunction"); !ok {
				t.Fatal("CRHT refusal removed room heating monitoring")
			}
			if _, ok := heatingUseCaseScenarios(t, peer, rooms[1], "HVACRoom", fixtureHeatingConfig); !ok {
				t.Fatal("CRHT refusal affected a separate addressed room")
			}
		})
	}
}

func assertRoomHeatingSetpointRequest(t *testing.T, call roomModeRequest, room string) {
	t.Helper()
	r := call.request
	if r.AssetID != semreg.AssetID("asset:"+room) || r.BindingID != semreg.NativeBindingID("binding:"+room) ||
		r.Operation.ID != "thermal.room.operation_set_heating_setpoint" || r.Timeout <= 0 || call.deadline.IsZero() ||
		len(r.Arguments) != 2 || r.Arguments[0].ID != fixtureHeatingSelector || r.Arguments[0].Value.Quantity == nil ||
		r.Arguments[0].Value.Quantity.Number.Coefficient != "2" || r.Arguments[1].ID != fixtureHeatingSetpoint ||
		r.Arguments[1].Value.Quantity == nil || r.Arguments[1].Value.Quantity.Number != (semreg.Decimal{Coefficient: "29515", Exponent10: -2}) {
		t.Fatalf("wrong addressed owner call for %s: %+v", room, call)
	}
}

func roomHeatingSetpointInput() *vehicleCutInput {
	input := roomHeatingModeInput()
	for _, name := range []semreg.Digest{"bare", "withdraw"} {
		cut, page := input.commits[name], input.pages[name]
		for i, room := range []string{"room-a", "room-b"} {
			for j := range page.Facts {
				fact := &page.Facts[j]
				if string(fact.Subject) == room && fact.Key.FactID == fixtureRoomMode+"_supported" {
					value := fact.Candidates[0].Value
					value.Symbols = append([]semreg.Symbol{{Namespace: fixtureRoomMode + "_supported", Token: "auto", Known: true}}, value.Symbols...)
				}
			}
			facts, settings, capability := roomSetpointFixture(room, i, "heating")
			page.Facts = append(page.Facts, facts...)
			cut.Snapshots[i].Capabilities = append(cut.Snapshots[i].Capabilities, capability)
			if name != "withdraw" || room != "room-a" {
				cut.SettingRoutes = append(cut.SettingRoutes, settings...)
			}
		}
		input.commits[name], input.pages[name] = cut, page
	}
	return input
}

func roomSetpointFixture(room string, index int, function string) ([]graph.LensFact, []semdriver.SettingRoute, semreg.CapabilityInstance) {
	snapshot, reference := roomModeFixture(room)
	namespace, qualifier := "thermal.room", "thermal.dimension."+function+"_setpoint"
	if function == "temperature" {
		namespace, qualifier = "thermal.dhw", "thermal.dimension.dhw_setpoint"
		reference.For.Key.Dimensions[0].ID = "thermal.dimension.dhw"
		snapshot.Resources[0].Kind = "resource.domestic_hot_water"
	}
	capability := snapshot.Capabilities[0]
	capability.InstanceID += semreg.CapabilityInstanceID(":setpoint:" + function)
	capability.Definition.ID = semreg.DefinitionID(namespace + ".capability_set_" + function + "_setpoint")
	reference.Route.CapabilityInstance = capability.InstanceID
	reference.Route.SourceID = semreg.SourceID("source:" + room)
	reference.Operation.ID = semreg.DefinitionID(namespace + ".operation_set_" + function + "_setpoint")
	minimum := roomSetpointQuantity("28315", -2, "unit.kelvin")
	maximum := roomSetpointQuantity("30315", -2, "unit.kelvin")
	step := roomSetpointQuantity("5", -1, "unit.kelvin")
	reference.Limits = &semdriver.ValueLimits{Min: minimum.Quantity, Max: maximum.Quantity, Step: step.Quantity,
		Origin: semdriver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{{
			Owner: "owner.test", Kind: "evidence.test", Contract: "test.evidence/v1",
			Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("room observed setting limits:"+room)))),
			Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
		}}}
	observed := func(element string, key semreg.FactKey, value semreg.Value) graph.LensFact {
		fact := vehicleFact(element, "", &value)
		fact.Subject = semreg.ResourceID(room)
		fact.AssetID = snapshot.AssetID
		fact.Key = key
		fact.Key.FactID = semreg.DefinitionID(element)
		candidate := &fact.Candidates[0]
		candidate.Key = fact.Key
		candidate.BindingID = &reference.Route.BindingID
		candidate.SourceEpochID = &reference.Route.SourceEpochID
		candidate.DriverGeneration = &reference.Route.DriverGeneration
		candidate.Origin.SourceID = &reference.Route.SourceID
		return fact
	}
	complete := true
	facts := []graph.LensFact{observed(namespace+".setpoint_"+function+"_relation_complete", reference.For.Key, semreg.Value{Kind: semreg.ValueBoolean, Boolean: &complete})}
	var settings []semdriver.SettingRoute
	for i, id := range []semreg.Value{roomSetpointQuantity("2", 0, "unit.one"), roomSetpointQuantity("1", int32(index), "unit.one")} {
		setting := reference
		setting.For.Key.FactID = semreg.DefinitionID(namespace + ".setpoint_" + function + "_value")
		setting.For.Key.Dimensions = append([]semreg.Dimension{{ID: semreg.DefinitionID(qualifier), Value: id}}, reference.For.Key.Dimensions...)
		slices.SortFunc(setting.For.Key.Dimensions, func(left, right semreg.Dimension) int { return strings.Compare(string(left.ID), string(right.ID)) })
		setting.Owner = semdriver.SourceRef{For: setting.For, Producer: setting.For.Subject, PathKey: function}
		settings = append(settings, setting)
		modes := namespace + ".setpoint_" + function + "_modes"
		values := []semreg.Symbol{{Namespace: semreg.DefinitionID(modes), Token: "auto", Known: true}}
		if i == 0 {
			values = append(values, semreg.Symbol{Namespace: semreg.DefinitionID(modes), Token: "on", Known: true})
		}
		facts = append(facts,
			observed(string(setting.For.Key.FactID), setting.For.Key, roomSetpointQuantity([]string{"29415", "29315"}[i], -2, "unit.kelvin")),
			observed(namespace+".setpoint_"+function+"_minimum", setting.For.Key, minimum),
			observed(namespace+".setpoint_"+function+"_maximum", setting.For.Key, maximum),
			observed(namespace+".setpoint_"+function+"_step", setting.For.Key, step),
			observed(modes, setting.For.Key, semreg.Value{Kind: semreg.ValueSymbols, Symbols: values}),
		)
	}
	return facts, settings, capability
}

func roomSetpointQuantity(coefficient string, exponent int32, unit semreg.DefinitionID) semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit,
	}}
}

func TestSecondHostBatteryControlUsesCommittedStorageInterface(t *testing.T) {
	for _, tc := range []struct {
		name    string
		coupled bool
	}{
		{name: "qualified interface", coupled: true},
		{name: "unlinked interface"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			factory, startup, owners := startSecondHostBattery(t, ctx, tc.coupled)
			inverter := "resource:hybrid-inverter"
			waitSecondHostEntity(t, ctx, startup.binding, inverter)
			node, err := factory.runtime.OutputNode()
			if err != nil {
				t.Fatal(err)
			}
			service := vehicleFixtureField(node, "service").Interface().(*eebusservicebridge.Service)
			peer := newVehicleReader(t, service)
			discovered := peer.discover(t)
			hybrids, inverters, batteries := discovered["PVESHybrid"], discovered["Inverter"], discovered["Battery"]
			if len(hybrids) != 1 || len(inverters) != 1 || len(batteries) != 1 ||
				!slices.Equal(inverters[0][:len(inverters[0])-1], hybrids[0]) ||
				!slices.Equal(batteries[0][:len(batteries[0])-1], inverters[0]) {
				t.Fatalf("qualified hybrid topology was not on the native node: %v", discovered)
			}
			if !heatingUseCaseAvailable(t, peer, inverters[0], "Inverter", "controlOfBattery") {
				t.Fatal("addressed inverter did not announce COB")
			}
			client := peer.installSettingClient(t, "CEM", []string{"Setpoint"})[0]
			server := peer.discovery(t).server(t, inverters[0], "Setpoint")
			management := vehicleNodeManagement()
			management.Device = client.Device
			peer.sendSetting(t, management, vehicleNodeManagement(), "call", "nodeManagementBindingRequestCall", map[string]any{
				"bindingRequest": map[string]any{"clientAddress": client, "serverAddress": server, "serverFeatureType": "Setpoint"},
			}, true)
			data := map[string]any{"setpointData": []any{map[string]any{
				"setpointId": 2, "value": map[string]int{"number": -149, "scale": 0}, "isSetpointActive": true,
			}}}
			peer.sendSetting(t, client, server, "write", "setpointListData", data, tc.coupled,
				json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
			calls := owners.PeerDispatches("storage-interface")
			if !tc.coupled {
				if len(calls) != 0 {
					t.Fatalf("unlinked interface owned a native write: %+v", calls)
				}
				return
			}
			if len(calls) != 1 {
				t.Fatalf("committed interface calls = %+v", calls)
			}
			assertBatteryInterfaceDispatch(t, ctx, startup.session, calls[0])
			owners.RefuseNextPeerWrite("storage-interface")
			peer.sendSetting(t, client, server, "write", "setpointListData", data, false,
				json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
			if calls := owners.PeerDispatches("storage-interface"); len(calls) != 2 {
				t.Fatalf("refusal did not come from the selected owner: %+v", calls)
			}
		})
	}
}

func startSecondHostBattery(t *testing.T, ctx context.Context, coupled bool) (*secondHostPeerFactory, secondHostPeerStartup, *eebusruntime.SecondHostPowerOwnerFactory) {
	t.Helper()
	factory := newSecondHostPeerFactory(t)
	owners := eebusruntime.NewSecondHostBatteryOwnerFactory(t, coupled)
	ready := make(chan struct{})
	factory.wrapSession = offlinepeer.WaitForInitialPublication(ready)
	raw, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "offline-storage-fixture", BridgeID: "bridge.storage", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{
			{Kind: owners.Kind(), Instance: "storage-interface", Enabled: true},
			{Kind: eebusdriver.Kind, Instance: "storage-output", Enabled: true, Options: raw},
		},
	}, factory, owners)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close storage host: %v", err)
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
		t.Fatalf("ordinary output startup: %+v", startup)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	close(ready)
	return factory, startup, owners
}

func assertBatteryInterfaceDispatch(t *testing.T, ctx context.Context, session semdriver.Session, call eebusruntime.SecondHostPowerDispatch) {
	t.Helper()
	ref := semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}, ID: "storage.operation.set_dc_power", Version: "1.1.0",
	}
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cut.SettingRoutes) != 1 {
		t.Fatalf("ordinary setting routes: %+v", cut.SettingRoutes)
	}
	route := cut.SettingRoutes[0]
	index := slices.IndexFunc(cut.Snapshots, func(snapshot semreg.Snapshot) bool {
		return slices.ContainsFunc(snapshot.Services, func(service semreg.ServiceInstance) bool {
			return service.Resource != nil && *service.Resource == "resource:storage-interface"
		})
	})
	if index < 0 {
		t.Fatal("storage interface service was not committed")
	}
	snapshot := cut.Snapshots[index]
	if route.For.Subject.ID != "resource:storage-interface" || len(snapshot.Capabilities) != 1 ||
		len(snapshot.Services) != 1 || snapshot.Services[0].Resource == nil ||
		*snapshot.Services[0].Resource != route.For.Subject.ID {
		t.Fatalf("service did not own the committed interface: route %+v services %+v", route, snapshot.Services)
	}
	request := call.Dispatch.Request
	if request.Operation != ref || request.AssetID != snapshot.AssetID || request.BindingID != route.Route.BindingID ||
		request.CapabilityInstanceID != route.Route.CapabilityInstance || request.ExpectedSourceEpochID != route.Route.SourceEpochID ||
		request.ExpectedDriverGeneration != route.Route.DriverGeneration || request.ExpectedSemanticRevision != snapshot.Revisions.Semantic ||
		request.ExpectedCapabilityRevision != snapshot.Revisions.Capabilities ||
		request.ExpectedCapabilityInstanceRevision != snapshot.Capabilities[0].Revision || request.Timeout <= 0 || call.Deadline.IsZero() {
		t.Fatalf("write did not retain the same-cut interface owner: %+v", request)
	}
	args := request.Arguments
	if len(args) != 2 || args[0].ID != "storage.setpoint.active" || args[0].Value.Boolean == nil || !*args[0].Value.Boolean {
		t.Fatalf("DC setpoint arguments: %+v", args)
	}
	assertSecondHostQuantity(t, args[1], "storage.setpoint.dc_power", "unit.watt", semreg.Decimal{Coefficient: "-149"})
	dimensions := call.Dispatch.ExpectedEffect.Fact.Dimensions
	if len(dimensions) != 1 || dimensions[0].ID != "storage.dimension.interface" ||
		dimensions[0].Value.Text == nil || *dimensions[0].Value.Text != "resource:storage-interface" {
		t.Fatalf("unexpected DC setpoint effect scope: %+v", dimensions)
	}
}

package eebusruntime_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const fixtureCoolingConfig = "configurationOfRoomCoolingTemperature"

func TestManagedRoomCoolingSetpointsShareTheServerAndPreserveAddressing(t *testing.T) {
	for _, shared := range []bool{false, true} {
		name := "independent records with equal owner-local identifiers"
		if shared {
			name = "shared observed native records"
		}
		t.Run(name, func(t *testing.T) {
			testManagedMixedRoomSetpoints(t, shared)
		})
	}
}

func testManagedMixedRoomSetpoints(t *testing.T, shared bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := roomCoolingSetpointInput(shared)
	owner := roomModeOwner{requests: make(chan roomModeRequest, 4)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	for i, room := range rooms {
		if _, ok := heatingUseCaseScenarios(t, peer, room, "HVACRoom", fixtureCoolingConfig); !ok {
			t.Fatalf("room %d did not announce CRCT", i)
		}
		if _, ok := heatingUseCaseScenarios(t, peer, room, "HVACRoom", fixtureHeatingConfig); ok != (i == 0) {
			t.Fatalf("room %d heating configuration availability: %t", i, ok)
		}
	}
	address := peer.discovery(t).server(t, rooms[0], "Setpoint")
	hvac := peer.discovery(t).server(t, rooms[0], "HVAC")
	coolingID := coolingSetpointForOn(t, peer, hvac)
	if (coolingID == 2) != shared {
		t.Fatalf("cooling wire identifier %d, shared source %t", coolingID, shared)
	}
	var observed offlinepeer.SetpointListData
	peer.read(t, address, "setpointListData", &observed)
	if len(observed.SetpointData) != map[bool]int{true: 2, false: 4}[shared] {
		t.Fatalf("Setpoint server records: %+v", observed)
	}
	write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), address.Entity, address.Feature, nil)
	if response := write(ctx, uint(coolingID), 22, true); response != offlinepeer.Accepted {
		t.Fatalf("native Setpoint write: %d", response)
	}
	function := "cooling"
	if shared {
		function = "heating"
	}
	assertMixedRoomSetpointCall(t, ctx, owner.requests, function)
	input.advance(t, "withdraw")
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", fixtureHeatingConfig); ok {
		t.Fatal("withdrawn heating route remains advertised")
	}
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", fixtureCoolingConfig); !ok {
		t.Fatal("heating withdrawal removed CRCT")
	}
	if after := coolingSetpointForOn(t, peer, hvac); after != coolingID {
		t.Fatalf("cooling identifier changed on heating withdrawal: %d to %d", coolingID, after)
	}
	peer.read(t, address, "setpointListData", &observed)
	if len(observed.SetpointData) != 2 {
		t.Fatalf("withdrawn heating records remain in the shared Setpoint feature: %+v", observed)
	}
	if response := write(ctx, uint(coolingID), 22, true); response != offlinepeer.Accepted {
		t.Fatalf("cooling write after unrelated withdrawal: %d", response)
	}
	assertMixedRoomSetpointCall(t, ctx, owner.requests, "cooling")
	if !shared {
		if response := write(ctx, 2, 22, true); response == offlinepeer.Accepted {
			t.Fatal("withdrawn heating identifier still accepts writes")
		}
		if len(owner.requests) != 0 {
			t.Fatal("withdrawn heating identifier reached an owner")
		}
	}
}

func coolingSetpointForOn(t *testing.T, peer *vehicleReader, address vehicleWireAddress) offlinepeer.SetpointID {
	t.Helper()
	var relations offlinepeer.HVACSetpointRelationListData
	peer.read(t, address, "hvacSystemFunctionSetpointRelationListData", &relations)
	for _, relation := range relations.HvacSystemFunctionSetpointRelationData {
		if *relation.SystemFunctionId == 2 && len(relation.SetpointId) == 1 {
			return relation.SetpointId[0]
		}
	}
	t.Fatalf("cooling on relationship missing: %+v", relations)
	return 0
}

func assertMixedRoomSetpointCall(t *testing.T, ctx context.Context, calls <-chan roomModeRequest, function string) {
	t.Helper()
	select {
	case call := <-calls:
		request := call.request
		if request.AssetID != "asset:room-a" || request.Operation.ID != semreg.DefinitionID("thermal.room.operation_set_"+function+"_setpoint") ||
			len(request.Arguments) != 2 || request.Arguments[0].ID != semreg.DefinitionID("thermal.room.key_"+function+"_setpoint") ||
			request.Arguments[0].Value.Quantity == nil || request.Arguments[0].Value.Quantity.Number.Coefficient != "2" {
			t.Fatalf("native address reached a different owner or selector: %+v", request)
		}
	case <-ctx.Done():
		t.Fatalf("%s write did not reach its owner: %v", function, ctx.Err())
	}
}

func roomCoolingSetpointInput(shared bool) *vehicleCutInput {
	input := roomHeatingSetpointInput()
	for _, name := range []semreg.Digest{"bare", "withdraw"} {
		cut, page := input.commits[name], input.pages[name]
		for i, room := range []string{"room-a", "room-b"} {
			facts := roomCoolingModeFacts(room)
			supported := facts[1].Candidates[0].Value
			supported.Symbols = append([]semreg.Symbol{{Namespace: fixtureCoolingMode + "_supported", Token: "auto", Known: true}}, supported.Symbols...)
			page.Facts = append(page.Facts, facts...)
			observations, routes, capability := roomSetpointFixture(room, i, "cooling")
			if shared {
				for index := range routes {
					routes[index].Owner.PathKey = "heating"
				}
			}
			page.Facts = append(page.Facts, observations...)
			cut.Snapshots[i].Capabilities = append(cut.Snapshots[i].Capabilities, capability)
			cut.SettingRoutes = slices.DeleteFunc(cut.SettingRoutes, func(route semdriver.SettingRoute) bool {
				return i == 1 && string(route.For.Subject.ID) == room && route.Operation.ID == "thermal.room.operation_set_heating_setpoint"
			})
			cut.SettingRoutes = append(cut.SettingRoutes, routes...)
		}
		input.commits[name], input.pages[name] = cut, page
	}
	return input
}

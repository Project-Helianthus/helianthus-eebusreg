package eebusruntime_test

import (
	"context"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const fixtureCoolingMode = "thermal.room.mode_zone_cooling"
const fixtureCoolingOperation = "thermal.room.operation_set_zone_cooling_mode"
const fixtureCoolingCapability = "thermal.room.capability_set_zone_cooling_mode"

func TestOutputBindingRoutesRoomCoolingAndHeatingIndependently(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := roomCoolingModeInput()
	owner := roomModeOwner{requests: make(chan roomModeRequest, 4)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	const heating = "configurationOfRoomHeatingSystemFunction"
	const cooling = "configurationOfRoomCoolingSystemFunction"
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	for i, room := range []string{"room-a", "room-b"} {
		address := peer.discovery(t).server(t, rooms[i], "HVAC")
		write := offlinepeer.RoomHeatingModeClient(t, service.LocalDevice(), address.Entity, address.Feature)
		if _, ok := heatingUseCaseScenarios(t, peer, rooms[i], "HVACRoom", cooling); !ok {
			t.Fatalf("missing cooling configuration on %s", room)
		}
		if result := write(ctx, 2, 6); result != offlinepeer.Accepted {
			t.Fatalf("room %s native cooling result %d", room, result)
		}
		assertRoomCoolingOwnerCall(t, owner, room)
		if result := write(ctx, 1, 2); result != offlinepeer.Accepted {
			t.Fatalf("room %s native heating result %d", room, result)
		}
		assertRoomModeOwnerCall(t, owner, room)
		if result := write(ctx, 2, 2); result == offlinepeer.Accepted {
			t.Fatalf("room %s accepted a heating mode ID for the cooling function", room)
		}
	}

	input.advance(t, "withdraw")
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", cooling); ok {
		t.Fatal("withdrawn room still announces cooling configuration")
	}
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", heating); !ok {
		t.Fatal("cooling withdrawal took away the admitted heating configuration")
	}
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[1], "HVACRoom", cooling); !ok {
		t.Fatal("cooling withdrawal took away another room's cooling configuration")
	}
	address := peer.discovery(t).server(t, rooms[0], "HVAC")
	write := offlinepeer.RoomHeatingModeClient(t, service.LocalDevice(), address.Entity, address.Feature)
	if result := write(ctx, 2, 6); result == offlinepeer.Accepted || len(owner.requests) != 0 {
		t.Fatal("withdrawn cooling or wrong-function request reached an owner")
	}
}

func assertRoomCoolingOwnerCall(t *testing.T, owner roomModeOwner, room string) {
	t.Helper()
	select {
	case call := <-owner.requests:
		request := call.request
		if request.AssetID != semreg.AssetID("asset:"+room) || request.Operation.ID != fixtureCoolingOperation ||
			request.CapabilityInstanceID != semreg.CapabilityInstanceID("capability:"+room+":cooling") ||
			len(request.Arguments) != 1 || request.Arguments[0].ID != fixtureCoolingMode ||
			request.Arguments[0].Value.Symbol == nil || request.Arguments[0].Value.Symbol.Token != "on" ||
			call.deadline.IsZero() {
			t.Fatalf("unexpected cooling owner call for %s: %+v", room, call)
		}
	default:
		t.Fatalf("no cooling owner call for %s", room)
	}
}

func roomCoolingModeInput() *vehicleCutInput {
	input := roomHeatingModeInput()
	for _, name := range []semreg.Digest{"bare", "withdraw"} {
		cut, page := input.commits[name], input.pages[name]
		cut.SettingRoutes = nil
		for i, room := range []string{"room-a", "room-b"} {
			_, heating := roomModeFixture(room)
			cut.SettingRoutes = append(cut.SettingRoutes, heating)
			cooling := heating
			cooling.For.Key.FactID = fixtureCoolingMode
			cooling.Operation.ID = fixtureCoolingOperation
			cooling.Route.CapabilityInstance += ":cooling"
			capability := cut.Snapshots[i].Capabilities[0]
			capability.InstanceID += ":cooling"
			capability.Definition.ID = fixtureCoolingCapability
			capability.Constraints = []semreg.TypedField{{ID: fixtureCoolingMode + "_supported", Value: *roomCoolingModeFacts(room)[1].Candidates[0].Value}}
			cut.Snapshots[i].Capabilities = append(cut.Snapshots[i].Capabilities, capability)
			if name != "withdraw" || room != "room-a" {
				cut.SettingRoutes = append(cut.SettingRoutes, cooling)
			}
			page.Facts = append(page.Facts, roomCoolingModeFacts(room)...)
		}
		input.commits[name], input.pages[name] = cut, page
	}
	return input
}

func roomCoolingModeFacts(room string) []graph.LensFact {
	facts := roomModeFixtureFacts(room)
	for i, element := range []semreg.DefinitionID{fixtureCoolingMode, fixtureCoolingMode + "_supported"} {
		facts[i].Definition.ID = element
		facts[i].Key.FactID = element
		value := facts[i].Candidates[0].Value
		if value.Symbol != nil {
			value.Symbol.Namespace = element
		}
		for index := range value.Symbols {
			value.Symbols[index].Namespace = element
		}
	}
	return facts
}

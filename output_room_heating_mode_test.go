package eebusruntime_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const fixtureRoomMode = "thermal.room.mode_zone"

func TestOutputBindingRoutesAddressedRoomHeatingMode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := roomHeatingModeInput()
	owner := roomModeOwner{requests: make(chan roomModeRequest, 4)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	const configuration = "configurationOfRoomHeatingSystemFunction"
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	first := peer.discovery(t).server(t, rooms[0], "HVAC")
	second := peer.discovery(t).server(t, rooms[1], "HVAC")
	writeA := offlinepeer.RoomHeatingModeClient(t, service.LocalDevice(), first.Entity, first.Feature)
	writeB := offlinepeer.RoomHeatingModeClient(t, service.LocalDevice(), second.Entity, second.Feature)
	for i, write := range []func(context.Context, uint, uint) int{writeA, writeB} {
		if scenarios, ok := heatingUseCaseScenarios(t, peer, rooms[i], "HVACRoom", configuration); !ok || !slices.Equal(scenarios, []uint{1}) {
			t.Fatalf("room %v configuration: %v (%t)", rooms[i], scenarios, ok)
		}
		if result := write(ctx, 1, 2); result != offlinepeer.Accepted {
			t.Fatalf("room %v native result %d", rooms[i], result)
		}
		assertRoomModeOwnerCall(t, owner, []string{"room-a", "room-b"}[i])
	}
	if result := writeA(ctx, 1, 4); result == offlinepeer.Accepted {
		t.Fatal("unsupported mode reached the addressed owner")
	}
	assertRoomModeRead(t, peer, first, true)
	assertRoomModeRead(t, peer, second, true)

	input.advance(t, "withdraw")
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[0], "HVACRoom", configuration); ok {
		t.Fatal("withdrawn room still announces configuration")
	}
	if _, ok := heatingUseCaseScenarios(t, peer, rooms[1], "HVACRoom", configuration); !ok {
		t.Fatal("other room lost its configuration route")
	}
	assertRoomModeRead(t, peer, first, false)
	if result := writeA(ctx, 1, 2); result == offlinepeer.Accepted || len(owner.requests) != 0 {
		t.Fatal("withdrawn, unsupported or cross-room request reached the owner")
	}
	if result := writeB(ctx, 1, 2); result != offlinepeer.Accepted {
		t.Fatalf("second room after unrelated withdrawal: %d", result)
	}
	assertRoomModeOwnerCall(t, owner, "room-b")
}

type roomModeRequest struct {
	request  semdriver.OperationRequest
	deadline time.Time
}

type roomModeOwner struct {
	semdriver.ScopedOperations
	requests chan roomModeRequest
}

func (owner roomModeOwner) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	deadline, _ := ctx.Deadline()
	owner.requests <- roomModeRequest{request: request, deadline: deadline}
	return semdriver.OperationResult{Status: "protocol_ack", Delivery: operation.DeliverySent}, nil
}

func assertRoomModeOwnerCall(t *testing.T, owner roomModeOwner, room string) {
	t.Helper()
	select {
	case call := <-owner.requests:
		request := call.request
		if request.AssetID != semreg.AssetID("asset:"+room) || request.BindingID != semreg.NativeBindingID("binding:"+room) ||
			request.CapabilityInstanceID != semreg.CapabilityInstanceID("capability:"+room) || request.Operation.ID != "thermal.room.operation_set_zone_mode" ||
			len(request.Arguments) != 1 || request.Arguments[0].ID != fixtureRoomMode || request.Arguments[0].Value.Symbol == nil ||
			request.Arguments[0].Value.Symbol.Token != "on" || request.Timeout <= 0 || call.deadline.IsZero() {
			t.Fatalf("wrong owner call for %s: %+v", room, call)
		}
	default:
		t.Fatalf("no owner call for %s", room)
	}
}

func assertRoomModeRead(t *testing.T, peer *vehicleReader, address vehicleWireAddress, writable bool) {
	t.Helper()
	var response struct {
		HvacSystemFunctionData []struct {
			CurrentOperationModeID      uint
			IsOperationModeIDChangeable bool
		}
	}
	peer.read(t, address, "hvacSystemFunctionListData", &response)
	rows := response.HvacSystemFunctionData
	if len(rows) != 1 || rows[0].CurrentOperationModeID != 3 || rows[0].IsOperationModeIDChangeable != writable {
		t.Fatalf("observed room mode or write permission changed unexpectedly: %+v", response)
	}
}

func roomHeatingModeInput() *vehicleCutInput {
	input := &vehicleCutInput{
		pages: map[semreg.Digest]graph.LensResult{}, commits: map[semreg.Digest]semdriver.SemanticCut{},
		next: make(chan semdriver.SemanticCut), resume: make(chan struct{}),
	}
	for _, name := range []semreg.Digest{"bare", "withdraw"} {
		ref := graph.CutRef{CutID: name, Completeness: graph.CutComplete}
		page := graph.LensResult{Cut: ref}
		cut := semdriver.SemanticCut{Ref: ref}
		circuit := semreg.Resource{ResourceID: "heat-circuit", Kind: "resource.thermal_circuit", State: semreg.ResourceCurrent}
		page.Resources = append(page.Resources, graph.LensResource{AssetID: "asset:circuit", Resource: circuit})
		for _, room := range []string{"room-a", "room-b"} {
			snapshot, setting := roomModeFixture(room)
			page.Resources = append(page.Resources, graph.LensResource{AssetID: snapshot.AssetID, Resource: snapshot.Resources[0]})
			page.Relations = append(page.Relations, graph.LensRelation{
				Definition: semreg.PackElement(semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}, ID: "thermal.relation.circuit_room", Version: "1.0.0"}), From: circuit.ResourceID,
				To: semreg.ResourceID(room), State: semreg.LinkQualified, Coherence: graph.CoherenceCoherent, InPlane: true,
			})
			page.Facts = append(page.Facts, roomModeFixtureFacts(room)...)
			cut.Snapshots = append(cut.Snapshots, snapshot)
			if name != "withdraw" || room != "room-a" {
				cut.SettingRoutes = append(cut.SettingRoutes, setting)
			}
		}
		input.pages[name], input.commits[name] = page, cut
	}
	return input
}

func roomModeFixtureFacts(room string) []graph.LensFact {
	const supported = fixtureRoomMode + "_supported"
	rows := []graph.LensFact{
		vehicleFact(fixtureRoomMode, "", &semreg.Value{Kind: semreg.ValueSymbol,
			Symbol: &semreg.Symbol{Namespace: fixtureRoomMode, Token: "off", Known: true}}),
		vehicleFact(supported, "", &semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
			{Namespace: supported, Token: "off", Known: true}, {Namespace: supported, Token: "on", Known: true},
		}}),
	}
	for i := range rows {
		rows[i].Subject, rows[i].AssetID = semreg.ResourceID(room), semreg.AssetID("asset:"+room)
		rows[i].Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: semreg.Value{Kind: semreg.ValueText, Text: &room}}}
	}
	return rows
}

func roomModeFixture(room string) (semreg.Snapshot, semdriver.SettingRoute) {
	resource := semreg.ResourceID(room)
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	asset, service, binding, epoch := semreg.AssetID("asset:"+room), semreg.ServiceInstanceID("service:"+room),
		semreg.NativeBindingID("binding:"+room), semreg.SourceEpochID("epoch:"+room)
	capability := semreg.CapabilityInstance{
		AssetID: asset, InstanceID: semreg.CapabilityInstanceID("capability:" + room), ServiceInstance: service,
		BindingID: binding, SourceEpochID: epoch, DriverGeneration: "4", Revision: "13",
		Definition:    semreg.DefinitionRef{Pack: pack, ID: "thermal.room.capability_set_zone_mode", Version: "1.0.0"},
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints: []semreg.TypedField{{ID: fixtureRoomMode + "_supported", Value: *roomModeFixtureFacts(room)[1].Candidates[0].Value}},
	}
	snapshot := semreg.Snapshot{
		AssetID: asset, Revisions: semreg.RevisionVector{Semantic: "10", Capabilities: "11"},
		Resources: []semreg.Resource{{ResourceID: resource, Kind: "resource.room", State: semreg.ResourceCurrent}},
		Services: []semreg.ServiceInstance{{InstanceID: service, AssetID: asset, Resource: &resource,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable}},
		Capabilities: []semreg.CapabilityInstance{capability},
	}
	setting := semdriver.SettingRoute{
		For: semdriver.Element{Subject: semdriver.NodeRef{Bridge: "bridge:room", ID: resource}, Key: semreg.FactKey{
			PackID: pack.ID, PackVersion: pack.Version, FactID: fixtureRoomMode,
			Dimensions: []semreg.Dimension{{ID: "thermal.dimension.room", Value: semreg.Value{Kind: semreg.ValueText, Text: &room}}},
		}},
		Operation: semreg.DefinitionRef{Pack: pack, ID: "thermal.room.operation_set_zone_mode", Version: "1.0.0"},
		Route: operation.Route{CapabilityInstance: capability.InstanceID, ServiceInstance: service, BindingID: binding,
			SourceEpochID: epoch, DriverGeneration: capability.DriverGeneration},
	}
	return snapshot, setting
}

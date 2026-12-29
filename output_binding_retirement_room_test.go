package eebusruntime_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestRoomSettingsStayReadableWithoutTheirRoute(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		measured, reported, withdrawn bool
		move                          bool
	}{
		{name: "temperature gone, settings omitted"},
		{name: "temperature reported unavailable, settings omitted", reported: true},
		{name: "temperature measured, settings omitted", measured: true, reported: true},
		{name: "temperature gone, settings withdrawn", withdrawn: true},
		{name: "zone moves while the room and settings are omitted", move: true},
	} {
		t.Run(tc.name, func(t *testing.T) { stopRoomSettings(t, tc.measured, tc.reported, tc.withdrawn, tc.move) })
	}
}

func stopRoomSettings(t *testing.T, measured, reported, withdrawn, move bool) {
	t.Helper()
	input := roomRetirementInput(measured, reported, withdrawn, move)
	owner := roomModeOwner{requests: make(chan roomModeRequest, 1)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	if move && len(rooms[0]) < len(rooms[1]) {
		rooms[0], rooms[1] = rooms[1], rooms[0]
	}
	setpoint, hvac := peer.discovery(t).server(t, rooms[0], "Setpoint"), peer.discovery(t).server(t, rooms[0], "HVAC")
	measurement := peer.discovery(t).server(t, rooms[0], "Measurement")
	values := func(address vehicleWireAddress) json.RawMessage {
		t.Helper()
		raw, err := peerReadResult(t, peer, address, "setpointListData")
		if err != nil || len(raw) == 0 {
			t.Fatalf("read setpoints: %s, %v", raw, err)
		}
		return raw
	}
	mode := func() (current uint, changeable bool) {
		t.Helper()
		var data struct {
			Rows []struct {
				Mode       uint `json:"currentOperationModeId"`
				Changeable bool `json:"isOperationModeIdChangeable"`
			} `json:"hvacSystemFunctionData"`
		}
		peer.read(t, hvac, "hvacSystemFunctionListData", &data)
		if len(data.Rows) != 1 {
			t.Fatalf("room modes %+v", data)
		}
		return data.Rows[0].Mode, data.Rows[0].Changeable
	}
	type roomState struct{ measured, monitored, configured bool }
	require := func(step string, first roomState) {
		t.Helper()
		for index, want := range []roomState{first, {true, true, true}} {
			if want.measured {
				got := readMeasurement(t, peer, peer.discovery(t).server(t, rooms[index], "Measurement"), "roomAirTemperature")
				if !sameReading(got, ptrTo(21)) {
					t.Errorf("%s: room %d temperature %s", step, index, readingText(got))
				}
			} else if raw, err := peerReadResult(t, peer, measurement, "measurementListData"); err == nil {
				// The Measurement server leaves with its only use case.
				t.Errorf("%s: room %d still answers %s", step, index, raw)
			}
			for name, announced := range map[string]bool{
				"monitoringOfRoomTemperature":              want.measured,
				"monitoringOfRoomHeatingSystemFunction":    want.monitored,
				fixtureHeatingConfig:                       want.configured,
				"configurationOfRoomHeatingSystemFunction": want.configured,
			} {
				if got := heatingUseCaseAvailable(t, peer, rooms[index], "HVACRoom", name); got != announced {
					t.Errorf("%s: room %d announces %s: %v, want %v", step, index, name, got, announced)
				}
			}
			if got := setpointWriteOffered(t, peer, rooms[index]); got != want.configured {
				t.Errorf("%s: room %d offers a setpoint write: %v", step, index, got)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	requireWrite := func(step string, index int, room string) {
		t.Helper()
		address := peer.discovery(t).server(t, rooms[index], "Setpoint")
		write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), address.Entity, address.Feature, nil)
		if result := write(ctx, 2, 22, true); result != offlinepeer.Accepted {
			t.Fatalf("%s: %s write answered %d", step, room, result)
		}
		assertRoomHeatingSetpointRequest(t, <-owner.requests, room)
	}
	require("published", roomState{true, true, true})
	requireWrite("published", 0, "room-a")
	stale := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), setpoint.Entity, setpoint.Feature, nil)
	heldValues := values(setpoint)
	heldMode, changeable := mode()
	if !changeable {
		t.Fatal("published mode is not changeable")
	}

	input.advance(t, "stopped")
	require("stopped", roomState{measured: measured, monitored: !withdrawn})
	if withdrawn {
		if raw, err := peerReadResult(t, peer, setpoint, "setpointListData"); err == nil {
			t.Errorf("withdrawn setpoints still answer %s", raw)
		}
	} else {
		if got := values(setpoint); !reflect.DeepEqual(got, heldValues) {
			t.Errorf("held setpoints changed from %s to %s", heldValues, got)
		}
		if got, changeable := mode(); got != heldMode || changeable {
			t.Errorf("held mode %d, changeable %v, want %d", got, changeable, heldMode)
		}
	}
	if result := stale(ctx, 2, 22, true); result == offlinepeer.Accepted || len(owner.requests) != 0 {
		t.Errorf("write without a route answered %d and reached %d owners", result, len(owner.requests))
	}
	requireWrite("stopped", 1, "room-b")

	if move {
		before := values(setpoint)
		input.advance(t, "moved")
		movedRooms := peer.discover(t)["HVACRoom"]
		if len(movedRooms) != 2 || slices.ContainsFunc(movedRooms, func(address []uint) bool { return slices.Equal(address, rooms[0]) }) {
			t.Fatalf("rooms after zone move %v, original room %v", movedRooms, rooms[0])
		}
		for _, address := range movedRooms {
			if slices.Equal(address, rooms[1]) {
				continue
			}
			movedSetpoint := peer.discovery(t).server(t, address, "Setpoint")
			if got := values(movedSetpoint); !reflect.DeepEqual(got, before) {
				t.Errorf("moved setpoints changed from %s to %s", before, got)
			}
			if setpointWriteOffered(t, peer, address) || heatingUseCaseAvailable(t, peer, address, "HVACRoom", fixtureHeatingConfig) {
				t.Error("moved room still offers setpoint configuration")
			}
		}
		if raw, err := peerReadResult(t, peer, setpoint, "setpointListData"); err == nil {
			t.Errorf("old room address still answers %s", raw)
		}
		requireWrite("moved", 1, "room-b")
	}
	input.advance(t, "bare")
	require("available again", roomState{true, true, true})
	requireWrite("available again", 0, "room-a")
}

func roomRetirementInput(measured, reported, withdrawn, move bool) *vehicleCutInput {
	const temperature, settings = "thermal.room.measurement_air_temperature", semreg.AssetID("asset:settings-a")
	input := roomHeatingSetpointInput()
	page, cut := input.pages["bare"], input.commits["bare"]
	source := semreg.Snapshot{AssetID: settings}
	for index := range page.Facts {
		if fact := &page.Facts[index]; fact.Subject == "room-a" {
			fact.AssetID = settings
			source.Facts = append(source.Facts, semreg.FactEnvelope{AssetID: settings, Key: fact.Key, Candidates: fact.Candidates})
		}
	}
	page.Relations[0].AssetID = "asset:link-a"
	if move {
		page.Resources = append(page.Resources,
			graph.LensResource{AssetID: "asset:other-circuit", Resource: semreg.Resource{ResourceID: "other-circuit", Kind: "resource.thermal_circuit", State: semreg.ResourceCurrent}},
			graph.LensResource{AssetID: "asset:zone", Resource: semreg.Resource{ResourceID: "zone", Kind: "resource.zone", State: semreg.ResourceCurrent}})
		parent := page.Relations[0]
		parent.Definition.ID, parent.From = "thermal.relation.zone_room", "zone"
		zone := parent
		zone.Definition.ID, zone.From, zone.To, zone.AssetID = "thermal.relation.circuit_zone", "heat-circuit", "zone", "asset:zone"
		page.Relations = append([]graph.LensRelation{parent}, page.Relations[1:]...)
		page.Relations = append(page.Relations, zone)
	}
	for _, snapshot := range cut.Snapshots {
		// The setpoint fixture reports the mode "auto", so the capability declares it.
		choices := &snapshot.Capabilities[0].Constraints[0].Value
		choices.Symbols = append([]semreg.Symbol{{Namespace: fixtureRoomMode + "_supported", Token: "auto", Known: true}}, choices.Symbols...)
	}
	stopped := graph.LensResult{Resources: page.Resources, Relations: page.Relations[1:], Facts: slices.Clone(page.Facts),
		Cut: graph.CutRef{CutID: "stopped", Completeness: graph.CutPartial, NotIncluded: []graph.NotIncludedAsset{
			{AssetID: "asset:link-a", Reason: graph.NotIncludedSourceUnavailable},
		}}}
	stoppedCut := semdriver.SemanticCut{Snapshots: slices.Clone(cut.Snapshots)}
	if withdrawn {
		stoppedCut.Snapshots = append(stoppedCut.Snapshots, semreg.Snapshot{AssetID: settings})
	} else {
		stopped.Cut.NotIncluded = append(stopped.Cut.NotIncluded, graph.NotIncludedAsset{AssetID: settings, Reason: graph.NotIncludedSourceUnavailable})
	}
	stoppedCut.Ref = stopped.Cut
	stopped.Facts = slices.DeleteFunc(stopped.Facts, func(fact graph.LensFact) bool { return fact.Subject == "room-a" })
	for _, route := range cut.SettingRoutes {
		if route.For.Subject.ID != "room-a" {
			stoppedCut.SettingRoutes = append(stoppedCut.SettingRoutes, route)
		}
	}
	for index, room := range []string{"room-a", "room-b"} {
		fact := retirementFact(temperature, "thermal.dimension.room", room, roomSetpointQuantity("29415", -2, "unit.kelvin"))
		fact.AssetID = semreg.AssetID("asset:" + room)
		envelope := semreg.FactEnvelope{AssetID: fact.AssetID, Key: fact.Key, Candidates: fact.Candidates}
		page.Facts = append(page.Facts, fact)
		cut.Snapshots[index].Facts = append(cut.Snapshots[index].Facts, envelope)
		if room == "room-b" || measured {
			stoppedCut.Snapshots[index].Facts = append(stoppedCut.Snapshots[index].Facts, envelope)
		} else {
			fact.Candidates = nil
		}
		if room == "room-b" || reported {
			stopped.Facts = append(stopped.Facts, fact)
		}
	}
	cut.Snapshots = append(cut.Snapshots, source)
	input.pages["bare"], input.commits["bare"] = page, cut
	input.pages["stopped"], input.commits["stopped"] = stopped, stoppedCut
	if move {
		moved, movedCut := stopped, stoppedCut
		moved.Cut.CutID = "moved"
		moved.Cut.NotIncluded = append(slices.Clone(stopped.Cut.NotIncluded),
			graph.NotIncludedAsset{AssetID: "asset:room-a", Reason: graph.NotIncludedSourceUnavailable})
		moved.Resources = slices.DeleteFunc(slices.Clone(stopped.Resources), func(resource graph.LensResource) bool { return resource.AssetID == "asset:room-a" })
		moved.Relations = slices.Clone(stopped.Relations)
		moved.Relations[len(moved.Relations)-1].From = "other-circuit"
		movedCut.Ref = moved.Cut
		movedCut.Snapshots = slices.DeleteFunc(slices.Clone(stoppedCut.Snapshots), func(snapshot semreg.Snapshot) bool { return snapshot.AssetID == "asset:room-a" })
		input.pages["moved"], input.commits["moved"] = moved, movedCut
	}
	return input
}

// setpointWriteOffered reports whether discovery offers the setpoint write of an entity.
func setpointWriteOffered(t *testing.T, peer *vehicleReader, entity []uint) bool {
	t.Helper()
	var discovery struct {
		Features []struct {
			Description struct {
				Type    string             `json:"featureType"`
				Address vehicleWireAddress `json:"featureAddress"`
				Offered []struct {
					Function   string `json:"function"`
					Operations struct {
						Write json.RawMessage `json:"write"`
					} `json:"possibleOperations"`
				} `json:"supportedFunction"`
			} `json:"description"`
		} `json:"featureInformation"`
	}
	peer.read(t, vehicleNodeManagement(), "nodeManagementDetailedDiscoveryData", &discovery)
	for _, feature := range discovery.Features {
		if feature.Description.Type != "Setpoint" || !slices.Equal(feature.Description.Address.Entity, entity) {
			continue
		}
		for _, offered := range feature.Description.Offered {
			if offered.Function == "setpointListData" {
				return len(offered.Operations.Write) != 0
			}
		}
	}
	return false
}

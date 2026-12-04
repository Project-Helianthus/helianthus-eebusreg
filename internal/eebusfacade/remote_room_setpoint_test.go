package eebusfacade

import (
	"encoding/json"
	"slices"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
	"strings"
	"testing"
)

func TestManagedRoomSetpointHasNoEvidenceBeforeObservation(t *testing.T) {
	rig := newUseCaseRig(t, "room", strings.Repeat("a", 40), 3, nil)
	if got := rig.useCases.qualifiedReadings(rig.observation(true)).RoomSetpoints; len(got) != 0 {
		t.Fatalf("unexpected setpoint evidence: %+v", got)
	}
}

func TestManagedRoomSetpointAddressedReplyAndNotify(t *testing.T) {
	notices := make(chan RemoteSourceNotice, 32)
	var observation runtimeGraphObservation
	rig := newUseCaseRig(t, "scalar", strings.Repeat("b", 40), 3, nil, func(useCases *remoteUseCases, _ string) {
		notices <- useCases.qualifiedReadings(observation)
	})
	observation = rig.observation(true)
	room := spine.NewEntityRemote(rig.peer, model.EntityTypeTypeHvacRoom, []model.AddressEntityType{7, 3})
	rig.peer.AddEntity(room)
	server := spine.NewFeatureRemote(9, room, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	room.AddFeature(server)
	hvac := spine.NewFeatureRemote(10, room, model.FeatureTypeTypeHvac, model.RoleTypeServer)
	room.AddFeature(hvac)
	modelAccess := func(feature spineapi.FeatureRemoteInterface, writable bool) []model.FunctionPropertyType {
		var access []model.FunctionPropertyType
		for _, function := range roomSetpointFunctions(feature) {
			operations := &model.PossibleOperationsType{Read: &model.PossibleOperationsReadType{}}
			if writable && function == model.FunctionTypeSetpointListData {
				operations.Write = &model.PossibleOperationsWriteType{Partial: util.Ptr(model.ElementTagType{})}
			}
			access = append(access, model.FunctionPropertyType{Function: util.Ptr(function), PossibleOperations: operations})
		}
		return access
	}
	server.SetOperations(modelAccess(server, true))
	hvac.SetOperations(modelAccess(hvac, false))
	lease := &rawRemoteLease{remote: rig.peer, ski: rig.ski}
	bridge := &rawFeatureRuntimeBridge{}
	bridge.remoteSubscriptions.initLocked()
	for _, feature := range []spineapi.FeatureRemoteInterface{server, hvac} {
		key := remoteSubscriptionKey(rig.ski, feature)
		entry := &remoteSubscriptionEntry{key: key, lease: lease, address: *feature.Address(), featureType: feature.Type()}
		bridge.remoteSubscriptions.active[key] = entry
		client := rig.local.EntityForType(model.EntityTypeTypeCEM).GetOrAddFeature(feature.Type(), model.RoleTypeClient)
		before := len(rig.sender.snapshot())
		bridge.readRoomSetpoint(entry, client)
		bridge.readRoomSetpoint(entry, client)
		calls := rig.sender.snapshot()[before:]
		want := 3
		if feature.Type() == model.FeatureTypeTypeHvac {
			want = 1
		}
		if len(calls) != want {
			t.Fatalf("initial reads for %s = %+v, want %d", feature.Type(), calls, want)
		}
		for _, call := range calls {
			if call.class != model.CmdClassifierTypeRead || call.destination != feature.Address().String() ||
				call.source != client.Address().String() {
				t.Fatalf("misaddressed initial read: %+v", call)
			}
		}
	}
	counter := model.MsgCounterType(1)
	send := func(feature spineapi.FeatureRemoteInterface, classifier model.CmdClassifierType, command model.CmdType) []QualifiedRoomSetpoint {
		t.Helper()
		client := rig.local.EntityForType(model.EntityTypeTypeCEM).GetOrAddFeature(feature.Type(), model.RoleTypeClient)
		header := model.HeaderType{
			AddressSource: feature.Address(), AddressDestination: client.Address(), MsgCounter: &counter, CmdClassifier: &classifier,
		}
		if classifier == model.CmdClassifierTypeReply {
			data, err := command.Data()
			if err != nil {
				t.Fatal(err)
			}
			reference, requestErr := client.RequestRemoteData(*data.Function, nil, nil, feature)
			if requestErr != nil {
				t.Fatalf("read: %v", requestErr)
			}
			header.MsgCounterReference = reference
		}
		encoded, err := json.Marshal(model.Datagram{Datagram: model.DatagramType{
			Header: header, Payload: model.PayloadType{Cmd: []model.CmdType{command}},
		}})
		counter++
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.peer.HandleSpineMesssage(encoded); err != nil {
			t.Fatalf("deliver %s: %v", classifier, err)
		}
		select {
		case notice := <-notices:
			if notice.SKI != rig.ski || notice.Generation != observation.SessionIndex {
				t.Fatalf("wrong notice origin: %+v", notice)
			}
			return notice.RoomSetpoints
		case <-time.After(5 * time.Second):
			t.Fatal("addressed evidence did not reach the source notice")
		}
		return nil
	}
	scalar, keyed := model.SetpointIdType(11), model.SetpointIdType(4)
	description := func(id model.SetpointIdType) model.SetpointDescriptionDataType {
		return model.SetpointDescriptionDataType{SetpointId: &id, ScopeType: util.Ptr(model.ScopeTypeTypeRoomAirTemperature),
			Unit: util.Ptr(model.UnitOfMeasurementTypedegC), SetpointType: util.Ptr(model.SetpointTypeTypeValueAbsolute)}
	}
	number := func(n model.NumberType, s model.ScaleType) *model.ScaledNumberType {
		return &model.ScaledNumberType{Number: &n, Scale: &s}
	}
	descriptions := model.CmdType{SetpointDescriptionListData: &model.SetpointDescriptionListDataType{
		SetpointDescriptionData: []model.SetpointDescriptionDataType{description(scalar), description(keyed)},
	}}
	values := model.CmdType{SetpointListData: &model.SetpointListDataType{
		SetpointData: []model.SetpointDataType{
			{SetpointId: &scalar, Value: number(215, -1), IsSetpointChangeable: util.Ptr(true)},
			{SetpointId: &keyed, Value: number(18, 0), IsSetpointChangeable: util.Ptr(true)},
		},
	}}
	relation := model.CmdType{HvacSystemFunctionSetPointRelationListData: &model.HvacSystemFunctionSetpointRelationListDataType{
		HvacSystemFunctionSetpointRelationData: []model.HvacSystemFunctionSetpointRelationDataType{{
			SystemFunctionId: util.Ptr(model.HvacSystemFunctionIdType(1)), OperationModeId: util.Ptr(model.HvacOperationModeIdType(2)),
			SetpointId: []model.SetpointIdType{keyed},
		}},
	}}
	bounds := func(id model.SetpointIdType) model.CmdType {
		return model.CmdType{SetpointConstraintsListData: &model.SetpointConstraintsListDataType{
			SetpointConstraintsData: []model.SetpointConstraintsDataType{{
				SetpointId: &id, SetpointRangeMin: number(16, 0), SetpointRangeMax: number(275, -1), SetpointStepSize: number(5, -1),
			}},
		}}
	}
	reply, notify := model.CmdClassifierTypeReply, model.CmdClassifierTypeNotify
	expect := func(got []QualifiedRoomSetpoint, writable bool, carrier model.CmdClassifierType) {
		t.Helper()
		if len(got) != 1 {
			t.Fatalf("wanted one scalar source, got %+v", got)
		}
		value := got[0]
		if value.Device != rig.address || !slices.Equal(value.Entity, []uint64{7, 3}) ||
			value.Feature != 9 || value.Selector != 11 || value.Generation != observation.SessionIndex ||
			value.Value != (NativeSetpointNumber{215, -1}) || value.Carrier != string(carrier) ||
			!value.ObservedAt.Equal(rig.clock.Now()) || (value.Limits != nil) != writable {
			t.Fatalf("wrong scalar source evidence: %+v", value)
		}
		if writable && (value.Limits.Minimum != (NativeSetpointNumber{16, 0}) ||
			value.Limits.Maximum != (NativeSetpointNumber{275, -1}) || value.Limits.Step == nil ||
			*value.Limits.Step != (NativeSetpointNumber{5, -1})) {
			t.Fatalf("wrong source limits: %+v", value.Limits)
		}
	}
	absent := func(got []QualifiedRoomSetpoint) {
		t.Helper()
		if len(got) != 0 {
			t.Fatalf("unexpected scalar evidence: %+v", got)
		}
	}
	absent(send(server, reply, descriptions))
	absent(send(server, notify, values))
	expect(send(hvac, reply, relation), false, notify)
	expect(send(server, reply, bounds(keyed)), false, notify)

	impostor := spine.NewDeviceRemote(rig.local, rig.ski, rig.sender)
	deviceType := model.DeviceTypeTypeHeatgenerationSystem
	impostor.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: rig.peer.Address()},
		DeviceType:    &deviceType,
	})
	impostorRoom := spine.NewEntityRemote(impostor, model.EntityTypeTypeHvacRoom, room.Address().Entity)
	impostor.AddEntity(impostorRoom)
	impostorServer := spine.NewFeatureRemote(9, impostorRoom, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	impostorRoom.AddFeature(impostorServer)
	impostorServer.SetOperations(modelAccess(impostorServer, true))
	rig.publishDirect(t, spineapi.EventPayload{
		Ski: rig.ski, EventType: spineapi.EventTypeDataChange, Device: impostor, Entity: impostorRoom,
		Feature: impostorServer, Function: model.FunctionTypeSetpointConstraintsListData,
		CmdClassifier: &reply, Data: bounds(scalar).SetpointConstraintsListData,
	})
	expect(rig.useCases.qualifiedReadings(observation).RoomSetpoints, false, notify)
	// A second room uses the same IDs and changes only its own origin.
	otherRoom := spine.NewEntityRemote(rig.peer, model.EntityTypeTypeHvacRoom, []model.AddressEntityType{7, 4})
	rig.peer.AddEntity(otherRoom)
	otherEntity := spine.NewFeatureRemote(9, otherRoom, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	otherRoom.AddFeature(otherEntity)
	otherEntity.SetOperations(modelAccess(otherEntity, true))
	expect(send(otherEntity, reply, bounds(keyed)), false, notify)
	expect(send(otherEntity, reply, bounds(scalar)), false, notify)

	expect(send(server, reply, bounds(scalar)), true, notify)
	expect(send(server, reply, values), true, reply)

	changeability := model.CmdType{
		Filter: []model.FilterType{*model.NewFilterTypePartial()},
		SetpointListData: &model.SetpointListDataType{SetpointData: []model.SetpointDataType{{
			SetpointId: &scalar, IsSetpointChangeable: util.Ptr(false),
		}}},
	}
	expect(send(server, notify, changeability), false, reply)
	expect(send(server, reply, values), true, reply)

	deletion := model.CmdType{
		Filter: []model.FilterType{{
			CmdControl:                &model.CmdControlType{Delete: &model.ElementTagType{}},
			SetpointListDataSelectors: &model.SetpointListDataSelectorsType{SetpointId: &scalar},
		}},
		SetpointListData: &model.SetpointListDataType{},
	}
	absent(send(server, notify, deletion))
	expect(send(server, reply, values), true, reply)

	// Native access is independently required even when all row evidence agrees.
	server.SetOperations(modelAccess(server, false))
	expect(send(server, notify, values), false, notify)
	server.SetOperations(modelAccess(server, true))

	observation.Paired = false
	absent(rig.useCases.qualifiedReadings(observation).RoomSetpoints)
	observation.Paired = true
	rig.sessions.set(2, true)
	observation = rig.observation(true)
	absent(send(server, notify, values))
	absent(send(server, reply, descriptions))
	expect(send(hvac, reply, relation), false, notify)
	expect(send(server, reply, bounds(scalar)), true, notify)

	// A second Setpoint server on the same room makes ownership ambiguous.
	otherFeature := spine.NewFeatureRemote(12, room, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	room.AddFeature(otherFeature)
	otherFeature.SetOperations(modelAccess(otherFeature, true))
	absent(send(otherFeature, reply, bounds(scalar)))
}

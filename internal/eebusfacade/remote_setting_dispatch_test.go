package eebusfacade

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

func TestZoneSettingWritesToItsNativeRoom(t *testing.T) {
	useCases, sink := heatingDispatchPeer(t)
	const ski = "heating-peer"
	remote := useCases.remotes[ski]
	readings := useCases.qualifiedHeating(ski, remote, 1)
	assertHeatingReadings(t, readings, []uint64{1, 2}, model.EntityTypeTypeHeatingZone,
		[]string{"air_temperature=205e-1", "name=Zone 1", "operation_mode_changeable=true", "temperature_setpoint=200e-1", "zone_mode=on"})
	settings := useCases.qualifiedSettings(ski, remote, 1)
	for _, operation := range []string{settingZoneTemperature, settingZoneMode} {
		var selected *QualifiedSetting
		for i := range settings {
			if settings[i].Operation == operation && slices.Equal(settings[i].Entity, []uint64{1, 2}) {
				selected = &settings[i]
			}
		}
		if selected == nil {
			t.Fatalf("no %s route for zone [1 2]", operation)
		}
		value := "225e-1"
		if operation == settingZoneMode {
			value = "off"
		}
		executeHeatingDispatch(t, sink, *selected, value, []model.AddressEntityType{1, 2, 9})
	}
}

func TestNestedSiblingHeatingKeepsReadingsAndRoutes(t *testing.T) {
	zone, room := []model.AddressEntityType{1, 1}, []model.AddressEntityType{1, 2}
	useCases, sink := heatingDispatchPeer(t, heatingDispatchPair{zone, room})
	const ski = "heating-peer"
	remote := useCases.remotes[ski]
	var zoneFields, roomFields []string
	for _, reading := range useCases.qualifiedHeating(ski, remote, 1) {
		switch {
		case slices.Equal(reading.Entity, []uint64{1, 1}):
			zoneFields = append(zoneFields, reading.Field+"="+reading.Text)
		case slices.Equal(reading.Entity, []uint64{1, 2}):
			roomFields = append(roomFields, reading.Field+"="+reading.Text)
		}
	}
	slices.Sort(zoneFields)
	slices.Sort(roomFields)
	wantZone := []string{"air_temperature=205e-1", "name=Zone 1", "operation_mode_changeable=true", "temperature_setpoint=200e-1", "zone_mode=on"}
	wantRoom := []string{"operation_mode_changeable=true", "room_air_temperature=205e-1", "room_mode=on"}
	if !slices.Equal(zoneFields, wantZone) || !slices.Equal(roomFields, wantRoom) {
		t.Fatalf("zone readings = %v, want %v; room readings = %v, want %v", zoneFields, wantZone, roomFields, wantRoom)
	}
	wantRoutes := map[string][]uint64{
		settingZoneTemperature: {1, 1}, settingZoneMode: {1, 1}, settingRoomMode: {1, 2},
	}
	for _, setting := range useCases.qualifiedSettings(ski, remote, 1) {
		if !slices.Equal(setting.Entity, wantRoutes[setting.Operation]) {
			t.Fatalf("unexpected %s route at %v", setting.Operation, setting.Entity)
		}
		delete(wantRoutes, setting.Operation)
		value := "off"
		if setting.Operation == settingZoneTemperature {
			value = "225e-1"
		}
		executeHeatingDispatch(t, sink, setting, value, room)
	}
	if len(wantRoutes) != 0 {
		t.Fatalf("missing routes: %v", wantRoutes)
	}
}

func TestHeatingReadingsKeepPositionalFallbackWithoutZoneWrites(t *testing.T) {
	for name, pairs := range map[string][]heatingDispatchPair{
		"nested zone": {{[]model.AddressEntityType{1, 1}, []model.AddressEntityType{2}}},
		"nested room": {{[]model.AddressEntityType{2}, []model.AddressEntityType{1, 1}}},
		"ambiguous siblings": {
			{[]model.AddressEntityType{1, 1}, []model.AddressEntityType{1, 3}},
			{[]model.AddressEntityType{1, 2}, []model.AddressEntityType{1, 4}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			useCases, _ := heatingDispatchPeer(t, pairs...)
			const ski = "heating-peer"
			remote := useCases.remotes[ski]
			readings := useCases.qualifiedHeating(ski, remote, 1)
			if len(readings) != 8*len(pairs) {
				t.Fatalf("heating readings = %v, want eight per zone and room pair", readings)
			}
			settings := useCases.qualifiedSettings(ski, remote, 1)
			if len(settings) != len(pairs) {
				t.Fatalf("expected one mode route for each room, got %+v", settings)
			}
			for i, pair := range pairs {
				zone, _ := remoteEntityKey(pair.zone)
				room, _ := remoteEntityKey(pair.room)
				temperature := strconv.Itoa(205+i) + "e-1"
				wantZone := []string{"air_temperature=" + temperature, "name=Zone " + strconv.Itoa(i+1), "operation_mode_changeable=true", "temperature_setpoint=200e-1", "zone_mode=on"}
				wantRoom := []string{"operation_mode_changeable=true", "room_air_temperature=" + temperature, "room_mode=on"}
				assertHeatingReadings(t, readings, zone, model.EntityTypeTypeHeatingZone, wantZone)
				assertHeatingReadings(t, readings, room, model.EntityTypeTypeHvacRoom, wantRoom)
				if settings[i].Operation != settingRoomMode || !slices.Equal(settings[i].Entity, room) {
					t.Fatalf("expected one mode route for room %v, got %+v", room, settings[i])
				}
			}
		})
	}
}

func assertHeatingReadings(t *testing.T, readings []heatingValue, address []uint64, kind model.EntityTypeType, want []string) {
	t.Helper()
	var got []string
	for _, reading := range readings {
		if slices.Equal(reading.Entity, address) {
			if reading.EntityType != string(kind) {
				t.Fatalf("entity %v type = %s, want %s", address, reading.EntityType, kind)
			}
			got = append(got, reading.Field+"="+reading.Text)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("entity %v readings = %v, want %v", address, got, want)
	}
}

func TestHeatingSettingRechecksLiveMaximum(t *testing.T) {
	useCases, sink := heatingDispatchPeer(t, heatingDispatchPair{[]model.AddressEntityType{1, 2}, []model.AddressEntityType{1, 2, 9}})
	const ski = "heating-peer"
	remote := useCases.remotes[ski]
	var admitted *QualifiedSetting
	for _, setting := range useCases.qualifiedSettings(ski, remote, 1) {
		if setting.Operation == settingZoneTemperature && slices.Equal(setting.Entity, []uint64{1, 2}) {
			admitted = &setting
		}
	}
	if admitted == nil || admitted.Maximum != "275e-1" {
		t.Fatalf("expected the original 27.5 °C route, got %+v", admitted)
	}
	room := useCases.local.RemoteDeviceForSki(ski).Entity([]model.AddressEntityType{1, 2, 9})
	feature := room.FeatureOfTypeAndRole(model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	bounds := roomSetpointTestBounds(1).SetpointConstraintsListData
	bounds.SetpointConstraintsData[0].SetpointRangeMax = heatingScaledNumber(220)
	useCases.HandleEvent(addressedSettingEvent(ski, room, feature, model.FunctionTypeSetpointConstraintsListData, bounds))
	executeHeatingDispatch(t, sink, *admitted, "250e-1", nil)
}

func executeHeatingDispatch(t *testing.T, sink *powerLimitSink, setting QualifiedSetting, value string, want []model.AddressEntityType) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	sent, _ := setting.Execute(ctx, value)
	var destinations [][]model.AddressEntityType
	for _, message := range drainSettingFrames(sink) {
		var frame model.Datagram
		if err := json.Unmarshal(message, &frame); err != nil {
			t.Fatal(err)
		}
		if remoteDeref(frame.Datagram.Header.CmdClassifier) == model.CmdClassifierTypeWrite {
			destinations = append(destinations, frame.Datagram.Header.AddressDestination.Entity)
		}
	}
	if want == nil {
		if sent || len(destinations) != 0 {
			t.Fatalf("out-of-range %s sent = %v, destinations = %v", value, sent, destinations)
		}
	} else if !sent || len(destinations) != 1 || !slices.Equal(destinations[0], want) {
		t.Fatalf("%s sent = %v, destinations = %v, want [%v]", setting.Operation, sent, destinations, want)
	}
}

func drainSettingFrames(sink *powerLimitSink) [][]byte {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	frames := sink.messages
	sink.messages = nil
	return frames
}

func addressedSettingEvent(ski string, entity spineapi.EntityRemoteInterface, feature spineapi.FeatureRemoteInterface, fn model.FunctionType, data any) spineapi.EventPayload {
	event := addressedUseCaseEvent(ski, entity.Device(), entity, fn, data, model.CmdClassifierTypeReply)
	event.Feature = feature
	return event
}

type heatingDispatchPair struct {
	zone, room []model.AddressEntityType
}

func heatingDispatchPeer(t *testing.T, pairs ...heatingDispatchPair) (*remoteUseCases, *powerLimitSink) {
	t.Helper()
	const ski = "heating-peer"
	local := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", model.DeviceTypeTypeEnergyManagementSystem, "")
	peer := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-heating", model.DeviceTypeTypeElectricitySupplySystem, "")
	cem := spine.NewEntityLocal(local, model.EntityTypeTypeCEM, []model.AddressEntityType{1}, 0)
	local.AddEntity(cem)
	peer.AddEntity(spine.NewEntityLocal(peer, model.EntityTypeTypeHeatingCircuit, []model.AddressEntityType{1}, 0))
	if len(pairs) == 0 {
		pairs = []heatingDispatchPair{
			{[]model.AddressEntityType{1, 2}, []model.AddressEntityType{1, 2, 9}},
			{[]model.AddressEntityType{1, 2, 1}, []model.AddressEntityType{1, 2, 1, 1}},
		}
	}
	for i, pair := range pairs {
		zone := spine.NewEntityLocal(peer, model.EntityTypeTypeHeatingZone, pair.zone, 0)
		classification := zone.GetOrAddFeature(model.FeatureTypeTypeDeviceClassification, model.RoleTypeServer)
		classification.AddFunctionType(model.FunctionTypeDeviceClassificationUserData, true, false)
		classification.SetData(model.FunctionTypeDeviceClassificationUserData, &model.DeviceClassificationUserDataType{
			UserLabel: util.Ptr(model.LabelType("synthetic label")),
		})
		peer.AddEntity(zone)
		room := spine.NewEntityLocal(peer, model.EntityTypeTypeHvacRoom, pair.room, 0)
		measurement := room.GetOrAddFeature(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
		for function, data := range heatingTestMeasurement(model.CommodityTypeTypeAir, model.ScopeTypeTypeRoomAirTemperature, 205+int64(i)) {
			measurement.AddFunctionType(function, true, false)
			measurement.SetData(function, data)
		}
		setpoint := room.GetOrAddFeature(model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
		hvac := room.GetOrAddFeature(model.FeatureTypeTypeHvac, model.RoleTypeServer)
		id := model.SetpointIdType(1)
		for function, data := range map[model.FunctionType]any{
			model.FunctionTypeSetpointDescriptionListData: &model.SetpointDescriptionListDataType{
				SetpointDescriptionData: []model.SetpointDescriptionDataType{{SetpointId: &id,
					ScopeType: util.Ptr(model.ScopeTypeTypeRoomAirTemperature), Unit: util.Ptr(model.UnitOfMeasurementTypedegC),
					SetpointType: util.Ptr(model.SetpointTypeTypeValueAbsolute)}},
			},
			model.FunctionTypeSetpointListData: &model.SetpointListDataType{
				SetpointData: []model.SetpointDataType{{SetpointId: &id, Value: heatingScaledNumber(200), IsSetpointChangeable: util.Ptr(true)}},
			},
			model.FunctionTypeSetpointConstraintsListData: roomSetpointTestBounds(id).SetpointConstraintsListData,
		} {
			setpoint.AddFunctionType(function, true, function == model.FunctionTypeSetpointListData)
			setpoint.SetData(function, data)
		}
		for function, data := range heatingTestSystemFunction(model.HvacSystemFunctionTypeTypeHeating, 1, false) {
			if state, ok := data.(*model.HvacSystemFunctionListDataType); ok {
				state.HvacSystemFunctionData[0].IsOperationModeIdChangeable = util.Ptr(true)
			}
			hvac.AddFunctionType(function, true, function == model.FunctionTypeHvacSystemFunctionListData)
			hvac.SetData(function, data)
		}
		peer.AddEntity(room)
	}
	toPeer, toLocal := &powerLimitSink{}, &powerLimitSink{}
	localReceiver := local.SetupRemoteDevice(ski, toPeer)
	peerReceiver := peer.SetupRemoteDevice("synthetic-cem", toLocal)
	t.Cleanup(func() { local.RemoveRemoteDevice(ski); peer.RemoveRemoteDevice("synthetic-cem") })
	pump := func() {
		for {
			outbound, inbound := drainSettingFrames(toPeer), drainSettingFrames(toLocal)
			if len(outbound)+len(inbound) == 0 {
				return
			}
			for _, message := range outbound {
				peerReceiver.HandleShipPayloadMessage(message)
			}
			for _, message := range inbound {
				localReceiver.HandleShipPayloadMessage(message)
			}
		}
	}
	pump()
	device := local.RemoteDeviceForSki(ski)
	sessions := &useCaseSessions{index: 1, up: true}
	useCases := &remoteUseCases{local: local, cem: cem, now: time.Now, session: sessions.get, remotes: make(map[string]*remoteRetainedRemote)}
	for _, entity := range device.Entities() {
		if entity.EntityType() != model.EntityTypeTypeHvacRoom && entity.EntityType() != model.EntityTypeTypeHeatingZone {
			continue
		}
		for _, feature := range entity.Features() {
			for function := range feature.Operations() {
				data := peer.Entity(entity.Address().Entity).FeatureOfTypeAndRole(feature.Type(), model.RoleTypeServer).DataCopy(function)
				useCases.HandleEvent(addressedSettingEvent(ski, entity, feature, function, data))
			}
		}
	}
	useCases.requestInboundCommands(ski, 1)
	deadline := time.Now().Add(time.Second)
	for {
		pump()
		useCases.mu.Lock()
		servers := useCases.settingServers(ski, useCases.remotes[ski])
		ready := len(servers) == 2*len(pairs)
		for _, server := range servers {
			_, bound := useCases.boundClient(ski, 1, server)
			ready = ready && bound
		}
		useCases.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("synthetic heating peer did not bind all room features")
		}
		time.Sleep(time.Millisecond)
	}
	return useCases, toPeer
}

func chargingPermittedCurrent(maximum int) *model.ElectricalConnectionPermittedValueSetListDataType {
	return &model.ElectricalConnectionPermittedValueSetListDataType{
		ElectricalConnectionPermittedValueSetData: []model.ElectricalConnectionPermittedValueSetDataType{{
			ParameterId: util.Ptr(model.ElectricalConnectionParameterIdType(0)),
			PermittedValueSet: []model.ScaledNumberSetType{{Range: []model.ScaledNumberRangeType{{
				Min: model.NewScaledNumberType(6), Max: model.NewScaledNumberType(float64(maximum)),
			}}}},
		}},
	}
}

func TestPhaseCurrentDispatchRechecksLiveMaximum(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
	defer cancel()
	readback := chargingSeriesReadback{phaseMaximum: 16}
	remote, commands, entity, pump, _ := chargingCommandPeer(t, ctx, time.Now, &readback, false)
	var admitted *QualifiedInboundCommand
	for _, command := range commands {
		if command.Operation == inboundAllocation && command.Phase == "a" {
			admitted = &command
		}
	}
	if admitted == nil || admitted.Maximum == nil || admitted.Maximum.Number.Coefficient != "16" {
		t.Fatalf("expected a 16 A maximum, got %+v", admitted)
	}
	circuit := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	readback.useCases.HandleEvent(addressedSettingEvent(remote.SKI, entity, circuit, inboundPermitted, chargingPermittedCurrent(12)))
	field := semreg.DefinitionID("evse.limit.allocated_current_phase")
	args := []semreg.TypedField{
		{ID: field, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Unit: "unit.ampere", Number: semreg.Decimal{Coefficient: "15"},
		}}},
		{ID: field + "_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: util.Ptr(true)}},
	}
	dispatch, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	sent, _ := admitted.Execute(dispatch, args)
	if writes := pump(); sent || len(writes) != 0 {
		t.Fatalf("15 A under the new 12 A maximum: sent = %v, native writes = %d", sent, len(writes))
	}
}

func TestRoomModeRelationChangeAdvancesPublicChoices(t *testing.T) {
	const ski = "heating-peer"
	useCases, _ := heatingDispatchPeer(t)
	remote := useCases.remotes[ski]
	address := []model.AddressEntityType{1, 2, 9}
	entity := useCases.local.RemoteDeviceForSki(ski).Entity(address)
	feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeHvac, model.RoleTypeServer)
	function := model.FunctionTypeHvacOperationModeDescriptionListData
	descriptions := heatingTestSystemFunction(model.HvacSystemFunctionTypeTypeHeating, 1, false)[function].(*model.HvacOperationModeDescriptionListDataType)
	descriptions.HvacOperationModeDescriptionData[0].OperationModeType = util.Ptr(model.HvacOperationModeTypeTypeAuto)
	useCases.HandleEvent(addressedSettingEvent(ski, entity, feature, function, descriptions))

	ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
	defer cancel()
	nativeAddress, _ := remoteEntityKey(address)
	instance := &gridFeedInInstance{
		settings: useCases.qualifiedSettings(ski, remote, 1),
		initial: inbound.Remote{Device: remote.deviceAddress, SKI: ski, Generation: 1, Ready: true, Entities: []inbound.Entity{{
			Type: "HVACRoom", Address: nativeAddress, Readings: []inbound.Reading{{
				Field: "room_mode", Text: "auto", Feature: "hvac/1", Carrier: "reply", ObservedUnix: time.Now().UnixNano(),
			}},
		}}},
	}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.heating", BridgeID: "bridge.heating", StateDir: t.TempDir(), Clock: chargingSessionClock{time.Now()},
		Instances: []host.InstanceConfig{{Kind: gridFeedInDriverKind, Instance: "instance.heating", Enabled: true}},
	}, gridFeedInFactory{instance})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	choices := func(want ...string) semreg.FactCandidate {
		t.Helper()
		cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, snapshot := range cut.Snapshots {
			for _, fact := range snapshot.Facts {
				if fact.Key.FactID != "thermal.room.mode_zone_supported" || len(fact.Candidates) != 1 {
					continue
				}
				candidate := fact.Candidates[0]
				var tokens []string
				if candidate.Value != nil {
					for _, symbol := range candidate.Value.Symbols {
						tokens = append(tokens, symbol.Token)
					}
				}
				if !slices.Equal(tokens, want) {
					t.Fatalf("public choices = %v, want %v", tokens, want)
				}
				return candidate
			}
		}
		t.Fatal("no public room mode choices")
		return semreg.FactCandidate{}
	}
	before := choices("auto", "off")
	relation := &model.HvacSystemFunctionOperationModeRelationListDataType{
		HvacSystemFunctionOperationModeRelationData: []model.HvacSystemFunctionOperationModeRelationDataType{{
			SystemFunctionId: util.Ptr(model.HvacSystemFunctionIdType(3)), OperationModeId: []model.HvacOperationModeIdType{1},
		}},
	}
	useCases.HandleEvent(addressedSettingEvent(ski, entity, feature, model.FunctionTypeHvacSystemFunctionOperationModeRelationListData, relation))
	settings := useCases.qualifiedSettings(ski, remote, 1)
	if _, err := instance.publisher.Apply(WithInboundCommands(ctx, ski, 1, nil, settings...), instance.session, []inbound.Remote{instance.initial}); err != nil {
		t.Fatal(err)
	}
	after := choices("auto")
	revision := func(value semreg.Uint64) uint64 {
		n, err := strconv.ParseUint(string(value), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if after.CandidateID != before.CandidateID || revision(after.Revision) <= revision(before.Revision) {
		t.Fatalf("choices revision %s -> %s with candidate %s -> %s", before.Revision, after.Revision, before.CandidateID, after.CandidateID)
	}
}

func TestPhaseCurrentDispatchKeepsPermittedGaps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
	defer cancel()
	readback := chargingSeriesReadback{phaseMaximum: 16}
	remote, commands, entity, pump, _ := chargingCommandPeer(t, ctx, time.Now, &readback, false)
	var admitted *QualifiedInboundCommand
	for _, command := range commands {
		if command.Operation == inboundAllocation && command.Phase == "a" {
			admitted = &command
		}
	}
	if admitted == nil {
		t.Fatal("no phase a allocation route")
	}
	permitted := chargingPermittedCurrent(16)
	set := &permitted.ElectricalConnectionPermittedValueSetData[0].PermittedValueSet[0]
	set.Value = []model.ScaledNumberType{*model.NewScaledNumberType(12)}
	set.Range = []model.ScaledNumberRangeType{
		{Min: model.NewScaledNumberType(6), Max: model.NewScaledNumberType(10)},
		{Min: model.NewScaledNumberType(13), Max: model.NewScaledNumberType(16)},
	}
	circuit := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	readback.useCases.HandleEvent(addressedSettingEvent(remote.SKI, entity, circuit, inboundPermitted, permitted))
	field := semreg.DefinitionID("evse.limit.allocated_current_phase")
	for _, step := range []struct {
		amperes string
		sent    bool
	}{{"11", false}, {"12", true}, {"14", true}} {
		args := []semreg.TypedField{
			{ID: field, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
				Unit: "unit.ampere", Number: semreg.Decimal{Coefficient: step.amperes},
			}}},
			{ID: field + "_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: util.Ptr(true)}},
		}
		dispatch, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		sent, _ := admitted.Execute(dispatch, args)
		stop()
		if writes := pump(); sent != step.sent || (len(writes) != 0) != step.sent {
			t.Fatalf("%s A: sent = %v, native writes = %d, want sent %v", step.amperes, sent, len(writes), step.sent)
		}
	}
}

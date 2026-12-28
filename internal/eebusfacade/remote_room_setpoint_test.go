package eebusfacade

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

func TestManagedRoomSetpointEvidenceGodoc(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "remote_room_setpoint.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range file.Decls {
		decl, ok := spec.(*ast.GenDecl)
		if !ok || decl.Tok != token.TYPE {
			continue
		}
		for _, spec := range decl.Specs {
			typ := spec.(*ast.TypeSpec)
			switch typ.Name.Name {
			case "NativeSetpointNumber", "QualifiedRoomSetpoint", "RoomSetpointLimits":
				if !strings.HasPrefix(decl.Doc.Text(), typ.Name.Name+" ") &&
					!strings.HasPrefix(typ.Doc.Text(), typ.Name.Name+" ") {
					t.Errorf("%s is missing godoc", typ.Name.Name)
				}
			}
		}
	}
}

type roomSetpointReadClient struct {
	spineapi.FeatureLocalInterface
	calls []model.FunctionType
	fail  model.FunctionType
}

func (client *roomSetpointReadClient) RequestRemoteData(function model.FunctionType, selector, elements any, destination spineapi.FeatureRemoteInterface) (*model.MsgCounterType, *model.ErrorType) {
	client.calls = append(client.calls, function)
	if function == client.fail {
		return nil, model.NewErrorTypeFromString("synthetic read failure")
	}
	return client.FeatureLocalInterface.RequestRemoteData(function, selector, elements, destination)
}

func TestManagedRoomSetpointReadsFollowFunctionAccess(t *testing.T) {
	rig := newUseCaseRig(t, "room", strings.Repeat("a", 40), 3, nil)
	room := spine.NewEntityRemote(rig.peer, model.EntityTypeTypeHvacRoom, []model.AddressEntityType{7, 3})
	rig.peer.AddEntity(room)
	server := spine.NewFeatureRemote(9, room, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	room.AddFeature(server)
	key := remoteSubscriptionKey(rig.ski, server)
	entry := &remoteSubscriptionEntry{key: key, lease: &rawRemoteLease{remote: rig.peer, ski: rig.ski}, address: *server.Address()}
	bridge := &rawFeatureRuntimeBridge{}
	bridge.remoteSubscriptions.initLocked()
	bridge.remoteSubscriptions.active[key] = entry
	client := &roomSetpointReadClient{
		FeatureLocalInterface: rig.local.EntityForType(model.EntityTypeTypeCEM).GetOrAddFeature(server.Type(), model.RoleTypeClient),
	}
	values := model.FunctionTypeSetpointListData
	descriptions := model.FunctionTypeSetpointDescriptionListData
	constraints := model.FunctionTypeSetpointConstraintsListData
	allow := func(functions ...model.FunctionType) {
		access := make([]model.FunctionPropertyType, 0, len(functions))
		for _, function := range functions {
			access = append(access, model.FunctionPropertyType{
				Function:           util.Ptr(function),
				PossibleOperations: &model.PossibleOperationsType{Read: &model.PossibleOperationsReadType{}},
			})
		}
		server.SetOperations(access)
	}
	refresh := func(want ...model.FunctionType) {
		t.Helper()
		client.calls = nil
		bridge.readRoomSetpoint(entry, client)
		if !slices.Equal(client.calls, want) {
			t.Errorf("initial read requests = %v, want %v", client.calls, want)
		}
	}
	allow(values)
	refresh(values)
	allow(values, descriptions, constraints)
	client.fail = constraints
	refresh(descriptions, constraints)
	client.fail = ""
	refresh(constraints)
	refresh()
	allow(values, constraints)
	refresh()
	allow(values, constraints, descriptions)
	refresh(descriptions)
}

// Run with -race: a refresh replaces the remote of the lease while the
// subscription actions of an earlier one request its setpoint data.
func TestManagedRoomSetpointReadRunsBesideRemoteRefresh(t *testing.T) {
	fixture := newRemoteSubscriptionFixture(t, strings.Repeat("a", 40), remoteSubscriptionMeasurementSpec())
	fixture.admit(t, 4)
	var refreshes sync.WaitGroup
	for range 4 {
		refreshes.Add(1)
		go func() {
			defer refreshes.Done()
			for range 50 {
				if err := fixture.bridge.refreshRemote(fixture.remoteSKI, fixture.shipID, 4, fixture.remote); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	refreshes.Wait()
}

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
	server.SetOperations(roomSetpointTestAccess(server, true))
	hvac.SetOperations(roomSetpointTestAccess(hvac, false))
	assertRoomSetpointInitialReads(t, rig, server, hvac)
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
	descriptions := model.CmdType{SetpointDescriptionListData: &model.SetpointDescriptionListDataType{
		SetpointDescriptionData: []model.SetpointDescriptionDataType{description(scalar), description(keyed)},
	}}
	values := model.CmdType{SetpointListData: &model.SetpointListDataType{
		SetpointData: []model.SetpointDataType{
			{SetpointId: &scalar, Value: roomSetpointTestNumber(215, -1), IsSetpointChangeable: util.Ptr(true)},
			{SetpointId: &keyed, Value: roomSetpointTestNumber(18, 0), IsSetpointChangeable: util.Ptr(true)},
		},
	}}
	relation := model.CmdType{HvacSystemFunctionSetPointRelationListData: &model.HvacSystemFunctionSetpointRelationListDataType{
		HvacSystemFunctionSetpointRelationData: []model.HvacSystemFunctionSetpointRelationDataType{{
			SystemFunctionId: util.Ptr(model.HvacSystemFunctionIdType(1)), OperationModeId: util.Ptr(model.HvacOperationModeIdType(2)),
			SetpointId: []model.SetpointIdType{keyed},
		}},
	}}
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
	expect(send(server, reply, roomSetpointTestBounds(keyed)), false, notify)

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
	impostorServer.SetOperations(roomSetpointTestAccess(impostorServer, true))
	rig.publishDirect(t, spineapi.EventPayload{
		Ski: rig.ski, EventType: spineapi.EventTypeDataChange, Device: impostor, Entity: impostorRoom,
		Feature: impostorServer, Function: model.FunctionTypeSetpointConstraintsListData,
		CmdClassifier: &reply, Data: roomSetpointTestBounds(scalar).SetpointConstraintsListData,
	})
	expect(rig.useCases.qualifiedReadings(observation).RoomSetpoints, false, notify)
	// A second room uses the same IDs and changes only its own origin.
	otherRoom := spine.NewEntityRemote(rig.peer, model.EntityTypeTypeHvacRoom, []model.AddressEntityType{7, 4})
	rig.peer.AddEntity(otherRoom)
	otherEntity := spine.NewFeatureRemote(9, otherRoom, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	otherRoom.AddFeature(otherEntity)
	otherEntity.SetOperations(roomSetpointTestAccess(otherEntity, true))
	expect(send(otherEntity, reply, roomSetpointTestBounds(keyed)), false, notify)
	expect(send(otherEntity, reply, roomSetpointTestBounds(scalar)), false, notify)

	expect(send(server, reply, roomSetpointTestBounds(scalar)), true, notify)
	expect(send(server, reply, values), true, reply)

	failedConstraints := func(id model.SetpointIdType) []QualifiedRoomSetpoint {
		t.Helper()
		// The pinned decoder cannot merge partial constraint rows. Deliver the
		// update at the facade event boundary to exercise its recovery path.
		rig.publishDirect(t, spineapi.EventPayload{
			Ski: rig.ski, EventType: spineapi.EventTypeDataChange, Device: rig.peer, Entity: room,
			Feature: server, Function: model.FunctionTypeSetpointConstraintsListData,
			CmdClassifier: &notify, FilterPartial: model.NewFilterTypePartial(), Data: roomSetpointTestBounds(id).SetpointConstraintsListData,
		})
		return (<-notices).RoomSetpoints
	}
	expect(failedConstraints(keyed), true, reply)
	expect(send(server, notify, values), true, notify)
	expect(failedConstraints(scalar), false, notify)
	expect(send(server, notify, values), false, notify)
	expect(send(server, reply, roomSetpointTestBounds(scalar)), true, notify)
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
	server.SetOperations(roomSetpointTestAccess(server, false))
	expect(send(server, notify, values), false, notify)
	server.SetOperations(roomSetpointTestAccess(server, true))

	observation.Paired = false
	absent(rig.useCases.qualifiedReadings(observation).RoomSetpoints)
	observation.Paired = true
	rig.sessions.set(2, true)
	observation = rig.observation(true)
	absent(send(server, notify, values))
	absent(send(server, reply, descriptions))
	expect(send(hvac, reply, relation), false, notify)
	expect(send(server, reply, roomSetpointTestBounds(scalar)), true, notify)

	// A second Setpoint server on the same room makes ownership ambiguous.
	otherFeature := spine.NewFeatureRemote(12, room, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	room.AddFeature(otherFeature)
	otherFeature.SetOperations(roomSetpointTestAccess(otherFeature, true))
	absent(send(otherFeature, reply, roomSetpointTestBounds(scalar)))
}

func roomSetpointTestNumber(n model.NumberType, s model.ScaleType) *model.ScaledNumberType {
	return &model.ScaledNumberType{Number: &n, Scale: &s}
}

func roomSetpointTestBounds(id model.SetpointIdType) model.CmdType {
	return model.CmdType{SetpointConstraintsListData: &model.SetpointConstraintsListDataType{
		SetpointConstraintsData: []model.SetpointConstraintsDataType{{
			SetpointId:       &id,
			SetpointRangeMin: roomSetpointTestNumber(16, 0),
			SetpointRangeMax: roomSetpointTestNumber(275, -1),
			SetpointStepSize: roomSetpointTestNumber(5, -1),
		}},
	}}
}

func roomSetpointTestAccess(feature spineapi.FeatureRemoteInterface, writable bool) []model.FunctionPropertyType {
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

func assertRoomSetpointInitialReads(t *testing.T, rig *useCaseRig, features ...spineapi.FeatureRemoteInterface) {
	t.Helper()
	lease := &rawRemoteLease{remote: rig.peer, ski: rig.ski}
	bridge := &rawFeatureRuntimeBridge{}
	bridge.remoteSubscriptions.initLocked()
	for _, feature := range features {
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
}

const roomRouteDriverKind = "eebusreg"
const roomRouteCapability = "thermal.room.capability_set_temperature"

type roomRouteFactory struct {
	instance *roomRouteInstance
}

func (f roomRouteFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{roomRouteDriverKind}}
}

func (f roomRouteFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: roomRouteDriverKind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (f roomRouteFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return f.instance, nil
}

type roomRouteInstance struct {
	session   semdriver.Session
	publisher *inbound.Publisher
	remote    inbound.Remote
	sends     []string
}

func (i *roomRouteInstance) Start(ctx context.Context, session semdriver.Session) error {
	i.session = session
	scope := session.(semdriver.ResourceIdentitySession).ResourceIdentity().Scope()
	var err error
	i.publisher, err = inbound.New(inbound.Scope{Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge)})
	if err != nil {
		return err
	}
	reading := inbound.Reading{
		Field: "room_temperature_setpoint", Text: "20", Unit: "degC", Carrier: "reply",
		Generation: 4, ObservedUnix: time.Now().UnixNano(), Writable: true, Feature: "setpoint/9/key/11",
	}
	reading.RoomSetpointLimits.Minimum = "15"
	reading.RoomSetpointLimits.Maximum = "25"
	reading.RoomSetpointLimits.Step = "0.5"
	i.remote = inbound.Remote{
		SKI: "synthetic-room", Device: "synthetic-room-device", Generation: 4, Ready: true,
		Entities: []inbound.Entity{{Type: "HVACRoom", Address: []uint64{7, 3}, Readings: []inbound.Reading{reading}}},
		Command: func(kind, operation, feature, entity, value string) error {
			i.sends = append(i.sends, strings.Join([]string{kind, operation, feature, entity, value}, " "))
			return nil
		},
	}
	_, err = i.publisher.Apply(ctx, session, []inbound.Remote{i.remote})
	return err
}

func (*roomRouteInstance) FenceWithdrawal() {}
func (*roomRouteInstance) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}

func TestManagedRoomSetpointOrdinarySession(t *testing.T) {
	for _, tc := range []struct {
		name, coefficient, bound string
		stale                    bool
		want                     operation.DeliveryState
	}{
		{name: "changed in range", coefficient: "29465", want: operation.DeliverySent},
		{name: "above maximum", coefficient: "29865", bound: "max", want: operation.DeliveryNotSent},
		{name: "off step is rounded by the room", coefficient: "29441", want: operation.DeliverySent},
		{name: "stale owner", coefficient: "29465", stale: true, want: operation.DeliveryNotSent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			i := &roomRouteInstance{}
			site, err := host.Open(ctx, host.Config{
				InstallationKey: "installation.room", BridgeID: "bridge.room", StateDir: t.TempDir(),
				Instances: []host.InstanceConfig{{Kind: roomRouteDriverKind, Instance: "instance.room", Enabled: true}},
			}, roomRouteFactory{instance: i})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := site.Close(ctx); err != nil {
					t.Errorf("close synthetic host: %v", err)
				}
			}()
			if err := site.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := site.WaitInitial(ctx); err != nil {
				t.Fatal(err)
			}
			request := roomRouteRequest(t, ctx, site, tc.coefficient)
			if tc.stale {
				if _, err := i.publisher.StopGeneration(ctx, i.session, i.remote.SKI, i.remote.Generation); err != nil {
					t.Fatal(err)
				}
			}
			result, err := i.session.ScopedOperations().Invoke(ctx, request)
			if err != nil || result.Delivery != tc.want {
				t.Fatalf("invoke = %+v, %v; want delivery %s", result, err, tc.want)
			}
			if tc.bound != "" && !strings.HasPrefix(result.Reason, "semantic.operation.reason.outside_limit "+tc.bound+"=") {
				t.Fatalf("refusal = %q, want %s limit refusal", result.Reason, tc.bound)
			}
			var want []string
			if tc.want == operation.DeliverySent {
				sent := map[string]string{"29465": "294.65", "29441": "294.41"}[tc.coefficient]
				want = []string{"semreg thermal.room.operation_set_temperature setpoint/9/key/11 7.3 " + sent}
			}
			if !slices.Equal(i.sends, want) {
				t.Fatalf("native sends = %v, want %v", i.sends, want)
			}
		})
	}
}

func roomRouteRequest(t *testing.T, ctx context.Context, site *host.Site, coefficient string) semdriver.OperationRequest {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range cut.Snapshots {
		for _, capability := range snapshot.Capabilities {
			if capability.Definition.ID != roomRouteCapability {
				continue
			}
			return semdriver.OperationRequest{
				AssetID: snapshot.AssetID, BindingID: capability.BindingID, CapabilityInstanceID: capability.InstanceID,
				Operation: semreg.DefinitionRef{Pack: capability.Definition.Pack, Version: capability.Definition.Version, ID: "thermal.room.operation_set_temperature"},
				Arguments: []semreg.TypedField{{ID: "thermal.room.setpoint_temperature_setpoint", Value: semreg.Value{
					Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Unit: "unit.kelvin", Number: semreg.Decimal{Coefficient: coefficient, Exponent10: -2}},
				}}},
				ExpectedSemanticRevision: snapshot.Revisions.Semantic, ExpectedCapabilityRevision: snapshot.Revisions.Capabilities,
				ExpectedCapabilityInstanceRevision: capability.Revision, ExpectedDriverGeneration: capability.DriverGeneration,
				ExpectedSourceEpochID: capability.SourceEpochID, Preconditions: []operation.Precondition{}, Timeout: time.Second,
			}
		}
	}
	t.Fatal("ordinary Session published no room setpoint capability")
	return semdriver.OperationRequest{}
}

package heating

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type scopedFixture struct {
	requests []semdriver.OperationRequest
	result   semdriver.OperationResult
}

func (f *scopedFixture) Invoke(_ context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	f.requests = append(f.requests, request)
	return f.result, nil
}

func (f *scopedFixture) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	panic("peer writes use scoped Invoke")
}

type writeFixture struct {
	address, operation, capability, element, scenario string
	id, mode                                          int
	value                                             semreg.Value
}

var writeFixtures = []writeFixture{
	{"c", "thermal.room.operation_set_temperature", "thermal.room.capability_set_temperature", "thermal.room.setpoint_temperature_setpoint", "CRHT-sc1", 1, 0, temperature("29415", -2)},
	{"d", "thermal.room.operation_set_temperature", "thermal.room.capability_set_temperature", "thermal.room.setpoint_temperature_setpoint", "CRHT-sc1", 1, 0, temperature("30115", -2)},
	{"c", "thermal.room.operation_set_occupied_cooling", "thermal.room.capability_set_occupied_cooling", "thermal.room.setpoint_occupied_cooling", "CRCT-sc1", 2, 0, temperature("29515", -2)},
	{"d", "thermal.room.operation_set_zone_mode", "thermal.room.capability_set_zone_mode", "thermal.room.mode_zone", "CRHSF-sc1", 1, 4, symbol("thermal.room.mode_zone", "eco")},
	{"c", "thermal.room.operation_set_zone_cooling_mode", "thermal.room.capability_set_zone_cooling_mode", "thermal.room.mode_zone_cooling", "CRCSF-sc1", 2, 7, symbol("thermal.room.mode_zone_cooling", "off")},
	{"e", "thermal.operation.set_dhw_temperature", "thermal.capability.set_dhw_temperature", "thermal.setpoint.dhw_temperature_setpoint", "CDT-sc1", 1, 0, temperature("32715", -2)},
	{"e", "thermal.operation.set_dhw_mode", "thermal.capability.set_dhw_mode", "thermal.mode.dhw", "CDSF-sc1", 1, 2, symbol("thermal.mode.dhw", "on")},
}

func captureFixture(rows []writeFixture) (semreg.Snapshot, []semdriver.OperationRequest) {
	snapshot := semreg.Snapshot{Revisions: semreg.RevisionVector{Semantic: "45", Capabilities: "52"}}
	var expected []semdriver.OperationRequest
	for index, row := range rows {
		label := fmt.Sprint(index + 1)
		resource := semreg.ResourceID("resource:" + row.address)
		service := semreg.ServiceInstanceID("service:" + label)
		asset := semreg.AssetID("asset:" + label)
		binding := semreg.NativeBindingID("binding:" + label)
		instance := semreg.CapabilityInstanceID("capability:" + label)
		epoch := semreg.SourceEpochID("epoch:" + label)
		revision, generation := semreg.Uint64(fmt.Sprint(index+10)), semreg.Uint64(fmt.Sprint(index+20))
		snapshot.Services = append(snapshot.Services, semreg.ServiceInstance{
			InstanceID: service, Resource: &resource,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		})
		snapshot.Capabilities = append(snapshot.Capabilities, semreg.CapabilityInstance{
			InstanceID: instance, ServiceInstance: service, AssetID: asset, BindingID: binding,
			Definition: expectedThermalRef(row.capability), SourceEpochID: epoch, DriverGeneration: generation, Revision: revision,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		})
		expected = append(expected, semdriver.OperationRequest{
			AssetID: asset, BindingID: binding, CapabilityInstanceID: instance, Operation: expectedThermalRef(row.operation),
			Arguments:                []semreg.TypedField{{ID: semreg.DefinitionID(row.element), Value: row.value}},
			ExpectedSemanticRevision: "45", ExpectedCapabilityRevision: "52", ExpectedCapabilityInstanceRevision: revision,
			ExpectedDriverGeneration: generation, ExpectedSourceEpochID: epoch, Preconditions: []operation.Precondition{},
		})
	}
	return snapshot, expected
}

func expectedThermalRef(id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}, ID: semreg.DefinitionID(id), Version: "1.0.0",
	}
}

func relayFixture(t *testing.T, ops *scopedFixture, snapshot semreg.Snapshot, tc writeFixture) route {
	relay := operations.NewRelay()
	return route{
		Snapshot: snapshot, Resource: "resource:" + tc.address,
		PeerWrite: func(snapshot semreg.Snapshot, resource string, ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string) (bool, string) {
			if actor != "HVACController" || scenario != tc.scenario {
				t.Errorf("actor %s scenario %s, want HVACController %s", actor, scenario, tc.scenario)
			}
			outcome, err := relay.PeerWrite(context.Background(), ops, operations.Capture{Snapshot: snapshot}, ref, args,
				resource, operations.Budget{Timeout: time.Second}, actor, scenario)
			return err == nil && outcome.Reply == operations.ReplyACK, outcome.Reason
		},
	}
}

func TestHeatingPeerWritesUseDistinctResourceSettingOwners(t *testing.T) {
	node := preparedNode(t)
	snapshot, expected := captureFixture(writeFixtures)
	for index, tc := range writeFixtures {
		t.Run(tc.address+"/"+tc.scenario, func(t *testing.T) {
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			initial := temperature("29815", -2)
			if tc.mode != 0 {
				initial = symbol(tc.element, "auto")
			}
			facts := []fact{{Element: tc.element, Value: initial}}
			if tc.address == "e" {
				const supported = "thermal.mode.dhw_supported"
				facts = append(facts, fact{Element: supported, Value: semreg.Value{Kind: semreg.ValueSymbols,
					Symbols: []semreg.Symbol{*symbol(supported, "auto").Symbol, *symbol(supported, "on").Symbol}}})
			}
			serveHeating(t, node, tc.address, facts, relayFixture(t, ops, snapshot, tc))
			peer, cmd := settingPeer(t, node, tc)
			if result := peer.write(t, cmd); result.ErrorNumber != 0 {
				t.Fatal(result.String())
			}
			if len(ops.requests) != 1 {
				t.Fatalf("owner calls = %d", len(ops.requests))
			}
			got := ops.requests[0]
			if got.Timeout <= 0 {
				t.Fatalf("invalid routed timeout %v", got.Timeout)
			}
			got.Timeout = 0
			if !reflect.DeepEqual(got, expected[index]) {
				t.Fatalf("request %+v, want %+v", got, expected[index])
			}
			checkAcceptedValue(t, peer, tc)
		})
	}
}

func checkAcceptedValue(t *testing.T, peer *offlinePeer, row writeFixture) {
	t.Helper()
	if row.mode == 0 {
		peer.read(t, model.CmdType{SetpointListData: &model.SetpointListDataType{}})
		for _, point := range peer.reply.SetpointListData.SetpointData {
			if *point.SetpointId == model.SetpointIdType(row.id) && reflect.DeepEqual(point.Value, inCelsius(row.value)) {
				return
			}
		}
		t.Fatal("accepted setpoint missing from peer read")
	}
	peer.read(t, model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}})
	for _, function := range peer.reply.HvacSystemFunctionListData.HvacSystemFunctionData {
		if *function.SystemFunctionId == model.HvacSystemFunctionIdType(row.id) && function.CurrentOperationModeId != nil &&
			*function.CurrentOperationModeId == model.HvacOperationModeIdType(row.mode) {
			return
		}
	}
	t.Fatal("accepted mode missing from peer read")
}

func TestHeatingPeerWritesSetpointWithOmittedScale(t *testing.T) {
	for _, index := range []int{0, 5} {
		row := writeFixtures[index]
		t.Run(row.scenario, func(t *testing.T) {
			node := preparedNode(t)
			row.value = temperature("29315", -2)
			snapshot, expected := captureFixture([]writeFixture{row})
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			serveHeating(t, node, row.address, []fact{{Element: row.element, Value: temperature("29815", -2)}}, relayFixture(t, ops, snapshot, row))
			peer, cmd := settingPeer(t, node, row)
			cmd.SetpointListData.SetpointData[0].Value = &model.ScaledNumberType{Number: ptr(model.NumberType(20))}
			if result := peer.write(t, cmd); result.ErrorNumber != model.ErrorNumberTypeNoError {
				t.Fatal(result.String())
			}
			if len(ops.requests) != 1 || !reflect.DeepEqual(ops.requests[0].Arguments, expected[0].Arguments) {
				t.Fatalf("owner requests %+v, want one with arguments %+v", ops.requests, expected[0].Arguments)
			}
			peer.read(t, model.CmdType{SetpointListData: &model.SetpointListDataType{}})
			points := peer.reply.SetpointListData.SetpointData
			if len(points) != 1 || points[0].Value == nil || points[0].Value.GetValue() != 20 {
				t.Fatalf("peer setpoints %+v, want 20 °C", points)
			}
		})
	}
}

func TestHeatingPeerSetpointRecoversAfterWithdrawal(t *testing.T) {
	for _, tc := range []struct {
		row   writeFixture
		actor model.UseCaseActorType
		names []model.UseCaseNameType
	}{
		{writeFixtures[0], model.UseCaseActorTypeHVACRoom, []model.UseCaseNameType{
			model.UseCaseNameTypeConfigurationOfRoomHeatingTemperature,
			model.UseCaseNameTypeConfigurationOfRoomCoolingTemperature,
		}},
		{writeFixtures[5], model.UseCaseActorTypeDHWCircuit, []model.UseCaseNameType{
			model.UseCaseNameTypeConfigurationOfDhwTemperature,
		}},
	} {
		t.Run(tc.row.scenario, func(t *testing.T) {
			node := preparedNode(t)
			row := tc.row
			initial := row
			initial.value = temperature("29815", -2)
			serveHeating(t, node, row.address, []fact{{Element: row.element, Value: initial.value}}, route{})
			entity := outputEntity(node, row.address)
			hvac := serverFeature(entity, model.FeatureTypeTypeHvac)
			for _, name := range tc.names {
				if err := node.WithdrawUseCase(row.address, tc.actor, name); err != nil {
					t.Fatal(err)
				}
				if node.HasUseCaseSupport(row.address, tc.actor, name) {
					t.Fatalf("%s still announced after withdrawal", name)
				}
			}
			if serverFeature(entity, model.FeatureTypeTypeSetpoint) != nil || hvac == nil || serverFeature(entity, model.FeatureTypeTypeHvac) != hvac {
				t.Fatal("withdrawal must detach Setpoint and leave HVAC attached")
			}

			snapshot, expected := captureFixture([]writeFixture{row})
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			serveHeating(t, node, row.address, nil, relayFixture(t, ops, snapshot, row))
			for _, name := range tc.names {
				if !node.HasUseCaseSupport(row.address, tc.actor, name) {
					t.Fatalf("%s missing after serving again", name)
				}
			}
			peer, cmd := settingPeer(t, node, row)
			checkAcceptedValue(t, peer, initial)
			if result := peer.write(t, cmd); result.ErrorNumber != model.ErrorNumberTypeNoError {
				t.Fatal(result.String())
			}
			if len(ops.requests) != 1 || ops.requests[0].Operation != expected[0].Operation || !reflect.DeepEqual(ops.requests[0].Arguments, expected[0].Arguments) {
				t.Fatalf("owner requests %+v, want one with operation %+v and arguments %+v", ops.requests, expected[0].Operation, expected[0].Arguments)
			}
			checkAcceptedValue(t, peer, row)
		})
	}
}

func TestHeatingPeerReadsIndependentChangeability(t *testing.T) {
	for _, tc := range []struct {
		name             string
		writable         writeFixture
		setpointWritable bool
	}{
		{"setpoint_only", writeFixtures[0], true},
		{"mode_only", writeFixtures[3], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := preparedNode(t)
			const mode = "thermal.room.mode_zone"
			facts := []fact{
				{Element: "thermal.room.setpoint_temperature_setpoint", Value: temperature("29315", -2)},
				{Element: mode, Value: symbol(mode, "on")},
			}
			snapshot, _ := captureFixture([]writeFixture{tc.writable})
			owner := route{Snapshot: snapshot, Resource: "resource:" + tc.writable.address}
			serveHeating(t, node, tc.writable.address, facts, owner)

			setpoint := featurePeer(t, node, tc.writable.address, model.FeatureTypeTypeSetpoint)
			setpoint.read(t, model.CmdType{SetpointListData: &model.SetpointListDataType{}})
			points := setpoint.reply.SetpointListData.SetpointData
			if len(points) != 1 || points[0].IsSetpointChangeable == nil || *points[0].IsSetpointChangeable != tc.setpointWritable {
				t.Errorf("peer setpoints %+v, want changeable %t", points, tc.setpointWritable)
			}
			hvac := featurePeer(t, node, tc.writable.address, model.FeatureTypeTypeHvac)
			hvac.read(t, model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}})
			functions := hvac.reply.HvacSystemFunctionListData.HvacSystemFunctionData
			if len(functions) != 1 || functions[0].IsOperationModeIdChangeable == nil || *functions[0].IsOperationModeIdChangeable == tc.setpointWritable {
				t.Errorf("peer HVAC functions %+v, want changeable %t", functions, !tc.setpointWritable)
			}
		})
	}
}

func TestHeatingPeerWritePreservesLocalAndScopedRejection(t *testing.T) {
	const missingRoute = "operation route missing"
	const missingExecutor = "setting executor absent"
	for _, tc := range []struct {
		name, reason string
		result       semdriver.OperationResult
		calls        int
	}{
		{"missing_capability", "capability instance", semdriver.OperationResult{}, 0},
		{"missing_route", missingRoute, semdriver.OperationResult{Status: "failed", Reason: missingRoute, Delivery: operation.DeliveryNotSent}, 1},
		{"missing_executor", missingExecutor, semdriver.OperationResult{Status: "rejected", Reason: missingExecutor, Delivery: operation.DeliveryNotSent}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := preparedNode(t)
			row := writeFixtures[0]
			var snapshot semreg.Snapshot
			if tc.calls > 0 {
				snapshot, _ = captureFixture([]writeFixture{row})
			}
			ops := &scopedFixture{result: tc.result}
			initial := temperature("29515", -2)
			serveHeating(t, node, row.address, []fact{{Element: row.element, Value: initial}}, relayFixture(t, ops, snapshot, row))
			peer, cmd := settingPeer(t, node, row)
			result := peer.write(t, cmd)
			if result.ErrorNumber != model.ErrorNumberTypeCommandRejected || result.Description == nil ||
				string(*result.Description) != row.operation+": "+tc.reason || len(ops.requests) != tc.calls {
				t.Fatalf("result %s, requests %v", result.String(), ops.requests)
			}
			peer.read(t, model.CmdType{SetpointListData: &model.SetpointListDataType{}})
			if got := peer.reply.SetpointListData.SetpointData[0].Value; !reflect.DeepEqual(got, inCelsius(initial)) {
				t.Fatalf("rejected write changed setpoint to %v", got)
			}
		})
	}
}

func settingPeer(t *testing.T, node *eebusfacade.OutputNode, row writeFixture) (*offlinePeer, model.CmdType) {
	t.Helper()
	var peer *offlinePeer
	cmd := model.CmdType{Filter: []model.FilterType{*model.NewFilterTypePartial()}}
	if row.mode == 0 {
		peer = featurePeer(t, node, row.address, model.FeatureTypeTypeSetpoint)
		cmd.Function = ptr(model.FunctionTypeSetpointListData)
		cmd.SetpointListData = &model.SetpointListDataType{SetpointData: []model.SetpointDataType{
			{SetpointId: ptr(model.SetpointIdType(row.id)), Value: inCelsius(row.value)},
		}}
	} else {
		peer = featurePeer(t, node, row.address, model.FeatureTypeTypeHvac)
		cmd.Function = ptr(model.FunctionTypeHvacSystemFunctionListData)
		cmd.HvacSystemFunctionListData = &model.HvacSystemFunctionListDataType{HvacSystemFunctionData: []model.HvacSystemFunctionDataType{
			{SystemFunctionId: ptr(model.HvacSystemFunctionIdType(row.id)), CurrentOperationModeId: ptr(model.HvacOperationModeIdType(row.mode))},
		}}
	}
	peer.bind(t)
	return peer, cmd
}

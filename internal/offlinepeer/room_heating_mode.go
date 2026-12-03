package offlinepeer

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

// RoomHeatingModeClient sends writes without binding, as the scenario specifies.
func RoomHeatingModeClient(t *testing.T, local spineapi.DeviceLocalInterface, entity []uint, feature uint) func(context.Context, uint, uint) int {
	t.Helper()
	return hvacModeClient(t, local, addressedHVAC(t, local, entity, feature))
}

// HasDHWSystemFunctionConfiguration reports the scenario on the addressed circuit.
func (r *Runtime) HasDHWSystemFunctionConfiguration(address string, scenario uint) bool {
	scenarios, available := r.node.UseCaseScenarios(address, model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeConfigurationOfDhwSystemFunction)
	return available && slices.Contains(scenarios, model.UseCaseScenarioSupportType(scenario))
}

// ModeWrite opens a wire client on the entity's exact HVAC server.
func (e Entity) ModeWrite(t *testing.T, observeDeadline func(time.Time)) func(context.Context, uint, uint) int {
	t.Helper()
	server := e.native.FeatureOfTypeAndRole(model.FeatureTypeTypeHvac, model.RoleTypeServer)
	if server == nil {
		t.Fatal("addressed HVAC server not found")
	}
	if err := server.AddWriteApprovalCallback(func(msg *spineapi.Message) {
		observeDeadline(msg.WriteApprovalDeadline)
		server.ApproveOrDenyWrite(msg, model.ErrorType{})
	}); err != nil {
		t.Fatal(err)
	}
	return hvacModeClient(t, e.native.Device(), server)
}

func hvacModeClient(t *testing.T, local spineapi.DeviceLocalInterface, server spineapi.FeatureLocalInterface) func(context.Context, uint, uint) int {
	t.Helper()
	write := hvacWriteClient(t, local, server)
	return func(ctx context.Context, function, mode uint) int {
		return write(ctx, model.CmdType{
			HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{HvacSystemFunctionData: []model.HvacSystemFunctionDataType{{
				SystemFunctionId:       util.Ptr(model.HvacSystemFunctionIdType(function)),
				CurrentOperationModeId: util.Ptr(model.HvacOperationModeIdType(mode)),
			}}},
		})
	}
}

func hvacWriteClient(t *testing.T, local spineapi.DeviceLocalInterface, server spineapi.FeatureLocalInterface) func(context.Context, model.CmdType) int {
	t.Helper()
	wire := newHVACPeer(t, local)
	var counter model.MsgCounterType
	return func(ctx context.Context, command model.CmdType) int {
		t.Helper()
		counter++
		command.Filter = []model.FilterType{*model.NewFilterTypePartial()}
		request := model.Datagram{Datagram: model.DatagramType{
			Header: model.HeaderType{AddressSource: wire.client, AddressDestination: server.Address(),
				MsgCounter: &counter, CmdClassifier: util.Ptr(model.CmdClassifierTypeWrite), AckRequest: util.Ptr(true)},
			Payload: model.PayloadType{Cmd: []model.CmdType{command}},
		}}
		message, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		// Native validation may return an error after it places the Result on the wire.
		_, _ = wire.remote.HandleSpineMesssage(message)
		return awaitHVACResult(t, ctx, wire.replies, counter)
	}
}

func awaitHVACResult(t *testing.T, ctx context.Context, replies wireSink, counter model.MsgCounterType) int {
	t.Helper()
	for {
		select {
		case response := <-replies:
			var reply model.Datagram
			if err := json.Unmarshal(response, &reply); err != nil {
				t.Fatal(err)
			}
			if ref := reply.Datagram.Header.MsgCounterReference; ref == nil || *ref != counter {
				continue
			}
			for _, cmd := range reply.Datagram.Payload.Cmd {
				if cmd.ResultData != nil && cmd.ResultData.ErrorNumber != nil {
					if *cmd.ResultData.ErrorNumber != model.ErrorNumberTypeNoError && cmd.ResultData.Description != nil {
						t.Logf("native SPINE rejection: %s", *cmd.ResultData.Description)
					}
					return int(*cmd.ResultData.ErrorNumber)
				}
			}
		case <-ctx.Done():
			t.Fatalf("HVAC write response: %v", ctx.Err())
		}
	}
}

package offlinepeer

import (
	"context"
	"encoding/json"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

// RoomHeatingModeClient sends writes without binding, as the scenario specifies.
func RoomHeatingModeClient(t *testing.T, local spineapi.DeviceLocalInterface, entity []uint, feature uint) func(context.Context, uint, uint) int {
	t.Helper()
	wire := newHVACPeer(t, local)
	server := addressedHVAC(t, local, entity, feature)
	var counter model.MsgCounterType
	return func(ctx context.Context, function, mode uint) int {
		t.Helper()
		counter++
		request := model.Datagram{Datagram: model.DatagramType{
			Header: model.HeaderType{AddressSource: wire.client, AddressDestination: server.Address(),
				MsgCounter: &counter, CmdClassifier: util.Ptr(model.CmdClassifierTypeWrite), AckRequest: util.Ptr(true)},
			Payload: model.PayloadType{Cmd: []model.CmdType{{
				Filter: []model.FilterType{*model.NewFilterTypePartial()},
				HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{HvacSystemFunctionData: []model.HvacSystemFunctionDataType{{
					SystemFunctionId:       util.Ptr(model.HvacSystemFunctionIdType(function)),
					CurrentOperationModeId: util.Ptr(model.HvacOperationModeIdType(mode)),
				}}},
			}}},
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

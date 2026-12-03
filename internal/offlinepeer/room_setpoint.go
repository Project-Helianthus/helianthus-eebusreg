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

// SetpointListData decodes Setpoint values returned to an offline peer.
type SetpointListData = model.SetpointListDataType

// HVACSetpointRelationListData decodes HVAC mode-to-setpoint relationships.
type HVACSetpointRelationListData = model.HvacSystemFunctionSetpointRelationListDataType

// SetpointID is the wire identifier within one Setpoint feature.
type SetpointID = model.SetpointIdType

// RoomSetpointClient sends addressed partial writes to one addressed Setpoint server.
func RoomSetpointClient(t *testing.T, local spineapi.DeviceLocalInterface, entity []uint, feature uint, observeDeadline func(time.Time)) func(context.Context, uint, int64, bool) int {
	t.Helper()
	wire := newThermalPeer(t, local, model.FeatureTypeTypeSetpoint)
	address := make([]model.AddressEntityType, len(entity))
	for i, part := range entity {
		address[i] = model.AddressEntityType(part)
	}
	server := local.FeatureByAddress(&model.FeatureAddressType{Entity: address, Feature: util.Ptr(model.AddressFeatureType(feature))})
	if server == nil || server.Type() != model.FeatureTypeTypeSetpoint {
		t.Fatal("addressed Setpoint server not found")
	}
	if observeDeadline != nil {
		if err := server.AddWriteApprovalCallback(func(msg *spineapi.Message) {
			observeDeadline(msg.WriteApprovalDeadline)
			server.ApproveOrDenyWrite(msg, model.ErrorType{})
		}); err != nil {
			t.Fatal(err)
		}
	}
	var counter model.MsgCounterType
	return func(ctx context.Context, id uint, value int64, partial bool) int {
		t.Helper()
		counter++
		command := model.CmdType{SetpointListData: &model.SetpointListDataType{
			SetpointData: []model.SetpointDataType{{SetpointId: util.Ptr(model.SetpointIdType(id)),
				Value: &model.ScaledNumberType{Number: util.Ptr(model.NumberType(value)), Scale: util.Ptr(model.ScaleType(0))}}},
		}}
		if partial {
			command.Filter = []model.FilterType{*model.NewFilterTypePartial()}
		}
		datagram := model.Datagram{Datagram: model.DatagramType{
			Header: model.HeaderType{AddressSource: wire.client, AddressDestination: server.Address(),
				MsgCounter: &counter, CmdClassifier: util.Ptr(model.CmdClassifierTypeWrite), AckRequest: util.Ptr(true)},
			Payload: model.PayloadType{Cmd: []model.CmdType{command}},
		}}
		raw, err := json.Marshal(datagram)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = wire.remote.HandleSpineMesssage(raw)
		return awaitHVACResult(t, ctx, wire.replies, counter)
	}
}

// SetpointWrite opens a wire client for the exact prepared native Setpoint address.
func (e Entity) SetpointWrite(t *testing.T, observeDeadline func(time.Time)) func(context.Context, uint, int64, bool) int {
	t.Helper()
	server := e.native.FeatureOfTypeAndRole(model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	if server == nil || server.Address() == nil || server.Address().Feature == nil {
		t.Fatal("addressed Setpoint server not found")
	}
	address := server.Address()
	entity := make([]uint, len(address.Entity))
	for i, part := range address.Entity {
		entity[i] = uint(part)
	}
	return RoomSetpointClient(t, e.native.Device(), entity, uint(*address.Feature), observeDeadline)
}

// HasDHWTemperatureConfiguration reports the addressed use case's native setpoint scenario.
func (r *Runtime) HasDHWTemperatureConfiguration(address string) bool {
	scenarios, found := r.node.UseCaseScenarios(address, model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeConfigurationOfDhwTemperature)
	return found && slices.Contains(scenarios, 1)
}

package ev

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type phaseReplayPeer struct {
	wire   *coordinationWire
	device *spine.DeviceRemote
	client *spine.FeatureRemote
}

func makePhaseReplayPeer(t *testing.T, local spineapi.DeviceLocalInterface, name string, guard bool) phaseReplayPeer {
	t.Helper()
	wire := &coordinationWire{results: make(chan coordinationResult, 8)}
	remote := spine.NewDeviceRemote(local, name, wire)
	remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType(name))},
	})
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	remote.AddEntity(entity)
	client := spine.NewFeatureRemote(1, entity, model.FeatureTypeTypeLoadControl, model.RoleTypeClient)
	entity.AddFeature(client)
	if guard {
		node := remote.Entity([]model.AddressEntityType{0}).FeatureOfTypeAndRole(model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
		if _, err := node.UpdateData(true, model.FunctionTypeNodeManagementUseCaseData, &model.NodeManagementUseCaseDataType{
			UseCaseInformation: []model.UseCaseInformationDataType{{
				Actor: ptr(model.UseCaseActorTypeEnergyGuard), Address: client.Address(),
				UseCaseSupport: []model.UseCaseSupportType{diagnosisSupport(opev, 1)},
			}},
		}, nil, nil); err != nil {
			t.Fatal(err.String())
		}
	}
	return phaseReplayPeer{wire: wire, device: remote, client: client}
}

func (p phaseReplayPeer) bind(manager spineapi.BindingManagerInterface, server spineapi.FeatureLocalInterface) error {
	return manager.AddBinding(p.device, model.BindingManagementRequestCallType{
		ClientAddress: p.client.Address(), ServerAddress: server.Address(), ServerFeatureType: ptr(server.Type()),
	})
}

func TestAddressedPhaseWritersFollowIndependentBindings(t *testing.T) {
	_, vehicle := preparedVehicle(t)
	kind := model.FeatureTypeTypeLoadControl
	function := model.FunctionTypeLoadControlLimitListData
	manager := vehicle.Device().BindingManager()
	feature := &phaseLimitFeature{
		FeatureLocalInterface: spine.NewFeatureLocal(vehicle.NextFeatureId(), vehicle, kind, model.RoleTypeServer),
		entity:                vehicle, limits: map[model.LoadControlLimitIdType]phaseLimit{},
	}
	feature.AddFunctionType(function, true, true)
	if err := feature.AddWriteApprovalCallback(feature.onWrite); err != nil {
		t.Fatal(err)
	}
	vehicle.AddFeature(feature)

	type ownerCall struct{ actor, operation string }
	calls := make(chan ownerCall, 8)
	data := &model.LoadControlLimitListDataType{}
	for index, row := range phaseLimits {
		id := model.LoadControlLimitIdType(index + 1)
		data.LoadControlLimitData = append(data.LoadControlLimitData, model.LoadControlLimitDataType{LimitId: &id})
		feature.limits[id] = phaseLimit{row: row, target: setting{
			Write: func(_ context.Context, definition semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, _ string) (operations.Outcome, error) {
				if len(args) == 2 && !budget.Absolute.IsZero() {
					calls <- ownerCall{actor, string(definition.ID)}
				}
				return operations.Outcome{Reply: operations.ReplyACK}, nil
			},
		}}
	}
	if err := writeData(feature, function, data); err != nil {
		t.Fatal(err)
	}
	cem := makePhaseReplayPeer(t, vehicle.Device(), "synthetic-cem", false)
	guard := makePhaseReplayPeer(t, vehicle.Device(), "synthetic-guard", true)
	duplicate := makePhaseReplayPeer(t, vehicle.Device(), "synthetic-duplicate-guard", true)
	if err := cem.bind(manager, feature); err != nil {
		t.Fatal(err)
	}
	var counter model.MsgCounterType
	write := func(peer phaseReplayPeer, id model.LoadControlLimitIdType, expected ownerCall) {
		t.Helper()
		counter++
		code := replayCoordinationWrite(t, peer.device, peer.wire, peer.client.Address(), feature, counter, model.CmdType{
			LoadControlLimitListData: &model.LoadControlLimitListDataType{LoadControlLimitData: []model.LoadControlLimitDataType{{
				LimitId: &id, IsLimitActive: ptr(true), Value: scaledNumber(12, 0),
			}}},
		})
		if expected.actor == "" {
			if code == model.ErrorNumberTypeNoError || len(calls) != 0 {
				t.Fatalf("unowned write returned %d and dispatched %d times", code, len(calls))
			}
			return
		}
		if code != model.ErrorNumberTypeNoError {
			t.Fatalf("owned write returned %d", code)
		}
		select {
		case received := <-calls:
			if received != expected {
				t.Fatalf("owners = %+v, want %+v", received, expected)
			}
		default:
			t.Fatal("wire acknowledged without an owner call")
		}
	}
	allocated := ownerCall{phaseScopeCEM, "evse.operation.set_allocated_current_phase"}
	recommended := ownerCall{phaseScopeCEM, "evse.operation.set_recommended_current_phase"}
	write(cem, 1, allocated)
	write(guard, 1, ownerCall{})
	if err := guard.bind(manager, feature); err != nil {
		t.Fatal(err)
	}
	if err := duplicate.bind(manager, feature); err == nil {
		t.Fatal("second guard acquired the existing write scope")
	}
	write(guard, 1, ownerCall{phaseScopeEnergyGuard, allocated.operation})
	write(cem, 2, recommended)
	write(guard, 2, ownerCall{})
	write(cem, 1, ownerCall{})
	manager.RemoveBindingsForDevice(guard.device)
	write(guard, 1, ownerCall{})
	write(cem, 1, allocated)
	write(cem, 2, recommended)
}

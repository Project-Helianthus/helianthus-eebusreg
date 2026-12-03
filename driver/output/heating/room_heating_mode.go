package heating

import (
	"maps"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type roomHeatingModeWrite = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type roomHeatingModeRoute struct {
	row   systemRow
	modes map[model.HvacOperationModeIdType]model.HvacOperationModeTypeType
	write roomHeatingModeWrite
}

type roomHeatingModeFeature struct {
	*spine.FeatureLocal
	route atomic.Pointer[roomHeatingModeRoute]
}

const roomModeFunction = model.FunctionTypeHvacSystemFunctionListData

func newRoomHeatingModeFeature(entity spineapi.EntityLocalInterface) (*roomHeatingModeFeature, error) {
	raw := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeHvac, model.RoleTypeServer)
	feature := &roomHeatingModeFeature{FeatureLocal: raw}
	for _, function := range []model.FunctionType{
		model.FunctionTypeHvacSystemFunctionDescriptionListData,
		model.FunctionTypeHvacOperationModeDescriptionListData,
		model.FunctionTypeHvacSystemFunctionOperationModeRelationListData,
		roomModeFunction,
	} {
		raw.AddFunctionType(function, true, function == roomModeFunction)
	}
	if err := raw.AddWriteApprovalCallback(feature.completeModeWrite); err != nil {
		return nil, err
	}
	entity.AddFeature(feature)
	return feature, nil
}

func (feature *roomHeatingModeFeature) Operations() map[model.FunctionType]spineapi.OperationsInterface {
	operations := feature.FeatureLocal.Operations()
	if feature.route.Load() == nil {
		operations = maps.Clone(operations)
		operations[roomModeFunction] = spine.NewOperations(true, false, false, false)
	}
	return operations
}

func (feature *roomHeatingModeFeature) Information() *model.NodeManagementDetailedDiscoveryFeatureInformationType {
	information := feature.FeatureLocal.Information()
	if feature.route.Load() != nil {
		return information
	}
	for i, entry := range information.Description.SupportedFunction {
		if entry.Function != nil && *entry.Function == roomModeFunction {
			information.Description.SupportedFunction[i].PossibleOperations = spine.NewOperations(true, false, false, false).Information()
			break
		}
	}
	return information
}

func (feature *roomHeatingModeFeature) AllowsUnboundWrite(function model.FunctionType, peer spineapi.FeatureRemoteInterface) bool {
	// CRHSF V1.0.0 §3.4.1.1 discourages binding for scenario 1.
	return function == roomModeFunction && peer.Type() == model.FeatureTypeTypeHvac && feature.route.Load() != nil
}

func (feature *roomHeatingModeFeature) completeModeWrite(msg *spineapi.Message) {
	feature.CompleteExternalWrite(msg, feature.dispatchModeWrite(msg))
}

func (feature *roomHeatingModeFeature) dispatchModeWrite(msg *spineapi.Message) model.ErrorType {
	route := feature.route.Load()
	if route == nil || !configurationPeer(msg) || msg.FeatureRemote.Type() != model.FeatureTypeTypeHvac ||
		feature.Device().Entity(feature.Entity().Address().Entity) != feature.Entity() ||
		feature.Entity().FeatureOfTypeAndRole(model.FeatureTypeTypeHvac, model.RoleTypeServer) != feature {
		return reject("room heating mode route is unavailable")
	}
	list := msg.Cmd.HvacSystemFunctionListData
	if list == nil || len(list.HvacSystemFunctionData) != 1 || msg.FilterDelete != nil ||
		!reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial()) {
		return reject("room heating mode write")
	}
	item := list.HvacSystemFunctionData[0]
	if item.SystemFunctionId == nil || item.CurrentOperationModeId == nil ||
		*item.SystemFunctionId != route.row.id ||
		item != (model.HvacSystemFunctionDataType{SystemFunctionId: item.SystemFunctionId, CurrentOperationModeId: item.CurrentOperationModeId}) {
		return reject("room heating function or mode identifier")
	}
	mode, allowed := route.modes[*item.CurrentOperationModeId]
	deadline := msg.WriteApprovalDeadline
	remaining := time.Until(deadline)
	if deadline.IsZero() || remaining <= 0 || !allowed || feature.route.Load() != route {
		return reject("room heating mode is unavailable")
	}
	ref := thermalRef(route.row.mode.operation)
	args := []semreg.TypedField{{ID: semreg.DefinitionID(route.row.mode.element), Value: semreg.Value{
		Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(route.row.mode.element), Token: string(mode), Known: true},
	}}}
	outcome, err := route.write(ref, args, operations.Budget{Absolute: deadline, Timeout: remaining},
		string(model.UseCaseActorTypeConfigurationAppliance), route.row.mode.scenario)
	if err != nil || outcome.Reply != operations.ReplyACK {
		return reject("room heating mode was not accepted")
	}
	return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
}

func publishRoomHeatingModeUseCase(node *eebusfacade.OutputNode, address string, available bool) error {
	const actor = model.UseCaseActorTypeHVACRoom
	const useCase = model.UseCaseNameTypeConfigurationOfRoomHeatingSystemFunction
	announced := node.HasUseCaseSupport(address, actor, useCase)
	if available == announced {
		return nil
	}
	if !available {
		return node.WithdrawUseCase(address, actor, useCase)
	}
	_, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
		Actor: actor, Name: useCase, Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
		Available: true, Scenarios: []model.UseCaseScenarioSupportType{1}, Features: []string{"hvac"},
	})
	return err
}

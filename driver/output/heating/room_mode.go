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

type roomModeWrite = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type roomModeRoute struct {
	row   systemRow
	modes map[model.HvacOperationModeIdType]model.HvacOperationModeTypeType
	write roomModeWrite
}

type roomModeRoutes map[model.HvacSystemFunctionIdType]roomModeRoute

type roomModeFeature struct {
	*spine.FeatureLocal
	routes           atomic.Pointer[roomModeRoutes]
	setpointRelation atomic.Bool
	setpointIDs      map[roomSetpointIdentity]model.SetpointIdType
}

const roomModeFunction = model.FunctionTypeHvacSystemFunctionListData

func newRoomModeFeature(entity spineapi.EntityLocalInterface) (*roomModeFeature, error) {
	raw := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeHvac, model.RoleTypeServer)
	feature := &roomModeFeature{FeatureLocal: raw}
	for _, function := range []model.FunctionType{
		model.FunctionTypeHvacSystemFunctionDescriptionListData,
		model.FunctionTypeHvacOperationModeDescriptionListData,
		model.FunctionTypeHvacSystemFunctionOperationModeRelationListData,
		roomSetpointRelation,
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

func (feature *roomModeFeature) Operations() map[model.FunctionType]spineapi.OperationsInterface {
	operations := feature.FeatureLocal.Operations()
	writable := feature.routes.Load() != nil
	relation := feature.setpointRelation.Load()
	if !writable || !relation {
		operations = maps.Clone(operations)
		if !writable {
			operations[roomModeFunction] = spine.NewOperations(true, false, false, false)
		}
		if !relation {
			delete(operations, roomSetpointRelation)
		}
	}
	return operations
}

func (feature *roomModeFeature) Information() *model.NodeManagementDetailedDiscoveryFeatureInformationType {
	information := feature.FeatureLocal.Information()
	operations := feature.Operations()
	visible := information.Description.SupportedFunction[:0]
	for _, entry := range information.Description.SupportedFunction {
		if entry.Function != nil {
			allowed := operations[*entry.Function]
			if allowed == nil {
				continue
			}
			entry.PossibleOperations = allowed.Information()
		}
		visible = append(visible, entry)
	}
	information.Description.SupportedFunction = visible
	return information
}

func (feature *roomModeFeature) AllowsUnboundWrite(function model.FunctionType, peer spineapi.FeatureRemoteInterface) bool {
	// CRHSF and CRCSF V1.0.0 §3.4.1.1 discourage binding for scenario 1.
	return function == roomModeFunction && peer.Type() == model.FeatureTypeTypeHvac && feature.routes.Load() != nil
}

func (feature *roomModeFeature) completeModeWrite(msg *spineapi.Message) {
	feature.CompleteExternalWrite(msg, feature.dispatchModeWrite(msg))
}

func (feature *roomModeFeature) dispatchModeWrite(msg *spineapi.Message) model.ErrorType {
	routes := feature.routes.Load()
	if routes == nil || !configurationPeer(msg) || msg.FeatureRemote.Type() != model.FeatureTypeTypeHvac ||
		feature.Device().Entity(feature.Entity().Address().Entity) != feature.Entity() ||
		feature.Entity().FeatureOfTypeAndRole(model.FeatureTypeTypeHvac, model.RoleTypeServer) != feature {
		return reject("room mode route is unavailable")
	}
	list := msg.Cmd.HvacSystemFunctionListData
	if list == nil || len(list.HvacSystemFunctionData) != 1 || msg.FilterDelete != nil ||
		!reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial()) {
		return reject("room heating mode write")
	}
	item := list.HvacSystemFunctionData[0]
	if item.SystemFunctionId == nil || item.CurrentOperationModeId == nil ||
		item != (model.HvacSystemFunctionDataType{SystemFunctionId: item.SystemFunctionId, CurrentOperationModeId: item.CurrentOperationModeId}) {
		return reject("room heating function or mode identifier")
	}
	route, exists := (*routes)[*item.SystemFunctionId]
	if !exists {
		return reject("addressed room function is unavailable")
	}
	mode, allowed := route.modes[*item.CurrentOperationModeId]
	deadline := msg.WriteApprovalDeadline
	remaining := time.Until(deadline)
	if deadline.IsZero() || remaining <= 0 || !allowed || feature.routes.Load() != routes {
		return reject("room mode is unavailable")
	}
	ref := thermalRef(route.row.mode.operation)
	args := []semreg.TypedField{{ID: semreg.DefinitionID(route.row.mode.element), Value: semreg.Value{
		Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(route.row.mode.element), Token: string(mode), Known: true},
	}}}
	outcome, err := route.write(ref, args, operations.Budget{Absolute: deadline, Timeout: remaining},
		string(model.UseCaseActorTypeConfigurationAppliance), route.row.mode.scenario)
	if err != nil || outcome.Reply != operations.ReplyACK {
		return reject("room mode was not accepted")
	}
	return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
}

func publishRoomModeUseCase(node *eebusfacade.OutputNode, address string, useCase model.UseCaseNameType, available bool) error {
	const actor = model.UseCaseActorTypeHVACRoom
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

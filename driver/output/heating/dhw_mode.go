package heating

import (
	"errors"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const dhwMode = "thermal.mode.dhw"

// ServeDHWMode publishes Monitoring of DHW System Function scenario 1 on an existing circuit.
func ServeDHWMode(surface any, address string, facts []fact) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil || entity.EntityType() != dhw {
		return nil, errors.New("existing DHW circuit is unavailable")
	}
	actor := model.UseCaseActorTypeDHWCircuit
	name := model.UseCaseNameTypeMonitoringOfDhwSystemFunction
	available := node.HasUseCaseSupport(address, actor, name)
	selected := selectFacts(facts)
	currentValue, supported := selected[dhwMode].Value, selected[dhwSupported].Value
	if !available && currentValue.Kind == "" && supported.Kind == "" {
		return nil, nil
	}
	modes, current, losses := monitoredDHWMode(currentValue, supported)
	if len(losses) != 0 {
		if available {
			return losses, node.WithdrawUseCase(address, actor, name)
		}
		return losses, nil
	}
	feature := serverFeature(entity, model.FeatureTypeTypeHvac)
	if feature == nil {
		if err := node.AddServerFeature(address, "hvac"); err != nil {
			return nil, err
		}
		feature = serverFeature(entity, model.FeatureTypeTypeHvac)
	}
	if err := publishDHWMode(feature, modes, current); err != nil {
		return nil, err
	}
	if available {
		return nil, nil
	}
	_, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
		Actor: actor, Name: name, Version: "1.0.0",
		SubRevision: model.UseCaseDocumentSubRevisionRelease, Available: true,
		Scenarios: []model.UseCaseScenarioSupportType{1}, Features: []string{"hvac"},
	})
	return nil, err
}

func monitoredDHWMode(current, supported semreg.Value) ([]model.HvacOperationModeDescriptionDataType, *model.HvacOperationModeIdType, []string) {
	var modes []model.HvacOperationModeDescriptionDataType
	var selected *model.HvacOperationModeIdType
	for index, mode := range modeNames {
		allowed := supported.Kind == semreg.ValueSymbols && slices.ContainsFunc(supported.Symbols, func(symbol semreg.Symbol) bool {
			return tokenMatches(&symbol, dhwSupported, mode)
		})
		if !allowed {
			continue
		}
		id := model.HvacOperationModeIdType(index + 1)
		modes = append(modes, model.HvacOperationModeDescriptionDataType{OperationModeId: &id, OperationModeType: &mode})
		if current.Kind == semreg.ValueSymbol && tokenMatches(current.Symbol, dhwMode, mode) {
			selected = &id
		}
	}
	var losses []string
	if selected == nil {
		losses = append(losses, dhwMode)
	}
	if len(modes) < 2 {
		losses = append(losses, dhwSupported)
	}
	return modes, selected, losses
}

func publishDHWMode(feature spineapi.FeatureLocalInterface, modes []model.HvacOperationModeDescriptionDataType, current *model.HvacOperationModeIdType) error {
	id := model.HvacSystemFunctionIdType(1)
	ids := make([]model.HvacOperationModeIdType, 0, len(modes))
	for _, mode := range modes {
		ids = append(ids, *mode.OperationModeId)
	}
	for _, entry := range []struct {
		function model.FunctionType
		value    any
	}{
		{model.FunctionTypeHvacSystemFunctionDescriptionListData, &model.HvacSystemFunctionDescriptionListDataType{
			HvacSystemFunctionDescriptionData: []model.HvacSystemFunctionDescriptionDataType{{
				SystemFunctionId: &id, SystemFunctionType: ptr(model.HvacSystemFunctionTypeTypeDhw),
			}},
		}},
		{model.FunctionTypeHvacOperationModeDescriptionListData, &model.HvacOperationModeDescriptionListDataType{
			HvacOperationModeDescriptionData: modes,
		}},
		{model.FunctionTypeHvacSystemFunctionOperationModeRelationListData, &model.HvacSystemFunctionOperationModeRelationListDataType{
			HvacSystemFunctionOperationModeRelationData: []model.HvacSystemFunctionOperationModeRelationDataType{{
				SystemFunctionId: &id, OperationModeId: ids,
			}},
		}},
		{model.FunctionTypeHvacSystemFunctionListData, &model.HvacSystemFunctionListDataType{
			HvacSystemFunctionData: []model.HvacSystemFunctionDataType{{
				SystemFunctionId: &id, CurrentOperationModeId: current, IsOperationModeIdChangeable: ptr(false),
			}},
		}},
	} {
		if err := writeData(feature, entry.function, entry.value); err != nil {
			return err
		}
	}
	return nil
}

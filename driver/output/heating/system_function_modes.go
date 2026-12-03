package heating

import (
	"errors"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type monitoredSystemFunctions struct {
	descriptions model.HvacSystemFunctionDescriptionListDataType
	modes        model.HvacOperationModeDescriptionListDataType
	relations    model.HvacSystemFunctionOperationModeRelationListDataType
	current      model.HvacSystemFunctionListDataType
}

// ServeSystemFunctionModes exposes qualified read-only HVAC mode monitoring on a room or DHW circuit.
func ServeSystemFunctionModes(surface any, address string, facts []fact, notifyCompletion bool) ([]string, error) {
	return serveSystemFunctionModes(surface, address, facts, nil, notifyCompletion)
}

// ServeRoomHeatingModes publishes observed room modes and the current heating mode route.
func ServeRoomHeatingModes(surface any, address string, facts []fact, write roomHeatingModeWrite) ([]string, error) {
	return serveSystemFunctionModes(surface, address, facts, write, false)
}

func serveSystemFunctionModes(surface any, address string, facts []fact, write roomHeatingModeWrite, notifyCompletion bool) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil || (entity.EntityType() != room && entity.EntityType() != dhw) ||
		(entity.EntityType() == room && !roomParent(entity)) {
		return nil, errors.New("existing heating system function hierarchy is unavailable")
	}

	actor := model.UseCaseActorType(entity.EntityType())
	selected := selectFacts(facts)
	var losses []string
	var data monitoredSystemFunctions
	var announcements []eebusfacade.OutputUseCase
	var withdrawals []model.UseCaseNameType
	overrun := monitoredDHWOverrun(selected[dhwOverrunElement])
	var heatingRoute *roomHeatingModeRoute
	for _, row := range systems {
		if row.entity != entity.EntityType() {
			continue
		}
		supported := row.mode.element + "_supported"
		currentValue, supportedValue := selected[row.mode.element].Value, selected[supported].Value
		scenarios, available := node.UseCaseScenarios(address, actor, row.monitoringUseCase)
		if !available && currentValue.Kind == "" && supportedValue.Kind == "" {
			continue
		}
		modes, current, gaps := monitoredModes(row, supported, currentValue, supportedValue)
		losses = append(losses, gaps...)
		if len(gaps) != 0 {
			if available {
				withdrawals = append(withdrawals, row.monitoringUseCase)
			}
			continue
		}
		data.add(row, modes, current)
		if write != nil && row.monitoringUseCase == model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction {
			allowed := make(map[model.HvacOperationModeIdType]model.HvacOperationModeTypeType, len(modes))
			for _, mode := range modes {
				allowed[*mode.OperationModeId] = *mode.OperationModeType
			}
			heatingRoute = &roomHeatingModeRoute{row: row, modes: allowed, write: write}
		}
		wanted := []model.UseCaseScenarioSupportType{1}
		if row.entity == dhw && overrun != "" {
			wanted = append(wanted, 2)
			data.current.HvacSystemFunctionData[0].IsOverrunActive = ptr(overrunIsActive(overrun))
		}
		if !slices.Equal(scenarios, wanted) {
			announcements = append(announcements, eebusfacade.OutputUseCase{
				Actor: actor, Name: row.monitoringUseCase, Version: "1.0.0",
				SubRevision: model.UseCaseDocumentSubRevisionRelease, Available: true,
				Scenarios: wanted, Features: []string{"hvac"},
			})
		}
	}
	feature := serverFeature(entity, model.FeatureTypeTypeHvac)
	if feature == nil && entity.EntityType() == room && len(data.current.HvacSystemFunctionData) != 0 {
		newFeature, err := newRoomHeatingModeFeature(entity)
		if err != nil {
			return losses, err
		}
		feature = newFeature
	}
	roomFeature, _ := feature.(*roomHeatingModeFeature)
	if roomFeature != nil {
		roomFeature.route.Store(nil)
	} else {
		heatingRoute = nil
	}
	if len(data.current.HvacSystemFunctionData) == 0 {
		if roomFeature != nil {
			if err := retainReadOnlySystemFunctionModes(roomFeature); err != nil {
				return losses, err
			}
		}
		return losses, withdrawModeUseCases(node, address, actor, withdrawals, entity.EntityType() == room)
	}
	if feature == nil {
		if err := node.AddServerFeature(address, "hvac"); err != nil {
			return losses, err
		}
		feature = serverFeature(entity, model.FeatureTypeTypeHvac)
	}
	if heatingRoute != nil {
		for i, current := range data.current.HvacSystemFunctionData {
			if *current.SystemFunctionId == heatingRoute.row.id {
				data.current.HvacSystemFunctionData[i].IsOperationModeIdChangeable = ptr(true)
			}
		}
	}
	if err := data.publish(feature); err != nil {
		return losses, err
	}
	if entity.EntityType() == dhw {
		id := *data.current.HvacSystemFunctionData[0].SystemFunctionId
		if err := publishDHWOverrun(feature, id, overrun, notifyCompletion); err != nil {
			return losses, err
		}
	}
	for _, support := range announcements {
		if _, err := node.RegisterUseCase(address, support); err != nil {
			return losses, err
		}
	}
	if err := withdrawModeUseCases(node, address, actor, withdrawals, entity.EntityType() == room && heatingRoute == nil); err != nil {
		return losses, err
	}
	if heatingRoute != nil {
		roomFeature.route.Store(heatingRoute)
		if err := publishRoomHeatingModeUseCase(node, address, true); err != nil {
			roomFeature.route.Store(nil)
			return losses, err
		}
	}
	return losses, nil
}

func withdrawModeUseCases(node *eebusfacade.OutputNode, address string, actor model.UseCaseActorType, withdrawals []model.UseCaseNameType, withdrawHeating bool) error {
	for _, name := range withdrawals {
		if err := node.WithdrawUseCase(address, actor, name); err != nil {
			return err
		}
	}
	if withdrawHeating {
		return publishRoomHeatingModeUseCase(node, address, false)
	}
	return nil
}

func retainReadOnlySystemFunctionModes(feature spineapi.FeatureLocalInterface) error {
	function := model.FunctionTypeHvacSystemFunctionListData
	current, ok := feature.DataCopy(function).(*model.HvacSystemFunctionListDataType)
	if !ok || current == nil {
		return nil
	}
	for i := range current.HvacSystemFunctionData {
		row := &current.HvacSystemFunctionData[i]
		if row.IsOperationModeIdChangeable != nil && *row.IsOperationModeIdChangeable {
			row.IsOperationModeIdChangeable = ptr(false)
			return writeData(feature, function, current)
		}
	}
	return nil
}

func monitoredModes(row systemRow, supportedElement string, current, supported semreg.Value) ([]model.HvacOperationModeDescriptionDataType, *model.HvacOperationModeIdType, []string) {
	var modes []model.HvacOperationModeDescriptionDataType
	var selected *model.HvacOperationModeIdType
	for index, mode := range modeNames {
		allowed := supported.Kind == semreg.ValueSymbols && slices.ContainsFunc(supported.Symbols, func(symbol semreg.Symbol) bool {
			return tokenMatches(&symbol, supportedElement, mode)
		})
		if !allowed {
			continue
		}
		id := modeID(row, index)
		modes = append(modes, model.HvacOperationModeDescriptionDataType{OperationModeId: &id, OperationModeType: &mode})
		if current.Kind == semreg.ValueSymbol && tokenMatches(current.Symbol, row.mode.element, mode) {
			selected = &id
		}
	}
	var losses []string
	if selected == nil {
		losses = append(losses, row.mode.element)
	}
	if len(modes) < 2 {
		losses = append(losses, supportedElement)
	}
	return modes, selected, losses
}

func (data *monitoredSystemFunctions) add(row systemRow, modes []model.HvacOperationModeDescriptionDataType, current *model.HvacOperationModeIdType) {
	id := row.id
	ids := make([]model.HvacOperationModeIdType, 0, len(modes))
	for _, mode := range modes {
		ids = append(ids, *mode.OperationModeId)
	}
	data.descriptions.HvacSystemFunctionDescriptionData = append(data.descriptions.HvacSystemFunctionDescriptionData, model.HvacSystemFunctionDescriptionDataType{
		SystemFunctionId: &id, SystemFunctionType: ptr(row.systemFunction),
	})
	data.modes.HvacOperationModeDescriptionData = append(data.modes.HvacOperationModeDescriptionData, modes...)
	data.relations.HvacSystemFunctionOperationModeRelationData = append(data.relations.HvacSystemFunctionOperationModeRelationData, model.HvacSystemFunctionOperationModeRelationDataType{
		SystemFunctionId: &id, OperationModeId: ids,
	})
	data.current.HvacSystemFunctionData = append(data.current.HvacSystemFunctionData, model.HvacSystemFunctionDataType{
		SystemFunctionId: &id, CurrentOperationModeId: current, IsOperationModeIdChangeable: ptr(false),
	})
}

func (data *monitoredSystemFunctions) publish(feature spineapi.FeatureLocalInterface) error {
	for _, entry := range []struct {
		function model.FunctionType
		value    any
	}{
		{model.FunctionTypeHvacSystemFunctionDescriptionListData, &data.descriptions},
		{model.FunctionTypeHvacOperationModeDescriptionListData, &data.modes},
		{model.FunctionTypeHvacSystemFunctionOperationModeRelationListData, &data.relations},
		{model.FunctionTypeHvacSystemFunctionListData, &data.current},
	} {
		if err := writeData(feature, entry.function, entry.value); err != nil {
			return err
		}
	}
	return nil
}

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
	return serveSystemFunctionModes(surface, address, facts, nil, DHWControls{}, notifyCompletion)
}

// ServeDHWSystemFunction publishes the circuit's observed modes and loading state, and its qualified configuration routes.
func ServeDHWSystemFunction(surface any, address string, facts []fact, controls DHWControls, notifyCompletion bool) ([]string, error) {
	return serveSystemFunctionModes(surface, address, facts, map[string]roomModeWrite{"thermal.mode.dhw": controls.Mode}, controls, notifyCompletion)
}

// ServeRoomModes publishes observed room modes and each current setting route.
func ServeRoomModes(surface any, address string, facts []fact, writes map[string]roomModeWrite) ([]string, error) {
	return serveSystemFunctionModes(surface, address, facts, writes, DHWControls{}, false)
}

func serveSystemFunctionModes(surface any, address string, facts []fact, writes map[string]roomModeWrite, dhwControls DHWControls, notifyCompletion bool) ([]string, error) {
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
	routes := roomModeRoutes{}
	for _, row := range systems {
		if row.entity != entity.EntityType() {
			continue
		}
		supported := row.mode.element + "_supported"
		currentValue, supportedValue := selected[row.mode.element].Value, selected[supported].Value
		scenarios, available := node.UseCaseScenarios(address, actor, row.monitoringUseCase)
		hasLoading := row.entity == dhw && overrun != "" && dhwControls.StartLoading != nil
		if !available && currentValue.Kind == "" && supportedValue.Kind == "" && !hasLoading {
			continue
		}
		modes, current, gaps := monitoredModes(row, supported, currentValue, supportedValue)
		losses = append(losses, gaps...)
		if len(gaps) != 0 {
			if available {
				withdrawals = append(withdrawals, row.monitoringUseCase)
			}
			if hasLoading {
				data.addDHWLoading(row, overrun)
			}
			continue
		}
		data.add(row, modes, current)
		if write := writes[row.mode.element]; write != nil {
			allowed := make(map[model.HvacOperationModeIdType]model.HvacOperationModeTypeType, len(modes))
			for _, mode := range modes {
				allowed[*mode.OperationModeId] = *mode.OperationModeType
			}
			routes[row.id] = roomModeRoute{row: row, modes: allowed, write: write}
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
	if feature == nil && len(data.current.HvacSystemFunctionData) != 0 {
		newFeature, err := newRoomModeFeature(entity)
		if err != nil {
			return losses, err
		}
		feature = newFeature
	}
	roomFeature, _ := feature.(*roomModeFeature)
	if roomFeature != nil {
		roomFeature.routes.Store(nil)
		roomFeature.overrunControl.Store(nil)
		roomFeature.overrunPublished.Store(false)
	} else {
		clear(routes)
	}
	if len(data.current.HvacSystemFunctionData) == 0 {
		if entity.EntityType() == dhw {
			if err := publishDHWConfiguration(node, address, actor, nil); err != nil {
				return losses, err
			}
		}
		if roomFeature != nil {
			if err := retainReadOnlySystemFunctionModes(roomFeature); err != nil {
				return losses, err
			}
		}
		return losses, withdrawModeUseCases(node, address, actor, withdrawals, routes)
	}
	if feature == nil {
		if err := node.AddServerFeature(address, "hvac"); err != nil {
			return losses, err
		}
		feature = serverFeature(entity, model.FeatureTypeTypeHvac)
	}
	for i, current := range data.current.HvacSystemFunctionData {
		if _, writable := routes[*current.SystemFunctionId]; writable {
			data.current.HvacSystemFunctionData[i].IsOperationModeIdChangeable = ptr(true)
		}
	}
	if err := data.publish(feature); err != nil {
		return losses, err
	}
	var dhwScenarios []model.UseCaseScenarioSupportType
	var control *dhwOverrunControl
	if entity.EntityType() == dhw {
		id := *data.current.HvacSystemFunctionData[0].SystemFunctionId
		dhwScenarios = dhwConfigurationScenarios(routes[id].write != nil, overrun, dhwControls)
		if roomFeature == nil {
			dhwScenarios = nil
		}
		if slices.Contains(dhwScenarios, 2) || slices.Contains(dhwScenarios, 3) {
			control = &dhwOverrunControl{start: dhwControls.StartLoading, stop: dhwControls.StopLoading}
		}
		if err := publishDHWOverrun(feature, id, overrun, notifyCompletion, control != nil); err != nil {
			return losses, err
		}
	}
	for _, support := range announcements {
		if _, err := node.RegisterUseCase(address, support); err != nil {
			return losses, err
		}
	}
	if entity.EntityType() == dhw {
		if err := publishDHWConfiguration(node, address, actor, dhwScenarios); err != nil {
			return losses, err
		}
	}
	if err := withdrawModeUseCases(node, address, actor, withdrawals, routes); err != nil {
		return losses, err
	}
	if entity.EntityType() == dhw && roomFeature != nil {
		roomFeature.overrunPublished.Store(overrun != "")
		roomFeature.overrunControl.Store(control)
	}
	if len(routes) != 0 {
		roomFeature.routes.Store(&routes)
		for _, row := range systems {
			if _, available := routes[row.id]; row.entity == room && entity.EntityType() == room && available {
				if err := publishRoomModeUseCase(node, address, actor, roomModeUseCase(row), true); err != nil {
					roomFeature.routes.Store(nil)
					return losses, err
				}
			}
		}
	}
	return losses, nil
}

func withdrawModeUseCases(node *eebusfacade.OutputNode, address string, actor model.UseCaseActorType, withdrawals []model.UseCaseNameType, routes roomModeRoutes) error {
	for _, name := range withdrawals {
		if err := node.WithdrawUseCase(address, actor, name); err != nil {
			return err
		}
	}
	for _, row := range systems {
		if _, available := routes[row.id]; row.entity == room && model.UseCaseActorType(row.entity) == actor && !available {
			if err := publishRoomModeUseCase(node, address, actor, roomModeUseCase(row), false); err != nil {
				return err
			}
		}
	}
	return nil
}

func retainReadOnlySystemFunctionModes(feature spineapi.FeatureLocalInterface) error {
	function := model.FunctionTypeHvacSystemFunctionListData
	current, ok := feature.DataCopy(function).(*model.HvacSystemFunctionListDataType)
	if !ok || current == nil {
		return nil
	}
	changed := false
	for i := range current.HvacSystemFunctionData {
		row := &current.HvacSystemFunctionData[i]
		if row.IsOperationModeIdChangeable != nil && *row.IsOperationModeIdChangeable {
			row.IsOperationModeIdChangeable = ptr(false)
			changed = true
		}
	}
	if changed {
		return writeData(feature, function, current)
	}
	return nil
}

func roomModeUseCase(row systemRow) model.UseCaseNameType {
	if row.systemFunction == model.HvacSystemFunctionTypeTypeCooling {
		return model.UseCaseNameTypeConfigurationOfRoomCoolingSystemFunction
	}
	return model.UseCaseNameTypeConfigurationOfRoomHeatingSystemFunction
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

func (data *monitoredSystemFunctions) addDHWLoading(row systemRow, status model.HvacOverrunStatusType) {
	id := row.id
	data.descriptions.HvacSystemFunctionDescriptionData = append(data.descriptions.HvacSystemFunctionDescriptionData, model.HvacSystemFunctionDescriptionDataType{
		SystemFunctionId: &id, SystemFunctionType: ptr(row.systemFunction),
	})
	data.current.HvacSystemFunctionData = append(data.current.HvacSystemFunctionData, model.HvacSystemFunctionDataType{
		SystemFunctionId: &id, IsOverrunActive: ptr(overrunIsActive(status)),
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

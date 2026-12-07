package heating

import (
	"errors"
	"fmt"
	"maps"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func attachSettings(entity spineapi.EntityLocalInterface) (*settings, error) {
	if feature := serverFeature(entity, model.FeatureTypeTypeHvac); feature != nil {
		existing, ok := feature.(*heatingFeature)
		if !ok {
			return nil, errors.New("existing HVAC server belongs to another use case")
		}
		state := existing.settings
		if setpoint := serverFeature(entity, model.FeatureTypeTypeSetpoint); setpoint == nil {
			// Withdrawal detaches the feature without removing its data or callback.
			entity.AddFeature(state.setpoint)
		} else if setpoint != state.setpoint {
			return nil, errors.New("existing Setpoint server belongs to another use case")
		}
		return state, nil
	}
	if serverFeature(entity, model.FeatureTypeTypeSetpoint) != nil {
		return nil, errors.New("existing Setpoint server belongs to another use case")
	}
	state := &settings{entity: entity, facts: map[string]fact{}}
	state.hvac = state.feature(model.FeatureTypeTypeHvac)
	for _, function := range []model.FunctionType{
		model.FunctionTypeHvacSystemFunctionDescriptionListData,
		model.FunctionTypeHvacOperationModeDescriptionListData,
		model.FunctionTypeHvacSystemFunctionOperationModeRelationListData,
		model.FunctionTypeHvacSystemFunctionSetPointRelationListData,
	} {
		state.hvac.AddFunctionType(function, true, false)
	}
	state.hvac.AddFunctionType(model.FunctionTypeHvacSystemFunctionListData, true, true)
	if err := state.hvac.AddWriteApprovalCallback(state.onMode); err != nil {
		return nil, err
	}
	entity.AddFeature(state.hvac)

	state.setpoint = state.feature(model.FeatureTypeTypeSetpoint)
	state.setpoint.AddFunctionType(model.FunctionTypeSetpointDescriptionListData, true, false)
	state.setpoint.AddFunctionType(model.FunctionTypeSetpointConstraintsListData, true, false)
	state.setpoint.AddFunctionType(model.FunctionTypeSetpointListData, true, true)
	if err := state.setpoint.AddWriteApprovalCallback(state.onSetpoint); err != nil {
		return nil, err
	}
	entity.AddFeature(state.setpoint)
	return state, nil
}

func (state *settings) feature(kind model.FeatureTypeType) *heatingFeature {
	feature := spine.NewFeatureLocal(state.entity.NextFeatureId(), state.entity, kind, model.RoleTypeServer)
	return &heatingFeature{FeatureLocal: feature, settings: state}
}

func (state *settings) publish(current map[string]fact, owner route) ([]string, error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	maps.Copy(state.facts, current)
	state.owner = owner

	var losses []string
	var clearSetpoint, clearMode bool
	setpoints := &model.SetpointListDataType{}
	setpointDescriptions := &model.SetpointDescriptionListDataType{}
	constraints := &model.SetpointConstraintsListDataType{}
	functions := &model.HvacSystemFunctionListDataType{}
	functionDescriptions := &model.HvacSystemFunctionDescriptionListDataType{}
	modeDescriptions := &model.HvacOperationModeDescriptionListDataType{}
	modeRelations := &model.HvacSystemFunctionOperationModeRelationListDataType{}

	for _, row := range systems {
		if row.entity != state.entity.EntityType() {
			continue
		}
		item, present := state.facts[row.setpoint.element]
		setpointChangeable := state.advertised(row.setpoint)
		if present || setpointChangeable {
			losses = append(losses, row.setpoint.element+" mode relation")
			entry := model.SetpointDataType{
				SetpointId: ptr(model.SetpointIdType(row.id)), Value: inCelsius(item.Value), IsSetpointChangeable: &setpointChangeable,
			}
			if entry.Value == nil {
				losses = append(losses, row.setpoint.element)
				clearSetpoint = true
			}
			setpoints.SetpointData = append(setpoints.SetpointData, entry)
			setpointDescriptions.SetpointDescriptionData = append(setpointDescriptions.SetpointDescriptionData, state.setpointDescription(row, entry.SetpointId))
			bounds := state.bounds(row, entry.SetpointId)
			if bounds.SetpointRangeMin == nil || bounds.SetpointRangeMax == nil {
				losses = append(losses, fmt.Sprintf("%s (%s) range", row.setpoint.element, row.dimension))
			}
			constraints.SetpointConstraintsData = append(constraints.SetpointConstraintsData, bounds)
		}

		item, present = state.facts[row.mode.element]
		modeChangeable := state.advertised(row.mode)
		if !present && !modeChangeable {
			continue
		}
		modes := state.modes(row)
		var currentMode *model.HvacOperationModeIdType
		var ids []model.HvacOperationModeIdType
		for id, mode := range modeNames {
			if !modes[id] {
				continue
			}
			wire := modeID(row, id)
			ids = append(ids, wire)
			modeDescriptions.HvacOperationModeDescriptionData = append(modeDescriptions.HvacOperationModeDescriptionData,
				model.HvacOperationModeDescriptionDataType{OperationModeId: &wire, OperationModeType: &mode})
			if tokenMatches(item.Value.Symbol, row.mode.element, mode) && item.Value.Kind == semreg.ValueSymbol {
				currentMode = &wire
			}
		}
		if currentMode == nil {
			losses = append(losses, modeLoss(row, item.Value))
			clearMode = true
		}
		if len(ids) < 2 {
			losses = append(losses, row.mode.element+" supported modes")
		}
		functions.HvacSystemFunctionData = append(functions.HvacSystemFunctionData, model.HvacSystemFunctionDataType{
			SystemFunctionId: &row.id, CurrentOperationModeId: currentMode, IsOperationModeIdChangeable: &modeChangeable,
		})
		functionDescriptions.HvacSystemFunctionDescriptionData = append(functionDescriptions.HvacSystemFunctionDescriptionData,
			model.HvacSystemFunctionDescriptionDataType{SystemFunctionId: &row.id, SystemFunctionType: &row.systemFunction})
		modeRelations.HvacSystemFunctionOperationModeRelationData = append(modeRelations.HvacSystemFunctionOperationModeRelationData,
			model.HvacSystemFunctionOperationModeRelationDataType{SystemFunctionId: &row.id, OperationModeId: ids})
	}

	for _, update := range []struct {
		feature  *heatingFeature
		function model.FunctionType
		data     any
		full     bool
	}{
		{state.setpoint, model.FunctionTypeSetpointDescriptionListData, setpointDescriptions, false},
		{state.setpoint, model.FunctionTypeSetpointConstraintsListData, constraints, false},
		{state.setpoint, model.FunctionTypeSetpointListData, setpoints, clearSetpoint},
		{state.hvac, model.FunctionTypeHvacSystemFunctionDescriptionListData, functionDescriptions, false},
		{state.hvac, model.FunctionTypeHvacOperationModeDescriptionListData, modeDescriptions, false},
		{state.hvac, model.FunctionTypeHvacSystemFunctionOperationModeRelationListData, modeRelations, false},
		{state.hvac, model.FunctionTypeHvacSystemFunctionSetPointRelationListData, &model.HvacSystemFunctionSetpointRelationListDataType{}, false},
		{state.hvac, model.FunctionTypeHvacSystemFunctionListData, functions, clearMode},
	} {
		if update.full {
			if !equalData(update.feature, update.function, update.data) {
				update.feature.SetData(update.function, update.data)
			}
			continue
		}
		if err := writeData(update.feature, update.function, update.data); err != nil {
			return losses, err
		}
	}
	return losses, nil
}

func (state *settings) setpointDescription(row systemRow, id *model.SetpointIdType) model.SetpointDescriptionDataType {
	scope := roomTemperature
	element := "thermal.room.measurement_air_temperature"
	if row.entity == dhw {
		scope = dhwTemperature
		element = "thermal.measurement.dhw_temperature"
	}
	description := model.SetpointDescriptionDataType{
		SetpointId: id, ScopeType: &scope, Unit: ptr(celsius), SetpointType: ptr(model.SetpointTypeTypeValueAbsolute),
	}
	if _, present := state.facts[element]; present {
		description.MeasurementId = ptr(model.MeasurementIdType(1))
	}
	return description
}

func (state *settings) bounds(row systemRow, id *model.SetpointIdType) model.SetpointConstraintsDataType {
	return model.SetpointConstraintsDataType{
		SetpointId: id, SetpointRangeMin: inCelsius(state.facts[row.minimum].Value),
		SetpointRangeMax: inCelsius(state.facts[row.maximum].Value),
	}
}

func (state *settings) modes(row systemRow) [len(modeNames)]bool {
	if row.entity == room {
		return [len(modeNames)]bool{true, true, true, true}
	}
	allowed := [len(modeNames)]bool{}
	supported := state.facts[dhwSupported].Value
	current := state.facts[row.mode.element].Value
	for index, mode := range modeNames {
		if supported.Kind == semreg.ValueSymbols {
			for _, candidate := range supported.Symbols {
				allowed[index] = allowed[index] || tokenMatches(&candidate, dhwSupported, mode)
			}
		} else if current.Kind == semreg.ValueSymbol && tokenMatches(current.Symbol, row.mode.element, mode) {
			allowed[index] = true
		}
	}
	return allowed
}

func modeID(row systemRow, index int) model.HvacOperationModeIdType {
	return model.HvacOperationModeIdType((int(row.id)-1)*len(modeNames) + index + 1)
}

func tokenMatches(symbol *semreg.Symbol, element string, mode model.HvacOperationModeTypeType) bool {
	return symbol != nil && symbol.Known && symbol.Namespace == semreg.DefinitionID(element) && symbol.Token == string(mode)
}

func modeLoss(row systemRow, value semreg.Value) string {
	if row.entity == dhw && value.Kind == semreg.ValueSymbol && value.Symbol != nil && value.Symbol.Known &&
		value.Symbol.Namespace == semreg.DefinitionID(row.mode.element) {
		switch value.Symbol.Token {
		case "manual", "timed", "vacation":
			return row.mode.element + "." + value.Symbol.Token
		}
	}
	return row.mode.element
}

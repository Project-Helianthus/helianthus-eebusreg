package inbound

import (
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func phaseCurrentRow(useCase model.UseCaseNameType, specialization string, argument semreg.DefinitionID, category model.LoadControlCategoryType, scope model.ScopeTypeType) CommandRow {
	return CommandRow{UseCase: useCase, Scenario: 1, Feature: model.FeatureTypeTypeLoadControl,
		Function: model.FunctionTypeLoadControlLimitListData, Description: model.FunctionTypeLoadControlLimitDescriptionListData,
		Specialization: specialization, CaseArgument: argument, Unit: model.UnitOfMeasurementTypeA, LimitCategory: category, Scope: scope}
}

// MatchesPhaseLimit joins a limit with its electrical phase through the measurement identifier.
func (row CommandRow) MatchesPhaseLimit(description model.LoadControlLimitDescriptionDataType, parameter model.ElectricalConnectionParameterDescriptionDataType, phase model.ElectricalConnectionPhaseNameType) bool {
	return row.Function == model.FunctionTypeLoadControlLimitListData &&
		description.LimitId != nil && equalPointer(description.LimitType, model.LoadControlLimitTypeTypeMaxValueLimit) &&
		equalPointer(description.LimitCategory, row.LimitCategory) && equalPointer(description.ScopeType, row.Scope) &&
		equalPointer(description.Unit, row.Unit) &&
		description.MeasurementId != nil && equalPointer(parameter.MeasurementId, *description.MeasurementId) &&
		len(phaseMembers(phase)) == 1 && equalPointer(parameter.AcMeasuredPhases, phase)
}

func equalPointer[T comparable](value *T, want T) bool {
	return value != nil && *value == want
}

// PhaseLimitWrite sets a limit when value is present and deactivates it when value is nil.
func PhaseLimitWrite(limit model.LoadControlLimitIdType, value *model.ScaledNumberType) model.CmdType {
	active := value != nil
	function := model.FunctionTypeLoadControlLimitListData
	return model.CmdType{
		Function: &function,
		Filter:   []model.FilterType{*model.NewFilterTypePartial()},
		LoadControlLimitListData: &model.LoadControlLimitListDataType{LoadControlLimitData: []model.LoadControlLimitDataType{{
			LimitId: &limit, IsLimitActive: &active, Value: value,
		}}},
	}
}

// ReadPhaseLimit returns the limit only when its identifier occurs once in the observed list.
func ReadPhaseLimit(observed model.LoadControlLimitListDataType, limit model.LoadControlLimitIdType) (model.LoadControlLimitDataType, bool) {
	var result model.LoadControlLimitDataType
	matches := 0
	for _, entry := range observed.LoadControlLimitData {
		if equalPointer(entry.LimitId, limit) {
			result = entry
			matches++
		}
	}
	return result, matches == 1
}

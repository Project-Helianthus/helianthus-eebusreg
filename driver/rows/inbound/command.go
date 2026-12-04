package inbound

import (
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

// CommandRow describes the addressed SPINE function and native selector for one operation.
type CommandRow struct {
	UseCase        model.UseCaseNameType
	Scenario       uint
	Feature        model.FeatureTypeType
	Function       model.FunctionType
	Description    model.FunctionType
	Specialization string
	CaseArgument   semreg.DefinitionID
	Unit           model.UnitOfMeasurementType
	LimitCategory  model.LoadControlCategoryType
	Scope          model.ScopeTypeType
	SeriesType     model.TimeSeriesTypeType
}

// SelectCommand returns a row only for an offered scenario and its exact operation argument.
func SelectCommand(operation semreg.DefinitionID, paired bool, useCase model.UseCaseNameType, scenarios []uint, argument semreg.DefinitionID) (CommandRow, bool) {
	if !paired {
		return CommandRow{}, false
	}
	row, ok := commandRows[operation]
	if !ok || row.UseCase != useCase || !slices.Contains(scenarios, row.Scenario) || row.CaseArgument != argument {
		return CommandRow{}, false
	}
	return row, true
}

var commandRows = map[semreg.DefinitionID]CommandRow{
	"evse.operation.set_allocated_current_phase": phaseCurrentRow(
		model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment, "LoadControlLimit_OverloadProtection",
		"evse.limit.allocated_current_phase", "obligation", "overloadProtection"),
	"evse.operation.set_recommended_current_phase": phaseCurrentRow(
		model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging, "LoadControlLimit_SelfConsumptionOptimization",
		"evse.limit.recommended_current_phase", "recommendation", "selfConsumption"),
	"energy.operation.modify_series_slot":   maximumSeriesRow,
	"energy.operation.write_incentive_slot": incentiveRow,
}

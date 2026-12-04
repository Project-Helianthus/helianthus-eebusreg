package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestCurrentCommandsTargetDifferentPhaseLimitInstances(t *testing.T) {
	phase := model.ElectricalConnectionPhaseNameTypeB
	measurement := model.MeasurementIdType(13)
	parameter := model.ElectricalConnectionParameterDescriptionDataType{MeasurementId: &measurement, AcMeasuredPhases: &phase}
	for _, tc := range []struct {
		operation, argument semreg.DefinitionID
		useCase             model.UseCaseNameType
		id                  model.LoadControlLimitIdType
		category            model.LoadControlCategoryType
		scope               model.ScopeTypeType
	}{
		{"evse.operation.set_allocated_current_phase", "evse.limit.allocated_current_phase", model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment, 7, "obligation", "overloadProtection"},
		{"evse.operation.set_recommended_current_phase", "evse.limit.recommended_current_phase", model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging, 8, "recommendation", "selfConsumption"},
	} {
		row, ok := SelectCommand(tc.operation, true, tc.useCase, []uint{1}, tc.argument)
		if !ok || row.Feature != model.FeatureTypeTypeLoadControl || row.Function != model.FunctionTypeLoadControlLimitListData {
			t.Fatalf("%s route = %+v, %v", tc.operation, row, ok)
		}
		description := model.LoadControlLimitDescriptionDataType{
			LimitId: &tc.id, LimitType: pointer(model.LoadControlLimitTypeTypeMaxValueLimit),
			LimitCategory: &tc.category, ScopeType: &tc.scope, MeasurementId: &measurement, Unit: pointer(model.UnitOfMeasurementTypeA),
		}
		if !row.MatchesPhaseLimit(description, parameter, phase) {
			t.Fatal("expected phase limit did not match")
		}
		for name, mutate := range map[string]func(*model.LoadControlLimitDescriptionDataType, *model.ElectricalConnectionParameterDescriptionDataType){
			"id": func(d *model.LoadControlLimitDescriptionDataType, _ *model.ElectricalConnectionParameterDescriptionDataType) {
				d.LimitId = nil
			},
			"type": func(d *model.LoadControlLimitDescriptionDataType, _ *model.ElectricalConnectionParameterDescriptionDataType) {
				d.LimitType = pointer(model.LoadControlLimitTypeType("minValueLimit"))
			},
			"category": func(d *model.LoadControlLimitDescriptionDataType, _ *model.ElectricalConnectionParameterDescriptionDataType) {
				d.LimitCategory = pointer(model.LoadControlCategoryType("other"))
			},
			"scope": func(d *model.LoadControlLimitDescriptionDataType, _ *model.ElectricalConnectionParameterDescriptionDataType) {
				d.ScopeType = pointer(model.ScopeTypeType("other"))
			},
			"unit": func(d *model.LoadControlLimitDescriptionDataType, _ *model.ElectricalConnectionParameterDescriptionDataType) {
				d.Unit = pointer(model.UnitOfMeasurementTypeW)
			},
			"measurement": func(_ *model.LoadControlLimitDescriptionDataType, p *model.ElectricalConnectionParameterDescriptionDataType) {
				p.MeasurementId = pointer(model.MeasurementIdType(14))
			},
			"phase": func(_ *model.LoadControlLimitDescriptionDataType, p *model.ElectricalConnectionParameterDescriptionDataType) {
				p.AcMeasuredPhases = pointer(model.ElectricalConnectionPhaseNameTypeC)
			},
		} {
			d, p := description, parameter
			mutate(&d, &p)
			if row.MatchesPhaseLimit(d, p, phase) {
				t.Fatalf("accepted a different %s", name)
			}
		}
		write := PhaseLimitWrite(tc.id, model.NewScaledNumberType(10))
		data := *write.LoadControlLimitListData
		if observation, ok := ReadPhaseLimit(data, tc.id); !ok || !equalPointer(observation.IsLimitActive, true) ||
			observation.Value == nil || observation.Value.GetValue() != 10 {
			t.Fatalf("set readback = %+v, %v", observation, ok)
		}
		if _, ok := ReadPhaseLimit(data, 15-tc.id); ok {
			t.Fatal("wrong limit accepted")
		}
		inverse := PhaseLimitWrite(tc.id, nil)
		if observation, ok := ReadPhaseLimit(*inverse.LoadControlLimitListData, tc.id); !ok || !equalPointer(observation.IsLimitActive, false) || observation.Value != nil {
			t.Fatalf("inactive readback = %+v, %v", observation, ok)
		}
	}
}

package heating

import (
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestRoomHeatingSetpointRecordsKeepSharedModeMembership(t *testing.T) {
	index := slices.IndexFunc(systems, func(row systemRow) bool {
		return row.monitoringUseCase == model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction
	})
	row := systems[index]
	selector := func(id string) semreg.Value {
		return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: id}, Unit: "unit.one",
		}}
	}
	both := eebusfacade.RoomHeatingSetpoint{
		Selector: selector("2"), Value: temperature("29415", -2),
		Minimum: temperature("28315", -2), Maximum: temperature("30315", -2),
		Step: temperature("5", -1), Modes: []string{"auto", "eco", "on"},
	}
	automatic := eebusfacade.RoomHeatingSetpoint{
		Selector: selector("1"), Value: temperature("29315", -2),
		Minimum: temperature("28315", -2), Maximum: temperature("30315", -2),
		Modes: []string{"auto"},
	}
	supported := []string{"auto", "on", "off", "eco"}
	records := []eebusfacade.RoomHeatingSetpoint{both, automatic}
	result, ok := prepareRoomHeatingSetpoints(row, records, supported)
	if !ok {
		t.Fatal("two explicit records with a shared setpoint were not recognized")
	}
	if len(result.values.SetpointData) != 2 || *result.values.SetpointData[0].SetpointId != 1 ||
		*result.values.SetpointData[1].SetpointId != 2 || *result.values.SetpointData[1].Value.Number != 21 {
		t.Fatalf("incorrect native setpoint IDs and values: %+v", result.values)
	}
	for i, description := range result.descriptions.SetpointDescriptionData {
		if *description.SetpointId != model.SetpointIdType(i+1) || *description.MeasurementId != 1 {
			t.Fatalf("incorrect addressed description: %+v", description)
		}
	}
	step := result.constraints.SetpointConstraintsData[1].SetpointStepSize
	if step == nil || *step.Number != 5 || *step.Scale != -1 {
		t.Fatalf("step must convert without applying the absolute temperature offset: %+v", step)
	}
	relations := result.relations.HvacSystemFunctionSetpointRelationData
	if len(relations) != 3 || !slices.Equal(relations[0].SetpointId, []model.SetpointIdType{1, 2}) ||
		!slices.Equal(relations[1].SetpointId, []model.SetpointIdType{2}) ||
		!slices.Equal(relations[2].SetpointId, []model.SetpointIdType{2}) {
		t.Fatalf("incorrect mode associations: %+v", relations)
	}
	records[1].Modes = []string{"auto", "on"}
	if _, ok := prepareRoomHeatingSetpoints(row, records, supported); ok {
		t.Fatal("on mode associated with two setpoints was advertised")
	}
}

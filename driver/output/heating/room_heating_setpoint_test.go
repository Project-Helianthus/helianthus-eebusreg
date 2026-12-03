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
	both := eebusfacade.RoomSetpoint{
		Selector: selector("2"), Value: temperature("29415", -2),
		Minimum: temperature("28315", -2), Maximum: temperature("30315", -2),
		Step: temperature("5", -1), Modes: []string{"auto", "eco", "on"},
	}
	automatic := eebusfacade.RoomSetpoint{
		Selector: selector("1"), Value: temperature("29315", -2),
		Minimum: temperature("28315", -2), Maximum: temperature("30315", -2),
		Modes: []string{"auto"},
	}
	supported := []string{"auto", "on", "off", "eco"}
	records := []eebusfacade.RoomSetpoint{both, automatic}
	result, ok := prepareRoomSetpoints(row, records, supported, nil, "heating")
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
	if _, ok := prepareRoomSetpoints(row, records, supported, nil, "heating"); ok {
		t.Fatal("on mode associated with two setpoints was advertised")
	}
}

func TestRoomSetpointPublicationRollbackKeepsMonitoringAndClearsWrites(t *testing.T) {
	node := preparedNode(t)
	entity := outputEntity(node, "c")
	hvac, err := newRoomModeFeature(entity)
	if err != nil {
		t.Fatal(err)
	}
	setpoint, err := newRoomSetpointFeature(entity)
	if err != nil {
		t.Fatal(err)
	}
	monitoring := model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction
	if _, err := node.RegisterUseCase("c", eebusfacade.OutputUseCase{
		Actor: model.UseCaseActorTypeHVACRoom, Name: monitoring,
		Version: "1.0.0", Available: true, Scenarios: []model.UseCaseScenarioSupportType{1}, Features: []string{"hvac"},
	}); err != nil {
		t.Fatal(err)
	}
	names := map[model.UseCaseNameType]bool{}
	for _, row := range roomSetpointRows {
		names[row.name] = true
	}
	if _, err := updateRoomSetpointUseCases(node, "c", model.UseCaseActorTypeHVACRoom, eebusfacade.RoomSetpointCut{}, names); err != nil {
		t.Fatal(err)
	}
	if err := publishRoomSetpointData(hvac, setpoint, roomSetpoints{}); err != nil {
		t.Fatal(err)
	}
	setpoint.route.Store(&roomSetpointRoute{})
	if err := discardRoomSetpointData(node, "c", hvac, setpoint); err != nil {
		t.Fatal(err)
	}
	if setpoint.route.Load() != nil || hvac.setpointRelation.Load() ||
		serverFeature(entity, model.FeatureTypeTypeSetpoint) != nil {
		t.Fatal("rolled-back configuration retains a route, relationship, or Setpoint server")
	}
	for name := range names {
		if node.HasUseCaseSupport("c", model.UseCaseActorTypeHVACRoom, name) {
			t.Fatalf("rolled-back configuration remains announced: %s", name)
		}
	}
	if !node.HasUseCaseSupport("c", model.UseCaseActorTypeHVACRoom, monitoring) {
		t.Fatal("roll-back withdrew independent room monitoring")
	}
}

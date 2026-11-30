package ev

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestPhaseLimitRejectsValueOnlyPartialWrite(t *testing.T) {
	for _, row := range phaseLimits {
		t.Run(row.operation, func(t *testing.T) {
			node, entity := preparedVehicle(t)
			calls := 0
			owner := phaseLimitOwner(row, func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
				calls++
				return operations.Outcome{Reply: operations.ReplyACK}, nil
			})
			facts := []fact{
				quantity("evse.ac.current", "a", "8", 0, "unit.ampere"),
				{Element: row.field + "_active", Phase: "a", Assertion: semreg.AssertionObserved,
					Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}},
			}
			if _, err := Serve(node, "b", "a", facts, owner); err != nil {
				t.Fatal(err)
			}
			feature, ok := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeLoadControl, model.RoleTypeServer).(*phaseLimitFeature)
			if !ok {
				t.Fatal("missing LoadControl server")
			}
			data := readFeature(t, entity, model.FeatureTypeTypeLoadControl,
				model.CmdType{LoadControlLimitListData: &model.LoadControlLimitListDataType{}}).LoadControlLimitListData
			if data == nil || len(data.LoadControlLimitData) != 1 {
				t.Fatalf("expected one phase limit, got %+v", data)
			}
			limit := data.LoadControlLimitData[0]
			if limit.LimitId == nil || limit.IsLimitActive == nil || *limit.IsLimitActive ||
				limit.IsLimitChangeable == nil || !*limit.IsLimitChangeable {
				t.Fatalf("expected an inactive, writable phase limit, got %+v", limit)
			}
			remote := spine.NewDeviceRemote(entity.Device(), "synthetic-limit-peer", &readingPeer{})
			remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
				DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType("synthetic-limit-peer"))},
			})
			actor := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
			client := spine.NewFeatureRemote(1, actor, model.FeatureTypeTypeLoadControl, model.RoleTypeClient)
			actor.AddFeature(client)
			remote.AddEntity(actor)
			if err := entity.Device().BindingManager().AddBinding(remote, model.BindingManagementRequestCallType{
				ClientAddress: client.Address(), ServerAddress: feature.Address(), ServerFeatureType: ptr(model.FeatureTypeTypeLoadControl),
			}); err != nil {
				t.Fatal(err)
			}
			result := feature.write(&spineapi.Message{
				EntityRemote: actor, FeatureRemote: client, FilterPartial: model.NewFilterTypePartial(),
				Cmd: model.CmdType{LoadControlLimitListData: &model.LoadControlLimitListDataType{
					LoadControlLimitData: []model.LoadControlLimitDataType{{LimitId: limit.LimitId,
						Value: &model.ScaledNumberType{Number: ptr(model.NumberType(6))}}},
				}},
			})
			if result.ErrorNumber != model.ErrorNumberTypeCommandRejected || calls != 0 {
				t.Fatalf("value-only partial write returned %v and invoked owner %d times", result, calls)
			}
		})
	}
}

func TestPhaseLimitMeasurementSurvivesEVCEMWithdrawal(t *testing.T) {
	for _, row := range phaseLimits {
		t.Run(row.operation, func(t *testing.T) {
			node, entity := preparedVehicle(t)
			owner := phaseLimitOwner(row, func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
				t.Fatal("publishing phase limits invoked the owner")
				return operations.Outcome{}, nil
			})
			facts := []fact{
				quantity("evse.ac.current", "a", "8", 0, "unit.ampere"),
				quantity(connectedPhasesElement, "", "1", 0, "unit.one"),
			}
			for i, update := range [][]fact{facts, {{Element: connectedPhasesElement}}} {
				// Supply admitted diagnosis scenarios to isolate feature ownership.
				ready := map[scenarioKey]bool{{row.useCase, 2}: true, {row.useCase, 3}: true}
				if _, err := publishVehicleFacts(node, "b", "a", update, owner, ready); err != nil {
					t.Fatal(err)
				}
				if _, err := publishUseCases(node, "b", ready); err != nil {
					t.Fatal(err)
				}
				assertSupport(t, entity, row.useCase, "1.0.1", []model.UseCaseScenarioSupportType{1, 2, 3})
				if i == 0 {
					assertSupport(t, entity, evcem, "1.0.1", []model.UseCaseScenarioSupportType{1})
				}
			}
			if node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, evcem) {
				t.Fatal("EVCEM still announced after the phase count became unknown")
			}
			limits := readFeature(t, entity, model.FeatureTypeTypeLoadControl, model.CmdType{
				LoadControlLimitDescriptionListData: &model.LoadControlLimitDescriptionListDataType{},
			}).LoadControlLimitDescriptionListData
			if limits == nil || len(limits.LoadControlLimitDescriptionData) != 1 || limits.LoadControlLimitDescriptionData[0].MeasurementId == nil {
				t.Fatalf("missing phase-limit measurement reference: %+v", limits)
			}
			id := *limits.LoadControlLimitDescriptionData[0].MeasurementId
			measurements := readFeature(t, entity, model.FeatureTypeTypeMeasurement,
				model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
			if measurements == nil || len(measurements.MeasurementData) != 1 {
				t.Fatalf("missing current measurement: %+v", measurements)
			}
			current := measurements.MeasurementData[0]
			if current.MeasurementId == nil || *current.MeasurementId != id || number(current.Value) != 8 {
				t.Fatalf("phase limit references measurement %d, got %+v", id, current)
			}
			parameters := readFeature(t, entity, model.FeatureTypeTypeElectricalConnection, model.CmdType{
				ElectricalConnectionParameterDescriptionListData: &model.ElectricalConnectionParameterDescriptionListDataType{},
			}).ElectricalConnectionParameterDescriptionListData
			mapped := phaseCurrentID(parameters, "a")
			if mapped == nil || *mapped != id {
				t.Fatalf("missing phase a mapping for measurement %d: %+v", id, parameters)
			}
		})
	}
}

func phaseLimitOwner(row phaseLimitRow, write func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)) routes {
	resource := semreg.ResourceID("fixture-phase-a")
	service := semreg.ServiceInstanceID("fixture-phase-service")
	return routes{
		Phases: map[string]string{"a": string(resource)},
		Settings: map[string]setting{string(resource): {
			Write: write,
			Capture: operations.Capture{Snapshot: semreg.Snapshot{
				Services: []semreg.ServiceInstance{{InstanceID: service, Resource: &resource,
					Availability: semreg.AvailabilityAvailable, Qualification: semreg.QualificationQualified}},
				Capabilities: []semreg.CapabilityInstance{{Definition: evDefinition("evse.capability." + row.operation), ServiceInstance: service,
					Availability: semreg.AvailabilityAvailable, Qualification: semreg.QualificationQualified}},
			}},
		}},
	}
}

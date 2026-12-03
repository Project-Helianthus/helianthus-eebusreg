package eebusfacade

import (
	"strings"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestRemoteAggregateDirectionUsesCurrentAddressedConnection(t *testing.T) {
	tests := []struct {
		name        string
		entity      spinemodel.EntityTypeType
		actor       spinemodel.UseCaseActorType
		useCase     spinemodel.UseCaseNameType
		scope       spinemodel.ScopeTypeType
		observation string
	}{
		{"battery discharge", spinemodel.EntityTypeTypeBatterySystem, spinemodel.UseCaseActorTypeBatterySystem,
			spinemodel.UseCaseNameTypeVisualizationOfAggregatedBatteryData, spinemodel.ScopeTypeTypeDischarge, "energyDischarged"},
		{"photovoltaic yield", spinemodel.EntityTypeTypePVSystem, spinemodel.UseCaseActorTypePVSystem,
			spinemodel.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData, spinemodel.ScopeTypeTypeACYieldTotal, "yieldTotal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rig := newUseCaseRig(t, "aggregate direction", strings.Repeat("a", 40), 9, nil)
			entity := spine.NewEntityRemote(rig.peer, test.entity, []spinemodel.AddressEntityType{3})
			rig.peer.AddEntity(entity)
			measurement := spine.NewFeatureRemote(7, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
			electrical := spine.NewFeatureRemote(8, entity, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
			decoy := spine.NewFeatureRemote(9, entity, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
			entity.AddFeature(measurement)
			entity.AddFeature(electrical)
			entity.AddFeature(decoy)

			const descriptions = spinemodel.FunctionTypeMeasurementDescriptionListData
			const values = spinemodel.FunctionTypeMeasurementListData
			const connections = spinemodel.FunctionTypeElectricalConnectionDescriptionListData
			const parameters = spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData
			reply := spinemodel.CmdClassifierTypeReply
			notify := spinemodel.CmdClassifierTypeNotify
			send := func(feature spineapi.FeatureRemoteInterface, fn spinemodel.FunctionType, data any, classifier spinemodel.CmdClassifierType) {
				t.Helper()
				if _, err := feature.UpdateData(true, fn, data, nil, nil); err != nil {
					t.Fatalf("retain %s: %v", fn, err)
				}
				event := addressedUseCaseEvent(rig.ski, rig.peer, entity, fn, data, classifier)
				event.Feature = feature
				rig.publishDirect(t, event)
			}
			announce := func() {
				data := &spinemodel.NodeManagementUseCaseDataType{}
				data.AddUseCaseSupport(*measurement.Address(), test.actor, test.useCase, "1.0.0", "RC1", true, []spinemodel.UseCaseScenarioSupportType{3})
				rig.publishDirect(t, rig.useCaseEvent(data, reply))
				send(measurement, descriptions, &spinemodel.MeasurementDescriptionListDataType{
					MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
						useCaseDescription(4, spinemodel.MeasurementTypeTypeEnergy, test.scope, spinemodel.UnitOfMeasurementTypeWh),
					}}, reply)
				send(measurement, values, &spinemodel.MeasurementListDataType{
					MeasurementData: []spinemodel.MeasurementDataType{useCaseValue(4, -3, 0)}}, reply)
			}
			assertObservation := func(expected *AggregateDirection) {
				t.Helper()
				for _, observed := range rig.snapshot().Entities {
					observation, ok := observationNamed(observed, 3, test.observation, "")
					if !ok {
						continue
					}
					if observation.Stale || observation.Number != -3 || observation.Unit != "Wh" {
						t.Fatalf("native reading changed: %+v", observation)
					}
					if actual := observation.Direction; (actual == nil) != (expected == nil) ||
						(actual != nil && *actual != *expected) {
						t.Fatalf("direction = %+v, want %+v", actual, expected)
					}
					qualified := rig.useCases.qualifiedReadings(rig.observation(true)).AggregateEnergy
					if expected == nil || expected.PositiveDirection != "consume" {
						if len(qualified) != 0 {
							t.Fatalf("unqualified managed observations: %+v", qualified)
						}
					} else if len(qualified) != 1 || qualified[0].Field != test.observation ||
						qualified[0].Direction != *expected || qualified[0].ObservedAt != observation.Updated ||
						qualified[0].Carrier != observation.Source {
						t.Fatalf("managed observation lost source evidence: %+v", qualified)
					}
					return
				}
				t.Fatal("native aggregate reading missing")
			}
			connectionID := spinemodel.ElectricalConnectionIdType(2)
			parameterID := spinemodel.ElectricalConnectionParameterIdType(5)
			measurementID := spinemodel.MeasurementIdType(4)
			ac := spinemodel.ElectricalConnectionVoltageTypeTypeAc
			consume := spinemodel.EnergyDirectionTypeConsume
			produce := spinemodel.EnergyDirectionTypeProduce
			link := &spinemodel.ElectricalConnectionParameterDescriptionListDataType{
				ElectricalConnectionParameterDescriptionData: []spinemodel.ElectricalConnectionParameterDescriptionDataType{{
					ElectricalConnectionId: &connectionID, ParameterId: &parameterID, MeasurementId: &measurementID,
				}}}
			connection := func(direction *spinemodel.EnergyDirectionType) *spinemodel.ElectricalConnectionDescriptionListDataType {
				return &spinemodel.ElectricalConnectionDescriptionListDataType{ElectricalConnectionDescriptionData: []spinemodel.ElectricalConnectionDescriptionDataType{{
					ElectricalConnectionId: &connectionID, PowerSupplyType: &ac, PositiveEnergyDirection: direction,
				}}}
			}

			announce()
			assertObservation(nil)
			send(electrical, parameters, link, reply)
			send(decoy, connections, connection(&consume), reply)
			assertObservation(nil)
			send(electrical, connections, connection(&consume), reply)
			expected := &AggregateDirection{Session: 1, MeasurementFeature: 7, MeasurementID: 4, ElectricalFeature: 8,
				ConnectionID: 2, ParameterID: 5, Coefficient: -3, PositiveDirection: "consume"}
			assertObservation(expected)
			send(decoy, parameters, link, notify)
			assertObservation(nil)
			send(decoy, parameters, &spinemodel.ElectricalConnectionParameterDescriptionListDataType{}, notify)
			partial := spinemodel.NewFilterTypePartial()
			partial.ElectricalConnectionDescriptionListDataSelectors = &spinemodel.ElectricalConnectionDescriptionListDataSelectorsType{
				ElectricalConnectionId: &connectionID,
			}
			changed := connection(&produce)
			if _, err := electrical.UpdateData(true, connections, changed, partial, nil); err != nil {
				t.Fatalf("partial direction update: %v", err)
			}
			assertObservation(expected)
			event := addressedUseCaseEvent(rig.ski, rig.peer, entity, connections, changed, notify)
			event.Feature, event.FilterPartial = electrical, partial
			// SPINE applies state before its application handlers consume queued events.
			if _, err := electrical.UpdateData(true, connections, connection(&consume), partial, nil); err != nil {
				t.Fatalf("advance native state before delivery: %v", err)
			}
			rig.publishDirect(t, event)
			expected.PositiveDirection = "produce"
			assertObservation(expected)
			event.Data = connection(&consume)
			rig.publishDirect(t, event)
			expected.PositiveDirection = "consume"
			assertObservation(expected)
			send(electrical, connections, connection(&produce), notify)
			expected.PositiveDirection = "produce"
			deleteDirection := &spinemodel.FilterType{
				CmdControl: &spinemodel.CmdControlType{Delete: &spinemodel.ElementTagType{}},
				ElectricalConnectionDescriptionListDataSelectors: partial.ElectricalConnectionDescriptionListDataSelectors,
				ElectricalConnectionDescriptionDataElements: &spinemodel.ElectricalConnectionDescriptionDataElementsType{
					PositiveEnergyDirection: &spinemodel.ElementTagType{},
				},
			}
			cleared := &spinemodel.ElectricalConnectionDescriptionListDataType{}
			if _, err := electrical.UpdateData(true, connections, cleared, nil, deleteDirection); err != nil {
				t.Fatalf("delete direction from matching connection: %v", err)
			}
			assertObservation(expected)
			event = addressedUseCaseEvent(rig.ski, rig.peer, entity, connections, cleared, notify)
			event.Feature, event.FilterDelete = electrical, deleteDirection
			rig.publishDirect(t, event)
			expected.PositiveDirection = "consume"
			expected.DirectionDefaulted = true
			assertObservation(expected)
			send(electrical, connections, connection(&consume), notify)
			expected.DirectionDefaulted = false
			assertObservation(expected)

			rig.sessions.set(10, true)
			announce()
			assertObservation(nil)
			send(electrical, parameters, link, reply)
			assertObservation(nil)
			send(electrical, connections, connection(&consume), reply)
			expected.Session = 10
			assertObservation(expected)
			send(electrical, connections, &spinemodel.ElectricalConnectionDescriptionListDataType{}, notify)
			assertObservation(nil)
		})
	}
}

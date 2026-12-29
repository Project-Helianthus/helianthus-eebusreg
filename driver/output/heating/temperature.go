package heating

import (
	"errors"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

var temperatureUseCases = map[model.EntityTypeType]model.UseCaseNameType{
	room:    model.UseCaseNameTypeMonitoringOfRoomTemperature,
	dhw:     model.UseCaseNameTypeMonitoringOfDhwTemperature,
	outdoor: model.UseCaseNameTypeMonitoringOfOutdoorTemperature,
}

// ServeTemperature publishes only the read-only temperature use case on an existing heating entity.
// A terminal unit or heat generator reading is published on its sensor without a use case.
func ServeTemperature(surface any, address string, facts []fact) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil || (entity.EntityType() == room && !roomParent(entity)) {
		return nil, errors.New("existing heating hierarchy is unavailable")
	}
	kind := entity.EntityType()
	current := selectFacts(facts)
	for _, row := range sensorObservations {
		if item, present := current[row.element]; present && row.entity == kind {
			return serveSensorObservation(node, address, entity, row, item)
		}
	}
	name, ok := temperatureUseCases[kind]
	if !ok {
		return nil, errors.New("existing entity does not monitor temperature")
	}
	for _, row := range measurements {
		if row.entity != kind {
			continue
		}
		item := current[row.element]
		actor := model.UseCaseActorType(kind)
		if kind == outdoor {
			actor = model.UseCaseActorTypeOutdoorTemperatureSensor
		}
		if inCelsius(item.Value) == nil {
			if !node.HasUseCaseSupport(address, actor, name) {
				return []string{row.element}, nil
			}
			if _, err := publishMeasurement(entity, row, item); err != nil {
				return []string{row.element}, err
			}
			return []string{row.element}, node.WithdrawUseCase(address, actor, name)
		}
		if serverFeature(entity, model.FeatureTypeTypeMeasurement) == nil {
			if err := node.AddServerFeature(address, "measurement"); err != nil {
				return nil, err
			}
		}
		if _, err := publishMeasurement(entity, row, item); err != nil {
			return nil, err
		}
		if !node.HasUseCaseSupport(address, actor, name) {
			_, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
				Actor: actor, Name: name, Version: "1.0.0",
				SubRevision: model.UseCaseDocumentSubRevisionRelease, Available: true,
				Scenarios: []model.UseCaseScenarioSupportType{1}, Features: []string{"measurement"},
			})
			return nil, err
		}
		return nil, nil
	}
	return nil, errors.New("existing heating temperature mapping is unavailable")
}

// serveSensorObservation attaches the measurement on the first known value. A
// node announces an entity once, with the features it has then, so the sensor
// leaves the device and returns with its measurement: a peer that subscribed to
// the discovery before then learns the feature address.
func serveSensorObservation(node *eebusfacade.OutputNode, address string, entity spineapi.EntityLocalInterface, row measurementRow, item fact) ([]string, error) {
	if serverFeature(entity, model.FeatureTypeTypeMeasurement) == nil {
		if inCelsius(item.Value) == nil {
			return []string{row.element}, nil
		}
		device := entity.Device()
		device.RemoveEntity(entity)
		defer device.AddEntity(entity)
		if err := node.AddServerFeature(address, "measurement"); err != nil {
			return nil, err
		}
	}
	known, err := publishMeasurement(entity, row, item)
	if !known {
		return []string{row.element}, err
	}
	return nil, err
}

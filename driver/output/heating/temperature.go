package heating

import (
	"errors"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

var temperatureUseCases = map[model.EntityTypeType]model.UseCaseNameType{
	room:    model.UseCaseNameTypeMonitoringOfRoomTemperature,
	dhw:     model.UseCaseNameTypeMonitoringOfDhwTemperature,
	outdoor: model.UseCaseNameTypeMonitoringOfOutdoorTemperature,
}

// ServeTemperature publishes only the read-only temperature use case on an existing heating entity.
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
	name, ok := temperatureUseCases[kind]
	if !ok {
		return nil, errors.New("existing entity does not monitor temperature")
	}
	for _, row := range measurements {
		if row.entity != kind {
			continue
		}
		item := selectFacts(facts)[row.element]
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

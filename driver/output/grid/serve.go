package grid

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type fact = struct {
	Element     string
	Phase       string
	Value       semreg.Value
	Assertion   semreg.AssertionKind
	PassiveSign bool
}

// Serve publishes admitted facts on the grid connection or meter already
// added to the opaque output node. The caller resolves facts to that resource
// before serving and supplies an empty Phase for totals, a/b/c for phases and
// ab/bc/ca for line pairs. Values are in the direction of their catalog element;
// PassiveSign is not read.
// Omitted facts retain their previous values. An explicit unavailable value
// clears the reading at its supplied scope and reports the element as a loss.
func Serve(surface any, address, resourceKind string, facts []fact) ([]string, error) {
	kind := model.EntityTypeTypeGridConnectionPointOfPremises
	actor := model.UseCaseActorTypeGridConnectionPoint
	name := model.UseCaseNameTypeMonitoringOfGridConnectionPoint
	scenarios := gridScenarios
	rows := gridMeasurements
	features := []string{"measurement", "electrical connection"}
	switch resourceKind {
	case "resource.grid_connection":
		features = append(features, "device configuration")
	case "resource.meter":
		kind = model.EntityTypeTypeSubMeterElectricity
		actor = model.UseCaseActorTypeMonitoredUnit
		name = model.UseCaseNameTypeMonitoringOfPowerConsumption
		scenarios = meterScenarios
		rows = meterMeasurements
	default:
		return nil, errors.New("resource is neither a grid connection nor a meter")
	}
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}

	mutex, entities := outputEntities(node)
	mutex.Lock()
	entity := outputEntity(entities, address)
	mutex.Unlock()
	if entity == nil || entity.EntityType() != kind {
		return nil, errors.New("existing output entity does not match the resource kind")
	}

	if !node.HasUseCaseSupport(address, actor, name) {
		support := eebusfacade.OutputUseCase{
			Actor: actor, Name: name, Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
			Available: true, Features: features,
		}
		for _, scenario := range scenarios {
			support.Scenarios = append(support.Scenarios, scenario.number)
		}
		if _, err := node.RegisterUseCase(address, support); err != nil {
			return nil, err
		}
	}

	mutex.Lock()
	defer mutex.Unlock()
	if outputEntity(entities, address) != entity {
		return nil, errors.New("output entity changed during registration")
	}
	losses, err := publishMeasurements(entity, rows, facts)
	if err == nil && kind == model.EntityTypeTypeGridConnectionPointOfPremises {
		losses, err = publishFactor(entity, facts, losses)
	}
	slices.Sort(losses)
	return slices.Compact(losses), err
}

func outputEntities(node *eebusfacade.OutputNode) (*sync.Mutex, reflect.Value) {
	value := reflect.ValueOf(node).Elem()
	mutex := (*sync.Mutex)(unsafe.Pointer(value.FieldByName("mu").UnsafeAddr()))
	field := value.FieldByName("byLetter")
	return mutex, reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

func outputEntity(entities reflect.Value, address string) spineapi.EntityLocalInterface {
	entity := entities.MapIndex(reflect.ValueOf(address))
	if !entity.IsValid() {
		return nil
	}
	return entity.Interface().(spineapi.EntityLocalInterface)
}

func selected(facts []fact, element, phase string) (fact, bool) {
	var found fact
	for _, candidate := range facts {
		if candidate.Element == element && candidate.Phase == phase {
			if found.Element != "" {
				return fact{}, true
			}
			found = candidate
		}
	}
	return found, found.Element != ""
}

func serverFeature(entity spineapi.EntityLocalInterface, kind model.FeatureTypeType, functions ...model.FunctionType) spineapi.FeatureLocalInterface {
	feature := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
	for _, function := range functions {
		feature.AddFunctionType(function, true, false)
	}
	return feature
}

func ptr[T any](value T) *T { return &value }

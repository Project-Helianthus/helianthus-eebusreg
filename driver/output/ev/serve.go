package ev

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type fact = struct {
	Element   string
	Phase     string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

type factKey struct {
	element string
	phase   string
}

type scenarioKey struct {
	useCase model.UseCaseNameType
	number  model.UseCaseScenarioSupportType
}

func Serve(surface any, address, parent string, facts []fact) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	value := reflect.ValueOf(node).Elem()
	mutex := (*sync.Mutex)(unsafe.Pointer(value.FieldByName("mu").UnsafeAddr()))
	mutex.Lock()
	defer mutex.Unlock()

	field := value.FieldByName("byLetter")
	entities := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(map[string]spineapi.EntityLocalInterface)
	vehicle, evse := entities[address], entities[parent]
	if vehicle == nil || evse == nil || vehicle.EntityType() != model.EntityTypeTypeEV || evse.EntityType() != model.EntityTypeTypeEVSE {
		return nil, errors.New("existing EV entity and EVSE parent are required")
	}
	path, parentPath := vehicle.Address().Entity, evse.Address().Entity
	if len(path) != len(parentPath)+1 || !slices.Equal(path[:len(parentPath)], parentPath) {
		return nil, errors.New("existing EV is outside the named EVSE")
	}

	selected := make(map[factKey]fact, len(facts))
	for _, input := range facts {
		key := factKey{input.Element, input.Phase}
		if _, duplicate := selected[key]; duplicate {
			selected[key] = fact{}
			continue
		}
		selected[key] = input
	}
	ready := map[scenarioKey]bool{{evcc, 1}: true, {evcc, 8}: true}
	losses, err := publishMeasurements(vehicle, selected, ready)
	if err != nil {
		return losses, err
	}
	commissioningLosses, err := publishCommissioning(vehicle, selected, ready)
	losses = append(losses, commissioningLosses...)
	if err != nil {
		return losses, err
	}
	discoveryLosses := publishUseCases(vehicle, ready)
	losses = append(losses, discoveryLosses...)
	slices.Sort(losses)
	return slices.Compact(losses), nil
}

func publishUseCases(entity spineapi.EntityLocalInterface, ready map[scenarioKey]bool) []string {
	var losses []string
	for _, useCase := range useCases {
		var available []model.UseCaseScenarioSupportType
		mandatoryReady := true
		for _, scenario := range useCase.scenarios {
			if ready[scenarioKey{useCase.name, scenario.number}] {
				available = append(available, scenario.number)
				continue
			}
			mandatoryReady = mandatoryReady && scenario.obligation != mandatory
			losses = append(losses, fmt.Sprintf("%s scenario %d: %s", useCase.name, scenario.number, scenario.loss))
		}
		if mandatoryReady && (!useCase.atLeastOne || len(available) != 0) {
			entity.AddUseCaseSupport(model.UseCaseActorTypeEV, useCase.name, useCase.version, useCase.revision, true, available)
		} else if useCase.name == evcem && entity.HasUseCaseSupport(model.UseCaseActorTypeEV, evcem) {
			entity.RemoveUseCaseSupport(model.UseCaseActorTypeEV, evcem)
		}
	}
	return losses
}

func serverFeature(entity spineapi.EntityLocalInterface, kind model.FeatureTypeType, functions ...model.FunctionType) spineapi.FeatureLocalInterface {
	feature := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
	if feature == nil {
		feature = spine.NewFeatureLocal(entity.NextFeatureId(), entity, kind, model.RoleTypeServer)
		entity.AddFeature(feature)
	}
	for _, function := range functions {
		feature.AddFunctionType(function, true, false)
	}
	return feature
}

func writeData(feature spineapi.FeatureLocalInterface, function model.FunctionType, data any) error {
	if err := feature.UpdateData(function, data, nil, nil); err != nil {
		return fmt.Errorf("%s: %s", function, err.String())
	}
	return nil
}

func ptr[T any](value T) *T { return &value }

func localData[T any](feature spineapi.FeatureLocalInterface, function model.FunctionType) T {
	var data T
	if feature != nil {
		data, _ = spine.LocalFeatureDataCopyOfType[T](feature, function)
	}
	return data
}

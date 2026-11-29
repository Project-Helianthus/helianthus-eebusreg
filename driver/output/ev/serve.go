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

// Serve publishes admitted facts on an existing EV directly nested under the
// existing EVSE named by parent on the output node. Omitted facts retain their
// published values. Explicitly unknown facts clear previously published values
// at their supplied scope. Losses report facts or scenarios the leaf could not
// serve and can accompany successful publication.
//
// See the [eeBUS output publication contract] for protocol semantics.
//
// [eeBUS output publication contract]: https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/api/_candidate/eebus-output-publication-v1.md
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
	discoveryLosses := publishUseCases(value, address, vehicle, ready)
	losses = append(losses, discoveryLosses...)
	slices.Sort(losses)
	return slices.Compact(losses), nil
}

func publishUseCases(node reflect.Value, address string, entity spineapi.EntityLocalInterface, ready map[scenarioKey]bool) []string {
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
			recordUseCaseFeatures(node, address, useCase.name, useCaseFeatures(useCase.name, ready))
			entity.AddUseCaseSupport(model.UseCaseActorTypeEV, useCase.name, useCase.version, useCase.revision, true, available)
		} else if useCase.name == evcem && entity.HasUseCaseSupport(model.UseCaseActorTypeEV, evcem) {
			entity.RemoveUseCaseSupport(model.UseCaseActorTypeEV, evcem)
		}
	}
	return losses
}

func useCaseFeatures(name model.UseCaseNameType, ready map[scenarioKey]bool) []string {
	switch name {
	case evcc:
		features := []string{"device configuration"}
		if ready[scenarioKey{evcc, 5}] {
			features = append(features, "device classification")
		}
		if ready[scenarioKey{evcc, 7}] {
			features = append(features, "device diagnosis")
		}
		return features
	case evcem:
		return []string{"measurement", "electrical connection"}
	case evsoc:
		if ready[scenarioKey{evsoc, 2}] {
			return []string{"measurement", "electrical connection"}
		}
		return []string{"measurement"}
	}
	return nil
}

// recordUseCaseFeatures updates the facade's withdrawal bookkeeping under the
// same node lock as publication. RegisterUseCase would acquire that lock again.
func recordUseCaseFeatures(node reflect.Value, address string, name model.UseCaseNameType, features []string) {
	field := node.FieldByName("useCases")
	owners := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	if owners.IsNil() {
		owners.Set(reflect.MakeMap(owners.Type()))
	}
	entityKey := reflect.ValueOf(address)
	entityOwners := owners.MapIndex(entityKey)
	if !entityOwners.IsValid() {
		entityOwners = reflect.MakeMap(owners.Type().Elem())
		owners.SetMapIndex(entityKey, entityOwners)
	}
	useCaseKey := reflect.New(entityOwners.Type().Key()).Elem()
	actorField := useCaseKey.FieldByName("actor")
	nameField := useCaseKey.FieldByName("name")
	reflect.NewAt(actorField.Type(), unsafe.Pointer(actorField.UnsafeAddr())).Elem().SetString(string(model.UseCaseActorTypeEV))
	reflect.NewAt(nameField.Type(), unsafe.Pointer(nameField.UnsafeAddr())).Elem().SetString(string(name))
	entityOwners.SetMapIndex(useCaseKey, reflect.ValueOf(features))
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

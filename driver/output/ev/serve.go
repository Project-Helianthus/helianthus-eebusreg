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

const (
	measurementFeature          = "measurement"
	electricalConnectionFeature = "electrical connection"
)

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
	var withdrawMeasurement bool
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
			withdrawMeasurement = true
		}
	}
	// EVSOC can acquire a shared feature in the same publication.
	if withdrawMeasurement {
		withdrawEVCEM(node, address, entity)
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
		return []string{measurementFeature, electricalConnectionFeature}
	case evsoc:
		if ready[scenarioKey{evsoc, 2}] {
			return []string{measurementFeature, electricalConnectionFeature}
		}
		return []string{measurementFeature}
	}
	return nil
}

// recordUseCaseFeatures updates the facade's withdrawal bookkeeping under the
// same node lock as publication. RegisterUseCase would acquire that lock again.
func recordUseCaseFeatures(node reflect.Value, address string, name model.UseCaseNameType, features []string) {
	owners := useCaseOwners(node)
	if owners.IsNil() {
		owners.Set(reflect.MakeMap(owners.Type()))
	}
	entityKey := reflect.ValueOf(address)
	entityOwners := owners.MapIndex(entityKey)
	if !entityOwners.IsValid() {
		entityOwners = reflect.MakeMap(owners.Type().Elem())
		owners.SetMapIndex(entityKey, entityOwners)
	}
	entityOwners.SetMapIndex(useCaseOwnerKey(entityOwners, name), reflect.ValueOf(features))
}

func useCaseOwners(node reflect.Value) reflect.Value {
	field := node.FieldByName("useCases")
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

func useCaseOwnerKey(entityOwners reflect.Value, name model.UseCaseNameType) reflect.Value {
	useCaseKey := reflect.New(entityOwners.Type().Key()).Elem()
	actorField := useCaseKey.FieldByName("actor")
	nameField := useCaseKey.FieldByName("name")
	reflect.NewAt(actorField.Type(), unsafe.Pointer(actorField.UnsafeAddr())).Elem().SetString(string(model.UseCaseActorTypeEV))
	reflect.NewAt(nameField.Type(), unsafe.Pointer(nameField.UnsafeAddr())).Elem().SetString(string(name))
	return useCaseKey
}

func withdrawEVCEM(node reflect.Value, address string, entity spineapi.EntityLocalInterface) {
	entityOwners := useCaseOwners(node).MapIndex(reflect.ValueOf(address))
	if entityOwners.IsValid() {
		key := useCaseOwnerKey(entityOwners, evcem)
		if previous := entityOwners.MapIndex(key); previous.IsValid() {
			entityOwners.SetMapIndex(key, reflect.Value{})
			unused := make(map[string]bool)
			for _, feature := range previous.Interface().([]string) {
				unused[feature] = true
			}
			for owners := entityOwners.MapRange(); owners.Next(); {
				for _, feature := range owners.Value().Interface().([]string) {
					delete(unused, feature)
				}
			}
			if len(unused) != 0 {
				removeEVCEMFeatures(entity, unused)
			}
		}
	}
	entity.RemoveUseCaseSupport(model.UseCaseActorTypeEV, evcem)
}

// The pinned SPINE entity has no feature removal method. Use its feature lock
// and replace the slice so readers holding the previous slice can finish.
func removeEVCEMFeatures(entity spineapi.EntityLocalInterface, unused map[string]bool) {
	local := reflect.ValueOf(entity).Elem()
	mutex := (*sync.Mutex)(unsafe.Pointer(local.FieldByName("mux").UnsafeAddr()))
	mutex.Lock()
	defer mutex.Unlock()
	features := (*[]spineapi.FeatureLocalInterface)(unsafe.Pointer(local.FieldByName("features").UnsafeAddr()))
	*features = slices.DeleteFunc(slices.Clone(*features), func(feature spineapi.FeatureLocalInterface) bool {
		if feature.Role() != model.RoleTypeServer {
			return false
		}
		switch feature.Type() {
		case model.FeatureTypeTypeMeasurement:
			return unused[measurementFeature]
		case model.FeatureTypeTypeElectricalConnection:
			return unused[electricalConnectionFeature]
		}
		return false
	})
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

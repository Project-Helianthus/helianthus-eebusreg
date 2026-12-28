package battery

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

// Serve publishes Monitoring of Battery for resource.battery on a non-nil
// *eebusfacade.OutputNode. The address must name an existing Battery under an
// Inverter whose parent is PVESHybrid or ElectricalStorage.
//
// A point omitted from facts keeps any previously published value. A point
// supplied as unknown replaces its previous value with an unknown, using the
// error state for measurements. The returned losses are SemReg element IDs for
// supplied facts that could not be published as known values.
//
// For resource.battery_pack it publishes the measurements alone, on a Battery
// entity without a parent. It announces no use case, because a pack is not the
// battery that Monitoring of Battery describes.
func Serve(surface any, address, resourceKind string, facts []fact) ([]string, error) {
	node, entity := resolveEntity(surface, address)
	if resourceKind == "resource.battery_pack" {
		return servePack(node, entity, address, facts)
	}
	if resourceKind != "resource.battery" || entity == nil || entity.EntityType() != model.EntityTypeTypeBattery || inverterVariant(parentOf(entity)) == "" {
		return nil, errors.New("existing battery hierarchy is unavailable")
	}
	if serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration) == nil {
		configuration := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeDeviceConfiguration, model.RoleTypeServer)
		configuration.AddFunctionType(model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, true, false)
		configuration.AddFunctionType(model.FunctionTypeDeviceConfigurationKeyValueListData, true, false)
		entity.AddFeature(configuration)
	}
	if err := announce(node, address, "Battery", "monitoringOfBattery", monitoringScenarios,
		[]string{"measurement", "electrical connection", "device diagnosis", "device classification", "device configuration"}); err != nil {
		return nil, err
	}
	var losses []string
	if err := publishMeasurements(entity, "", facts, &losses); err != nil {
		return losses, err
	}
	if err := publishMetadata(entity, facts, &losses); err != nil {
		return losses, err
	}
	return losses, nil
}

func servePack(node *eebusfacade.OutputNode, entity spineapi.EntityLocalInterface, address string, facts []fact) ([]string, error) {
	if entity == nil || entity.EntityType() != model.EntityTypeTypeBattery || parentOf(entity) != nil {
		return nil, errors.New("existing battery pack entity is unavailable")
	}
	unserved := serverFeature(entity, model.FeatureTypeTypeMeasurement) == nil
	if _, err := node.AddServerFeatures(address, []string{"measurement", "electrical connection"}); err != nil {
		return nil, err
	}
	var losses []string
	err := publishMeasurements(entity, "battery pack", facts, &losses)
	if unserved {
		// The node announced the entity before it had servers, and announces no
		// later feature. A peer acts only on an entity it does not know, so the
		// entity is removed and added again with its servers.
		entity.Device().RemoveEntity(entity)
		entity.Device().AddEntity(entity)
	}
	return losses, err
}

func resolveEntity(surface any, address string) (*eebusfacade.OutputNode, spineapi.EntityLocalInterface) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, nil
	}
	value := reflect.ValueOf(node).Elem()
	mutexField, lettersField := value.FieldByName("mu"), value.FieldByName("byLetter")
	if !mutexField.IsValid() || !lettersField.IsValid() {
		return node, nil
	}
	mutex := (*sync.Mutex)(unsafe.Pointer(mutexField.UnsafeAddr()))
	letters := reflect.NewAt(lettersField.Type(), unsafe.Pointer(lettersField.UnsafeAddr())).Elem()
	mutex.Lock()
	defer mutex.Unlock()
	entry := letters.MapIndex(reflect.ValueOf(address))
	if !entry.IsValid() {
		return node, nil
	}
	return node, entry.Interface().(spineapi.EntityLocalInterface)
}

func parentOf(entity spineapi.EntityLocalInterface) spineapi.EntityLocalInterface {
	if entity == nil {
		return nil
	}
	path := entity.Address().Entity
	if len(path) < 2 {
		return nil
	}
	return entity.Device().Entity(path[:len(path)-1])
}

func inverterVariant(entity spineapi.EntityLocalInterface) model.EntityTypeType {
	if entity == nil || entity.EntityType() != model.EntityTypeTypeInverter {
		return ""
	}
	parent := parentOf(entity)
	if parent != nil && (parent.EntityType() == storage || parent.EntityType() == hybrid) {
		return parent.EntityType()
	}
	return ""
}

func announce(node *eebusfacade.OutputNode, address string, actor model.UseCaseActorType, name model.UseCaseNameType, scenarios []scenario, features []string) error {
	if node.HasUseCaseSupport(address, actor, name) {
		return nil
	}
	support := eebusfacade.OutputUseCase{
		Actor: actor, Name: name, Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
		Available: true, Features: features,
	}
	for _, item := range scenarios {
		support.Scenarios = append(support.Scenarios, item.number)
	}
	_, err := node.RegisterUseCase(address, support)
	return err
}

func selected(facts []fact, element string) (fact, bool) {
	var found fact
	present := false
	for _, item := range facts {
		if item.Element == element && item.Phase == "" {
			if present {
				return fact{}, true
			}
			found, present = item, true
		}
	}
	return found, present
}

func serverFeature(entity spineapi.EntityLocalInterface, feature model.FeatureTypeType) spineapi.FeatureLocalInterface {
	return entity.FeatureOfTypeAndRole(feature, model.RoleTypeServer)
}

func localData[T any](feature spineapi.FeatureLocalInterface, function model.FunctionType) *T {
	data, _ := spine.LocalFeatureDataCopyOfType[*T](feature, function)
	if data == nil {
		return new(T)
	}
	return data
}

func writeData[T any](feature spineapi.FeatureLocalInterface, function model.FunctionType, data *T, filter *model.FilterType) error {
	current, _ := spine.LocalFeatureDataCopyOfType[*T](feature, function)
	if filter == nil && reflect.DeepEqual(current, data) {
		return nil
	}
	if filter != nil && equalPartialData(function, current, data, filter, nil) {
		return nil
	}
	if err := feature.UpdateData(function, data, filter, nil); err != nil {
		return fmt.Errorf("%s: %s", function, err.String())
	}
	return nil
}

func equalPartialData[T any](function model.FunctionType, current, data *T, partial, deleted *model.FilterType) bool {
	if current == nil {
		return false
	}
	candidate := spine.NewFunctionData[T](function)
	_, _ = candidate.UpdateData(false, true, current, nil, nil)
	_, err := candidate.UpdateData(false, true, data, partial, deleted)
	return err == nil && reflect.DeepEqual(current, candidate.DataCopy())
}

func put[T any, K comparable](items []T, key func(T) *K, item T) []T {
	id := key(item)
	at := slices.IndexFunc(items, func(old T) bool {
		return key(old) != nil && *key(old) == *id
	})
	if at < 0 {
		return append(slices.Clone(items), item)
	}
	items = slices.Clone(items)
	items[at] = item
	return items
}

func ptr[T any](value T) *T { return &value }

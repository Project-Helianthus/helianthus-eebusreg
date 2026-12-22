package inverter

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"sync"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type fact = struct {
	Element     string
	Phase       string
	Value       semreg.Value
	Assertion   semreg.AssertionKind
	PassiveSign bool
}

// Serve registers inverter and power-consumption monitoring and publishes facts
// on an Inverter already added at address on the facade's opaque OutputNode.
// The fact slice uses anonymous structs with Element and Phase strings, Value
// (semreg.Value), Assertion (semreg.AssertionKind), and PassiveSign (bool).
// Use an empty Phase for aggregate and unscoped facts. Set PassiveSign for
// signed AC power, current, and power factor only when their values follow the
// passive sign convention (consumption is positive).
//
// Each call updates the supplied facts and retains prior values for omitted
// facts. Loss strings identify an unknown hierarchy parent and elements
// whose values or scopes could not be represented. An error can leave earlier
// updates from the same call in place.
func Serve(surface any, address string, facts []fact) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil || entity.EntityType() != model.EntityTypeTypeInverter {
		return nil, errors.New("existing inverter entity is unavailable")
	}

	losses := []string{}
	parts := entity.Address().Entity
	if len(parts) == 1 {
		losses = append(losses, "inverter hierarchy parent")
	} else {
		parent := entity.Device().Entity(parts[:len(parts)-1])
		if parent == nil || !slices.Contains([]model.EntityTypeType{"PV", "PVESHybrid", "ElectricalStorage"}, parent.EntityType()) {
			return losses, errors.New("invalid inverter hierarchy parent")
		}
	}

	for _, support := range []eebusfacade.OutputUseCase{
		useCase("Inverter", "monitoringOfInverter", inverterScenarios,
			[]string{"measurement", "electrical connection", "device diagnosis", "device classification", "device configuration", "state information"}),
		useCase("MonitoredUnit", "monitoringOfPowerConsumption", powerScenarios, []string{"measurement", "electrical connection"}),
	} {
		if !entity.HasUseCaseSupport(support.Actor, support.Name) {
			if _, err := node.RegisterUseCase(address, support); err != nil {
				return losses, err
			}
		}
	}

	if err := publishMeasurements(entity, facts, &losses); err != nil {
		return losses, err
	}
	if err := publishMetadata(node, address, entity, facts, &losses); err != nil {
		return losses, err
	}
	sort.Strings(losses)
	return slices.Compact(losses), nil
}

func useCase(actor model.UseCaseActorType, name model.UseCaseNameType, scenarios []scenario, features []string) eebusfacade.OutputUseCase {
	support := eebusfacade.OutputUseCase{
		Actor: actor, Name: name, Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
		Available: true, Features: features,
	}
	for _, item := range scenarios {
		support.Scenarios = append(support.Scenarios, item.number)
	}
	return support
}

func outputEntity(node *eebusfacade.OutputNode, address string) spineapi.EntityLocalInterface {
	value := reflect.ValueOf(node).Elem()
	mutexField, lettersField := value.FieldByName("mu"), value.FieldByName("byLetter")
	if !mutexField.IsValid() || !lettersField.IsValid() {
		return nil
	}
	mutex := (*sync.Mutex)(unsafe.Pointer(mutexField.UnsafeAddr()))
	letters := reflect.NewAt(lettersField.Type(), unsafe.Pointer(lettersField.UnsafeAddr())).Elem()
	mutex.Lock()
	defer mutex.Unlock()
	entity := letters.MapIndex(reflect.ValueOf(address))
	if !entity.IsValid() {
		return nil
	}
	resolved, _ := entity.Interface().(spineapi.EntityLocalInterface)
	return resolved
}

type configurationValueAccess struct {
	entity             spineapi.EntityLocalInterface
	readOnly, writable spineapi.OperationsInterface
}

func (access configurationValueAccess) current() spineapi.OperationsInterface {
	_, battery := serverFeature(access.entity, model.FeatureTypeTypeSetpoint).(interface {
		ApproveBatteryConfiguration(*spineapi.Message) (model.ErrorType, bool)
	})
	if battery || access.entity.HasUseCaseSupport(model.UseCaseActorTypeControllableSystem, model.UseCaseNameTypeLimitationOfPowerProduction) {
		return access.writable
	}
	return access.readOnly
}

func (access configurationValueAccess) Read() bool         { return access.current().Read() }
func (access configurationValueAccess) ReadPartial() bool  { return access.current().ReadPartial() }
func (access configurationValueAccess) Write() bool        { return access.current().Write() }
func (access configurationValueAccess) WritePartial() bool { return access.current().WritePartial() }
func (access configurationValueAccess) String() string     { return access.current().String() }
func (access configurationValueAccess) Information() *model.PossibleOperationsType {
	return access.current().Information()
}

func declareConfigurationValues(entity spineapi.EntityLocalInterface, feature spineapi.FeatureLocalInterface) error {
	const function = model.FunctionTypeDeviceConfigurationKeyValueListData
	feature.AddFunctionType(function, true, false)
	declared := feature.Operations()[function]
	if _, installed := declared.(configurationValueAccess); installed || declared.Write() {
		return nil
	}
	writer := spine.NewFeatureLocal(0, entity, model.FeatureTypeTypeDeviceConfiguration, model.RoleTypeServer)
	writer.AddFunctionType(function, true, true)
	value := reflect.ValueOf(feature).Elem()
	mutexField, operationsField := value.FieldByName("localOperationsMu"), value.FieldByName("operations")
	if !mutexField.IsValid() || !operationsField.IsValid() {
		return errors.New("configuration access declaration is unavailable")
	}
	mutex := *(**sync.RWMutex)(unsafe.Pointer(mutexField.UnsafeAddr()))
	mutex.Lock()
	defer mutex.Unlock()
	operations := *(*map[model.FunctionType]spineapi.OperationsInterface)(unsafe.Pointer(operationsField.UnsafeAddr()))
	operations[function] = configurationValueAccess{entity: entity, readOnly: declared, writable: writer.Operations()[function]}
	return nil
}

func serverFeature(entity spineapi.EntityLocalInterface, feature model.FeatureTypeType) spineapi.FeatureLocalInterface {
	return entity.FeatureOfTypeAndRole(feature, model.RoleTypeServer)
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

func ptr[T any](value T) *T { return &value }

func selected(facts []fact, element, phase string) (fact, bool) {
	var found fact
	present := false
	for _, candidate := range facts {
		if candidate.Element == element && candidate.Phase == phase {
			if present {
				return fact{}, true
			}
			found, present = candidate, true
		}
	}
	return found, present
}

func quantity(value semreg.Value, unit string, wireUnit model.UnitOfMeasurementType) *model.ScaledNumberType {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != semreg.DefinitionID(unit) {
		return nil
	}
	return scaledNumber(value.Quantity.Number, unit, string(wireUnit))
}

func updateMeasurementValues(feature spineapi.FeatureLocalInterface, changes []model.MeasurementDataType) error {
	if len(changes) == 0 {
		return nil
	}
	list, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](feature, model.FunctionTypeMeasurementListData)
	if list == nil {
		list = &model.MeasurementListDataType{}
	}
	list.MeasurementData = slices.Clone(list.MeasurementData)
	for _, change := range changes {
		index := slices.IndexFunc(list.MeasurementData, func(row model.MeasurementDataType) bool {
			return row.MeasurementId != nil && *row.MeasurementId == *change.MeasurementId
		})
		if index < 0 {
			list.MeasurementData = append(list.MeasurementData, change)
		} else {
			list.MeasurementData[index] = change
		}
	}
	return writeData(feature, model.FunctionTypeMeasurementListData, list, nil)
}

package heating

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type fact = struct {
	Element   string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

type route = struct {
	Snapshot       semreg.Snapshot
	Resource       string
	PeerWrite      func(semreg.Snapshot, string, semreg.DefinitionRef, []semreg.TypedField, string, string) (bool, string)
	PeerLimitWrite func(semreg.DefinitionRef, []semreg.TypedField, string, string, time.Time) bool
}

type heatingFeature struct {
	*spine.FeatureLocal
	settings *settings
}

type settings struct {
	mu       sync.Mutex
	entity   spineapi.EntityLocalInterface
	setpoint *heatingFeature
	hvac     *heatingFeature
	facts    map[string]fact
	owner    route
}

// Serve publishes heating facts and use cases on an existing output entity.
// Pass the output node as surface and the address used to add the entity.
// Each fact carries a SemReg element ID, value, and assertion kind. Omit an
// element to keep its previous value, or pass an unknown value to clear it.
// Repeating an element ID in one call makes that element unknown.
//
// For room and hot-water settings, pass the current SemReg snapshot and the
// bound resource ID in owner. Each call replaces that write route. PeerWrite
// receives the snapshot, resource ID, operation reference, typed arguments in
// SemReg units, peer actor, and scenario. Returning true accepts the write and
// updates the published setting. Returning false rejects it with the supplied
// reason and preserves the setting. A nil callback rejects writes.
//
// A heat pump uses PeerLimitWrite for its exact power-limit operation. It
// receives the original native approval deadline.
//
// The returned strings identify publication losses. An error may follow a
// partial update. Values and use cases already published remain in effect.
func Serve(surface any, address string, facts []fact, owner route) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil {
		return nil, errors.New("existing heating entity is unavailable")
	}
	kind := entity.EntityType()
	switch kind {
	case circuit, zone:
	case room:
		if !roomParent(entity) {
			return nil, errors.New("existing HVAC room hierarchy is unavailable")
		}
	case model.EntityTypeTypeHeatPumpAppliance:
		return serveHeatPumpLimit(node, address, entity, owner)
	case dhw, outdoor:
	default:
		return nil, errors.New("existing entity is outside the heating family")
	}

	current := selectFacts(facts)
	var losses []string
	if kind == room || kind == dhw {
		state, err := attachSettings(entity)
		if err != nil {
			return nil, err
		}
		losses, err = state.publish(current, owner)
		if err != nil {
			return losses, err
		}
	}
	for _, useCase := range useCases[kind] {
		if node.HasUseCaseSupport(address, useCase.actor, useCase.name) {
			continue
		}
		support := eebusfacade.OutputUseCase{
			Actor: useCase.actor, Name: useCase.name, Version: "1.0.0",
			SubRevision: model.UseCaseDocumentSubRevisionRelease, Available: true, Features: useCase.features,
		}
		for _, scenario := range useCase.scenarios {
			if scenario.served {
				support.Scenarios = append(support.Scenarios, scenario.number)
			}
		}
		if _, err := node.RegisterUseCase(address, support); err != nil {
			return losses, err
		}
	}
	for _, row := range measurements {
		if row.entity != kind {
			continue
		}
		if item, present := current[row.element]; present {
			if serverFeature(entity, model.FeatureTypeTypeMeasurement) == nil {
				if err := node.AddServerFeature(address, "measurement"); err != nil {
					return losses, err
				}
			}
			known, err := publishMeasurement(entity, row, item)
			if !known {
				losses = append(losses, row.element)
			}
			if err != nil {
				return losses, fmt.Errorf("%s (%s): %w", row.element, row.dimension, err)
			}
		}
	}
	if kind == dhw {
		losses = append(losses, "thermal.overrun.one_time_dhw", "thermal.operation.set_overrun_one_time_dhw")
	}
	return losses, nil
}

func selectFacts(facts []fact) map[string]fact {
	result := make(map[string]fact, len(facts))
	for _, item := range facts {
		if _, duplicate := result[item.Element]; duplicate {
			result[item.Element] = fact{}
		} else {
			result[item.Element] = item
		}
	}
	return result
}

func roomParent(entity spineapi.EntityLocalInterface) bool {
	path := entity.Address().Entity
	if len(path) < 2 {
		return false
	}
	parent := entity.Device().Entity(path[:len(path)-1])
	if parent == nil {
		return false
	}
	if parent.EntityType() == circuit {
		return true
	}
	if parent.EntityType() != zone || len(path) < 3 {
		return false
	}
	grandparent := entity.Device().Entity(path[:len(path)-2])
	return grandparent != nil && grandparent.EntityType() == circuit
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
	entry := letters.MapIndex(reflect.ValueOf(address))
	if !entry.IsValid() {
		return nil
	}
	entity, _ := entry.Interface().(spineapi.EntityLocalInterface)
	return entity
}

func serverFeature(entity spineapi.EntityLocalInterface, kind model.FeatureTypeType) spineapi.FeatureLocalInterface {
	return entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
}

func writeData(feature spineapi.FeatureLocalInterface, function model.FunctionType, data any) error {
	if equalData(feature, function, data) {
		return nil
	}
	if err := feature.UpdateData(function, data, nil, nil); err != nil {
		return fmt.Errorf("%s: %s", function, err.String())
	}
	return nil
}

func equalData(feature spineapi.FeatureLocalInterface, function model.FunctionType, data any) bool {
	return reflect.DeepEqual(feature.DataCopy(function), data)
}

// RebuildSetpointServer creates the room feature at a new address without a
// write route. A later settings cut can configure it in the usual way.
func (*roomSetpointFeature) RebuildSetpointServer(entity spineapi.EntityLocalInterface) (spineapi.FeatureLocalInterface, error) {
	return newRoomSetpointFeature(entity)
}

// Operations offers the setpoint write only while a route can take it.
func (feature *roomSetpointFeature) Operations() map[model.FunctionType]spineapi.OperationsInterface {
	operations := feature.FeatureLocal.Operations()
	if feature.route.Load() == nil {
		operations = maps.Clone(operations)
		operations[roomSetpointFunction] = spine.NewOperations(true, false, false, false)
	}
	return operations
}

func (feature *roomSetpointFeature) Information() *model.NodeManagementDetailedDiscoveryFeatureInformationType {
	information := feature.FeatureLocal.Information()
	allowed := feature.Operations()[roomSetpointFunction]
	for index := range information.Description.SupportedFunction {
		entry := &information.Description.SupportedFunction[index]
		if entry.Function != nil && *entry.Function == roomSetpointFunction {
			entry.PossibleOperations = allowed.Information()
		}
	}
	return information
}

const temperatureMeasurementID model.MeasurementIdType = 1

func publishMeasurement(entity spineapi.EntityLocalInterface, row measurementRow, item fact) (bool, error) {
	feature := serverFeature(entity, model.FeatureTypeTypeMeasurement)
	if feature == nil {
		return false, errors.New("measurement server is unavailable")
	}
	// A peer reads only the functions that the discovery declares.
	for _, function := range []model.FunctionType{
		model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData,
		model.FunctionTypeMeasurementConstraintsListData,
	} {
		feature.AddFunctionType(function, true, false)
	}
	id := temperatureMeasurementID
	description := model.MeasurementDescriptionDataType{
		MeasurementId: &id, MeasurementType: ptr(model.MeasurementTypeTypeTemperature),
		Unit: ptr(celsius),
	}
	if row.scope != "" {
		description.ScopeType = &row.scope
	}
	if row.commodity != "" {
		description.CommodityType = &row.commodity
	}
	if err := publishTemperatureDescription(feature, description); err != nil {
		return false, err
	}
	data := model.MeasurementDataType{
		MeasurementId: &id, ValueType: ptr(model.MeasurementValueTypeTypeValue), Value: inCelsius(item.Value),
	}
	switch item.Assertion {
	case semreg.AssertionObserved:
		data.ValueSource = ptr(model.MeasurementValueSourceTypeMeasuredValue)
	case semreg.AssertionInferred:
		data.ValueSource = ptr(model.MeasurementValueSourceTypeCalculatedValue)
	}
	if data.Value == nil {
		data.ValueState = ptr(model.MeasurementValueStateTypeError)
	} else {
		data.ValueState = ptr(model.MeasurementValueStateTypeNormal)
	}
	return data.Value != nil, publishTemperatureValue(feature, data)
}

func publishTemperatureDescription(feature spineapi.FeatureLocalInterface, description model.MeasurementDescriptionDataType) error {
	const function = model.FunctionTypeMeasurementDescriptionListData
	list := &model.MeasurementDescriptionListDataType{}
	if current, _ := feature.DataCopy(function).(*model.MeasurementDescriptionListDataType); current != nil {
		list.MeasurementDescriptionData = slices.Clone(current.MeasurementDescriptionData)
	}
	index := slices.IndexFunc(list.MeasurementDescriptionData, func(row model.MeasurementDescriptionDataType) bool {
		return row.MeasurementId != nil && *row.MeasurementId == *description.MeasurementId
	})
	if index < 0 {
		list.MeasurementDescriptionData = append(list.MeasurementDescriptionData, description)
	} else {
		list.MeasurementDescriptionData[index] = description
	}
	return writeData(feature, function, list)
}

func publishTemperatureValue(feature spineapi.FeatureLocalInterface, value model.MeasurementDataType) error {
	const function = model.FunctionTypeMeasurementListData
	list := &model.MeasurementListDataType{}
	if current, _ := feature.DataCopy(function).(*model.MeasurementListDataType); current != nil {
		list.MeasurementData = slices.Clone(current.MeasurementData)
	}
	index := slices.IndexFunc(list.MeasurementData, func(row model.MeasurementDataType) bool {
		return row.MeasurementId != nil && *row.MeasurementId == *value.MeasurementId &&
			row.ValueType != nil && *row.ValueType == *value.ValueType
	})
	if index < 0 {
		list.MeasurementData = append(list.MeasurementData, value)
	} else {
		if reflect.DeepEqual(list.MeasurementData[index], value) {
			return nil
		}
		list.MeasurementData[index] = value
	}
	store, ok := feature.(interface {
		StoreData(model.FunctionType, any) *model.ErrorType
	})
	if !ok {
		return errors.New("measurement feature cannot store a complete list")
	}
	if err := store.StoreData(function, list); err != nil {
		return fmt.Errorf("%s: %s", function, err.String())
	}
	feature.Device().NotifySubscribers(feature.Address(), model.CmdType{Function: ptr(function), MeasurementListData: list})
	return nil
}

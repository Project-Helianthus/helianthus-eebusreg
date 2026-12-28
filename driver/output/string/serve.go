package string

import (
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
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

// Serve registers PV-string monitoring and publishes facts on a PVString
// already added at address on the facade's opaque OutputNode. The entity must
// sit under an Inverter in a PV or PVESHybrid hierarchy, and resourceKind must
// be "resource.pv_string".
//
// The fact slice uses anonymous structs with Element and Phase strings, Value
// (semreg.Value), and Assertion (semreg.AssertionKind). Supply string-scoped
// facts with an empty Phase. Calls update supplied values and retain omitted
// measurements. Loss strings identify unsupported elements and supplied
// measurements whose values are published as unknown. An error can leave
// earlier updates from the same call in place; the first call announces the
// use case only after its facts are published.
func Serve(surface any, address, resourceKind string, facts []fact) ([]string, error) {
	if resourceKind != "resource.pv_string" {
		return nil, errors.New("resource is not a PV string")
	}
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if !hasStringHierarchy(entity) {
		return nil, errors.New("existing PV string hierarchy is unavailable")
	}

	support := eebusfacade.OutputUseCase{
		Actor: model.UseCaseActorTypePVString, Name: model.UseCaseNameTypeMonitoringOfPvString,
		Version: "1.0.0", SubRevision: "RC4", Available: true, Features: []string{"measurement", "electrical connection"},
	}
	for _, scenario := range scenarios {
		support.Scenarios = append(support.Scenarios, scenario.number)
	}
	if entity.HasUseCaseSupport(support.Actor, support.Name) {
		return publishMeasurements(entity, facts)
	}
	// Peers are notified of the use case but not of added functions, so the
	// features are filled before the use case is announced.
	if _, err := node.AddServerFeatures(address, support.Features); err != nil {
		return nil, err
	}
	losses, err := publishMeasurements(entity, facts)
	if err != nil {
		return losses, err
	}
	_, err = node.RegisterUseCase(address, support)
	return losses, err
}

func hasStringHierarchy(entity spineapi.EntityLocalInterface) bool {
	if entity == nil || entity.EntityType() != model.EntityTypeTypePVString {
		return false
	}
	path := entity.Address().Entity
	if len(path) < 3 {
		return false
	}
	inverter := entity.Device().Entity(path[:len(path)-1])
	parent := entity.Device().Entity(path[:len(path)-2])
	return inverter != nil && inverter.EntityType() == model.EntityTypeTypeInverter &&
		parent != nil && (parent.EntityType() == model.EntityTypeTypePV || parent.EntityType() == model.EntityTypeTypePVESHybrid)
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

func publishMeasurements(entity spineapi.EntityLocalInterface, facts []fact) ([]string, error) {
	var losses []string
	for _, item := range facts {
		if slices.Contains(unsupportedAngleElements, item.Element) {
			losses = append(losses, item.Element)
		}
	}
	electrical := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	measurement := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	connectionID := model.ElectricalConnectionIdType(1)
	connection := &model.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []model.ElectricalConnectionDescriptionDataType{{
			ElectricalConnectionId: &connectionID, PowerSupplyType: ptr(model.ElectricalConnectionVoltageTypeTypeDc),
			PositiveEnergyDirection: ptr(model.EnergyDirectionTypeConsume),
		}},
	}
	filter := model.NewFilterTypePartial()
	if err := writeData(electrical, model.FunctionTypeElectricalConnectionDescriptionListData, connection, filter); err != nil {
		return losses, err
	}

	descriptions := &model.MeasurementDescriptionListDataType{}
	parameters := &model.ElectricalConnectionParameterDescriptionListDataType{}
	values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](measurement, model.FunctionTypeMeasurementListData)
	if values == nil {
		values = &model.MeasurementListDataType{}
	}
	values.MeasurementData = slices.Clone(values.MeasurementData)
	withdrawn := false
	for index, row := range measurements {
		fact, present := selected(facts, row.element)
		if !present {
			continue
		}
		id := model.MeasurementIdType(index + 1)
		description := model.MeasurementDescriptionDataType{MeasurementId: &id, MeasurementType: ptr(row.kind), ScopeType: ptr(row.scope), Unit: ptr(row.wireUnit)}
		if row.kind != model.MeasurementTypeTypeTemperature {
			description.CommodityType = ptr(model.CommodityTypeTypeElectricity)
			parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, model.ElectricalConnectionParameterDescriptionDataType{
				ElectricalConnectionId: &connectionID, ParameterId: ptr(model.ElectricalConnectionParameterIdType(id)),
				MeasurementId: &id, VoltageType: ptr(model.ElectricalConnectionVoltageTypeTypeDc), ScopeType: ptr(row.scope),
			})
		}
		descriptions.MeasurementDescriptionData = append(descriptions.MeasurementDescriptionData, description)
		value := scaledNumber(fact.Value, row.unit, row.wireUnit, row.produced)
		state := model.MeasurementValueStateTypeNormal
		if value == nil {
			state = model.MeasurementValueStateTypeError
			losses = append(losses, row.element)
		}
		entry := model.MeasurementDataType{MeasurementId: &id, ValueType: ptr(model.MeasurementValueTypeTypeValue), Value: value, ValueState: &state}
		if value != nil && fact.Assertion == semreg.AssertionObserved {
			entry.ValueSource = ptr(model.MeasurementValueSourceTypeMeasuredValue)
		}
		slot := slices.IndexFunc(values.MeasurementData, func(existing model.MeasurementDataType) bool {
			return existing.MeasurementId != nil && *existing.MeasurementId == id
		})
		if slot < 0 {
			values.MeasurementData = append(values.MeasurementData, entry)
		} else {
			old := values.MeasurementData[slot]
			withdrawn = withdrawn || old.Value != nil && entry.Value == nil || old.ValueSource != nil && entry.ValueSource == nil
			values.MeasurementData[slot] = entry
		}
	}
	if len(descriptions.MeasurementDescriptionData) > 0 {
		if err := writeData(measurement, model.FunctionTypeMeasurementDescriptionListData, descriptions, filter); err != nil {
			return losses, err
		}
	}
	if len(parameters.ElectricalConnectionParameterDescriptionData) > 0 {
		if err := writeData(electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters, filter); err != nil {
			return losses, err
		}
	}
	slices.Sort(losses)
	losses = slices.Compact(losses)
	if withdrawn {
		measurement.SetData(model.FunctionTypeMeasurementListData, values)
		return losses, nil
	}
	if len(descriptions.MeasurementDescriptionData) > 0 {
		return losses, writeData(measurement, model.FunctionTypeMeasurementListData, values, nil)
	}
	return losses, nil
}

func selected(facts []fact, element string) (fact, bool) {
	var found fact
	present := false
	for _, candidate := range facts {
		if candidate.Element == element && candidate.Phase == "" {
			if present {
				return fact{}, true
			}
			found, present = candidate, true
		}
	}
	return found, present
}

func scaledNumber(value semreg.Value, unit string, wireUnit model.UnitOfMeasurementType, produced bool) *model.ScaledNumberType {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != semreg.DefinitionID(unit) {
		return nil
	}
	decimal := value.Quantity.Number
	if decimal.Validate() != nil {
		return nil
	}
	number, ok := new(big.Rat).SetString(decimal.Coefficient + "e" + strconv.FormatInt(int64(decimal.Exponent10), 10))
	if !ok || (produced && number.Sign() > 0) {
		return nil
	}
	switch wireUnit {
	case "Wh":
		number.Quo(number, big.NewRat(3600, 1))
	case "degC":
		number.Sub(number, big.NewRat(27315, 100))
	}
	for scale := -128; scale <= 127; scale++ {
		if scale > 0 {
			number.Quo(number, big.NewRat(10, 1))
		}
		text := strings.Replace(number.FloatString(max(-scale, 0)), ".", "", 1)
		coefficient, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			continue
		}
		if coefficient == 0 {
			if number.Sign() != 0 {
				return nil
			}
			scale = 0
		}
		for coefficient != 0 && coefficient%10 == 0 && scale < 127 {
			coefficient /= 10
			scale++
		}
		return &model.ScaledNumberType{Number: ptr(model.NumberType(coefficient)), Scale: ptr(model.ScaleType(scale))}
	}
	return nil
}

// writeData stores data and then declares its function readable, so discovery
// lists only functions that hold data.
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
	feature.AddFunctionType(function, true, false)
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

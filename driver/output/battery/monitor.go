package battery

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const connection = model.ElectricalConnectionIdType(1)

func publishMeasurements(entity spineapi.EntityLocalInterface, point model.DescriptionType, facts []fact, losses *[]string) error {
	measurement := serverFeature(entity, model.FeatureTypeTypeMeasurement)
	electrical := serverFeature(entity, model.FeatureTypeTypeElectricalConnection)
	measurement.AddFunctionType(model.FunctionTypeMeasurementDescriptionListData, true, false)
	measurement.AddFunctionType(model.FunctionTypeMeasurementListData, true, false)
	electrical.AddFunctionType(model.FunctionTypeElectricalConnectionDescriptionListData, true, false)
	electrical.AddFunctionType(model.FunctionTypeElectricalConnectionParameterDescriptionListData, true, false)
	electrical.AddFunctionType(model.FunctionTypeElectricalConnectionCharacteristicListData, true, false)
	descriptions := &model.MeasurementDescriptionListDataType{}
	parameters := &model.ElectricalConnectionParameterDescriptionListDataType{}
	values := localData[model.MeasurementListDataType](measurement, model.FunctionTypeMeasurementListData)
	for index, row := range measurements {
		item, present := selected(facts, row.element)
		if !present {
			continue
		}
		id := model.MeasurementIdType(index + 1)
		description := model.MeasurementDescriptionDataType{MeasurementId: &id, ScopeType: ptr(row.scope), MeasurementType: ptr(row.kind), Unit: ptr(row.wireUnit)}
		if point != "" {
			description.Description = &point
		}
		if row.electricity {
			description.CommodityType = ptr(model.CommodityTypeTypeElectricity)
		}
		if row.parameter != 0 {
			parameter := model.ElectricalConnectionParameterDescriptionDataType{ElectricalConnectionId: ptr(connection), ParameterId: ptr(row.parameter), MeasurementId: &id, ScopeType: ptr(row.scope)}
			if row.dc {
				parameter.VoltageType = ptr(model.ElectricalConnectionVoltageTypeTypeDc)
			}
			parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, parameter)
		}
		descriptions.MeasurementDescriptionData = append(descriptions.MeasurementDescriptionData, description)
		value := convert(item.Value, row.unit, row.conversion)
		entry := model.MeasurementDataType{MeasurementId: &id, ValueType: ptr(model.MeasurementValueTypeTypeValue), Value: value}
		switch {
		case value == nil:
			entry.ValueState = ptr(model.MeasurementValueStateTypeError)
			*losses = append(*losses, row.element)
		case row.scope == model.ScopeTypeTypeStateOfCharge || item.Assertion == semreg.AssertionInferred:
			entry.ValueSource = ptr(model.MeasurementValueSourceTypeCalculatedValue)
		case item.Assertion == semreg.AssertionObserved:
			entry.ValueSource = ptr(model.MeasurementValueSourceTypeMeasuredValue)
		}
		values.MeasurementData = put(values.MeasurementData, func(old model.MeasurementDataType) *model.MeasurementIdType { return old.MeasurementId }, entry)
	}

	partial := model.NewFilterTypePartial()
	if err := writeData(electrical, model.FunctionTypeElectricalConnectionDescriptionListData, &model.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []model.ElectricalConnectionDescriptionDataType{{
			ElectricalConnectionId: ptr(connection), PowerSupplyType: ptr(model.ElectricalConnectionVoltageTypeTypeDc),
			PositiveEnergyDirection: ptr(model.EnergyDirectionTypeConsume),
		}},
	}, partial); err != nil {
		return err
	}
	if len(parameters.ElectricalConnectionParameterDescriptionData) != 0 {
		if err := writeData(electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters, partial); err != nil {
			return err
		}
	}
	if len(descriptions.MeasurementDescriptionData) != 0 {
		if err := writeData(measurement, model.FunctionTypeMeasurementDescriptionListData, descriptions, partial); err != nil {
			return err
		}
		if err := replaceMeasurements(measurement, values); err != nil {
			return err
		}
	}
	return publishCharacteristics(electrical, facts, losses)
}

// replaceMeasurements stores the complete list and notifies it without a filter.
// UpdateData marks each notification as partial, and a subscriber merging that
// would keep the value of a withdrawn reading and the error state of a restored one.
func replaceMeasurements(feature spineapi.FeatureLocalInterface, values *model.MeasurementListDataType) error {
	function := model.FunctionTypeMeasurementListData
	if reflect.DeepEqual(localData[model.MeasurementListDataType](feature, function), values) {
		return nil
	}
	store, ok := feature.(interface {
		StoreData(model.FunctionType, any) *model.ErrorType
	})
	if !ok {
		return errors.New("measurement feature cannot store a complete list")
	}
	if err := store.StoreData(function, values); err != nil {
		return fmt.Errorf("%s: %s", function, err.String())
	}
	feature.Device().NotifySubscribers(feature.Address(), model.CmdType{Function: &function, MeasurementListData: values})
	return nil
}

func publishCharacteristics(feature spineapi.FeatureLocalInterface, facts []fact, losses *[]string) error {
	function := model.FunctionTypeElectricalConnectionCharacteristicListData
	data := localData[model.ElectricalConnectionCharacteristicListDataType](feature, function)
	params := localData[model.ElectricalConnectionParameterDescriptionListDataType](feature, model.FunctionTypeElectricalConnectionParameterDescriptionListData)
	changed := false
	for index, row := range characteristics {
		item, present := selected(facts, row.element)
		id := model.ElectricalConnectionCharacteristicIdType(index + 1)
		old := slices.IndexFunc(data.ElectricalConnectionCharacteristicData, func(entry model.ElectricalConnectionCharacteristicDataType) bool {
			return entry.CharacteristicId != nil && *entry.CharacteristicId == id
		})
		if !present && old < 0 {
			continue
		}
		entry := model.ElectricalConnectionCharacteristicDataType{
			CharacteristicId: &id, CharacteristicContext: ptr(model.ElectricalConnectionCharacteristicContextTypeEntity),
			CharacteristicType: ptr(row.kind), Unit: ptr(row.wireUnit),
		}
		if present {
			entry.Value = convert(item.Value, row.unit, row.conversion)
			if entry.Value == nil {
				*losses = append(*losses, row.element)
			}
		} else {
			entry.Value = data.ElectricalConnectionCharacteristicData[old].Value
		}
		if slices.ContainsFunc(params.ElectricalConnectionParameterDescriptionData, func(param model.ElectricalConnectionParameterDescriptionDataType) bool {
			return param.ParameterId != nil && *param.ParameterId == row.parameter
		}) {
			entry.ElectricalConnectionId, entry.ParameterId = ptr(connection), ptr(row.parameter)
		}
		data.ElectricalConnectionCharacteristicData = put(data.ElectricalConnectionCharacteristicData, func(old model.ElectricalConnectionCharacteristicDataType) *model.ElectricalConnectionCharacteristicIdType {
			return old.CharacteristicId
		}, entry)
		changed = true
	}
	if changed {
		return writeData(feature, function, data, nil)
	}
	return nil
}

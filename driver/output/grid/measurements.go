package grid

import (
	"fmt"
	"reflect"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const connectionID model.ElectricalConnectionIdType = 1

func publishMeasurements(entity spineapi.EntityLocalInterface, rows []measurementRow, facts []fact) ([]string, error) {
	measurement := serverFeature(entity, model.FeatureTypeTypeMeasurement,
		model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData)
	electrical := serverFeature(entity, model.FeatureTypeTypeElectricalConnection,
		model.FunctionTypeElectricalConnectionDescriptionListData, model.FunctionTypeElectricalConnectionParameterDescriptionListData)
	connection := &model.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []model.ElectricalConnectionDescriptionDataType{{
			ElectricalConnectionId: ptr(connectionID), PowerSupplyType: ptr(model.ElectricalConnectionVoltageTypeTypeAc),
			PositiveEnergyDirection: ptr(model.EnergyDirectionTypeConsume),
		}},
	}
	if err := writeData(electrical, model.FunctionTypeElectricalConnectionDescriptionListData, connection, model.NewFilterTypePartial()); err != nil {
		return nil, err
	}

	var losses []string
	for _, fact := range facts {
		if slices.ContainsFunc(rows, func(row measurementRow) bool {
			return row.element == fact.Element && !slices.ContainsFunc(phases, func(phase phaseRow) bool {
				return phase.scope == row.phase && phase.key == fact.Phase
			})
		}) {
			losses = append(losses, fact.Element)
		}
	}

	descriptions := &model.MeasurementDescriptionListDataType{}
	parameters := &model.ElectricalConnectionParameterDescriptionListDataType{}
	values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](measurement, model.FunctionTypeMeasurementListData)
	if values == nil {
		values = &model.MeasurementListDataType{}
	}
	values.MeasurementData = slices.Clone(values.MeasurementData)
	for index, row := range rows {
		for phaseIndex, phase := range phases {
			if phase.scope != row.phase {
				continue
			}
			fact, present := selected(facts, row.element, phase.key)
			if !present {
				continue
			}
			id := model.MeasurementIdType(index*len(phases) + phaseIndex + 1)
			descriptions.MeasurementDescriptionData = append(descriptions.MeasurementDescriptionData, model.MeasurementDescriptionDataType{
				MeasurementId: &id, MeasurementType: ptr(row.typ), CommodityType: ptr(model.CommodityTypeTypeElectricity),
				ScopeType: ptr(row.scope), Unit: ptr(row.wireUnit),
			})
			parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, parameter(id, row, phase))
			reading := measurementValue(id, row, fact)
			if reading.Value == nil {
				losses = append(losses, row.element)
			}
			slot := slices.IndexFunc(values.MeasurementData, func(prior model.MeasurementDataType) bool {
				return prior.MeasurementId != nil && *prior.MeasurementId == id
			})
			if slot < 0 {
				values.MeasurementData = append(values.MeasurementData, reading)
			} else {
				values.MeasurementData[slot] = reading
			}
		}
	}
	if len(descriptions.MeasurementDescriptionData) == 0 {
		return losses, nil
	}
	filter := model.NewFilterTypePartial()
	if err := writeData(measurement, model.FunctionTypeMeasurementDescriptionListData, descriptions, filter); err != nil {
		return losses, err
	}
	if err := writeData(electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters, filter); err != nil {
		return losses, err
	}
	return losses, writeData(measurement, model.FunctionTypeMeasurementListData, values, nil)
}

func parameter(id model.MeasurementIdType, row measurementRow, phase phaseRow) model.ElectricalConnectionParameterDescriptionDataType {
	result := model.ElectricalConnectionParameterDescriptionDataType{
		ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(model.ElectricalConnectionParameterIdType(id)),
		MeasurementId: &id, VoltageType: ptr(model.ElectricalConnectionVoltageTypeTypeAc),
	}
	if row.acType != "" {
		result.AcMeasurementType = ptr(row.acType)
	}
	if phase.measured != "" {
		result.AcMeasuredPhases = ptr(phase.measured)
	}
	if phase.reference != "" {
		result.AcMeasuredInReferenceTo = ptr(phase.reference)
	}
	if row.typ == model.MeasurementTypeTypeCurrent || row.typ == model.MeasurementTypeTypeVoltage {
		result.AcMeasurementVariant = ptr(model.ElectricalConnectionMeasurandVariantTypeRms)
	}
	return result
}

func measurementValue(id model.MeasurementIdType, row measurementRow, fact fact) model.MeasurementDataType {
	reading := model.MeasurementDataType{MeasurementId: &id, ValueType: ptr(model.MeasurementValueTypeTypeValue)}
	value := scaled(fact.Value, row.quantityRow)
	if value == nil || fact.Assertion != semreg.AssertionObserved || (row.passiveSign && !fact.PassiveSign) ||
		(row.exportCounter && *value.Number != 0) {
		reading.ValueState = ptr(model.MeasurementValueStateTypeError)
		return reading
	}
	reading.Value = value
	reading.ValueSource = ptr(model.MeasurementValueSourceTypeMeasuredValue)
	reading.ValueState = ptr(model.MeasurementValueStateTypeNormal)
	return reading
}

func publishFactor(entity spineapi.EntityLocalInterface, facts []fact, losses []string) ([]string, error) {
	feature := serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration,
		model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, model.FunctionTypeDeviceConfigurationKeyValueListData)
	for _, fact := range facts {
		if fact.Element == curtailmentFactor.element && fact.Phase != "" {
			losses = append(losses, fact.Element)
		}
	}
	fact, present := selected(facts, curtailmentFactor.element, "")
	if !present {
		return losses, nil
	}
	id := model.DeviceConfigurationKeyIdType(1)
	descriptions := &model.DeviceConfigurationKeyValueDescriptionListDataType{
		DeviceConfigurationKeyValueDescriptionData: []model.DeviceConfigurationKeyValueDescriptionDataType{{
			KeyId: &id, KeyName: ptr(model.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor),
			ValueType: ptr(model.DeviceConfigurationKeyValueTypeTypeScaledNumber), Unit: ptr(model.UnitOfMeasurementTypepct),
		}},
	}
	if err := writeData(feature, model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, descriptions, model.NewFilterTypePartial()); err != nil {
		return losses, err
	}
	values, _ := spine.LocalFeatureDataCopyOfType[*model.DeviceConfigurationKeyValueListDataType](feature, model.FunctionTypeDeviceConfigurationKeyValueListData)
	if values == nil {
		values = &model.DeviceConfigurationKeyValueListDataType{}
	}
	values.DeviceConfigurationKeyValueData = slices.Clone(values.DeviceConfigurationKeyValueData)
	entry := model.DeviceConfigurationKeyValueDataType{KeyId: &id, IsValueChangeable: ptr(false)}
	if value := scaled(fact.Value, curtailmentFactor); value != nil {
		entry.Value = &model.DeviceConfigurationKeyValueValueType{ScaledNumber: value}
	} else {
		losses = append(losses, curtailmentFactor.element)
	}
	slot := slices.IndexFunc(values.DeviceConfigurationKeyValueData, func(prior model.DeviceConfigurationKeyValueDataType) bool {
		return prior.KeyId != nil && *prior.KeyId == id
	})
	if slot < 0 {
		values.DeviceConfigurationKeyValueData = append(values.DeviceConfigurationKeyValueData, entry)
	} else {
		values.DeviceConfigurationKeyValueData[slot] = entry
	}
	return losses, writeData(feature, model.FunctionTypeDeviceConfigurationKeyValueListData, values, nil)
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

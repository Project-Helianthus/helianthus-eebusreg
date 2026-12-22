package inverter

import (
	"slices"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const connectionID model.ElectricalConnectionIdType = 1

func publishMeasurements(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	measurement := serverFeature(entity, model.FeatureTypeTypeMeasurement)
	electrical := serverFeature(entity, model.FeatureTypeTypeElectricalConnection)
	measurement.AddFunctionType(model.FunctionTypeMeasurementSeriesListData, true, false)
	measurement.AddFunctionType(model.FunctionTypeMeasurementDescriptionListData, true, false)
	measurement.AddFunctionType(model.FunctionTypeMeasurementListData, true, false)
	electrical.AddFunctionType(model.FunctionTypeElectricalConnectionDescriptionListData, true, false)
	electrical.AddFunctionType(model.FunctionTypeElectricalConnectionParameterDescriptionListData, true, false)
	electrical.AddFunctionType(model.FunctionTypeElectricalConnectionCharacteristicListData, true, false)

	connection := &model.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []model.ElectricalConnectionDescriptionDataType{{
			ElectricalConnectionId: ptr(connectionID), PowerSupplyType: ptr(model.ElectricalConnectionVoltageTypeTypeAc),
			PositiveEnergyDirection: ptr(model.EnergyDirectionTypeConsume),
		}},
	}
	if err := writeData(electrical, model.FunctionTypeElectricalConnectionDescriptionListData, connection, model.NewFilterTypePartial()); err != nil {
		return err
	}

	descriptions := &model.MeasurementDescriptionListDataType{}
	parameters := &model.ElectricalConnectionParameterDescriptionListDataType{}
	var values []model.MeasurementDataType
	for index, row := range measurements {
		for phaseIndex, phase := range phases {
			if !applicablePhase(row, phaseIndex) {
				continue
			}
			fact, present := selected(facts, row.element, phase.key)
			id := model.MeasurementIdType(index*len(phases) + phaseIndex + 1)
			if !present {
				parameterID := model.ElectricalConnectionParameterIdType(id)
				if slices.ContainsFunc(nominals, func(nominal characteristicRow) bool {
					if nominal.parameter != parameterID {
						return false
					}
					_, supplied := selected(facts, nominal.element, "")
					return supplied
				}) {
					parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, electricalParameter(id, row, phaseIndex))
				}
				continue
			}
			description := model.MeasurementDescriptionDataType{
				MeasurementId: &id, MeasurementType: ptr(row.kind), ScopeType: ptr(row.scope), Unit: ptr(row.wireUnit),
			}
			if row.acType != "" {
				description.CommodityType = ptr(model.CommodityTypeTypeElectricity)
				parameter := electricalParameter(id, row, phaseIndex)
				parameter.MeasurementId = &id
				parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, parameter)
			}
			descriptions.MeasurementDescriptionData = append(descriptions.MeasurementDescriptionData, description)
			value := quantity(fact.Value, row.unit, row.wireUnit)
			if (row.passiveSign && !fact.PassiveSign) || (row.produced && value != nil && *value.Number > 0) {
				value = nil
			}
			state := model.MeasurementValueStateTypeNormal
			if value == nil {
				state = model.MeasurementValueStateTypeError
				*losses = append(*losses, row.element)
			}
			data := model.MeasurementDataType{MeasurementId: &id, ValueType: ptr(model.MeasurementValueTypeTypeValue), Value: value, ValueState: &state}
			if value != nil && fact.Assertion == "observed" {
				data.ValueSource = ptr(model.MeasurementValueSourceTypeMeasuredValue)
			}
			values = append(values, data)
		}

		if slices.ContainsFunc(facts, func(candidate fact) bool {
			return candidate.Element == row.element && !hasPhase(row, candidate.Phase)
		}) {
			*losses = append(*losses, row.element)
		}
	}
	for _, item := range facts {
		if slices.Contains(unmappedElements, item.Element) {
			*losses = append(*losses, item.Element)
		}
	}
	if len(descriptions.MeasurementDescriptionData) > 0 {
		if err := writeData(measurement, model.FunctionTypeMeasurementDescriptionListData, descriptions, model.NewFilterTypePartial()); err != nil {
			return err
		}
	}
	if len(parameters.ElectricalConnectionParameterDescriptionData) > 0 {
		if err := writeData(electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters, model.NewFilterTypePartial()); err != nil {
			return err
		}
	}
	return updateMeasurementValues(measurement, values)
}

func electricalParameter(id model.MeasurementIdType, row measurementRow, phaseIndex int) model.ElectricalConnectionParameterDescriptionDataType {
	parameter := model.ElectricalConnectionParameterDescriptionDataType{
		ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(model.ElectricalConnectionParameterIdType(id)),
		VoltageType: ptr(model.ElectricalConnectionVoltageTypeTypeAc),
		ScopeType:   ptr(row.scope),
	}
	if row.kind != "frequency" {
		parameter.AcMeasurementType = ptr(row.acType)
	}
	if row.scope == "acCosPhi" {
		parameter.AcMeasurementVariant = ptr(model.ElectricalConnectionMeasurandVariantType("cosPhi"))
	} else if row.kind == "power" || row.kind == "current" || row.kind == "voltage" {
		parameter.AcMeasurementVariant = ptr(model.ElectricalConnectionMeasurandVariantType("rms"))
	}
	if phaseIndex == 0 && (row.acType == "apparent" || row.acType == "reactive") {
		parameter.AcMeasuredInReferenceTo = ptr(model.ElectricalConnectionPhaseNameTypeNeutral)
	}
	if phaseIndex != 0 {
		phase := phases[phaseIndex]
		parameter.AcMeasuredPhases = ptr(phase.measured)
		if row.kind != "current" && row.scope != "acCosPhi" {
			parameter.AcMeasuredInReferenceTo = ptr(phase.reference)
		}
	}
	return parameter
}

func hasPhase(row measurementRow, key string) bool {
	for index, phase := range phases {
		if phase.key == key {
			return applicablePhase(row, index)
		}
	}
	return false
}

func applicablePhase(row measurementRow, index int) bool {
	return row.phased == (index != 0) && (index < 4 || row.scope == "acVoltage")
}

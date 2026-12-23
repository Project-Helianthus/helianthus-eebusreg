package ev

import (
	"slices"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

var phaseNames = []model.ElectricalConnectionPhaseNameType{"", "a", "b", "c"}

const connectionID model.ElectricalConnectionIdType = 1

func publishMeasurements(entity spineapi.EntityLocalInterface, selected map[factKey]fact, held map[factKey]semreg.Value, ready map[scenarioKey]bool) ([]string, error) {
	var losses []string
	feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	values := localData[*model.MeasurementListDataType](feature, model.FunctionTypeMeasurementListData)
	if values == nil {
		values = &model.MeasurementListDataType{}
	}
	values.MeasurementData = slices.Clone(values.MeasurementData)
	descriptions := &model.MeasurementDescriptionListDataType{}
	parameters := &model.ElectricalConnectionParameterDescriptionListDataType{}
	changed := false
	newParameters := false
	for index, row := range measurements {
		useCase := evsoc
		if row.phases || row.scope == model.ScopeTypeTypeCharge {
			useCase = evcem
		}
		for phaseIndex, phase := range phaseNames {
			if (phase != "") != row.phases {
				continue
			}
			id := model.MeasurementIdType(index*len(phaseNames) + phaseIndex + 1)
			slot := slices.IndexFunc(values.MeasurementData, func(data model.MeasurementDataType) bool {
				return data.MeasurementId != nil && *data.MeasurementId == id
			})
			key := factKey{row.element, string(phase)}
			input, present := selected[key]
			if row.kind == model.MeasurementTypeTypeCurrent {
				input = signedCurrent(input, selected[factKey{activePowerElement, string(phase)}])
			}
			reading := measurementValue(id, row, input)
			if present && reading.Value == nil {
				losses = append(losses, row.element)
			}
			switch {
			case slot >= 0:
				if present {
					values.MeasurementData[slot] = reading
					changed = true
				}
			case reading.Value != nil || scaled(held[key], row.quantity) != nil:
				values.MeasurementData = append(values.MeasurementData, reading)
				descriptions.MeasurementDescriptionData = append(descriptions.MeasurementDescriptionData, measureDescription(id, row, useCase))
				newParameters = newParameters || useCase == evcem
				slot = len(values.MeasurementData) - 1
				changed = true
			}
			if slot < 0 {
				continue
			}
			if row.scope == model.ScopeTypeTypeCharge {
				ready[scenarioKey{useCase, row.scenario}] = values.MeasurementData[slot].Value != nil
				continue
			}
			if useCase == evcem {
				parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, measureParameter(id, row, phase))
			}
			ready[scenarioKey{useCase, row.scenario}] = true
		}
	}

	if changed {
		feature = serverFeature(entity, model.FeatureTypeTypeMeasurement,
			model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData, model.FunctionTypeMeasurementConstraintsListData)
		if len(descriptions.MeasurementDescriptionData) != 0 {
			if err := writePartial(feature, model.FunctionTypeMeasurementDescriptionListData, descriptions); err != nil {
				return losses, err
			}
		}
	}
	phaseFact, present := selected[factKey{element: connectedPhasesElement}]
	phases, err := publishConnection(entity, parameters, newParameters, phaseFact, present)
	if err != nil {
		return losses, err
	}
	if changed {
		if err := writeData(feature, model.FunctionTypeMeasurementListData, values); err != nil {
			return losses, err
		}
	}
	currentScenario := scenarioKey{evcem, 1}
	ready[currentScenario] = ready[currentScenario] && phases != nil

	capacity, err := publishCapacity(entity, selected, ready)
	losses = append(losses, capacity...)
	if err != nil {
		return losses, err
	}
	power, err := publishVehicleParameters(entity, selected, phases, ready)
	return append(losses, power...), err
}

func signedCurrent(current, power fact) fact {
	if current.Value.Quantity == nil || power.Value.Quantity == nil ||
		!strings.HasPrefix(power.Value.Quantity.Number.Coefficient, "-") {
		return current
	}
	quantity := *current.Value.Quantity
	if quantity.Number.Coefficient != "0" && !strings.HasPrefix(quantity.Number.Coefficient, "-") {
		quantity.Number.Coefficient = "-" + quantity.Number.Coefficient
	}
	current.Value.Quantity = &quantity
	return current
}

func measureDescription(id model.MeasurementIdType, row measurementRow, useCase model.UseCaseNameType) model.MeasurementDescriptionDataType {
	result := model.MeasurementDescriptionDataType{
		MeasurementId: &id, MeasurementType: ptr(row.kind), ScopeType: ptr(row.scope), Unit: ptr(row.wireUnit),
	}
	if useCase == evcem || row.scope == model.ScopeTypeTypeStateOfCharge {
		result.CommodityType = ptr(model.CommodityTypeTypeElectricity)
	}
	return result
}

func measurementValue(id model.MeasurementIdType, row measurementRow, input fact) model.MeasurementDataType {
	result := model.MeasurementDataType{MeasurementId: &id, ValueType: ptr(model.MeasurementValueTypeTypeValue)}
	if input.Assertion == semreg.AssertionObserved || input.Assertion == semreg.AssertionInferred {
		result.Value = scaled(input.Value, row.quantity)
	}
	if result.Value != nil {
		switch {
		case row.scope == model.ScopeTypeTypeStateOfCharge, input.Assertion == semreg.AssertionInferred:
			result.ValueSource = ptr(model.MeasurementValueSourceTypeCalculatedValue)
		case row.scope == model.ScopeTypeTypeStateOfHealth, row.scope == model.ScopeTypeTypeTravelRange, row.scope == model.ScopeTypeTypeCharge:
			result.ValueSource = ptr(model.MeasurementValueSourceTypeMeasuredValue)
		}
	} else if row.scope == model.ScopeTypeTypeStateOfHealth || row.scope == model.ScopeTypeTypeTravelRange {
		result.ValueState = ptr(model.MeasurementValueStateTypeError)
	}
	return result
}

func measureParameter(id model.MeasurementIdType, row measurementRow, phase model.ElectricalConnectionPhaseNameType) model.ElectricalConnectionParameterDescriptionDataType {
	parameter := model.ElectricalConnectionParameterDescriptionDataType{
		ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(model.ElectricalConnectionParameterIdType(id)), MeasurementId: &id,
	}
	if phase != "" {
		parameter.AcMeasuredPhases = &phase
	}
	switch row.kind {
	case model.MeasurementTypeTypeCurrent:
		parameter.AcMeasurementVariant = ptr(model.ElectricalConnectionMeasurandVariantTypeRms)
	case model.MeasurementTypeTypeEnergy:
		parameter.VoltageType = ptr(model.ElectricalConnectionVoltageTypeTypeAc)
		parameter.AcMeasurementType = ptr(model.ElectricalConnectionAcMeasurementTypeTypeReal)
	}
	return parameter
}

func publishConnection(entity spineapi.EntityLocalInterface, parameters *model.ElectricalConnectionParameterDescriptionListDataType, newParameters bool, input fact, present bool) (*uint, error) {
	function := model.FunctionTypeElectricalConnectionDescriptionListData
	electrical := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	prior := localData[*model.ElectricalConnectionDescriptionListDataType](electrical, function)
	var previous *uint
	if prior != nil {
		for _, connection := range prior.ElectricalConnectionDescriptionData {
			if connection.ElectricalConnectionId != nil && *connection.ElectricalConnectionId == connectionID {
				previous = connection.AcConnectedPhases
				break
			}
		}
	}
	phases := previous
	if present {
		phases = connectedPhaseCount(input)
	}
	if !newParameters && (!present || phases == nil && previous == nil) {
		return phases, nil
	}

	electrical = serverFeature(entity, model.FeatureTypeTypeElectricalConnection, function,
		model.FunctionTypeElectricalConnectionParameterDescriptionListData)
	if err := writeData(electrical, function, connectionDescription(phases)); err != nil {
		return nil, err
	}
	// Withdrawal can remove these parameters while EVSOC retains the measurements.
	if len(parameters.ElectricalConnectionParameterDescriptionData) != 0 && (newParameters || previous == nil && phases != nil) {
		if err := writePartial(electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters); err != nil {
			return nil, err
		}
	}
	return phases, nil
}

func connectionDescription(phases *uint) *model.ElectricalConnectionDescriptionListDataType {
	return &model.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []model.ElectricalConnectionDescriptionDataType{{
			ElectricalConnectionId: ptr(connectionID), PowerSupplyType: ptr(model.ElectricalConnectionVoltageTypeTypeAc),
			PositiveEnergyDirection: ptr(model.EnergyDirectionTypeConsume), AcConnectedPhases: phases,
		}},
	}
}

func publishVehicleParameters(entity spineapi.EntityLocalInterface, selected map[factKey]fact, phases *uint, ready map[scenarioKey]bool) ([]string, error) {
	const descriptionFunction = model.FunctionTypeElectricalConnectionDescriptionListData
	const parameterFunction = model.FunctionTypeElectricalConnectionParameterDescriptionListData
	const valueFunction = model.FunctionTypeElectricalConnectionPermittedValueSetListData

	electrical := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	priorValues := localData[*model.ElectricalConnectionPermittedValueSetListDataType](electrical, valueFunction)
	power, losses := chargingPowerSet(priorValues, selected)
	ready[scenarioKey{evcc, 6}] = power != nil

	measured := model.ElectricalConnectionPhaseNameTypeNone
	if phases != nil && *phases == 3 {
		measured = model.ElectricalConnectionPhaseNameTypeAbc
	}
	energy, replaced := ready[scenarioKey{evcem, 3}], false
	parameters := &model.ElectricalConnectionParameterDescriptionListDataType{}
	current := localData[*model.ElectricalConnectionParameterDescriptionListDataType](electrical, parameterFunction)
	if current != nil {
		for _, parameter := range current.ElectricalConnectionParameterDescriptionData {
			switch {
			case parameter.ParameterId != nil && *parameter.ParameterId == sessionEnergyParameterID:
				energy = true
			case parameter.ParameterId != nil && *parameter.ParameterId == chargingPowerParameterID:
				replaced = true
			default:
				parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, parameter)
			}
		}
	}
	if energy {
		parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData,
			sessionEnergyParameter(measured))
	}
	if power != nil {
		parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData,
			model.ElectricalConnectionParameterDescriptionDataType{
				ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(chargingPowerParameterID),
				AcMeasuredPhases: &measured, ScopeType: ptr(model.ScopeTypeTypeACPowerTotal),
			})
	}
	if !energy && power == nil && !replaced {
		return losses, nil
	}

	electrical = serverFeature(entity, model.FeatureTypeTypeElectricalConnection, descriptionFunction, parameterFunction)
	if localData[*model.ElectricalConnectionDescriptionListDataType](electrical, descriptionFunction) == nil {
		if err := writeData(electrical, descriptionFunction, connectionDescription(phases)); err != nil {
			return losses, err
		}
	}
	slices.SortStableFunc(parameters.ElectricalConnectionParameterDescriptionData, func(a, b model.ElectricalConnectionParameterDescriptionDataType) int {
		return int(*a.ParameterId) - int(*b.ParameterId)
	})
	if err := writeData(electrical, parameterFunction, parameters); err != nil {
		return losses, err
	}
	if power == nil && priorValues == nil {
		return losses, nil
	}
	values := &model.ElectricalConnectionPermittedValueSetListDataType{}
	if power != nil {
		values.ElectricalConnectionPermittedValueSetData = []model.ElectricalConnectionPermittedValueSetDataType{{
			ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(chargingPowerParameterID),
			PermittedValueSet: []model.ScaledNumberSetType{*power},
		}}
	}
	electrical = serverFeature(entity, model.FeatureTypeTypeElectricalConnection, valueFunction)
	return losses, writeData(electrical, valueFunction, values)
}

func sessionEnergyParameter(measured model.ElectricalConnectionPhaseNameType) model.ElectricalConnectionParameterDescriptionDataType {
	id := model.MeasurementIdType(sessionEnergyParameterID)
	return measureParameter(id, measurementRow{kind: model.MeasurementTypeTypeEnergy}, measured)
}

func chargingPowerSet(prior *model.ElectricalConnectionPermittedValueSetListDataType, selected map[factKey]fact) (*model.ScaledNumberSetType, []string) {
	var minimum, maximum, standby *model.ScaledNumberType
	if prior != nil {
		for _, entry := range prior.ElectricalConnectionPermittedValueSetData {
			for _, set := range entry.PermittedValueSet {
				for _, window := range set.Range {
					minimum, maximum = window.Min, window.Max
				}
				for _, value := range set.Value {
					standby = &value
				}
			}
		}
	}
	var losses []string
	for _, row := range []struct {
		element string
		target  **model.ScaledNumberType
	}{{minimumPowerElement, &minimum}, {maximumPowerElement, &maximum}, {standbyPowerElement, &standby}} {
		input, present := selected[factKey{element: row.element}]
		if !present {
			continue
		}
		*row.target = nil
		if input.Assertion == semreg.AssertionObserved {
			*row.target = scaled(input.Value, quantityRow{"unit.watt", identity})
		}
		if *row.target == nil {
			losses = append(losses, row.element)
		}
	}
	if minimum == nil {
		return nil, losses
	}
	set := &model.ScaledNumberSetType{Range: []model.ScaledNumberRangeType{{Min: minimum, Max: maximum}}}
	if standby != nil {
		set.Value = []model.ScaledNumberType{*standby}
	}
	return set, losses
}

func connectedPhaseCount(input fact) *uint {
	if input.Assertion != semreg.AssertionObserved {
		return nil
	}
	value := scaled(input.Value, quantityRow{"unit.one", identity})
	// SemReg decimals are canonical. Counts of one to three have exponent zero.
	if value == nil || *value.Scale != 0 || *value.Number < 1 || *value.Number > 3 {
		return nil
	}
	return ptr(uint(*value.Number))
}

func publishCapacity(entity spineapi.EntityLocalInterface, selected map[factKey]fact, ready map[scenarioKey]bool) ([]string, error) {
	function := model.FunctionTypeElectricalConnectionCharacteristicListData
	feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	prior := localData[*model.ElectricalConnectionCharacteristicListDataType](feature, function)
	ready[scenarioKey{evsoc, 2}] = prior != nil && len(prior.ElectricalConnectionCharacteristicData) != 0
	input, present := selected[factKey{element: capacityElement}]
	if !present {
		return nil, nil
	}
	value := scaled(input.Value, quantityRow{"unit.joule", jouleToWattHour})
	if input.Assertion != semreg.AssertionObserved {
		value = nil
	}
	var losses []string
	if value == nil {
		losses = append(losses, capacityElement)
		if !ready[scenarioKey{evsoc, 2}] {
			return losses, nil
		}
	}
	feature = serverFeature(entity, model.FeatureTypeTypeElectricalConnection, function)
	data := &model.ElectricalConnectionCharacteristicListDataType{
		ElectricalConnectionCharacteristicData: []model.ElectricalConnectionCharacteristicDataType{{
			ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(model.ElectricalConnectionParameterIdType(1)),
			CharacteristicId:      ptr(model.ElectricalConnectionCharacteristicIdType(1)),
			CharacteristicContext: ptr(model.ElectricalConnectionCharacteristicContextTypeEntity),
			CharacteristicType:    ptr(model.ElectricalConnectionCharacteristicTypeTypeEnergyCapacityNominalMax),
			Unit:                  ptr(model.UnitOfMeasurementTypeWh), Value: value,
		}},
	}
	ready[scenarioKey{evsoc, 2}] = true
	return losses, writeData(feature, function, data)
}

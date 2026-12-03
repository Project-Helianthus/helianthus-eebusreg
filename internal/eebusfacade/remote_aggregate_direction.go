package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

// AggregateDirection identifies the native AC connection of an aggregate measurement.
type AggregateDirection struct {
	Session            uint64
	MeasurementFeature uint64
	MeasurementID      uint64
	ElectricalFeature  uint64
	ConnectionID       uint64
	ParameterID        uint64
	Coefficient        int64
	Scale              int8
	PositiveDirection  string
	DirectionDefaulted bool
}

type aggregateList[T any] struct {
	session uint64
	data    *spine.FunctionData[T]
}

type aggregateMeasurementFeature struct {
	descriptions aggregateList[spinemodel.MeasurementDescriptionListDataType]
	values       aggregateList[spinemodel.MeasurementListDataType]
}

type aggregateConnectionFeature struct {
	descriptions aggregateList[spinemodel.ElectricalConnectionDescriptionListDataType]
	parameters   aggregateList[spinemodel.ElectricalConnectionParameterDescriptionListDataType]
}

type aggregateEvidence struct {
	measurements map[spinemodel.AddressFeatureType]aggregateMeasurementFeature
	connections  map[spinemodel.AddressFeatureType]aggregateConnectionFeature
}

func (entity *remoteRetainedEntity) recordAggregateEvidence(payload spineapi.EventPayload, session uint64) *spinemodel.AddressFeatureType {
	switch spinemodel.EntityTypeType(entity.entityType) {
	case spinemodel.EntityTypeTypePVSystem, spinemodel.EntityTypeTypeBatterySystem:
	default:
		return nil
	}
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || feature.Address() == nil || feature.Address().Feature == nil || feature.Role() != spinemodel.RoleTypeServer {
		return nil
	}
	id := *feature.Address().Feature
	switch feature.Type() {
	case spinemodel.FeatureTypeTypeMeasurement:
		entity.aggregate.recordMeasurementFeature(id, payload, session)
		return &id
	case spinemodel.FeatureTypeTypeElectricalConnection:
		entity.aggregate.recordConnectionFeature(id, payload, session)
	}
	return nil
}

func (list *aggregateList[T]) retain(payload spineapi.EventPayload, session uint64) {
	data, ok := payload.Data.(*T)
	if !ok || data == nil {
		return
	}
	if list.session != session || list.data == nil {
		list.session = session
		list.data = spine.NewFunctionData[T](payload.Function)
	}
	if _, err := list.data.UpdateData(false, true, data, payload.FilterPartial, payload.FilterDelete); err != nil {
		list.data = nil
	}
}

func (list aggregateList[T]) current(session uint64) *T {
	if list.session != session || list.data == nil {
		return nil
	}
	return list.data.DataCopy()
}

func (evidence *aggregateEvidence) recordMeasurementFeature(id spinemodel.AddressFeatureType, payload spineapi.EventPayload, session uint64) {
	current := evidence.measurements[id]
	switch payload.Function {
	case spinemodel.FunctionTypeMeasurementDescriptionListData:
		current.descriptions.retain(payload, session)
	case spinemodel.FunctionTypeMeasurementListData:
		current.values.retain(payload, session)
	default:
		return
	}
	if evidence.measurements == nil {
		evidence.measurements = make(map[spinemodel.AddressFeatureType]aggregateMeasurementFeature)
	}
	evidence.measurements[id] = current
}

func (evidence *aggregateEvidence) recordConnectionFeature(id spinemodel.AddressFeatureType, payload spineapi.EventPayload, session uint64) {
	current := evidence.connections[id]
	switch payload.Function {
	case spinemodel.FunctionTypeElectricalConnectionDescriptionListData:
		current.descriptions.retain(payload, session)
	case spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData:
		current.parameters.retain(payload, session)
	default:
		return
	}
	if evidence.connections == nil {
		evidence.connections = make(map[spinemodel.AddressFeatureType]aggregateConnectionFeature)
	}
	evidence.connections[id] = current
}

func (evidence *aggregateEvidence) direction(rule remoteUseCaseRule, match remoteRuleMatch, session uint64) *AggregateDirection {
	switch rule.useCase {
	case spinemodel.UseCaseNameTypeVisualizationOfAggregatedBatteryData:
		if rule.scenario < 1 || rule.scenario > 3 {
			return nil
		}
	case spinemodel.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData:
		if rule.scenario != 2 && rule.scenario != 3 {
			return nil
		}
	default:
		return nil
	}

	if match.value.measurementFeature == nil {
		return nil
	}
	id := spinemodel.MeasurementIdType(match.measurementID)
	feature := *match.value.measurementFeature
	number := evidence.measurements[feature].number(rule, id, match.value.number, session)
	if number == nil {
		return nil
	}
	witness := &AggregateDirection{
		Session: session, MeasurementFeature: uint64(feature), MeasurementID: uint64(id),
		Coefficient: int64(*number.Number), Scale: int8(remoteDeref(number.Scale)),
	}
	if !evidence.attachConnection(witness, id, session) {
		return nil
	}
	return witness
}

func (measurement aggregateMeasurementFeature) number(rule remoteUseCaseRule, id spinemodel.MeasurementIdType, number float64, session uint64) *spinemodel.ScaledNumberType {
	references, values := measurement.descriptions.current(session), measurement.values.current(session)
	if references == nil || values == nil {
		return nil
	}
	described := false
	for _, row := range references.MeasurementDescriptionData {
		if row.MeasurementId != nil && *row.MeasurementId == id {
			if described || remoteDeref(row.MeasurementType) != rule.measurement || remoteDeref(row.ScopeType) != rule.scope ||
				remoteDeref(row.CommodityType) != spinemodel.CommodityTypeTypeElectricity || string(remoteDeref(row.Unit)) != rule.unit {
				return nil
			}
			described = true
		}
	}
	var matched *spinemodel.ScaledNumberType
	for _, row := range values.MeasurementData {
		if row.MeasurementId == nil || *row.MeasurementId != id ||
			(row.ValueType != nil && *row.ValueType != spinemodel.MeasurementValueTypeTypeValue) {
			continue
		}
		if matched != nil || row.Value == nil || row.Value.Number == nil || row.Value.GetValue() != number {
			return nil
		}
		matched = row.Value
	}
	if !described {
		return nil
	}
	return matched
}

func (evidence *aggregateEvidence) attachConnection(witness *AggregateDirection, id spinemodel.MeasurementIdType, session uint64) bool {
	matched := false
	for feature, connection := range evidence.connections {
		parameters := connection.parameters.current(session)
		if parameters == nil {
			continue
		}
		for _, parameter := range parameters.ElectricalConnectionParameterDescriptionData {
			if parameter.MeasurementId == nil || *parameter.MeasurementId != id {
				continue
			}
			if matched || parameter.ElectricalConnectionId == nil || parameter.ParameterId == nil {
				return false
			}
			matched = true
			witness.ElectricalFeature = uint64(feature)
			witness.ConnectionID = uint64(*parameter.ElectricalConnectionId)
			witness.ParameterID = uint64(*parameter.ParameterId)
			witness.PositiveDirection, witness.DirectionDefaulted = connection.direction(*parameter.ElectricalConnectionId, session)
		}
	}
	return matched && witness.PositiveDirection != ""
}

func (connection aggregateConnectionFeature) direction(id spinemodel.ElectricalConnectionIdType, session uint64) (direction string, defaulted bool) {
	descriptions := connection.descriptions.current(session)
	if descriptions == nil {
		return "", false
	}
	matched := false
	for _, row := range descriptions.ElectricalConnectionDescriptionData {
		if row.ElectricalConnectionId == nil || *row.ElectricalConnectionId != id {
			continue
		}
		if matched || remoteDeref(row.PowerSupplyType) != spinemodel.ElectricalConnectionVoltageTypeTypeAc {
			return "", false
		}
		matched = true
		if row.PositiveEnergyDirection == nil {
			direction = string(spinemodel.EnergyDirectionTypeConsume)
			defaulted = true
		} else {
			direction = string(*row.PositiveEnergyDirection)
		}
	}
	return direction, defaulted
}

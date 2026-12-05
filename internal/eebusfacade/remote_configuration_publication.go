package eebusfacade

import (
	"math"
	"slices"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

// QualifiedConfigurationValue carries native source evidence to the owning driver.
type QualifiedConfigurationValue struct {
	Device      string
	Entity      []uint64
	EntityType  string
	Actor       string
	Feature     uint64
	Key         uint64
	Field       string
	Unit        string
	Generation  uint64
	ObservedAt  time.Time
	Carrier     string
	Coefficient int64
	Scale       int8
}

func (useCases *remoteUseCases) qualifiedReadings(observation runtimeGraphObservation) RemoteSourceNotice {
	session := observation.SessionIndex
	notice := RemoteSourceNotice{Kind: RemoteSourceQualifiedReadings, SKI: observation.RemoteSKI, Generation: session}
	if !observation.Paired || observation.SessionState != "connected" || session == 0 {
		return notice
	}
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	remote := useCases.remotes[observation.RemoteSKI]
	if useCases.stopped || remote == nil || remote.deviceAddress == "" {
		return notice
	}
	notice.Configuration = remote.qualifiedConfiguration(session)
	notice.AggregateEnergy = remote.qualifiedAggregateEnergy(session)
	notice.BatterySOC = remote.qualifiedBatterySOC(session)
	notice.RoomSetpoints = useCases.qualifiedRoomSetpoints(observation.RemoteSKI, remote, session)
	return notice
}

func (remote *remoteRetainedRemote) qualifiedConfiguration(session uint64) []QualifiedConfigurationValue {
	var out []QualifiedConfigurationValue
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		for _, rule := range remoteUseCaseRules {
			if rule.configKey != spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor {
				continue
			}
			announcement, ok := entity.announcements[rule.useCase]
			if !ok || announcement.actor != rule.actor || announcement.announced.session != session ||
				!slices.Contains(announcement.scenarios, rule.scenario) {
				continue
			}
			switch entity.entityType {
			case "GridConnectionPointOfPremises", "CEM":
			default:
				continue
			}
			values := entity.qualifiedConfigurationValues(rule, session)
			for index := range values {
				values[index].Device = remote.deviceAddress
			}
			out = append(out, values...)
		}
	}
	return out
}

func (entity *remoteRetainedEntity) qualifiedConfigurationValues(rule remoteUseCaseRule, session uint64) []QualifiedConfigurationValue {
	var out []QualifiedConfigurationValue
	for _, feature := range remoteSortedKeys(entity.configuration) {
		configuration := entity.configuration[feature]
		for _, id := range remoteSortedKeys(configuration.keyNames) {
			description := configuration.keyNames[id]
			stored, ok := configuration.values[id]
			value := stored.retained
			if !ok || description.name != rule.configKey || description.generation != session ||
				description.valueType != spinemodel.DeviceConfigurationKeyValueTypeTypeScaledNumber ||
				description.unit != spinemodel.UnitOfMeasurementTypepct || value.session != session || value.kind != RemoteMonitoringKindNumber {
				continue
			}
			out = append(out, QualifiedConfigurationValue{
				Entity: slices.Clone(entity.address), EntityType: entity.entityType, Actor: string(rule.actor), Feature: uint64(feature), Key: uint64(id),
				Field: rule.name, Unit: rule.unit, Generation: session, ObservedAt: value.at, Carrier: value.source,
				Coefficient: stored.coefficient, Scale: stored.scale,
			})
		}
	}
	return out
}

type remoteBatteryMeasurement struct {
	aggregateMeasurementFeature
	observed map[spinemodel.MeasurementIdType]remoteRetainedValue
}

func (entity *remoteRetainedEntity) recordBatteryMeasurement(payload spineapi.EventPayload, value remoteRetainedValue) {
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || feature.Address() == nil || feature.Address().Feature == nil ||
		feature.Role() != spinemodel.RoleTypeServer || feature.Type() != spinemodel.FeatureTypeTypeMeasurement {
		return
	}
	switch payload.Function {
	case spinemodel.FunctionTypeMeasurementDescriptionListData, spinemodel.FunctionTypeMeasurementListData:
	default:
		return
	}
	id := *feature.Address().Feature
	current := entity.batterySOC[id]
	if current == nil {
		if entity.batterySOC == nil {
			entity.batterySOC = make(map[spinemodel.AddressFeatureType]*remoteBatteryMeasurement)
		}
		current = &remoteBatteryMeasurement{}
		entity.batterySOC[id] = current
	}
	switch payload.Function {
	case spinemodel.FunctionTypeMeasurementDescriptionListData:
		current.descriptions.retain(payload, value.session)
	case spinemodel.FunctionTypeMeasurementListData:
		if current.values.session != value.session || (payload.FilterPartial == nil && payload.FilterDelete == nil) {
			current.observed = make(map[spinemodel.MeasurementIdType]remoteRetainedValue)
		}
		current.values.retain(payload, value.session)
		data, ok := payload.Data.(*spinemodel.MeasurementListDataType)
		if !ok || data == nil {
			return
		}
		for _, row := range data.MeasurementData {
			if row.MeasurementId != nil && row.Value != nil {
				current.observed[*row.MeasurementId] = value
			}
		}
	}
}

func (remote *remoteRetainedRemote) qualifiedBatterySOC(session uint64) []QualifiedBatterySOC {
	var out []QualifiedBatterySOC
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		announcement := entity.announcements[batterySOCRule.useCase]
		if announcement.actor != batterySOCRule.actor || announcement.announced.session != session ||
			!slices.Contains(announcement.scenarios, batterySOCRule.scenario) {
			continue
		}
		for _, sample := range entity.batteryMeasurements(session) {
			sample.Device = remote.deviceAddress
			out = append(out, sample)
		}
	}
	return out
}

func (entity *remoteRetainedEntity) batteryMeasurements(session uint64) []QualifiedBatterySOC {
	if entity.entityType != string(spinemodel.EntityTypeTypeBattery) || len(entity.address) == 0 {
		return nil
	}
	var out []QualifiedBatterySOC
	for _, feature := range remoteSortedKeys(entity.batterySOC) {
		measurement := entity.batterySOC[feature]
		descriptions, values := measurement.descriptions.current(session), measurement.values.current(session)
		if descriptions == nil || values == nil {
			continue
		}
		for _, row := range values.MeasurementData {
			if row.MeasurementId == nil || row.Value == nil || row.Value.Number == nil ||
				(row.ValueType != nil && *row.ValueType != spinemodel.MeasurementValueTypeTypeValue) ||
				(row.ValueState != nil && *row.ValueState != spinemodel.MeasurementValueStateTypeNormal) {
				continue
			}
			id := *row.MeasurementId
			seen := measurement.observed[id]
			if seen.session != session || seen.at.IsZero() || !batterySOCDescription(descriptions, id) {
				continue
			}
			percent := row.Value.GetValue()
			if math.IsNaN(percent) || percent < 0 || percent > 100 {
				continue
			}
			out = append(out, QualifiedBatterySOC{
				Entity: slices.Clone(entity.address), Feature: uint64(feature), Measurement: uint64(id),
				Generation: session, ObservedAt: seen.at, Carrier: seen.source,
				Coefficient: int64(*row.Value.Number), Scale: int8(remoteDeref(row.Value.Scale)),
			})
		}
	}
	return out
}

func batterySOCDescription(descriptions *spinemodel.MeasurementDescriptionListDataType, id spinemodel.MeasurementIdType) bool {
	matched := false
	for _, row := range descriptions.MeasurementDescriptionData {
		if row.MeasurementId == nil || *row.MeasurementId != id {
			continue
		}
		if matched || remoteDeref(row.MeasurementType) != batterySOCRule.measurement ||
			remoteDeref(row.ScopeType) != batterySOCRule.scope || string(remoteDeref(row.Unit)) != batterySOCRule.unit {
			return false
		}
		matched = true
	}
	return matched
}

func (useCases *remoteUseCases) publishReadings(ski string, payload spineapi.EventPayload) {
	if useCases.publish == nil {
		return
	}
	switch payload.Data.(type) {
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType, *spinemodel.DeviceConfigurationKeyValueListDataType,
		*spinemodel.NodeManagementUseCaseDataType, *spinemodel.SetpointDescriptionListDataType,
		*spinemodel.SetpointConstraintsListDataType, *spinemodel.SetpointListDataType,
		*spinemodel.HvacSystemFunctionSetpointRelationListDataType:
		useCases.publish(useCases, ski)
	case *spinemodel.MeasurementDescriptionListDataType, *spinemodel.MeasurementListDataType,
		*spinemodel.ElectricalConnectionDescriptionListDataType, *spinemodel.ElectricalConnectionParameterDescriptionListDataType:
		if !isNilRawRuntimeValue(payload.Entity) {
			switch payload.Entity.EntityType() {
			case spinemodel.EntityTypeTypeBatterySystem, spinemodel.EntityTypeTypePVSystem, spinemodel.EntityTypeTypeBattery:
				useCases.publish(useCases, ski)
			}
		}
	}
}

func (handler *runtimeServiceHandler) publishQualifiedReadings(useCases *remoteUseCases, ski string) {
	handler.qualifiedReadingsMu.Lock()
	defer handler.qualifiedReadingsMu.Unlock()
	for _, observation := range handler.remoteMonitoringObservations() {
		if observation.RemoteSKI != ski || !observation.Paired || observation.SessionState != "connected" || observation.SessionIndex == 0 {
			continue
		}
		handler.notifySource(useCases.qualifiedReadings(observation))
		return
	}
}

func (handler *runtimeServiceHandler) reconcileQualifiedReadingsTrust() {
	handler.qualifiedReadingsMu.Lock()
	defer handler.qualifiedReadingsMu.Unlock()
	handler.mu.Lock()
	useCases := handler.remoteUseCases
	handler.mu.Unlock()
	if useCases == nil {
		return
	}
	for _, observation := range handler.remoteMonitoringObservations() {
		if observation.SessionState != "connected" || observation.SessionIndex == 0 {
			continue
		}
		notice := useCases.qualifiedReadings(observation)
		if !observation.Paired || len(notice.Configuration) != 0 || len(notice.AggregateEnergy) != 0 || len(notice.BatterySOC) != 0 || len(notice.RoomSetpoints) != 0 {
			handler.notifySource(notice)
		}
	}
}

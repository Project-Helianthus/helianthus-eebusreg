package eebusfacade

import (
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
	notice.AggregateEnergy = append(remote.qualifiedAggregateEnergy(session), remote.qualifiedGridFeedIn(session)...)
	notice.RoomSetpoints = useCases.qualifiedRoomSetpoints(observation.RemoteSKI, remote, session)
	return notice
}

func (remote *remoteRetainedRemote) qualifiedGridFeedIn(session uint64) []QualifiedAggregateEnergy {
	var out []QualifiedAggregateEnergy
	const useCase = spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		announcement, ok := entity.announcements[useCase]
		if !isGridFeedInEntity(entity.entityType) || !ok || announcement.announced.session != session ||
			announcement.actor != spinemodel.UseCaseActorTypeGridConnectionPoint || !slices.Contains(announcement.scenarios, 3) {
			continue
		}
		for _, rule := range remoteUseCaseRules {
			if rule.useCase != useCase || rule.name != "energyFeedIn" {
				continue
			}
			matches := entity.matches(rule, announcement)
			if len(matches) != 1 {
				continue
			}
			match := matches[0]
			value := match.value
			if value.session != session || value.at.IsZero() || value.measurementFeature == nil {
				continue
			}
			featureID := *value.measurementFeature
			measurementID := spinemodel.MeasurementIdType(match.measurementID)
			number := entity.aggregate.measurements[featureID].number(rule, measurementID, value.number, session)
			if number == nil {
				continue
			}
			direction := AggregateDirection{
				Session: session, MeasurementFeature: uint64(featureID), MeasurementID: uint64(measurementID),
				Coefficient: int64(*number.Number), Scale: int8(remoteDeref(number.Scale)),
			}
			if !entity.aggregate.attachConnection(&direction, measurementID, session) || direction.PositiveDirection != "consume" {
				continue
			}
			out = append(out, QualifiedAggregateEnergy{
				Device: remote.deviceAddress, Entity: slices.Clone(entity.address), EntityType: entity.entityType,
				Actor: string(announcement.actor), Field: rule.name, Unit: rule.unit,
				ObservedAt: value.at, Carrier: value.source, Direction: direction,
			})
		}
	}
	return out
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
			case spinemodel.EntityTypeTypeBatterySystem, spinemodel.EntityTypeTypePVSystem,
				spinemodel.EntityTypeTypeGridConnectionPointOfPremises, spinemodel.EntityTypeTypeCEM:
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
		if !observation.Paired || len(notice.Configuration) != 0 || len(notice.AggregateEnergy) != 0 || len(notice.RoomSetpoints) != 0 {
			handler.notifySource(notice)
		}
	}
}

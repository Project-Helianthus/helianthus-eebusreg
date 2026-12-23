package eebusfacade

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const (
	monitoredTextLimit       = 4096
	monitoredUnstated        = "unstated"
	monitoredRankRelayed     = "relayed"
	monitoredRankSecondary   = "secondary"
	monitoredConnectedField  = "connected"
	monitoredConnectedSource = "value/" + monitoredConnectedField
)

type monitoredDevice struct {
	Device     string
	Generation uint64
	Entities   []monitoredEntity
}

type monitoredEntity struct {
	Entity     []uint64
	Parent     []uint64
	EntityType string
	Actor      string
	Readings   []monitoredReading
}

type monitoredReading struct {
	Field           string
	Phase           string
	Text            string
	Unit            string
	Carrier         string
	Rank            string
	Selector        string
	EnergyDirection string
	ObservedAt      time.Time
}

var monitoredUseCases = []spinemodel.UseCaseNameType{
	spinemodel.UseCaseNameTypeMonitoringOfBattery,
	spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint,
	spinemodel.UseCaseNameTypeVisualizationOfAggregatedBatteryData,
	spinemodel.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData,
	spinemodel.UseCaseNameTypeEVSECommissioningAndConfiguration,
	spinemodel.UseCaseNameTypeEVCommissioningAndConfiguration,
	spinemodel.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging,
	spinemodel.UseCaseNameTypeEVStateOfCharge,
	spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption,
}

func monitoredHandedOverElsewhere(rule remoteUseCaseRule) bool {
	switch rule.useCase {
	case spinemodel.UseCaseNameTypeMonitoringOfBattery:
		return true
	case spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint:
		return rule.name == "powerLimitationFactor" || rule.name == "energyFeedIn"
	case spinemodel.UseCaseNameTypeVisualizationOfAggregatedBatteryData:
		return rule.name == "energyCharged" || rule.name == "energyDischarged"
	case spinemodel.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData:
		return rule.name == "yieldTotal"
	}
	return false
}

func (useCases *remoteUseCases) monitors(ski string, entity spineapi.EntityRemoteInterface) bool {
	if isNilRawRuntimeValue(entity) || entity.Address() == nil {
		return false
	}
	_, key := remoteEntityKey(entity.Address().Entity)
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	remote := useCases.remotes[ski]
	if remote == nil {
		return false
	}
	retained := remote.entities[key]
	return retained != nil && len(retained.announcements) != 0
}

func (remote *remoteRetainedRemote) qualifiedMonitored(session uint64) monitoredDevice {
	out := monitoredDevice{Device: remote.deviceAddress, Generation: session}
	qualified := make(map[string]monitoredEntity)
	for _, slot := range remoteSortedKeys(remote.entities) {
		if value, ok := remote.entities[slot].qualifiedMonitored(session); ok {
			qualified[slot] = value
		}
	}
	remote.completeChargingStation(qualified, session)
	for _, slot := range remoteSortedKeys(qualified) {
		entity := qualified[slot]
		if len(entity.Readings) == 0 && entity.EntityType != string(spinemodel.EntityTypeTypeEVSE) {
			continue
		}
		out.Entities = append(out.Entities, entity)
	}
	rankChargerPhases(out.Entities, remote.chargerOf)
	return out
}

func (remote *remoteRetainedRemote) completeChargingStation(qualified map[string]monitoredEntity, session uint64) {
	occupied := make(map[string]bool)
	for _, slot := range remoteSortedKeys(qualified) {
		entity := qualified[slot]
		if entity.EntityType != string(spinemodel.EntityTypeTypeEV) {
			continue
		}
		if slices.ContainsFunc(entity.Readings, func(reading monitoredReading) bool {
			return reading.Field == monitoredConnectedField
		}) {
			occupied[remote.chargerOf(entity.Entity)] = true
		}
		for key, parent := range remote.entities {
			if _, known := qualified[key]; !known && parent.entityType == string(spinemodel.EntityTypeTypeEVSE) &&
				slices.Equal(parent.address, entity.Parent) {
				qualified[key] = parent.monitoredEntity(string(spinemodel.UseCaseActorTypeEVSE))
			}
		}
	}
	for _, slot := range remoteSortedKeys(remote.entities) {
		station, left := remote.entities[slot], remote.vehiclesLeft[slot]
		if station.entityType != string(spinemodel.EntityTypeTypeEVSE) || occupied[slot] ||
			left.session != session || left.at.IsZero() {
			continue
		}
		entity, known := qualified[slot]
		if !known {
			entity = station.monitoredEntity(string(spinemodel.UseCaseActorTypeEVSE))
		}
		entity.Readings = append(entity.Readings, monitoredReading{
			Field: monitoredConnectedField, Text: strconv.FormatBool(false), Carrier: left.source,
			Selector: monitoredConnectedSource, ObservedAt: left.at,
		})
		qualified[slot] = entity
	}
}

func (remote *remoteRetainedRemote) chargerOf(address []uint64) string {
	charger, depth, only, chargers := "", 0, "", 0
	for _, slot := range remoteSortedKeys(remote.entities) {
		station := remote.entities[slot]
		if station.entityType != string(spinemodel.EntityTypeTypeEVSE) {
			continue
		}
		only, chargers = slot, chargers+1
		if length := len(station.address); length > depth && length <= len(address) &&
			slices.Equal(station.address, address[:length]) {
			charger, depth = slot, length
		}
	}
	if charger == "" && chargers == 1 {
		return only
	}
	return charger
}

func rankChargerPhases(entities []monitoredEntity, chargerOf func([]uint64) string) {
	claimed := make(map[string]bool)
	for _, kind := range []spinemodel.EntityTypeType{spinemodel.EntityTypeTypeEV, spinemodel.EntityTypeTypeEVSE} {
		taken := make(map[string]bool)
		for index := range entities {
			entity := &entities[index]
			if entity.EntityType != string(kind) {
				continue
			}
			entity.Readings = slices.DeleteFunc(entity.Readings, func(reading monitoredReading) bool {
				if reading.Phase == "" {
					return false
				}
				key := chargerOf(entity.Entity) + "/" + reading.Field + "/" + reading.Phase
				duplicate := taken[key]
				taken[key] = true
				return duplicate
			})
			for position := range entity.Readings {
				reading := &entity.Readings[position]
				if reading.Phase != "" && claimed[chargerOf(entity.Entity)+"/"+reading.Field+"/"+reading.Phase] {
					reading.Rank = monitoredRankSecondary
				}
			}
		}
		for key := range taken {
			claimed[key] = true
		}
	}
}

func (entity *remoteRetainedEntity) monitoredEntity(actor string) monitoredEntity {
	return monitoredEntity{
		Entity: slices.Clone(entity.address), Parent: entity.parentAddress(), EntityType: entity.entityType, Actor: actor,
	}
}

// ofSession is a view of the entity without the entries an earlier session left, so they cannot win a selection.
func (entity *remoteRetainedEntity) ofSession(session uint64) *remoteRetainedEntity {
	out := *entity
	out.descriptions = maps.Clone(entity.descriptions)
	maps.DeleteFunc(out.descriptions, func(_ uint, row remoteRetainedDescription) bool { return row.session != session })
	earlier := func(value remoteRetainedValue) bool { return value.session != session }
	out.measurements = maps.Clone(entity.measurements)
	maps.DeleteFunc(out.measurements, func(_ uint, value remoteRetainedValue) bool { return earlier(value) })
	out.named = maps.Clone(entity.named)
	maps.DeleteFunc(out.named, func(_ string, value remoteRetainedValue) bool { return earlier(value) })
	out.limits = make(map[uint]map[string]remoteRetainedValue, len(entity.limits))
	for id, limits := range entity.limits {
		out.limits[id] = maps.Clone(limits)
		maps.DeleteFunc(out.limits[id], func(_ string, value remoteRetainedValue) bool { return earlier(value) })
	}
	return &out
}

func (entity *remoteRetainedEntity) qualifiedMonitored(session uint64) (monitoredEntity, bool) {
	entity = entity.ofSession(session)
	actor := ""
	var readings []monitoredReading
	seen := make(map[string]bool)
	for _, useCase := range monitoredUseCases {
		announcement, ok := entity.announcements[useCase]
		if !ok || announcement.announced.session != session {
			continue
		}
		for _, rule := range remoteUseCaseRules {
			if rule.useCase != useCase || rule.actor != announcement.actor || !slices.Contains(announcement.scenarios, rule.scenario) {
				continue
			}
			if actor == "" {
				actor = string(rule.actor)
			}
			if monitoredHandedOverElsewhere(rule) {
				continue
			}
			matches := entity.matches(rule, announcement)
			if rule.named == "identification" && len(matches) != 1 {
				continue
			}
			for _, match := range matches {
				key := rule.name + "/" + match.phase
				if seen[key] {
					continue
				}
				if reading, ok := entity.monitoredReading(rule, match, session); ok {
					seen[key] = true
					readings = append(readings, reading)
				}
			}
		}
	}
	if actor == "" || entity.entityType == "" {
		return monitoredEntity{}, false
	}
	out := entity.monitoredEntity(actor)
	if entity.entityType == string(spinemodel.EntityTypeTypeCEM) && actor == string(spinemodel.UseCaseActorTypeGridConnectionPoint) {
		for index := range readings {
			readings[index].Rank = monitoredRankRelayed
		}
	}
	for index := range readings {
		if !entity.signedReading(actor, readings[index].Field) {
			readings[index].EnergyDirection = ""
		}
	}
	out.Readings = readings
	return out, true
}

func (entity *remoteRetainedEntity) signedReading(actor, field string) bool {
	if field == "powerPerPhase" {
		return true
	}
	if field != "power" {
		return false
	}
	switch spinemodel.EntityTypeType(entity.entityType) {
	case spinemodel.EntityTypeTypeGridConnectionPointOfPremises, spinemodel.EntityTypeTypeEVSE,
		spinemodel.EntityTypeTypePVSystem, spinemodel.EntityTypeTypeBatterySystem:
		return true
	case spinemodel.EntityTypeTypeCEM:
		return actor == string(spinemodel.UseCaseActorTypeGridConnectionPoint)
	}
	return false
}

func (entity *remoteRetainedEntity) monitoredReading(
	rule remoteUseCaseRule, match remoteRuleMatch, session uint64,
) (monitoredReading, bool) {
	value := match.value
	if value.session != session || value.at.IsZero() {
		return monitoredReading{}, false
	}
	selector := "value/" + rule.name
	if rule.measurement != "" {
		if entity.descriptions[match.measurementID].session != session {
			return monitoredReading{}, false
		}
		selector = fmt.Sprintf("measurement/%d", match.measurementID)
	}
	text := value.text
	switch value.kind {
	case RemoteMonitoringKindNumber:
		text = value.decimal
	case RemoteMonitoringKindBoolean:
		text = strconv.FormatBool(value.flag)
	}
	if text == "" || len(text) > monitoredTextLimit {
		return monitoredReading{}, false
	}
	reading := monitoredReading{
		Field: rule.name, Phase: match.phase, Text: text, Unit: rule.unit, Carrier: value.source,
		Selector: selector, ObservedAt: value.at,
	}
	if rule.name != "power" && rule.name != "powerPerPhase" {
		return reading, true
	}
	switch rule.useCase {
	case spinemodel.UseCaseNameTypeVisualizationOfAggregatedBatteryData,
		spinemodel.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData:
		if witness := entity.aggregate.direction(rule, match, session); witness != nil {
			reading.EnergyDirection = witness.PositiveDirection
		}
	default:
		reading.EnergyDirection = entity.aggregate.statedDirection(match.measurementID, session)
	}
	return reading, true
}

func (evidence *aggregateEvidence) statedDirection(id uint, session uint64) string {
	result := ""
	for _, feature := range remoteSortedKeys(evidence.connections) {
		connection := evidence.connections[feature]
		parameters, descriptions := connection.parameters.current(session), connection.descriptions.current(session)
		if parameters == nil || descriptions == nil {
			continue
		}
		for _, parameter := range parameters.ElectricalConnectionParameterDescriptionData {
			if parameter.MeasurementId == nil || uint(*parameter.MeasurementId) != id || parameter.ElectricalConnectionId == nil {
				continue
			}
			for _, row := range descriptions.ElectricalConnectionDescriptionData {
				if row.ElectricalConnectionId == nil || *row.ElectricalConnectionId != *parameter.ElectricalConnectionId {
					continue
				}
				stated := string(spinemodel.EnergyDirectionTypeConsume)
				if row.PositiveEnergyDirection != nil {
					stated = string(*row.PositiveEnergyDirection)
				}
				if result != "" && result != stated {
					return monitoredUnstated
				}
				result = stated
			}
		}
	}
	return result
}

func (entity *remoteRetainedEntity) recordConnectionEvidence(payload spineapi.EventPayload, session uint64) {
	switch spinemodel.EntityTypeType(entity.entityType) {
	case spinemodel.EntityTypeTypePVSystem, spinemodel.EntityTypeTypeBatterySystem:
		return
	}
	feature := payload.Feature
	if isGridFeedInEntity(entity.entityType) || isNilRawRuntimeValue(feature) || feature.Address() == nil ||
		feature.Address().Feature == nil || feature.Role() != spinemodel.RoleTypeServer ||
		feature.Type() != spinemodel.FeatureTypeTypeElectricalConnection {
		return
	}
	entity.aggregate.recordConnectionFeature(*feature.Address().Feature, payload, session)
}

func (remote *remoteRetainedRemote) noteVehicleDeparture(key string, left remoteRetainedValue) {
	for existing, entity := range remote.entities {
		if (existing != key && !strings.HasPrefix(existing, key+".")) || entity.entityType != string(spinemodel.EntityTypeTypeEV) {
			continue
		}
		announcement, ok := entity.announcements[spinemodel.UseCaseNameTypeEVCommissioningAndConfiguration]
		if ok && announcement.announced.session == left.session && slices.Contains(announcement.scenarios, 1) {
			if remote.vehiclesLeft == nil {
				remote.vehiclesLeft = make(map[string]remoteRetainedValue)
			}
			remote.vehiclesLeft[remote.chargerOf(entity.address)] = left
		}
	}
}

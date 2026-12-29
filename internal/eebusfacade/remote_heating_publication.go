package eebusfacade

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const heatingTextLimit = 256

type heatingValue struct {
	Device     string
	Entity     []uint64
	EntityType string
	Field      string
	Text       string
	Unit       string
	Feature    uint64
	Selector   uint64
	Generation uint64
	ObservedAt time.Time
	Carrier    string
}

type remoteHeatingFeature struct {
	feature                 spineapi.FeatureRemoteInterface
	generation              uint64
	measurementDescriptions aggregateList[model.MeasurementDescriptionListDataType]
	measurements            aggregateList[model.MeasurementListDataType]
	setpointDescriptions    aggregateList[model.SetpointDescriptionListDataType]
	setpoints               aggregateList[model.SetpointListDataType]
	functions               aggregateList[model.HvacSystemFunctionDescriptionListDataType]
	modes                   aggregateList[model.HvacOperationModeDescriptionListDataType]
	relations               aggregateList[model.HvacSystemFunctionOperationModeRelationListDataType]
	states                  aggregateList[model.HvacSystemFunctionListDataType]
	overruns                aggregateList[model.HvacOverrunDescriptionListDataType]
	overrunStates           aggregateList[model.HvacOverrunListDataType]
	constraints             aggregateList[model.SetpointConstraintsListDataType]
	labels                  aggregateList[model.DeviceClassificationUserDataType]
	stamps                  map[uint]remoteRetainedValue
	// described reports that the measurement descriptions include a whole list.
	// Partial updates alone leave the other rows of the feature unknown.
	described bool
}

func heatingEntityType(entityType model.EntityTypeType) bool {
	switch entityType {
	case model.EntityTypeTypeDHWCircuit, model.EntityTypeTypeHeatingZone, model.EntityTypeTypeHvacRoom, model.EntityTypeTypeTemperatureSensor:
		return true
	}
	return false
}

func heatingDevice(device spineapi.DeviceRemoteInterface) bool {
	if isNilRawRuntimeValue(device) {
		return false
	}
	return slices.ContainsFunc(device.Entities(), func(entity spineapi.EntityRemoteInterface) bool {
		return !isNilRawRuntimeValue(entity) && heatingEntityType(entity.EntityType())
	})
}

func heatingFunctions(entityType model.EntityTypeType, featureType model.FeatureTypeType) []model.FunctionType {
	measurement := []model.FunctionType{model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData}
	systemFunction := []model.FunctionType{
		model.FunctionTypeHvacSystemFunctionDescriptionListData, model.FunctionTypeHvacOperationModeDescriptionListData,
		model.FunctionTypeHvacSystemFunctionOperationModeRelationListData, model.FunctionTypeHvacSystemFunctionListData,
	}
	switch {
	case entityType == model.EntityTypeTypeDHWCircuit && featureType == model.FeatureTypeTypeSetpoint:
		return []model.FunctionType{model.FunctionTypeSetpointDescriptionListData, model.FunctionTypeSetpointConstraintsListData, model.FunctionTypeSetpointListData}
	case entityType == model.EntityTypeTypeDHWCircuit && featureType == model.FeatureTypeTypeHvac:
		return append(systemFunction, model.FunctionTypeHvacOverrunDescriptionListData, model.FunctionTypeHvacOverrunListData)
	case entityType == model.EntityTypeTypeHvacRoom && featureType == model.FeatureTypeTypeHvac:
		return systemFunction
	case featureType == model.FeatureTypeTypeMeasurement && (entityType == model.EntityTypeTypeDHWCircuit ||
		entityType == model.EntityTypeTypeHvacRoom || entityType == model.EntityTypeTypeTemperatureSensor):
		return measurement
	case entityType == model.EntityTypeTypeHeatingZone && featureType == model.FeatureTypeTypeDeviceClassification:
		return []model.FunctionType{model.FunctionTypeDeviceClassificationUserData}
	}
	return nil
}

func heatingReadFunctions(feature spineapi.FeatureRemoteInterface) []model.FunctionType {
	if feature.Role() != model.RoleTypeServer || isNilRawRuntimeValue(feature.Entity()) {
		return nil
	}
	if deviceInformation(feature.Entity()) && feature.Type() == model.FeatureTypeTypeDeviceClassification {
		return []model.FunctionType{model.FunctionTypeDeviceClassificationManufacturerData}
	}
	return heatingFunctions(feature.Entity().EntityType(), feature.Type())
}

func (entity *remoteRetainedEntity) recordHeating(payload spineapi.EventPayload, observed remoteRetainedValue) {
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || feature.Role() != model.RoleTypeServer ||
		!slices.Contains(heatingFunctions(model.EntityTypeType(entity.entityType), feature.Type()), payload.Function) {
		return
	}
	address := feature.Address()
	if address == nil || address.Feature == nil || address.Device == nil || payload.Device.Address() == nil ||
		*address.Device != *payload.Device.Address() ||
		!slices.Equal(address.Entity, payload.Entity.Address().Entity) ||
		!sameRawRuntimeValue(feature.Entity(), payload.Entity) ||
		!sameRawRuntimeValue(payload.Device.FeatureByAddress(address), feature) ||
		!roomSetpointReadable(feature, payload.Function) {
		return
	}
	if entity.heating == nil {
		entity.heating = make(map[model.AddressFeatureType]*remoteHeatingFeature)
	}
	stored := entity.heating[*address.Feature]
	if stored == nil || stored.generation != observed.session || !sameRawRuntimeValue(stored.feature, feature) {
		stored = &remoteHeatingFeature{feature: feature, generation: observed.session, stamps: make(map[uint]remoteRetainedValue)}
		entity.heating[*address.Feature] = stored
	}
	stored.retain(payload, observed)
}

func (stored *remoteHeatingFeature) retain(payload spineapi.EventPayload, observed remoteRetainedValue) {
	session := observed.session
	switch data := payload.Data.(type) {
	case *model.MeasurementDescriptionListDataType:
		stored.measurementDescriptions.retain(payload, session)
		whole := data != nil && payload.FilterPartial == nil && payload.FilterDelete == nil
		stored.described = stored.measurementDescriptions.current(session) != nil && (whole || stored.described)
	case *model.MeasurementListDataType:
		stored.measurements.retain(payload, session)
		if data != nil {
			for _, row := range data.MeasurementData {
				if row.MeasurementId != nil && row.Value != nil {
					stored.stamps[uint(*row.MeasurementId)] = observed
				}
			}
		}
	case *model.SetpointDescriptionListDataType:
		stored.setpointDescriptions.retain(payload, session)
	case *model.SetpointListDataType:
		stored.setpoints.retain(payload, session)
		if data != nil {
			for _, row := range data.SetpointData {
				if row.SetpointId != nil && row.Value != nil {
					stored.stamps[uint(*row.SetpointId)] = observed
				}
			}
		}
	case *model.HvacSystemFunctionDescriptionListDataType:
		stored.functions.retain(payload, session)
	case *model.HvacOperationModeDescriptionListDataType:
		stored.modes.retain(payload, session)
	case *model.HvacSystemFunctionOperationModeRelationListDataType:
		stored.relations.retain(payload, session)
	case *model.HvacSystemFunctionListDataType:
		stored.states.retain(payload, session)
		if data != nil {
			for _, row := range data.HvacSystemFunctionData {
				if row.SystemFunctionId != nil {
					stored.stamps[uint(*row.SystemFunctionId)] = observed
				}
			}
		}
	case *model.HvacOverrunDescriptionListDataType:
		stored.overruns.retain(payload, session)
	case *model.HvacOverrunListDataType:
		stored.overrunStates.retain(payload, session)
	case *model.SetpointConstraintsListDataType:
		stored.constraints.retain(payload, session)
	case *model.DeviceClassificationUserDataType:
		stored.labels.retain(payload, session)
		stored.stamps[0] = observed
	}
}

type heatingQualification struct {
	remote  *remoteRetainedRemote
	session uint64
	out     []heatingValue
}

func (useCases *remoteUseCases) qualifiedHeating(ski string, remote *remoteRetainedRemote, session uint64) []heatingValue {
	if isNilRawRuntimeValue(useCases.local) {
		return nil
	}
	device := useCases.local.RemoteDeviceForSki(ski)
	if isNilRawRuntimeValue(device) || device.Address() == nil || string(*device.Address()) != remote.deviceAddress {
		return nil
	}
	entities := heatingEntities(device)
	qualification := &heatingQualification{remote: remote, session: session}
	if circuits := entities[model.EntityTypeTypeDHWCircuit]; len(circuits) == 1 {
		qualification.hotWater(circuits[0])
	}
	if sensor, ok := qualification.outdoorSensor(entities[model.EntityTypeTypeTemperatureSensor]); ok {
		qualification.temperature(sensor, sensor, "outdoor_air_temperature",
			model.CommodityTypeTypeAir, model.ScopeTypeTypeOutsideAirTemperature)
	}
	zones, rooms := entities[model.EntityTypeTypeHeatingZone], entities[model.EntityTypeTypeHvacRoom]
	for _, room := range rooms {
		qualification.room(room)
	}
	for index, zone := range zones {
		room, ok := heatingRoomForZone(zone, zones, rooms)
		if !ok && len(zones) == len(rooms) {
			// Preserve positional readings when the topology gives no unique room.
			room, ok = rooms[index], true
		}
		if ok {
			qualification.zone(zone, room, index+1)
		}
	}
	if len(qualification.out) == 0 {
		return nil
	}
	if information := entities[model.EntityTypeTypeDeviceInformation]; len(information) == 1 {
		qualification.identity(information[0])
	}
	return qualification.out
}

func heatingEntities(device spineapi.DeviceRemoteInterface) map[model.EntityTypeType][]spineapi.EntityRemoteInterface {
	entities := make(map[model.EntityTypeType][]spineapi.EntityRemoteInterface)
	for _, entity := range device.Entities() {
		if !isNilRawRuntimeValue(entity) && entity.Address() != nil {
			entities[entity.EntityType()] = append(entities[entity.EntityType()], entity)
		}
	}
	for _, list := range entities {
		slices.SortFunc(list, func(left, right spineapi.EntityRemoteInterface) int {
			return slices.Compare(left.Address().Entity, right.Address().Entity)
		})
	}
	return entities
}

func heatingRoomForZone(
	zone spineapi.EntityRemoteInterface, zones, rooms []spineapi.EntityRemoteInterface,
) (spineapi.EntityRemoteInterface, bool) {
	address := zone.Address().Entity
	room, unique := onlyRow(rooms, func(room spineapi.EntityRemoteInterface) bool {
		return heatingChildOf(room, address)
	})
	// An explicit child takes precedence. Multiple children leave the zone ambiguous.
	if room != nil {
		return room, unique
	}
	if len(address) < 2 {
		return nil, false
	}
	parent := address[:len(address)-1]
	if entity := zone.Device().Entity(parent); !isNilRawRuntimeValue(entity) && entity.EntityType() == model.EntityTypeTypeHeatingZone {
		return nil, false
	}
	sibling := func(entity spineapi.EntityRemoteInterface) bool { return heatingChildOf(entity, parent) }
	if _, uniqueZone := onlyRow(zones, sibling); !uniqueZone {
		return nil, false
	}
	return onlyRow(rooms, sibling)
}

func heatingChildOf(entity spineapi.EntityRemoteInterface, parent []model.AddressEntityType) bool {
	address := entity.Address().Entity
	return len(address) > 1 && slices.Equal(parent, address[:len(address)-1])
}

func flatHeatingEntities(entities []spineapi.EntityRemoteInterface) bool {
	for _, entity := range entities {
		if len(entity.Address().Entity) != 1 {
			return false
		}
	}
	return true
}

func (qualification *heatingQualification) retained(entity spineapi.EntityRemoteInterface) *remoteRetainedEntity {
	_, key := remoteEntityKey(entity.Address().Entity)
	retained := qualification.remote.entities[key]
	if retained == nil || retained.entityType != string(entity.EntityType()) {
		return nil
	}
	return retained
}

func (qualification *heatingQualification) source(
	entity spineapi.EntityRemoteInterface, featureType model.FeatureTypeType,
) (*remoteHeatingFeature, bool) {
	var current spineapi.FeatureRemoteInterface
	for _, feature := range entity.Features() {
		if isNilRawRuntimeValue(feature) || feature.Role() != model.RoleTypeServer || feature.Type() != featureType {
			continue
		}
		if current != nil {
			return nil, false
		}
		current = feature
	}
	retained := qualification.retained(entity)
	if current == nil || current.Address() == nil || current.Address().Feature == nil || retained == nil {
		return nil, false
	}
	stored := retained.heating[*current.Address().Feature]
	if stored == nil || stored.generation != qualification.session || !sameRawRuntimeValue(stored.feature, current) {
		return nil, false
	}
	return stored, true
}

func (qualification *heatingQualification) emit(
	entity spineapi.EntityRemoteInterface, field, text, unit string, feature, selector uint64, stamp remoteRetainedValue,
) {
	if stamp.session != qualification.session || stamp.at.IsZero() || text == "" {
		return
	}
	address, _ := remoteEntityKey(entity.Address().Entity)
	qualification.out = append(qualification.out, heatingValue{
		Device: qualification.remote.deviceAddress, Entity: address, EntityType: string(entity.EntityType()),
		Field: field, Text: text, Unit: unit, Feature: feature, Selector: selector,
		Generation: qualification.session, ObservedAt: stamp.at, Carrier: stamp.source,
	})
}

// outdoorSensor returns the sensor whose description on this connection states
// the outside air scope. Sensors of equipment use the same entity type. More than
// one such description leaves the outdoor sensor unknown, whether or not each has
// a value: the reading must not move to another sensor when a value is lost. A
// complete outdoor row may arrive in a partial list. Every other readable sensor
// needs a full description to establish that it has no outdoor row.
func (qualification *heatingQualification) outdoorSensor(
	sensors []spineapi.EntityRemoteInterface,
) (outdoor spineapi.EntityRemoteInterface, ok bool) {
	stated := 0
	for _, sensor := range sensors {
		retained := qualification.retained(sensor)
		for _, feature := range sensor.Features() {
			if isNilRawRuntimeValue(feature) || feature.Address() == nil || feature.Address().Feature == nil ||
				!slices.Contains(heatingReadFunctions(feature), model.FunctionTypeMeasurementDescriptionListData) ||
				!roomSetpointReadable(feature, model.FunctionTypeMeasurementDescriptionListData) {
				continue
			}
			var stored *remoteHeatingFeature
			if retained != nil {
				stored = retained.heating[*feature.Address().Feature]
			}
			if stored == nil || !sameRawRuntimeValue(stored.feature, feature) {
				return nil, false
			}
			descriptions := stored.measurementDescriptions.current(qualification.session)
			if descriptions == nil {
				return nil, false
			}
			hasOutdoorScope := false
			for _, row := range descriptions.MeasurementDescriptionData {
				if remoteDeref(row.ScopeType) == model.ScopeTypeTypeOutsideAirTemperature {
					outdoor = sensor
					stated++
					hasOutdoorScope = true
				}
			}
			if !stored.described && !hasOutdoorScope {
				return nil, false
			}
		}
	}
	return outdoor, stated == 1
}

func (qualification *heatingQualification) temperature(
	target, origin spineapi.EntityRemoteInterface, field string,
	commodity model.CommodityTypeType, scope model.ScopeTypeType,
) {
	stored, ok := qualification.source(origin, model.FeatureTypeTypeMeasurement)
	if !ok || !roomSetpointReadable(stored.feature, model.FunctionTypeMeasurementDescriptionListData) ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeMeasurementListData) {
		return
	}
	descriptions, values := stored.measurementDescriptions.current(qualification.session), stored.measurements.current(qualification.session)
	if descriptions == nil || values == nil {
		return
	}
	description, ok := onlyRow(descriptions.MeasurementDescriptionData, func(row model.MeasurementDescriptionDataType) bool {
		return remoteDeref(row.ScopeType) == scope
	})
	if !ok || description.MeasurementId == nil || remoteDeref(description.CommodityType) != commodity ||
		remoteDeref(description.MeasurementType) != model.MeasurementTypeTypeTemperature ||
		remoteDeref(description.Unit) != model.UnitOfMeasurementTypedegC {
		return
	}
	id := *description.MeasurementId
	value, ok := onlyRow(values.MeasurementData, func(row model.MeasurementDataType) bool {
		return row.MeasurementId != nil && *row.MeasurementId == id &&
			(row.ValueType == nil || *row.ValueType == model.MeasurementValueTypeTypeValue)
	})
	if !ok || value.Value == nil || value.Value.Number == nil {
		return
	}
	qualification.emit(target, field, heatingNumber(nativeSetpointNumber(value.Value)), string(model.UnitOfMeasurementTypedegC),
		uint64(*stored.feature.Address().Feature), uint64(id), stored.stamps[uint(id)])
}

func (qualification *heatingQualification) hotWaterScalar(
	circuit spineapi.EntityRemoteInterface,
) (*remoteHeatingFeature, model.SetpointIdType, model.SetpointDataType, bool) {
	var none model.SetpointDataType
	stored, ok := qualification.source(circuit, model.FeatureTypeTypeSetpoint)
	if !ok || !roomSetpointReadable(stored.feature, model.FunctionTypeSetpointDescriptionListData) ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeSetpointListData) {
		return nil, 0, none, false
	}
	descriptions, values := stored.setpointDescriptions.current(qualification.session), stored.setpoints.current(qualification.session)
	if descriptions == nil || values == nil {
		return nil, 0, none, false
	}
	description, ok := onlyRow(descriptions.SetpointDescriptionData, func(row model.SetpointDescriptionDataType) bool {
		return remoteDeref(row.ScopeType) == model.ScopeTypeTypeDhwTemperature
	})
	if !ok || description.SetpointId == nil || description.TimeTableId != nil ||
		remoteDeref(description.Unit) != model.UnitOfMeasurementTypedegC ||
		remoteDeref(description.SetpointType) != model.SetpointTypeTypeValueAbsolute {
		return nil, 0, none, false
	}
	id := *description.SetpointId
	value, ok := onlyRow(values.SetpointData, func(row model.SetpointDataType) bool {
		return row.SetpointId != nil && *row.SetpointId == id
	})
	if !ok || value.Value == nil || value.Value.Number == nil || value.ValueMin != nil || value.ValueMax != nil || value.TimePeriod != nil {
		return nil, 0, none, false
	}
	return stored, id, value, true
}

func (qualification *heatingQualification) hotWaterSetpoint(circuit spineapi.EntityRemoteInterface) {
	stored, id, value, ok := qualification.hotWaterScalar(circuit)
	if !ok {
		return
	}
	qualification.emit(circuit, "dhw_temperature_setpoint", heatingNumber(nativeSetpointNumber(value.Value)),
		string(model.UnitOfMeasurementTypedegC), uint64(*stored.feature.Address().Feature), uint64(id), stored.stamps[uint(id)])
}

func (qualification *heatingQualification) systemFunctionState(
	origin spineapi.EntityRemoteInterface, functionType model.HvacSystemFunctionTypeType,
) (*remoteHeatingFeature, model.HvacSystemFunctionIdType, model.HvacSystemFunctionDataType, bool) {
	var none model.HvacSystemFunctionDataType
	stored, ok := qualification.source(origin, model.FeatureTypeTypeHvac)
	if !ok || !roomSetpointReadable(stored.feature, model.FunctionTypeHvacSystemFunctionDescriptionListData) ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeHvacSystemFunctionListData) {
		return nil, 0, none, false
	}
	functions, states := stored.functions.current(qualification.session), stored.states.current(qualification.session)
	if functions == nil || states == nil {
		return nil, 0, none, false
	}
	description, ok := onlyRow(functions.HvacSystemFunctionDescriptionData, func(row model.HvacSystemFunctionDescriptionDataType) bool {
		return remoteDeref(row.SystemFunctionType) == functionType
	})
	if !ok || description.SystemFunctionId == nil {
		return nil, 0, none, false
	}
	id := *description.SystemFunctionId
	state, ok := onlyRow(states.HvacSystemFunctionData, func(row model.HvacSystemFunctionDataType) bool {
		return row.SystemFunctionId != nil && *row.SystemFunctionId == id
	})
	return stored, id, state, ok
}

func (qualification *heatingQualification) systemFunction(
	target, origin spineapi.EntityRemoteInterface, functionType model.HvacSystemFunctionTypeType, modeField, overrunField string,
) {
	stored, id, state, ok := qualification.systemFunctionState(origin, functionType)
	if !ok {
		return
	}
	feature, stamp := uint64(*stored.feature.Address().Feature), stored.stamps[uint(id)]
	if state.CurrentOperationModeId != nil {
		qualification.emit(target, modeField, stored.operationMode(qualification.session, id, *state.CurrentOperationModeId), "",
			feature, uint64(id), stamp)
	}
	if state.IsOperationModeIdChangeable != nil {
		qualification.emit(target, "operation_mode_changeable", strconv.FormatBool(*state.IsOperationModeIdChangeable), "",
			feature, uint64(id), stamp)
	}
	if overrunField == "" || state.IsOverrunActive == nil ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeHvacOverrunDescriptionListData) {
		return
	}
	overruns := stored.overruns.current(qualification.session)
	if overruns == nil {
		return
	}
	if _, ok := onlyRow(overruns.HvacOverrunDescriptionData, func(row model.HvacOverrunDescriptionDataType) bool {
		return remoteDeref(row.OverrunType) == model.HvacOverrunTypeTypeOneTimeDhw && slices.Contains(row.AffectedSystemFunctionId, id)
	}); ok {
		qualification.emit(target, overrunField, strconv.FormatBool(*state.IsOverrunActive), "", feature, uint64(id), stamp)
	}
}

func (stored *remoteHeatingFeature) operationMode(
	session uint64, function model.HvacSystemFunctionIdType, mode model.HvacOperationModeIdType,
) string {
	modes, relations := stored.modes.current(session), stored.relations.current(session)
	if modes == nil || relations == nil ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeHvacOperationModeDescriptionListData) ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeHvacSystemFunctionOperationModeRelationListData) {
		return ""
	}
	relation, ok := onlyRow(relations.HvacSystemFunctionOperationModeRelationData,
		func(row model.HvacSystemFunctionOperationModeRelationDataType) bool {
			return row.SystemFunctionId != nil && *row.SystemFunctionId == function
		})
	if !ok || !slices.Contains(relation.OperationModeId, mode) {
		return ""
	}
	description, ok := onlyRow(modes.HvacOperationModeDescriptionData, func(row model.HvacOperationModeDescriptionDataType) bool {
		return row.OperationModeId != nil && *row.OperationModeId == mode
	})
	if !ok {
		return ""
	}
	return string(remoteDeref(description.OperationModeType))
}

func (qualification *heatingQualification) hotWater(circuit spineapi.EntityRemoteInterface) {
	qualification.temperature(circuit, circuit, "dhw_temperature",
		model.CommodityTypeTypeDomestichotwater, model.ScopeTypeTypeDhwTemperature)
	qualification.hotWaterSetpoint(circuit)
	qualification.systemFunction(circuit, circuit, model.HvacSystemFunctionTypeTypeDhw, "dhw_mode", "one_time_dhw")
}

func (qualification *heatingQualification) room(room spineapi.EntityRemoteInterface) {
	qualification.temperature(room, room, "room_air_temperature",
		model.CommodityTypeTypeAir, model.ScopeTypeTypeRoomAirTemperature)
	qualification.systemFunction(room, room, model.HvacSystemFunctionTypeTypeHeating, "room_mode", "")
}

func (qualification *heatingQualification) zone(zone, room spineapi.EntityRemoteInterface, number int) {
	qualification.temperature(zone, room, "air_temperature",
		model.CommodityTypeTypeAir, model.ScopeTypeTypeRoomAirTemperature)
	qualification.systemFunction(zone, room, model.HvacSystemFunctionTypeTypeHeating, "zone_mode", "")
	if retained := qualification.retained(room); retained != nil {
		if value, ok := retained.qualifiedRoomSetpoint(room.Features(), qualification.session); ok {
			qualification.emit(zone, "temperature_setpoint", heatingNumber(value.Value), string(model.UnitOfMeasurementTypedegC),
				value.Feature, value.Selector, remoteRetainedValue{at: value.ObservedAt, source: value.Carrier, session: value.Generation})
		}
	}
	stored, ok := qualification.source(zone, model.FeatureTypeTypeDeviceClassification)
	if !ok || !roomSetpointReadable(stored.feature, model.FunctionTypeDeviceClassificationUserData) {
		return
	}
	data := stored.labels.current(qualification.session)
	if data == nil {
		return
	}
	if label := string(remoteDeref(data.UserLabel)); label != "" && len(label) <= heatingTextLimit {
		qualification.emit(zone, "name", "Zone "+strconv.Itoa(number), "",
			uint64(*stored.feature.Address().Feature), 0, stored.stamps[0])
	}
}

func (qualification *heatingQualification) identity(information spineapi.EntityRemoteInterface) {
	retained := qualification.retained(information)
	if retained == nil {
		return
	}
	for _, name := range []struct{ native, field string }{{"brandName", "brand_name"}, {"vendorName", "vendor_name"}} {
		if value := retained.named[name.native]; len(value.text) <= heatingTextLimit {
			qualification.emit(information, name.field, value.text, "", 0, 0, value)
		}
	}
}

func onlyRow[T any](rows []T, match func(T) bool) (found T, ok bool) {
	count := 0
	for _, row := range rows {
		if match(row) {
			found = row
			count++
		}
	}
	return found, count == 1
}

func heatingNumber(value NativeSetpointNumber) string {
	return fmt.Sprintf("%de%d", value.Coefficient, value.Scale)
}

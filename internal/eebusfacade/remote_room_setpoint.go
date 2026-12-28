package eebusfacade

import (
	"math/big"
	"slices"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const roomSetpointRelation = model.FunctionTypeHvacSystemFunctionSetPointRelationListData

// NativeSetpointNumber preserves the exact decimal value Coefficient × 10^Scale.
// An omitted native scale is represented by zero.
type NativeSetpointNumber struct {
	Coefficient int64
	Scale       int8
}

// QualifiedRoomSetpoint is a scalar room-temperature reading tied to its native
// address, selector, and connection generation. Nil Limits means the reading
// qualified, but the source did not establish a writable target.
type QualifiedRoomSetpoint struct {
	Device     string
	Entity     []uint64
	Feature    uint64
	Selector   uint64
	Generation uint64
	ObservedAt time.Time
	Carrier    string
	Value      NativeSetpointNumber
	Limits     *RoomSetpointLimits
}

// RoomSetpointLimits contains the inclusive bounds reported for the reading's
// own selector. A nil Step means the source supplied no increment.
type RoomSetpointLimits struct {
	Minimum NativeSetpointNumber
	Maximum NativeSetpointNumber
	Step    *NativeSetpointNumber
}

type remoteRoomSetpoint struct {
	feature              spineapi.FeatureRemoteInterface
	generation           uint64
	descriptions         *spine.FunctionData[model.SetpointDescriptionListDataType]
	constraints          *spine.FunctionData[model.SetpointConstraintsListDataType]
	values               *spine.FunctionData[model.SetpointListDataType]
	stamps               map[model.SetpointIdType]remoteRetainedValue
	relation             map[model.SetpointIdType]bool
	descriptionComplete  bool
	valueWriteEvidence   bool
	constraintsUncertain bool
	uncertainLimits      map[model.SetpointIdType]bool
}

func roomSetpointFunctions(feature spineapi.FeatureRemoteInterface) []model.FunctionType {
	if feature.Role() != model.RoleTypeServer || isNilRawRuntimeValue(feature.Entity()) ||
		feature.Entity().EntityType() != model.EntityTypeTypeHvacRoom {
		return nil
	}
	switch feature.Type() {
	case model.FeatureTypeTypeSetpoint:
		return []model.FunctionType{model.FunctionTypeSetpointDescriptionListData, model.FunctionTypeSetpointConstraintsListData, model.FunctionTypeSetpointListData}
	case model.FeatureTypeTypeHvac:
		return []model.FunctionType{roomSetpointRelation}
	}
	return nil
}

func (entity *remoteRetainedEntity) recordRoomSetpoint(payload spineapi.EventPayload, observed remoteRetainedValue) {
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || !slices.Contains(roomSetpointFunctions(feature), payload.Function) {
		return
	}
	address := feature.Address()
	if address == nil || address.Feature == nil || address.Device == nil || payload.Device.Address() == nil ||
		*address.Device != *payload.Device.Address() ||
		!slices.Equal(address.Entity, payload.Entity.Address().Entity) ||
		!sameRuntimeRemoteDevice(feature.Device(), payload.Device) ||
		!sameRawRuntimeValue(feature.Entity(), payload.Entity) ||
		!sameRawRuntimeValue(payload.Device.FeatureByAddress(address), feature) ||
		!roomSetpointReadable(feature, payload.Function) {
		return
	}
	if entity.roomSetpoints == nil {
		entity.roomSetpoints = make(map[model.AddressFeatureType]*remoteRoomSetpoint)
	}
	stored := entity.roomSetpoints[*address.Feature]
	if stored == nil || stored.generation != observed.session || !sameRawRuntimeValue(stored.feature, feature) {
		stored = &remoteRoomSetpoint{
			feature: feature, generation: observed.session,
			descriptions: spine.NewFunctionData[model.SetpointDescriptionListDataType](model.FunctionTypeSetpointDescriptionListData),
			constraints:  spine.NewFunctionData[model.SetpointConstraintsListDataType](model.FunctionTypeSetpointConstraintsListData),
			values:       spine.NewFunctionData[model.SetpointListDataType](model.FunctionTypeSetpointListData),
		}
		entity.roomSetpoints[*address.Feature] = stored
	}
	switch data := payload.Data.(type) {
	case *model.SetpointDescriptionListDataType:
		if payload.Function == model.FunctionTypeSetpointDescriptionListData {
			if _, err := stored.descriptions.UpdateData(false, true, data, payload.FilterPartial, payload.FilterDelete); err != nil {
				stored.descriptionComplete = false
			} else if payload.FilterPartial == nil && payload.FilterDelete == nil {
				stored.descriptionComplete = data != nil
			}
		}
	case *model.SetpointConstraintsListDataType:
		if payload.Function == model.FunctionTypeSetpointConstraintsListData {
			stored.recordConstraints(payload, data)
		}
	case *model.SetpointListDataType:
		if payload.Function == model.FunctionTypeSetpointListData && data != nil {
			stored.recordValues(payload, data, observed)
		}
	case *model.HvacSystemFunctionSetpointRelationListDataType:
		if payload.Function == roomSetpointRelation {
			stored.relation = roomSetpointModeSelectors(payload, data)
		}
	}
}

func (stored *remoteRoomSetpoint) recordConstraints(payload spineapi.EventPayload, data *model.SetpointConstraintsListDataType) {
	if _, err := stored.constraints.UpdateData(false, true, data, payload.FilterPartial, payload.FilterDelete); err == nil {
		if payload.FilterPartial == nil && payload.FilterDelete == nil {
			stored.constraintsUncertain = false
			stored.uncertainLimits = nil
		}
		return
	}

	// Keep the last accepted table. A failed update only invalidates write
	// evidence for selectors it could have changed, until a full list arrives.
	if stored.uncertainLimits == nil {
		stored.uncertainLimits = make(map[model.SetpointIdType]bool)
	}
	hasRows := data != nil && len(data.SetpointConstraintsData) != 0
	for _, filter := range []*model.FilterType{payload.FilterPartial, payload.FilterDelete} {
		if filter == nil {
			continue
		}
		if selector := filter.SetpointConstraintsListDataSelectors; selector != nil && selector.SetpointId != nil {
			stored.uncertainLimits[*selector.SetpointId] = true
		} else if filter == payload.FilterDelete || !hasRows {
			stored.constraintsUncertain = true
		}
	}
	if hasRows {
		for _, row := range data.SetpointConstraintsData {
			if row.SetpointId == nil {
				stored.constraintsUncertain = true
			} else {
				stored.uncertainLimits[*row.SetpointId] = true
			}
		}
	}
}

func (stored *remoteRoomSetpoint) recordValues(payload spineapi.EventPayload, data *model.SetpointListDataType, observed remoteRetainedValue) {
	if _, err := stored.values.UpdateData(false, true, data, payload.FilterPartial, payload.FilterDelete); err != nil {
		stored.valueWriteEvidence = false
		return
	}
	if payload.FilterPartial == nil && payload.FilterDelete == nil {
		stored.valueWriteEvidence = true
	}
	touched := make(map[model.SetpointIdType]bool)
	for _, row := range data.SetpointData {
		if row.SetpointId != nil && row.Value != nil {
			touched[*row.SetpointId] = true
		}
	}
	stamps := make(map[model.SetpointIdType]remoteRetainedValue)
	for _, row := range stored.values.DataCopy().SetpointData {
		if row.SetpointId == nil || row.Value == nil || row.Value.Number == nil {
			continue
		}
		id := *row.SetpointId
		if touched[id] {
			stamps[id] = observed
		} else if stamp, ok := stored.stamps[id]; ok {
			stamps[id] = stamp
		}
	}
	stored.stamps = stamps
}

func roomSetpointModeSelectors(payload spineapi.EventPayload, data *model.HvacSystemFunctionSetpointRelationListDataType) map[model.SetpointIdType]bool {
	if data == nil || payload.FilterPartial != nil || payload.FilterDelete != nil {
		return nil
	}
	keys := make(map[model.SetpointIdType]bool)
	for _, row := range data.HvacSystemFunctionSetpointRelationData {
		if row.SystemFunctionId == nil || row.OperationModeId == nil {
			return nil
		}
		for _, id := range row.SetpointId {
			keys[id] = true
		}
	}
	return keys
}

func roomSetpointReadable(feature spineapi.FeatureRemoteInterface, function model.FunctionType) bool {
	access := feature.Operations()[function]
	return access != nil && access.Read()
}

func (useCases *remoteUseCases) qualifiedRoomSetpoints(ski string, remote *remoteRetainedRemote, session uint64) []QualifiedRoomSetpoint {
	if isNilRawRuntimeValue(useCases.local) {
		return nil
	}
	device := useCases.local.RemoteDeviceForSki(ski)
	if isNilRawRuntimeValue(device) || device.Address() == nil || string(*device.Address()) != remote.deviceAddress {
		return nil
	}
	var out []QualifiedRoomSetpoint
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		if entity.entityType != string(model.EntityTypeTypeHvacRoom) {
			continue
		}
		address := make([]model.AddressEntityType, len(entity.address))
		for i, part := range entity.address {
			address[i] = model.AddressEntityType(part)
		}
		if current := device.Entity(address); !isNilRawRuntimeValue(current) && current.EntityType() == model.EntityTypeTypeHvacRoom {
			if value, ok := entity.qualifiedRoomSetpoint(current.Features(), session); ok {
				value.Device = remote.deviceAddress
				value.Entity = slices.Clone(entity.address)
				out = append(out, value)
			}
		}
	}
	return out
}

func (entity *remoteRetainedEntity) qualifiedRoomSetpoint(features []spineapi.FeatureRemoteInterface, session uint64) (QualifiedRoomSetpoint, bool) {
	var zero QualifiedRoomSetpoint
	var source *remoteRoomSetpoint
	modeSelectors := make(map[model.SetpointIdType]bool)
	setpointServers := 0
	for _, feature := range features {
		if isNilRawRuntimeValue(feature) || feature.Role() != model.RoleTypeServer ||
			feature.Address() == nil || feature.Address().Feature == nil {
			continue
		}
		stored := entity.roomSetpoints[*feature.Address().Feature]
		current := stored != nil && stored.generation == session && sameRawRuntimeValue(stored.feature, feature)
		switch feature.Type() {
		case model.FeatureTypeTypeSetpoint:
			setpointServers++
			if current {
				source = stored
			}
		case model.FeatureTypeTypeHvac:
			if feature.Operations()[roomSetpointRelation] == nil {
				continue
			}
			if !current || stored.relation == nil || !roomSetpointReadable(feature, roomSetpointRelation) {
				return zero, false
			}
			for id := range stored.relation {
				modeSelectors[id] = true
			}
		}
	}
	if setpointServers != 1 || source == nil {
		return zero, false
	}
	return source.qualified(modeSelectors)
}

func (stored *remoteRoomSetpoint) qualified(modeSelectors map[model.SetpointIdType]bool) (QualifiedRoomSetpoint, bool) {
	var result QualifiedRoomSetpoint
	feature := stored.feature
	descriptions, values := stored.descriptions.DataCopy(), stored.values.DataCopy()
	if descriptions == nil || !stored.descriptionComplete || values == nil || !roomSetpointReadable(feature, model.FunctionTypeSetpointDescriptionListData) ||
		!roomSetpointReadable(feature, model.FunctionTypeSetpointListData) {
		return result, false
	}
	var scalar *model.SetpointIdType
	for _, row := range descriptions.SetpointDescriptionData {
		if row.SetpointId == nil || modeSelectors[*row.SetpointId] ||
			remoteDeref(row.ScopeType) != model.ScopeTypeTypeRoomAirTemperature {
			continue
		}
		if scalar != nil || row.TimeTableId != nil || remoteDeref(row.Unit) != model.UnitOfMeasurementTypedegC ||
			remoteDeref(row.SetpointType) != model.SetpointTypeTypeValueAbsolute {
			return result, false
		}
		scalar = row.SetpointId
	}
	if scalar == nil {
		return result, false
	}
	for _, row := range values.SetpointData {
		if row.SetpointId == nil || *row.SetpointId != *scalar {
			continue
		}
		stamp, present := stored.stamps[*scalar]
		if result.Carrier != "" || !present || row.Value == nil || row.Value.Number == nil ||
			row.ValueMin != nil || row.ValueMax != nil || row.TimePeriod != nil {
			return QualifiedRoomSetpoint{}, false
		}
		result = QualifiedRoomSetpoint{
			Feature: uint64(*feature.Address().Feature), Selector: uint64(*scalar), Generation: stored.generation,
			ObservedAt: stamp.at, Carrier: stamp.source, Value: nativeSetpointNumber(row.Value),
		}
		if stored.valueWriteEvidence && feature.Operations()[model.FunctionTypeSetpointListData].WritePartial() &&
			remoteDeref(row.IsSetpointChangeable) &&
			roomSetpointReadable(feature, model.FunctionTypeSetpointConstraintsListData) {
			result.Limits = stored.limits(*scalar, result.Value)
		}
	}
	return result, result.Carrier != ""
}

func (stored *remoteRoomSetpoint) limits(id model.SetpointIdType, value NativeSetpointNumber) *RoomSetpointLimits {
	if stored.constraintsUncertain || stored.uncertainLimits[id] {
		return nil
	}
	data := stored.constraints.DataCopy()
	if data == nil {
		return nil
	}
	var limits *RoomSetpointLimits
	for _, row := range data.SetpointConstraintsData {
		if row.SetpointId == nil || *row.SetpointId != id {
			continue
		}
		if limits != nil || row.SetpointRangeMin == nil || row.SetpointRangeMin.Number == nil ||
			row.SetpointRangeMax == nil || row.SetpointRangeMax.Number == nil {
			return nil
		}
		limits = &RoomSetpointLimits{Minimum: nativeSetpointNumber(row.SetpointRangeMin), Maximum: nativeSetpointNumber(row.SetpointRangeMax)}
		if row.SetpointStepSize != nil {
			if row.SetpointStepSize.Number == nil || *row.SetpointStepSize.Number <= 0 {
				return nil
			}
			step := nativeSetpointNumber(row.SetpointStepSize)
			limits.Step = &step
		}
		observed := value.exact()
		if limits.Minimum.exact().Cmp(observed) > 0 || limits.Maximum.exact().Cmp(observed) < 0 {
			return nil
		}
	}
	return limits
}

func nativeSetpointNumber(value *model.ScaledNumberType) NativeSetpointNumber {
	return NativeSetpointNumber{Coefficient: int64(*value.Number), Scale: int8(remoteDeref(value.Scale))}
}

func (number NativeSetpointNumber) exact() *big.Rat {
	exponent := int64(number.Scale)
	scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(max(exponent, -exponent)), nil))
	value := new(big.Rat).SetInt64(number.Coefficient)
	if exponent < 0 {
		return value.Quo(value, scale)
	}
	return value.Mul(value, scale)
}

func (bridge *rawFeatureRuntimeBridge) readRoomSetpoint(entry *remoteSubscriptionEntry, client spineapi.FeatureLocalInterface) {
	bridge.mu.Lock()
	active := bridge.remoteSubscriptions.active[entry.key] == entry && !entry.lease.retired
	// A refresh replaces the remote of the lease under this lock.
	remote := entry.lease.remote
	bridge.mu.Unlock()
	if !active {
		return
	}

	// Subscription actions are serialized. Carry forward only successful
	// requests for functions that are still readable on this refresh.
	previous := entry.roomSetpointReads
	entry.roomSetpointReads = nil
	feature := remote.FeatureByAddress(&entry.address)
	if isNilRawRuntimeValue(feature) {
		return
	}
	for _, function := range append(roomSetpointFunctions(feature), heatingReadFunctions(feature)...) {
		if !roomSetpointReadable(feature, function) {
			continue
		}
		if !previous[function] {
			if _, err := client.RequestRemoteData(function, nil, nil, feature); err != nil {
				continue
			}
		}
		if entry.roomSetpointReads == nil {
			entry.roomSetpointReads = make(map[model.FunctionType]bool)
		}
		entry.roomSetpointReads[function] = true
	}
}

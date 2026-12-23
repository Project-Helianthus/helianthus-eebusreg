package eebusfacade

import (
	"slices"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

// remoteListRow remembers which feature and session stated a list row, so a later list of that feature can remove it.
type remoteListRow[T any] struct {
	feature spinemodel.AddressFeatureType
	session uint64
	data    T
}

func listFeature(payload spineapi.EventPayload) spinemodel.AddressFeatureType {
	if isNilRawRuntimeValue(payload.Feature) || payload.Feature.Address() == nil {
		return 0
	}
	return remoteDeref(payload.Feature.Address().Feature)
}

// removedRows returns the IDs that a list removes from what its feature stated in this session. A list without
// filters replaces the whole list, a delete filter removes what it selects and a partial list keeps the rest.
func removedRows[T any](
	stored map[uint]remoteListRow[T], payload spineapi.EventPayload, session uint64,
	stated []T, holds func(T) (uint, bool),
) []uint {
	feature := listFeature(payload)
	var ids []uint
	var kept []T
	for _, id := range remoteSortedKeys(stored) {
		if row := stored[id]; row.feature == feature && row.session == session {
			ids, kept = append(ids, id), append(kept, row.data)
		}
	}
	switch {
	case payload.FilterDelete != nil:
		kept, _ = spinemodel.UpdateList(false, kept, nil, nil, payload.FilterDelete)
	case payload.FilterPartial == nil:
		kept = stated
	}
	remaining := make(map[uint]bool, len(kept))
	for _, row := range kept {
		if id, ok := holds(row); ok {
			remaining[id] = true
		}
	}
	return slices.DeleteFunc(ids, func(id uint) bool { return remaining[id] })
}

func measurementValueRow(item spinemodel.MeasurementDataType) bool {
	return item.ValueType == nil || *item.ValueType == spinemodel.MeasurementValueTypeTypeValue
}

func (entity *remoteRetainedEntity) recordMeasurements(
	payload spineapi.EventPayload, data *spinemodel.MeasurementListDataType, value remoteRetainedValue,
) {
	if entity.measurementRows == nil {
		entity.measurementRows = make(map[uint]remoteListRow[spinemodel.MeasurementDataType])
	}
	for _, id := range removedRows(entity.measurementRows, payload, value.session, data.MeasurementData,
		func(item spinemodel.MeasurementDataType) (uint, bool) {
			if item.MeasurementId == nil || item.Value == nil || item.Value.Number == nil || !measurementValueRow(item) {
				return 0, false
			}
			return uint(*item.MeasurementId), true
		}) {
		delete(entity.measurements, id)
		delete(entity.measurementRows, id)
	}
	for _, item := range data.MeasurementData {
		if item.MeasurementId == nil || !measurementValueRow(item) {
			continue
		}
		id := uint(*item.MeasurementId)
		normal := item.ValueState == nil || *item.ValueState == spinemodel.MeasurementValueStateTypeNormal
		if item.Value == nil || item.Value.Number == nil {
			if !normal {
				delete(entity.measurements, id)
				delete(entity.measurementRows, id)
			}
			continue
		}
		observed := value.asNumber(item.Value.GetValue())
		if normal {
			observed = value.asScaled(item.Value)
		}
		entity.measurements[id] = observed
		entity.measurementRows[id] = remoteListRow[spinemodel.MeasurementDataType]{
			feature: listFeature(payload), session: value.session, data: item,
		}
	}
}

func (entity *remoteRetainedEntity) recordMeasurementDescriptions(
	payload spineapi.EventPayload, data *spinemodel.MeasurementDescriptionListDataType, session uint64,
) {
	if entity.descriptionRows == nil {
		entity.descriptionRows = make(map[uint]remoteListRow[spinemodel.MeasurementDescriptionDataType])
	}
	for _, id := range removedRows(entity.descriptionRows, payload, session, data.MeasurementDescriptionData,
		func(item spinemodel.MeasurementDescriptionDataType) (uint, bool) {
			if item.MeasurementId == nil {
				return 0, false
			}
			return uint(*item.MeasurementId), true
		}) {
		delete(entity.descriptions, id)
		delete(entity.descriptionRows, id)
	}
	for _, item := range data.MeasurementDescriptionData {
		if item.MeasurementId != nil {
			entity.descriptionRows[uint(*item.MeasurementId)] = remoteListRow[spinemodel.MeasurementDescriptionDataType]{
				feature: listFeature(payload), session: session, data: item,
			}
			entity.descriptions[uint(*item.MeasurementId)] = remoteRetainedDescription{
				measurement: remoteDeref(item.MeasurementType), commodity: remoteDeref(item.CommodityType),
				scope: remoteDeref(item.ScopeType), unit: string(remoteDeref(item.Unit)), session: session,
			}
		}
	}
}

package ev

import (
	"reflect"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func (f *seriesFeature) writeCurvePeriods(msg *spineapi.Message, row, committed model.TimeSeriesDataType, removed *model.TimeSeriesSlotIdType) model.ErrorType {
	if !reflect.DeepEqual(row, model.TimeSeriesDataType{
		TimeSeriesId: row.TimeSeriesId, TimePeriod: row.TimePeriod, TimeSeriesSlot: row.TimeSeriesSlot,
	}) || row.TimePeriod.EndTime == nil {
		return rejected("vehicle maximum-power curve period fields")
	}
	start, startErr := row.TimePeriod.StartTime.GetTimeDuration()
	end, endErr := row.TimePeriod.EndTime.GetTimeDuration()
	if startErr != nil || endErr != nil || start < 0 || end <= start {
		return rejected("vehicle maximum-power curve period")
	}
	records, covered, valid := curvePeriodRecords(row.TimeSeriesSlot, end-start)
	if !valid {
		return rejected("vehicle maximum-power curve slot periods")
	}
	// Relative positions describe the complete span. Keeping an unlisted
	// committed slot would add a duration outside that span.
	for _, current := range committed.TimeSeriesSlot {
		currentID := curveSlotID(current)
		if removed != nil && currentID == *removed {
			continue
		}
		if _, retained := covered[currentID]; !retained {
			return rejected("vehicle maximum-power curve period omission")
		}
	}
	records = append([]semreg.FieldRecord{{
		coordinationField("curve.end", secondsValue(end)),
		coordinationField("curve.start", secondsValue(start)),
	}}, records...)
	args := []semreg.TypedField{
		coordinationField("key.series", unsignedValue(uint(*row.TimeSeriesId))),
		coordinationField("curve.records", semreg.Value{Kind: semreg.ValueRecords, Records: &records}),
		coordinationField("curve.slots_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}),
	}
	if removed != nil {
		selectors := []semreg.FieldRecord{{coordinationField("key.series_slot", unsignedValue(uint(*removed)))}}
		args = append(args, coordinationField("curve.removed_slots", semreg.Value{Kind: semreg.ValueRecords, Records: &selectors}))
	}
	return f.dispatchCurve(msg, args)
}

func curveSlotID(slot model.TimeSeriesSlotType) model.TimeSeriesSlotIdType {
	if slot.TimeSeriesSlotId != nil {
		return *slot.TimeSeriesSlotId
	}
	return 0
}

func curvePeriodRecords(slots []model.TimeSeriesSlotType, span time.Duration) ([]semreg.FieldRecord, map[model.TimeSeriesSlotIdType]struct{}, bool) {
	records := make([]semreg.FieldRecord, 0, len(slots))
	covered := make(map[model.TimeSeriesSlotIdType]struct{}, len(slots))
	var offset time.Duration
	for i, slot := range slots {
		id := curveSlotID(slot)
		if _, seen := covered[id]; seen || (i > 0 && id <= curveSlotID(slots[i-1])) {
			return nil, nil, false
		}
		start, end, ok := curveSlotPeriod(slot, slots[i+1:])
		if !ok || start != offset || end > span {
			return nil, nil, false
		}
		maximum := wireQuantity(slot.MaxValue, "unit.watt")
		if maximum.Quantity == nil || *slot.MaxValue.Number < 0 {
			return nil, nil, false
		}
		record := semreg.FieldRecord{
			coordinationField("curve.duration", secondsValue(end-start)),
			coordinationField("curve.maximum_power", maximum),
			coordinationField("key.series_slot", unsignedValue(uint(id))),
		}
		records = append(records, record)
		covered[id] = struct{}{}
		offset = end
	}
	return records, covered, offset == span
}

func curveSlotPeriod(slot model.TimeSeriesSlotType, rest []model.TimeSeriesSlotType) (time.Duration, time.Duration, bool) {
	if slot.TimePeriod == nil || slot.TimePeriod.StartTime == nil || !reflect.DeepEqual(slot, model.TimeSeriesSlotType{
		TimeSeriesSlotId: slot.TimeSeriesSlotId, TimePeriod: slot.TimePeriod, MaxValue: slot.MaxValue,
	}) {
		return 0, 0, false
	}
	endTime := slot.TimePeriod.EndTime
	if endTime == nil && len(rest) != 0 && rest[0].TimePeriod != nil {
		endTime = rest[0].TimePeriod.StartTime
	}
	if endTime == nil {
		return 0, 0, false
	}
	start, startErr := slot.TimePeriod.StartTime.GetTimeDuration()
	end, endErr := endTime.GetTimeDuration()
	return start, end, startErr == nil && endErr == nil && end > start
}

func publishedCurveRecords(records []semreg.FieldRecord, period *model.TimePeriodType, facts map[seriesFactKey]semreg.Value, id model.TimeSeriesIdType) ([]model.TimeSeriesSlotType, *model.TimePeriodType) {
	slots := make([]model.TimeSeriesSlotType, 0, len(records))
	for _, record := range records {
		fields := make(map[semreg.DefinitionID]semreg.Value, len(record))
		for _, field := range record {
			fields[field.ID] = field.Value
		}
		get := func(field string) semreg.Value { return fields[semreg.DefinitionID(coordination+field)] }
		slot, ok := indexValue(get("key.series_slot"))
		if !ok {
			start, end := relativeSeconds(get("curve.start")), relativeSeconds(get("curve.end"))
			period = &model.TimePeriodType{StartTime: start, EndTime: end}
			continue
		}
		slotID := model.TimeSeriesSlotIdType(slot)
		recordPresence := get("curve.slot_present").Boolean
		scopedPresence := seriesValue(facts, id, slotID, "curve.slot_present").Boolean
		if (recordPresence != nil && !*recordPresence) || (scopedPresence != nil && !*scopedPresence) {
			continue
		}
		maximum := scaled(get("curve.maximum_power"), quantityRow{"unit.watt", identity})
		duration := durationSeconds(get("curve.duration"))
		if maximum == nil || duration == nil {
			return nil, period
		}
		slots = append(slots, model.TimeSeriesSlotType{TimeSeriesSlotId: &slotID, Duration: duration, MaxValue: maximum})
	}
	return slots, period
}

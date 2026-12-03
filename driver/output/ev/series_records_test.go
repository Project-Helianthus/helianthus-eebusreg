package ev

import (
	"reflect"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestCurvePeriodRecordsUseAdjacentNativeStart(t *testing.T) {
	first := model.TimeSeriesSlotType{
		TimePeriod: &model.TimePeriodType{StartTime: ptr(model.AbsoluteOrRelativeTimeType("PT0S"))},
		MaxValue:   scaledNumber(31, 2),
	}
	last := model.TimeSeriesSlotType{
		TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(1)),
		TimePeriod: &model.TimePeriodType{
			StartTime: ptr(model.AbsoluteOrRelativeTimeType("PT10M")),
			EndTime:   ptr(model.AbsoluteOrRelativeTimeType("PT25M")),
		},
		MaxValue: scaledNumber(33, 2),
	}
	slots := []model.TimeSeriesSlotType{first, last}
	records, covered, valid := curvePeriodRecords(slots, 25*time.Minute)
	want := []semreg.FieldRecord{
		{
			coordinationField("curve.duration", secondsValue(10*time.Minute)),
			coordinationField("curve.maximum_power", wireQuantity(first.MaxValue, "unit.watt")),
			coordinationField("key.series_slot", unsignedValue(0)),
		},
		{
			coordinationField("curve.duration", secondsValue(15*time.Minute)),
			coordinationField("curve.maximum_power", wireQuantity(last.MaxValue, "unit.watt")),
			coordinationField("key.series_slot", unsignedValue(1)),
		},
	}
	if !valid || !reflect.DeepEqual(records, want) || len(covered) != 2 || first.TimeSeriesSlotId != nil {
		t.Fatalf("unexpected normalized curve: %+v, %+v, %v", records, covered, valid)
	}
	slots[1].TimePeriod.EndTime = nil
	if _, _, valid := curvePeriodRecords(slots, 25*time.Minute); valid {
		t.Fatal("accepted a missing explicit final endpoint")
	}
}

func TestPublishedCurveRecordsKeepSiblingsOfObservedAbsence(t *testing.T) {
	period := &model.TimePeriodType{
		StartTime: ptr(model.AbsoluteOrRelativeTimeType("PT0S")),
		EndTime:   ptr(model.AbsoluteOrRelativeTimeType("PT15M")),
	}
	records := []semreg.FieldRecord{
		{
			coordinationField("curve.slot_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}),
			coordinationField("key.series_slot", unsignedValue(1)),
		},
		{
			coordinationField("curve.duration", secondsValue(15*time.Minute)),
			coordinationField("curve.maximum_power", wireQuantity(scaledNumber(33, 2), "unit.watt")),
			coordinationField("key.series_slot", unsignedValue(2)),
		},
	}
	slots, actualPeriod := publishedCurveRecords(records, period, nil, 7)
	if len(slots) != 1 || curveSlotID(slots[0]) != 2 || actualPeriod != period {
		t.Fatalf("observed absence hid active sibling or parent period: %+v, %+v", slots, actualPeriod)
	}
}

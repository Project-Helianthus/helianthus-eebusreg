package ev

import (
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestUnnumberedTariffRetainsUnobservedNativeFields(t *testing.T) {
	feature := tariffFeature{descriptions: map[tariffKey]incentiveRow{
		{tariff: 2, tier: 1, boundary: 1, incentive: 1}: incentives[1],
	}}
	slot := model.IncentiveTableIncentiveSlotType{
		TimeInterval: &model.TimeTableDataType{
			StartTime: &model.AbsoluteOrRecurringTimeType{Relative: model.NewDurationType(5 * time.Minute)},
		},
		Tier: []model.IncentiveTableTierType{{
			Boundary:  []model.TierBoundaryDataType{{LowerBoundaryValue: scaledNumber(0, 0)}},
			Incentive: []model.IncentiveDataType{{Value: scaledNumber(35, 0)}},
		}},
	}
	record, ok := feature.unnumberedInterval(2, slot)
	if !ok || len(record) != 2 || record[0].ID != coordinationField("tariff.slot_start", secondsValue(0)).ID {
		t.Fatalf("unexpected interval record: %+v", record)
	}
	tiers := *record[1].Value.Records
	if len(tiers) != 1 || len(tiers[0]) != 2 {
		t.Fatalf("unnumbered tier gained an identity: %+v", tiers)
	}
	boundaries := *tiers[0][0].Value.Records
	values := *tiers[0][1].Value.Records
	if len(boundaries) != 1 || len(boundaries[0]) != 2 || len(values) != 1 || len(values[0]) != 1 ||
		values[0][0].Value.Quantity == nil || values[0][0].Value.Quantity.Number.Coefficient != "35" ||
		values[0][0].Value.Quantity.Number.Exponent10 != -2 {
		t.Fatalf("unexpected boundaries and incentive: %+v, %+v", boundaries, values)
	}
	slot.TimeInterval.TimeSlotId = ptr(model.TimeSlotIdType(0))
	if _, ok := feature.unnumberedInterval(2, slot); ok {
		t.Fatal("accepted explicit numbering in an unnumbered tariff list")
	}
	slot.TimeInterval.TimeSlotId = nil
	if _, ok := feature.unnumberedInterval(3, slot); ok {
		t.Fatal("invented a tariff description for a different tariff")
	}
}

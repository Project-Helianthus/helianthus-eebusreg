package ev

import (
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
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
	published, ok := publishedTariffIntervals([]semreg.FieldRecord{record}, 2, feature.descriptions)
	if !ok || len(published) != 1 || published[0].TimeInterval == nil ||
		published[0].TimeInterval.TimeTableId != nil || published[0].TimeInterval.TimeSlotId != nil ||
		published[0].TimeInterval.EndTime != nil || published[0].Tier[0].Tier != nil ||
		published[0].Tier[0].Boundary[0].BoundaryId != nil || published[0].Tier[0].Incentive[0].IncentiveId != nil ||
		number(published[0].Tier[0].Incentive[0].Value) != 35 {
		t.Fatalf("publication changed native shape: %+v", published)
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

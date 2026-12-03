package ev

import (
	"reflect"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func (f *tariffFeature) writeUnnumberedValues(msg *spineapi.Message, table model.IncentiveTableType) model.ErrorType {
	tariff := uint(*table.Tariff.TariffId)
	if msg.FilterPartial != nil || !f.writable[tariff] ||
		!reflect.DeepEqual(*table.Tariff, model.TariffDataType{TariffId: table.Tariff.TariffId}) {
		return rejected("vehicle unnumbered incentive table scope")
	}
	intervals := make([]semreg.FieldRecord, 0, len(table.IncentiveSlot))
	for _, slot := range table.IncentiveSlot {
		record, ok := f.unnumberedInterval(tariff, slot)
		if !ok {
			return rejected("vehicle unnumbered incentive slot")
		}
		intervals = append(intervals, record)
	}
	return f.dispatchValues(msg, []semreg.TypedField{
		coordinationField("key.tariff", unsignedValue(tariff)),
		recordField("tariff.interval_records", intervals),
		coordinationField("tariff.values_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}),
	})
}

func (f *tariffFeature) unnumberedInterval(tariff uint, slot model.IncentiveTableIncentiveSlotType) (semreg.FieldRecord, bool) {
	var record semreg.FieldRecord
	if interval := slot.TimeInterval; interval != nil {
		if !reflect.DeepEqual(*interval, model.TimeTableDataType{StartTime: interval.StartTime, EndTime: interval.EndTime}) {
			return nil, false
		}
		for _, endpoint := range []struct {
			field string
			value *model.AbsoluteOrRecurringTimeType
		}{{"tariff.slot_end", interval.EndTime}, {"tariff.slot_start", interval.StartTime}} {
			if endpoint.value == nil {
				continue
			}
			if !relativeTariffTime(endpoint.value) {
				return nil, false
			}
			offset, err := endpoint.value.Relative.GetTimeDuration()
			if err != nil {
				return nil, false
			}
			record = append(record, coordinationField(endpoint.field, secondsValue(offset)))
		}
	}
	tiers := make([]semreg.FieldRecord, 0, len(slot.Tier))
	for _, tier := range slot.Tier {
		id, ok := unnumberedTierID(tier.Tier, len(slot.Tier))
		if !ok {
			return nil, false
		}
		fields, ok := f.unnumberedTierMembers(tariffKey{tariff: tariff, tier: defaultSelector(id)}, tier)
		if !ok {
			return nil, false
		}
		if id != nil {
			fields = append(semreg.FieldRecord{coordinationField("key.tier", unsignedValue(uint(*id)))}, fields...)
		}
		tiers = append(tiers, fields)
	}
	return append(record, recordField("tariff.tier_records", tiers)), len(tiers) != 0
}

func unnumberedTierID(tier *model.TierDataType, count int) (*model.TierIdType, bool) {
	if tier == nil {
		return nil, count == 1
	}
	return tier.TierId, reflect.DeepEqual(*tier, model.TierDataType{TierId: tier.TierId}) && (tier.TierId != nil || count == 1)
}

func (f *tariffFeature) unnumberedTierMembers(key tariffKey, tier model.IncentiveTableTierType) (semreg.FieldRecord, bool) {
	boundaries := make([]semreg.FieldRecord, 0, len(tier.Boundary))
	for _, boundary := range tier.Boundary {
		record, ok := unnumberedPowerBoundary(boundary, len(tier.Boundary))
		if !ok {
			return nil, false
		}
		boundaries = append(boundaries, record)
	}
	incentives := make([]semreg.FieldRecord, 0, len(tier.Incentive))
	for _, incentive := range tier.Incentive {
		var record semreg.FieldRecord
		if !reflect.DeepEqual(incentive, model.IncentiveDataType{IncentiveId: incentive.IncentiveId, Value: incentive.Value}) ||
			(incentive.IncentiveId == nil && len(tier.Incentive) != 1) {
			return nil, false
		}
		if incentive.IncentiveId != nil {
			record = append(record, coordinationField("key.incentive", unsignedValue(uint(*incentive.IncentiveId))))
		}
		value, ok := f.unnumberedIncentive(key, tier.Boundary, incentive)
		if !ok {
			return nil, false
		}
		incentives = append(incentives, append(record, value))
	}
	return semreg.FieldRecord{
		recordField("tariff.boundary_records", boundaries),
		recordField("tariff.incentive_records", incentives),
	}, len(boundaries) != 0 && len(incentives) != 0
}

func unnumberedPowerBoundary(boundary model.TierBoundaryDataType, count int) (semreg.FieldRecord, bool) {
	if !reflect.DeepEqual(boundary, model.TierBoundaryDataType{
		BoundaryId: boundary.BoundaryId, LowerBoundaryValue: boundary.LowerBoundaryValue, UpperBoundaryValue: boundary.UpperBoundaryValue,
	}) || (boundary.BoundaryId == nil && count != 1) {
		return nil, false
	}
	var record semreg.FieldRecord
	if boundary.BoundaryId != nil {
		record = append(record, coordinationField("key.boundary", unsignedValue(uint(*boundary.BoundaryId))))
	}
	for _, endpoint := range []struct {
		field string
		value *model.ScaledNumberType
	}{{"tariff.lower_power", boundary.LowerBoundaryValue}, {"tariff.upper_power", boundary.UpperBoundaryValue}} {
		if endpoint.value == nil {
			continue
		}
		value := wireQuantity(endpoint.value, "unit.watt")
		if value.Quantity == nil {
			return nil, false
		}
		record = append(record, coordinationField(endpoint.field, value))
	}
	return record, boundary.LowerBoundaryValue != nil || boundary.UpperBoundaryValue != nil
}

func (f *tariffFeature) unnumberedIncentive(key tariffKey, boundaries []model.TierBoundaryDataType, incentive model.IncentiveDataType) (semreg.TypedField, bool) {
	key.incentive = defaultSelector(incentive.IncentiveId)
	var field semreg.TypedField
	for _, boundary := range boundaries {
		key.boundary = defaultSelector(boundary.BoundaryId)
		rule, known := f.descriptions[key]
		if !known {
			return semreg.TypedField{}, false
		}
		value := incentiveQuantity(incentive.Value, rule)
		current := coordinationField("tariff."+rule.field, value)
		if value.Quantity == nil || (field.ID != "" && !reflect.DeepEqual(field, current)) {
			return semreg.TypedField{}, false
		}
		field = current
	}
	return field, field.ID != ""
}

func recordField(name string, records []semreg.FieldRecord) semreg.TypedField {
	return coordinationField(name, semreg.Value{Kind: semreg.ValueRecords, Records: &records})
}

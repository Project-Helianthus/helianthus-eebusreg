package ev

import (
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func publishedTariffIntervals(records []semreg.FieldRecord, tariff uint, registry map[tariffKey]incentiveRow) ([]model.IncentiveTableIncentiveSlotType, bool) {
	slots := make([]model.IncentiveTableIncentiveSlotType, 0, len(records))
	for _, record := range records {
		fields := tariffRecordFields(record)
		tiers := fields["tariff.tier_records"].Records
		if tiers == nil || len(*tiers) == 0 {
			return nil, false
		}
		start, startOK := publishedTariffEndpoint(fields["tariff.slot_start"])
		end, endOK := publishedTariffEndpoint(fields["tariff.slot_end"])
		if !startOK || !endOK {
			return nil, false
		}
		var slot model.IncentiveTableIncentiveSlotType
		if start != nil || end != nil {
			slot.TimeInterval = &model.TimeTableDataType{StartTime: start, EndTime: end}
		}
		for _, tier := range *tiers {
			native, ok := publishedTariffTier(tariffRecordFields(tier), tariff, len(*tiers), registry)
			if !ok {
				return nil, false
			}
			slot.Tier = append(slot.Tier, native)
		}
		slots = append(slots, slot)
	}
	return slots, true
}

func tariffRecordFields(record semreg.FieldRecord) map[string]semreg.Value {
	fields := make(map[string]semreg.Value, len(record))
	for _, field := range record {
		if len(field.ID) > len(coordination) && string(field.ID[:len(coordination)]) == coordination {
			fields[string(field.ID[len(coordination):])] = field.Value
		}
	}
	return fields
}

func publishedTariffEndpoint(value semreg.Value) (*model.AbsoluteOrRecurringTimeType, bool) {
	if value.Kind == "" {
		return nil, true
	}
	duration := durationSeconds(value)
	if duration == nil {
		return nil, false
	}
	return &model.AbsoluteOrRecurringTimeType{Relative: duration}, true
}

func publishedTariffMember[T ~uint](value semreg.Value, count int) (*T, bool) {
	if value.Kind == "" {
		return nil, count == 1
	}
	id, ok := indexValue(value)
	if !ok {
		return nil, false
	}
	return ptr(T(id)), true
}

func publishedTariffTier(fields map[string]semreg.Value, tariff uint, count int, registry map[tariffKey]incentiveRow) (model.IncentiveTableTierType, bool) {
	var tier model.IncentiveTableTierType
	tierID, ok := publishedTariffMember[model.TierIdType](fields["key.tier"], count)
	boundaries, incentives := fields["tariff.boundary_records"].Records, fields["tariff.incentive_records"].Records
	if !ok || boundaries == nil || len(*boundaries) == 0 || incentives == nil || len(*incentives) == 0 {
		return tier, false
	}
	if tierID != nil {
		tier.Tier = &model.TierDataType{TierId: tierID}
	}
	for _, record := range *boundaries {
		fields := tariffRecordFields(record)
		id, ok := publishedTariffMember[model.TierBoundaryIdType](fields["key.boundary"], len(*boundaries))
		if !ok || !recordSymbol(fields, "boundary_kind", "power") {
			return tier, false
		}
		low, high := fields["tariff.lower_power"], fields["tariff.upper_power"]
		lower, upper := scaled(low, quantityRow{"unit.watt", identity}), scaled(high, quantityRow{"unit.watt", identity})
		if (low.Kind != "" && lower == nil) || (high.Kind != "" && upper == nil) {
			return tier, false
		}
		tier.Boundary = append(tier.Boundary, model.TierBoundaryDataType{BoundaryId: id, LowerBoundaryValue: lower, UpperBoundaryValue: upper})
	}
	for _, record := range *incentives {
		fields := tariffRecordFields(record)
		id, ok := publishedTariffMember[model.IncentiveIdType](fields["key.incentive"], len(*incentives))
		if !ok {
			return tier, false
		}
		key := tariffKey{tariff: tariff, tier: defaultSelector(tierID), incentive: defaultSelector(id)}
		value := publishedTariffIncentive(fields, key, tier.Boundary, registry)
		if value == nil {
			return tier, false
		}
		tier.Incentive = append(tier.Incentive, model.IncentiveDataType{IncentiveId: id, Value: value})
	}
	return tier, true
}

func publishedTariffIncentive(fields map[string]semreg.Value, key tariffKey, boundaries []model.TierBoundaryDataType, registry map[tariffKey]incentiveRow) *model.ScaledNumberType {
	var row incentiveRow
	for _, boundary := range boundaries {
		key.boundary = defaultSelector(boundary.BoundaryId)
		current, found := registry[key]
		if !found || (row.field != "" && row != current) {
			return nil
		}
		row = current
	}
	return wireIncentive(fields["tariff."+row.field], row)
}

func tariffSlotIDSupport(owner *semreg.CapabilityInstance, aggregate bool) *bool {
	if owner != nil {
		for _, constraint := range owner.Constraints {
			if constraint.ID == semreg.DefinitionID(coordination+"tariff.slot_ids_supported") && constraint.Value.Boolean != nil {
				return constraint.Value.Boolean
			}
		}
	}
	return ptr(!aggregate)
}

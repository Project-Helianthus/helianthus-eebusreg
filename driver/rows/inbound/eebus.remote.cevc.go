package inbound

import (
	"slices"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

var maximumSeriesRow = CommandRow{
	UseCase: model.UseCaseNameTypeCoordinatedEVCharging, Scenario: 2,
	Feature: model.FeatureTypeTypeTimeSeries, Function: model.FunctionTypeTimeSeriesListData,
	Description:    model.FunctionTypeTimeSeriesDescriptionListData,
	Specialization: "TimeSeries_AcPowerMaxWriteable", CaseArgument: "energy.series.slot_power_maximum",
	Unit: model.UnitOfMeasurementTypeW, SeriesType: model.TimeSeriesTypeTypeConstraints,
}

var incentiveRow = CommandRow{
	UseCase: model.UseCaseNameTypeCoordinatedEVCharging, Scenario: 3,
	Feature: model.FeatureTypeTypeIncentiveTable, Function: model.FunctionTypeIncentiveTableData,
	Description:    model.FunctionTypeIncentiveTableDescriptionData,
	Specialization: "IncentiveTable_SimpleIncentiveTableWriteable",
	CaseArgument:   "energy.incentive.incentive_value", Scope: "simpleIncentiveTable",
}

// MatchesSeries checks that the series describes a writable limit in the row's unit.
func (row CommandRow) MatchesSeries(description model.TimeSeriesDescriptionDataType) bool {
	return row.Function == model.FunctionTypeTimeSeriesListData && description.TimeSeriesId != nil &&
		equalPointer(description.TimeSeriesType, row.SeriesType) && equalPointer(description.TimeSeriesWriteable, true) &&
		equalPointer(description.Unit, row.Unit)
}

// ReadSeriesSlot returns a unique slot from the requested series in the observed list.
func ReadSeriesSlot(observed model.TimeSeriesListDataType, series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType) (model.TimeSeriesSlotType, bool) {
	var result model.TimeSeriesSlotType
	matches, seriesMatches := 0, 0
	for _, entry := range observed.TimeSeriesData {
		if !equalPointer(entry.TimeSeriesId, series) {
			continue
		}
		seriesMatches++
		for _, candidate := range entry.TimeSeriesSlot {
			if matchesSeriesSlot(candidate, slot) {
				result = candidate
				matches++
			}
		}
	}
	return result, seriesMatches == 1 && matches == 1
}

func matchesSeriesSlot(candidate model.TimeSeriesSlotType, slot model.TimeSeriesSlotIdType) bool {
	return equalPointer(candidate.TimeSeriesSlotId, slot) || candidate.TimeSeriesSlotId == nil && slot == 0
}

// ReadIncentiveTariff returns a unique tariff from the observed incentive table.
func ReadIncentiveTariff(observed model.IncentiveTableDataType, tariff model.TariffIdType) (model.IncentiveTableType, bool) {
	var result model.IncentiveTableType
	matches := 0
	for _, entry := range observed.IncentiveTable {
		if entry.Tariff != nil && equalPointer(entry.Tariff.TariffId, tariff) {
			result = entry
			matches++
		}
	}
	return result, matches == 1
}

// MatchesTariff checks that the tariff is writable and serves the row's scope.
func (row CommandRow) MatchesTariff(description model.TariffDescriptionDataType) bool {
	return row.Function == model.FunctionTypeIncentiveTableData && description.TariffId != nil &&
		equalPointer(description.ScopeType, row.Scope) && equalPointer(description.TariffWriteable, true)
}

// SeriesSlotWrite updates the maximum power and duration of a unique observed slot.
// SPINE merges at the series ID, so the payload includes the full slot list.
func SeriesSlotWrite(observed model.TimeSeriesListDataType, series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType, period model.TimePeriodType, duration model.DurationType, maximum model.ScaledNumberType) (model.CmdType, bool) {
	if _, found := ReadSeriesSlot(observed, series, slot); !found {
		return model.CmdType{}, false
	}
	index := slices.IndexFunc(observed.TimeSeriesData, func(entry model.TimeSeriesDataType) bool {
		return equalPointer(entry.TimeSeriesId, series)
	})
	entry := observed.TimeSeriesData[index]
	entry.TimePeriod = &period
	entry.TimeSeriesSlot = slices.Clone(entry.TimeSeriesSlot)
	slotIndex := slices.IndexFunc(entry.TimeSeriesSlot, func(candidate model.TimeSeriesSlotType) bool {
		return matchesSeriesSlot(candidate, slot)
	})
	entry.TimeSeriesSlot[slotIndex].Duration = &duration
	entry.TimeSeriesSlot[slotIndex].MaxValue = &maximum

	function := model.FunctionTypeTimeSeriesListData
	return model.CmdType{
		Function:           &function,
		Filter:             []model.FilterType{*model.NewFilterTypePartial()},
		TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{entry}},
	}, true
}

// SeriesSlotInverse removes a unique slot from the observed series while preserving its siblings.
func SeriesSlotInverse(observed model.TimeSeriesListDataType, series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType) (model.CmdType, bool) {
	if _, found := ReadSeriesSlot(observed, series, slot); !found {
		return model.CmdType{}, false
	}
	index := slices.IndexFunc(observed.TimeSeriesData, func(entry model.TimeSeriesDataType) bool {
		return equalPointer(entry.TimeSeriesId, series)
	})
	entry := observed.TimeSeriesData[index]
	entry.TimeSeriesSlot = slices.DeleteFunc(slices.Clone(entry.TimeSeriesSlot), func(candidate model.TimeSeriesSlotType) bool {
		return matchesSeriesSlot(candidate, slot)
	})
	function := model.FunctionTypeTimeSeriesListData
	filter := model.NewFilterTypePartial()
	if len(entry.TimeSeriesSlot) == 0 {
		// An omitted slot list in a partial write leaves the existing slots in place.
		// Clear the slot element explicitly when removing the final slot.
		filter = &model.FilterType{
			CmdControl:                  &model.CmdControlType{Delete: &model.ElementTagType{}},
			TimeSeriesListDataSelectors: &model.TimeSeriesListDataSelectorsType{TimeSeriesId: &series},
			TimeSeriesDataElements:      &model.TimeSeriesDataElementsType{TimeSeriesSlot: &model.TimeSeriesSlotElementsType{}},
		}
		entry = model.TimeSeriesDataType{TimeSeriesId: &series}
	}
	return model.CmdType{
		Function: &function, Filter: []model.FilterType{*filter},
		TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{entry}},
	}, true
}

// IncentiveTariffInverse builds an unfiltered replacement of the observed values without the selected tariff.
func IncentiveTariffInverse(observed model.IncentiveTableDataType, tariff model.TariffIdType) model.CmdType {
	return incentiveValuesWrite(observed, tariff)
}

func incentiveValuesWrite(observed model.IncentiveTableDataType, tariff model.TariffIdType, replacement ...model.IncentiveTableType) model.CmdType {
	function := model.FunctionTypeIncentiveTableData
	entries := slices.DeleteFunc(slices.Clone(observed.IncentiveTable), func(entry model.IncentiveTableType) bool {
		return entry.Tariff != nil && equalPointer(entry.Tariff.TariffId, tariff)
	})
	return model.CmdType{
		Function:           &function,
		IncentiveTableData: &model.IncentiveTableDataType{IncentiveTable: append(entries, replacement...)},
	}
}

// IncentiveTariffWrite builds unfiltered replacements from the observed lists for one writable tariff.
func IncentiveTariffWrite(row CommandRow, descriptions model.IncentiveTableDescriptionDataType, values model.IncentiveTableDataType, description model.IncentiveTableDescriptionType, table model.IncentiveTableType) ([2]model.CmdType, bool) {
	if description.TariffDescription == nil || !row.MatchesTariff(*description.TariffDescription) ||
		table.Tariff == nil || !equalPointer(table.Tariff.TariffId, *description.TariffDescription.TariffId) {
		return [2]model.CmdType{}, false
	}
	tariff := *description.TariffDescription.TariffId
	entries := slices.DeleteFunc(slices.Clone(descriptions.IncentiveTableDescription), func(entry model.IncentiveTableDescriptionType) bool {
		return entry.TariffDescription != nil && equalPointer(entry.TariffDescription.TariffId, tariff)
	})
	descriptionFunction := model.FunctionTypeIncentiveTableDescriptionData
	return [2]model.CmdType{
		{
			Function: &descriptionFunction,
			IncentiveTableDescriptionData: &model.IncentiveTableDescriptionDataType{
				IncentiveTableDescription: append(entries, description),
			},
		},
		incentiveValuesWrite(values, tariff, table),
	}, true
}

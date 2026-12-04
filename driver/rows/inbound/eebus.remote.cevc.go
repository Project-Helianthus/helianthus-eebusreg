package inbound

import "github.com/Project-Helianthus/helianthus-spine-go/model"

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
			if equalPointer(candidate.TimeSeriesSlotId, slot) || candidate.TimeSeriesSlotId == nil && slot == 0 {
				result = candidate
				matches++
			}
		}
	}
	return result, seriesMatches == 1 && matches == 1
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

// SeriesSlotWrite builds a partial write for the specified slot's maximum power and duration.
func SeriesSlotWrite(series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType, period model.TimePeriodType, duration model.DurationType, maximum model.ScaledNumberType) model.CmdType {
	function := model.FunctionTypeTimeSeriesListData
	return model.CmdType{
		Function: &function,
		Filter:   []model.FilterType{*model.NewFilterTypePartial()},
		TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{{
			TimeSeriesId: &series, TimePeriod: &period,
			TimeSeriesSlot: []model.TimeSeriesSlotType{{TimeSeriesSlotId: &slot, Duration: &duration, MaxValue: &maximum}},
		}}},
	}
}

// SeriesSlotInverse builds a partial deletion addressed to one slot in one series.
func SeriesSlotInverse(series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType) model.CmdType {
	function := model.FunctionTypeTimeSeriesListData
	return model.CmdType{
		Function: &function,
		Filter: []model.FilterType{{
			CmdControl:                  &model.CmdControlType{Delete: &model.ElementTagType{}},
			TimeSeriesListDataSelectors: &model.TimeSeriesListDataSelectorsType{TimeSeriesId: &series, TimeSeriesSlotId: &slot},
		}},
		TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{{TimeSeriesId: &series}}},
	}
}

// IncentiveTariffInverse builds a partial deletion addressed to one tariff.
func IncentiveTariffInverse(tariff model.TariffIdType) model.CmdType {
	function := model.FunctionTypeIncentiveTableData
	return model.CmdType{
		Function: &function,
		Filter: []model.FilterType{{
			CmdControl: &model.CmdControlType{Delete: &model.ElementTagType{}},
			IncentiveTableDataSelectors: &model.IncentiveTableDataSelectorsType{
				Tariff: &model.TariffListDataSelectorsType{TariffId: &tariff},
			},
		}},
		IncentiveTableData: &model.IncentiveTableDataType{IncentiveTable: []model.IncentiveTableType{{
			Tariff: &model.TariffDataType{TariffId: &tariff},
		}}},
	}
}

// IncentiveTariffWrite builds the paired description and value writes for one writable tariff.
func IncentiveTariffWrite(row CommandRow, description model.IncentiveTableDescriptionType, table model.IncentiveTableType) ([2]model.CmdType, bool) {
	if description.TariffDescription == nil || !row.MatchesTariff(*description.TariffDescription) ||
		table.Tariff == nil || !equalPointer(table.Tariff.TariffId, *description.TariffDescription.TariffId) {
		return [2]model.CmdType{}, false
	}
	descriptionFunction := model.FunctionTypeIncentiveTableDescriptionData
	function := model.FunctionTypeIncentiveTableData
	return [2]model.CmdType{
		{
			Function: &descriptionFunction,
			Filter:   []model.FilterType{*model.NewFilterTypePartial()},
			IncentiveTableDescriptionData: &model.IncentiveTableDescriptionDataType{
				IncentiveTableDescription: []model.IncentiveTableDescriptionType{description},
			},
		},
		{
			Function:           &function,
			Filter:             []model.FilterType{*model.NewFilterTypePartial()},
			IncentiveTableData: &model.IncentiveTableDataType{IncentiveTable: []model.IncentiveTableType{table}},
		},
	}, true
}

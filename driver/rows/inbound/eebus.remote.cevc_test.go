package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestCoordinatedChargingRoutesUseDistinctOperations(t *testing.T) {
	useCase := model.UseCaseNameTypeCoordinatedEVCharging
	for _, tc := range []struct {
		operation, argument semreg.DefinitionID
		scenario            uint
		feature             model.FeatureTypeType
		function            model.FunctionType
	}{
		{"energy.operation.modify_series_slot", "energy.series.slot_power_maximum", 2, model.FeatureTypeTypeTimeSeries, model.FunctionTypeTimeSeriesListData},
		{"energy.operation.write_incentive_slot", "energy.incentive.incentive_value", 3, model.FeatureTypeTypeIncentiveTable, model.FunctionTypeIncentiveTableData},
	} {
		got, ok := SelectCommand(tc.operation, true, useCase, []uint{2, 3}, tc.argument)
		if !ok || got.Scenario != tc.scenario || got.Feature != tc.feature || got.Function != tc.function {
			t.Fatalf("%s route = %+v, %v", tc.operation, got, ok)
		}
		if _, ok := SelectCommand(tc.operation, false, useCase, []uint{2, 3}, tc.argument); ok {
			t.Fatal("unpaired peer admitted")
		}
		if _, ok := SelectCommand(tc.operation, true, model.UseCaseNameTypeEVStateOfCharge, []uint{2, 3}, tc.argument); ok {
			t.Fatal("wrong use case admitted")
		}
		if _, ok := SelectCommand(tc.operation, true, useCase, []uint{5 - tc.scenario}, tc.argument); ok {
			t.Fatal("unannounced scenario admitted")
		}
		if _, ok := SelectCommand(tc.operation, true, useCase, []uint{2, 3}, "energy.series.slot_power_nominal"); ok {
			t.Fatal("nominal argument admitted")
		}
		if _, ok := SelectCommand("energy.operation.schedule_sequence", true, useCase, []uint{2, 3}, tc.argument); ok {
			t.Fatal("argument selected a different operation")
		}
	}
}

func TestMaximumSeriesCommandAndReadbackSelectSameSlot(t *testing.T) {
	series, otherSeries := model.TimeSeriesIdType(7), model.TimeSeriesIdType(8)
	slot, sibling := model.TimeSeriesSlotIdType(3), model.TimeSeriesSlotIdType(4)
	duration := model.DurationType("PT15M")
	watts := model.ScaledNumberType{Number: pointer(model.NumberType(31)), Scale: pointer(model.ScaleType(2))}
	observed := model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{{
		TimeSeriesId: &series, TimeSeriesSlot: []model.TimeSeriesSlotType{{TimeSeriesSlotId: &slot}},
	}}}
	write, ok := SeriesSlotWrite(observed, series, slot, model.TimePeriodType{}, duration, watts)
	if !ok || !equalPointer(write.Function, model.FunctionTypeTimeSeriesListData) ||
		len(write.Filter) != 1 || write.Filter[0].CmdControl.Partial == nil {
		t.Fatalf("series write = %+v", write)
	}
	data := write.TimeSeriesListData
	got, found := ReadSeriesSlot(*data, series, slot)
	if !found || !equalPointer(got.Duration, duration) || got.MaxValue == nil ||
		!equalPointer(got.MaxValue.Number, model.NumberType(31)) || !equalPointer(got.MaxValue.Scale, model.ScaleType(2)) || got.Value != nil {
		t.Fatalf("maximum power slot = %+v, %v", got, found)
	}
	if _, found := ReadSeriesSlot(*data, otherSeries, slot); found {
		t.Fatal("slot from wrong series accepted")
	}
	if _, found := ReadSeriesSlot(*data, series, sibling); found {
		t.Fatal("wrong slot accepted")
	}
	inverse, ok := SeriesSlotInverse(*data, series, slot)
	if !ok {
		t.Fatal("inverse did not find original slot")
	}
	if !equalPointer(inverse.Function, model.FunctionTypeTimeSeriesListData) ||
		len(inverse.Filter) != 1 || inverse.TimeSeriesListData == nil ||
		len(inverse.TimeSeriesListData.TimeSeriesData) != 0 {
		t.Fatal("series inverse must use one filter and carry no replacement rows")
	}
	filter := inverse.Filter[0]
	selectors := filter.TimeSeriesListDataSelectors
	if filter.CmdControl == nil || filter.CmdControl.Delete == nil || selectors == nil ||
		!equalPointer(selectors.TimeSeriesId, series) || !equalPointer(selectors.TimeSeriesSlotId, slot) ||
		filter.TimeSeriesDataElements == nil || filter.TimeSeriesDataElements.TimeSeriesSlot == nil {
		t.Fatal("series inverse must select the original series and slot for deletion")
	}
	data.TimeSeriesData[0].TimeSeriesSlot[0].TimeSeriesSlotId = &sibling
	if _, found := ReadSeriesSlot(*data, series, slot); found {
		t.Fatal("sibling confirmed removed slot")
	}
	if _, ok := SeriesSlotWrite(observed, series, sibling, model.TimePeriodType{}, duration, watts); ok {
		t.Fatal("write accepted a slot missing from the observed series")
	}
	observed.TimeSeriesData[0].TimeSeriesSlot = append(observed.TimeSeriesData[0].TimeSeriesSlot, model.TimeSeriesSlotType{TimeSeriesSlotId: &slot})
	if _, ok := SeriesSlotWrite(observed, series, slot, model.TimePeriodType{}, duration, watts); ok {
		t.Fatal("write accepted an ambiguous slot")
	}
}

func TestIncentiveWriteAndInverseSelectSameTariff(t *testing.T) {
	id, other := model.TariffIdType(7), model.TariffIdType(8)
	description := model.IncentiveTableDescriptionType{TariffDescription: &model.TariffDescriptionDataType{
		TariffId: &id, ScopeType: pointer(model.ScopeTypeType("simpleIncentiveTable")), TariffWriteable: pointer(true),
	}}
	entry := model.IncentiveTableType{Tariff: &model.TariffDataType{TariffId: &id}}
	write, ok := IncentiveTariffWrite(incentiveRow, model.IncentiveTableDescriptionDataType{}, model.IncentiveTableDataType{}, description, entry)
	if !ok || !equalPointer(write[0].Function, model.FunctionTypeIncentiveTableDescriptionData) ||
		!equalPointer(write[1].Function, model.FunctionTypeIncentiveTableData) {
		t.Fatalf("tariff write = %+v, %v", write, ok)
	}
	if _, ok := ReadIncentiveTariff(*write[1].IncentiveTableData, id); !ok {
		t.Fatal("requested tariff missing")
	}
	if _, ok := ReadIncentiveTariff(*write[1].IncentiveTableData, other); ok {
		t.Fatal("wrong tariff accepted")
	}
	entry.Tariff = &model.TariffDataType{TariffId: &other}
	if _, ok := IncentiveTariffWrite(incentiveRow, model.IncentiveTableDescriptionDataType{}, model.IncentiveTableDataType{}, description, entry); ok {
		t.Fatal("description and value for different tariffs accepted")
	}
	inverse := IncentiveTariffInverse(*write[1].IncentiveTableData, id)
	if len(inverse.Filter) != 1 || !equalPointer(inverse.Function, model.FunctionTypeIncentiveTableData) ||
		inverse.IncentiveTableData == nil || len(inverse.IncentiveTableData.IncentiveTable) != 0 {
		t.Fatal("tariff inverse must use one filter and carry no replacement rows")
	}
	filter := inverse.Filter[0]
	if filter.CmdControl == nil || filter.CmdControl.Delete == nil || filter.IncentiveTableDataSelectors == nil ||
		filter.IncentiveTableDataSelectors.Tariff == nil ||
		!equalPointer(filter.IncentiveTableDataSelectors.Tariff.TariffId, id) {
		t.Fatal("tariff inverse must select the original tariff for deletion")
	}
}

func TestMaximumSeriesRequiresWritableWattConstraints(t *testing.T) {
	description := model.TimeSeriesDescriptionDataType{
		TimeSeriesId: pointer(model.TimeSeriesIdType(7)), TimeSeriesType: pointer(model.TimeSeriesTypeTypeConstraints),
		TimeSeriesWriteable: pointer(true), Unit: pointer(model.UnitOfMeasurementTypeW),
	}
	if !maximumSeriesRow.MatchesSeries(description) {
		t.Fatal("maximum power description did not match")
	}
	for name, mutate := range map[string]func(*model.TimeSeriesDescriptionDataType){
		"id":        func(d *model.TimeSeriesDescriptionDataType) { d.TimeSeriesId = nil },
		"type":      func(d *model.TimeSeriesDescriptionDataType) { d.TimeSeriesType = pointer(model.TimeSeriesTypeTypePlan) },
		"writeable": func(d *model.TimeSeriesDescriptionDataType) { d.TimeSeriesWriteable = pointer(false) },
		"unit":      func(d *model.TimeSeriesDescriptionDataType) { d.Unit = pointer(model.UnitOfMeasurementTypeA) },
	} {
		changed := description
		mutate(&changed)
		if maximumSeriesRow.MatchesSeries(changed) {
			t.Fatalf("matched description with wrong %s", name)
		}
	}
}

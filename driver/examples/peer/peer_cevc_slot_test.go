package peer

import (
	"errors"
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestPeerCEVCSelectedSlotInverse(t *testing.T) {
	cases := []struct {
		name   string
		series model.TimeSeriesIdType
		slot   model.TimeSeriesSlotIdType
	}{
		{"SelectedSlot", cevcSeries, cevcOtherSlot},
		{"DifferentSlot", cevcSeries, cevcSlot},
		{"DifferentSeries", cevcOtherSeries, cevcOtherSlot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cevcSelectedSlotInverse(t, tc.series, tc.slot)
		})
	}
}

func cevcSelectedSlotInverse(t *testing.T, series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType) {
	t.Helper()
	seed := cevcStandardSeed()
	seed.series[1].TimeSeriesSlot = append(seed.series[1].TimeSeriesSlot, cevcSeriesSlot(cevcOtherSlot, 600, "PT10M", nil))
	f := newCEVCFixture(t, seed)
	f.refreshSeries(t, func() bool {
		selected, selectedErr := f.series.Readback(cevcSeries)
		other, otherErr := f.series.Readback(cevcOtherSeries)
		return selectedErr == nil && otherErr == nil && len(selected.Slots) == 2 && len(other.Slots) == 2
	})
	f.bindSeries(t)
	sel := f.seriesSelector()
	sel.TimeSeriesID = series
	before := f.seriesRead(t, series)
	otherSeries := cevcOtherSeries
	if series == cevcOtherSeries {
		otherSeries = cevcSeries
	}
	otherBefore := f.seriesRead(t, otherSeries)
	otherPeerBefore := f.peerSeries(t, otherSeries)
	siblingID := cevcSlot
	if slot == cevcSlot {
		siblingID = cevcOtherSlot
	}
	sibling := cevcSlotByID(t, before.Slots, siblingID)

	write, err := f.series.Write(sel, *before.TimePeriod, slot, cevcWrittenWatts, "PT30M")
	if err != nil {
		t.Fatal(err)
	}
	cevcAck(t, f.series.Result, write.Counter)
	f.refreshSeries(t, func() bool {
		got, err := f.series.Readback(series)
		return err == nil && len(got.Slots) == 2 && cevcSlotWatts(got.Slots, slot) == cevcWrittenWatts
	})
	written := f.seriesRead(t, series)
	cevcJSONEqual(t, cevcSlotByID(t, written.Slots, siblingID), sibling)
	cevcJSONEqual(t, written.TimePeriod, before.TimePeriod)

	inverse, err := f.series.engine.(*cevcSeriesCore).inverseSlot(sel, slot)
	if err != nil {
		t.Fatal(err)
	}
	if inverse.TimeSeriesID != series || inverse.Counter == write.Counter {
		t.Fatalf("inverse receipt %+v after write %+v", inverse, write)
	}
	cevcAck(t, f.series.Result, inverse.Counter)
	remaining := []model.TimeSeriesSlotType{sibling}
	cevcJSONEqual(t, f.peerSeries(t, series), model.TimeSeriesDataType{
		TimeSeriesId: &series, TimePeriod: before.TimePeriod, TimeSeriesSlot: remaining,
	})
	cevcJSONEqual(t, f.peerSeries(t, otherSeries), otherPeerBefore)
	f.refreshSeries(t, func() bool {
		got, err := f.series.Readback(series)
		return err == nil && len(got.Slots) == 1
	})
	cevcJSONEqual(t, f.seriesRead(t, series), CEVCTimeSeriesReadback{
		TimeSeriesID: series, TimePeriod: before.TimePeriod, Slots: remaining,
	})
	cevcJSONEqual(t, f.seriesRead(t, otherSeries), otherBefore)
	cevcAssertSlotDelete(t, f.toPeer.Recorded(), series, slot)
}

func cevcAssertSlotDelete(t *testing.T, writes []model.CmdType, series model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType) {
	t.Helper()
	if len(writes) != 2 {
		t.Fatalf("recorded %d writes, want one partial write and one slot delete", len(writes))
	}
	cmd := writes[1]
	if cmd.Function == nil || *cmd.Function != model.FunctionTypeTimeSeriesListData || len(cmd.Filter) != 1 ||
		cmd.TimeSeriesListData == nil || len(cmd.TimeSeriesListData.TimeSeriesData) != 0 {
		t.Fatalf("slot delete command = %+v", cmd)
	}
	filter := cmd.Filter[0]
	if filter.CmdControl == nil || filter.CmdControl.Delete == nil || filter.CmdControl.Partial != nil {
		t.Fatalf("slot delete control = %+v", filter.CmdControl)
	}
	cevcJSONEqual(t, filter.TimeSeriesListDataSelectors, &model.TimeSeriesListDataSelectorsType{
		TimeSeriesId: &series, TimeSeriesSlotId: &slot,
	})
	cevcJSONEqual(t, filter.TimeSeriesDataElements, &model.TimeSeriesDataElementsType{
		TimeSeriesSlot: &model.TimeSeriesSlotElementsType{},
	})
}

func TestPeerCEVCSlotInverseRejectsMissingAndDuplicateSlot(t *testing.T) {
	seed := cevcStandardSeed()
	seed.series[0].TimeSeriesSlot = append(seed.series[0].TimeSeriesSlot, seed.series[0].TimeSeriesSlot[0])
	f := newCEVCFixture(t, seed)
	f.refreshSeries(t, f.otherSeriesReady)
	f.bindSeries(t)
	core := f.series.engine.(*cevcSeriesCore)
	if _, err := core.inverseSlot(f.seriesSelector(), cevcUnknownSlot); !errors.Is(err, errCEVCNoSlot) {
		t.Fatalf("inverse of an absent slot = %v, want %v", err, errCEVCNoSlot)
	}
	if _, err := core.inverseSlot(f.seriesSelector(), cevcOtherSlot); !errors.Is(err, errCEVCAmbiguous) {
		t.Fatalf("inverse of a duplicated slot = %v, want %v", err, errCEVCAmbiguous)
	}
	if writes := f.toPeer.Recorded(); len(writes) != 0 {
		t.Fatalf("invalid slots recorded writes: %+v", writes)
	}
}

package ev

import (
	"reflect"
	"slices"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func (f *seriesFeature) writeCompoundCurve(msg *spineapi.Message) model.ErrorType {
	filters := msg.Cmd.Filter
	rows := msg.Cmd.TimeSeriesListData.TimeSeriesData
	if len(filters) != 2 || len(rows) != 1 || !reflect.DeepEqual(filters[0], *msg.FilterDelete) ||
		!reflect.DeepEqual(filters[1], *model.NewFilterTypePartial()) {
		return rejected("vehicle compound curve command")
	}
	deleteFilter := filters[0]
	selectors := deleteFilter.TimeSeriesListDataSelectors
	if selectors == nil || !reflect.DeepEqual(deleteFilter, model.FilterType{
		CmdControl:                  &model.CmdControlType{Delete: &model.ElementTagType{}},
		FilterId:                    deleteFilter.FilterId,
		TimeSeriesListDataSelectors: selectors,
	}) {
		return rejected("vehicle compound curve removal selector")
	}
	row := rows[0]
	if row.TimeSeriesId == nil || selectors.TimeSeriesId == nil || selectors.TimeSeriesSlotId == nil ||
		*row.TimeSeriesId != *selectors.TimeSeriesId || !f.curves[*row.TimeSeriesId] ||
		row.TimePeriod == nil || row.TimePeriod.StartTime == nil || len(row.TimeSeriesSlot) == 0 {
		return rejected("vehicle compound curve series scope")
	}
	committed := f.committedSeries(*row.TimeSeriesId)
	if !slices.ContainsFunc(committed.TimeSeriesSlot, func(slot model.TimeSeriesSlotType) bool {
		return curveSlotID(slot) == *selectors.TimeSeriesSlotId
	}) {
		return rejected("vehicle compound curve removal slot")
	}
	return f.writeCurvePeriods(msg, row, committed, selectors.TimeSeriesSlotId)
}

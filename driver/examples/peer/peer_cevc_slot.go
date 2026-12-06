package peer

import (
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

func (s *cevcSeriesCore) inverseSlot(sel CEVCTimeSeriesSelector, slot model.TimeSeriesSlotIdType) (CEVCTimeSeriesReceipt, error) {
	selection, err := s.Select(sel)
	if err != nil {
		return CEVCTimeSeriesReceipt{}, err
	}
	id := selection.TimeSeriesID
	current, err := s.Readback(id)
	if err != nil {
		return CEVCTimeSeriesReceipt{}, err
	}
	found := false
	for _, candidate := range current.Slots {
		if candidate.TimeSeriesSlotId == nil || *candidate.TimeSeriesSlotId != slot {
			continue
		}
		if found {
			return CEVCTimeSeriesReceipt{}, errCEVCAmbiguous
		}
		found = true
	}
	if !found {
		return CEVCTimeSeriesReceipt{}, errCEVCNoSlot
	}

	return s.send(id, model.CmdType{
		Function: util.Ptr(model.FunctionTypeTimeSeriesListData),
		Filter: []model.FilterType{{
			CmdControl:                  &model.CmdControlType{Delete: &model.ElementTagType{}},
			TimeSeriesListDataSelectors: &model.TimeSeriesListDataSelectorsType{TimeSeriesId: &id, TimeSeriesSlotId: &slot},
			TimeSeriesDataElements:      &model.TimeSeriesDataElementsType{TimeSeriesSlot: &model.TimeSeriesSlotElementsType{}},
		}},
		TimeSeriesListData: &model.TimeSeriesListDataType{},
	})
}

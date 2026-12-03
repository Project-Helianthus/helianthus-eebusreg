package heating

import (
	"errors"
	"fmt"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const dhwOverrunElement = "thermal.dhw.one_time_overrun"

func monitoredDHWOverrun(observation fact) model.HvacOverrunStatusType {
	symbol := observation.Value.Symbol
	if observation.Assertion != semreg.AssertionObserved || observation.Value.Kind != semreg.ValueSymbol ||
		symbol == nil || !symbol.Known || symbol.Namespace != dhwOverrunElement {
		return ""
	}
	status := model.HvacOverrunStatusType(symbol.Token)
	switch status {
	case model.HvacOverrunStatusTypeActive, model.HvacOverrunStatusTypeRunning,
		model.HvacOverrunStatusTypeFinished, model.HvacOverrunStatusTypeInactive:
		return status
	default:
		return ""
	}
}

func overrunIsActive(status model.HvacOverrunStatusType) bool {
	return status == model.HvacOverrunStatusTypeActive || status == model.HvacOverrunStatusTypeRunning
}

func publishDHWOverrun(feature spineapi.FeatureLocalInterface, systemID model.HvacSystemFunctionIdType, status model.HvacOverrunStatusType, notifyCompletion, changeable bool) error {
	const descriptionFunction = model.FunctionTypeHvacOverrunDescriptionListData
	const statusFunction = model.FunctionTypeHvacOverrunListData
	if status == "" {
		var clearDescription, clearStatus error
		if existing, _ := feature.DataCopy(descriptionFunction).(*model.HvacOverrunDescriptionListDataType); existing != nil && len(existing.HvacOverrunDescriptionData) != 0 {
			clearDescription = writeData(feature, descriptionFunction, &model.HvacOverrunDescriptionListDataType{})
		}
		if existing, _ := feature.DataCopy(statusFunction).(*model.HvacOverrunListDataType); existing != nil && len(existing.HvacOverrunData) != 0 {
			clearStatus = writeData(feature, statusFunction, &model.HvacOverrunListDataType{})
		}
		return errors.Join(clearDescription, clearStatus)
	}

	id := dhwOverrunID
	if !slices.Contains(feature.Functions(), statusFunction) {
		feature.AddFunctionType(descriptionFunction, true, false)
		feature.AddFunctionType(statusFunction, true, false)

	}

	if existing, ok := feature.DataCopy(descriptionFunction).(*model.HvacOverrunDescriptionListDataType); !ok || existing == nil || len(existing.HvacOverrunDescriptionData) == 0 {
		descriptions := &model.HvacOverrunDescriptionListDataType{HvacOverrunDescriptionData: []model.HvacOverrunDescriptionDataType{{
			OverrunId: &id, OverrunType: ptr(model.HvacOverrunTypeTypeOneTimeDhw),
			AffectedSystemFunctionId: []model.HvacSystemFunctionIdType{systemID},
		}}}
		if err := writeData(feature, descriptionFunction, descriptions); err != nil {
			return err
		}
	}

	notifyCompletion = notifyCompletion && status == model.HvacOverrunStatusTypeFinished
	if status == model.HvacOverrunStatusTypeFinished {
		status = model.HvacOverrunStatusTypeInactive
	}
	if !hasDHWOverrunStatus(feature, id, status, changeable) {
		data := dhwOverrunStatus(id, status, changeable)
		if status == model.HvacOverrunStatusTypeInactive {
			if err := storeDHWOverrun(feature, data); err != nil {
				return err
			}
		} else if err := writeData(feature, statusFunction, data); err != nil {
			return err
		}
	}
	if notifyCompletion {
		feature.Device().NotifySubscribers(feature.Address(), model.CmdType{
			Function: ptr(statusFunction), HvacOverrunListData: dhwOverrunStatus(id, model.HvacOverrunStatusTypeFinished, changeable),
		})
	}
	return nil
}

func hasDHWOverrunStatus(feature spineapi.FeatureLocalInterface, id model.HvacOverrunIdType, status model.HvacOverrunStatusType, changeable bool) bool {
	existing, ok := feature.DataCopy(model.FunctionTypeHvacOverrunListData).(*model.HvacOverrunListDataType)
	if !ok || existing == nil || len(existing.HvacOverrunData) != 1 {
		return false
	}
	entry := existing.HvacOverrunData[0]
	return entry.OverrunId != nil && *entry.OverrunId == id &&
		entry.OverrunStatus != nil && *entry.OverrunStatus == status &&
		entry.IsOverrunStatusChangeable != nil && *entry.IsOverrunStatusChangeable == changeable
}

func dhwOverrunStatus(id model.HvacOverrunIdType, status model.HvacOverrunStatusType, changeable bool) *model.HvacOverrunListDataType {
	return &model.HvacOverrunListDataType{HvacOverrunData: []model.HvacOverrunDataType{{
		OverrunId: &id, OverrunStatus: &status, IsOverrunStatusChangeable: ptr(changeable),
	}}}
}

func storeDHWOverrun(feature spineapi.FeatureLocalInterface, data *model.HvacOverrunListDataType) error {
	store, ok := feature.(interface {
		StoreData(model.FunctionType, any) *model.ErrorType
	})
	if !ok {
		return errors.New("HVAC feature cannot store reply data")
	}
	if err := store.StoreData(model.FunctionTypeHvacOverrunListData, data); err != nil {
		return fmt.Errorf("%s: %s", model.FunctionTypeHvacOverrunListData, err.String())
	}
	return nil
}

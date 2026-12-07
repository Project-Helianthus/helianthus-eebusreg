package charger

import (
	"reflect"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func publishDiagnosisState(node *eebusfacade.OutputNode, address string, state *spinemodel.DeviceDiagnosisStateDataType) error {
	if entity := chargerEntity(node, address); entity != nil {
		if feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer); feature != nil {
			current, _ := spine.LocalFeatureDataCopyOfType[*spinemodel.DeviceDiagnosisStateDataType](feature, spinemodel.FunctionTypeDeviceDiagnosisStateData)
			if reflect.DeepEqual(current, state) {
				return nil
			}
		}
	}
	return node.SetDeviceDiagnosisState(address, state)
}

func publishMeasurementValue(node *eebusfacade.OutputNode, address string, row wireRow, id spinemodel.MeasurementIdType) error {
	data := row.measurementValue(id)
	clear := row.clearSource()
	if entity := chargerEntity(node, address); entity != nil {
		feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
		if feature != nil {
			list := &spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{data}}
			var deleted *spinemodel.FilterType
			if clear != nil {
				deleted = &spinemodel.FilterType{
					MeasurementListDataSelectors: &spinemodel.MeasurementListDataSelectorsType{MeasurementId: &id},
					MeasurementDataElements:      clear,
				}
			}
			if equalPartialData(feature, spinemodel.FunctionTypeMeasurementListData, list, spinemodel.NewFilterTypePartial(), deleted) {
				return nil
			}
		}
	}
	return node.UpdateMeasurementValue(address, id, data, clear)
}

func equalPartialData[T any](feature spineapi.FeatureLocalInterface, function spinemodel.FunctionType, data *T, partial, deleted *spinemodel.FilterType) bool {
	current, _ := spine.LocalFeatureDataCopyOfType[*T](feature, function)
	if current == nil {
		return false
	}
	candidate := spine.NewFunctionData[T](function)
	_, _ = candidate.UpdateData(false, true, current, nil, nil)
	_, err := candidate.UpdateData(false, true, data, partial, deleted)
	return err == nil && reflect.DeepEqual(current, candidate.DataCopy())
}

func writePartial[T any](feature spineapi.FeatureLocalInterface, function spinemodel.FunctionType, list *T) *spinemodel.ErrorType {
	filter := spinemodel.NewFilterTypePartial()
	if equalPartialData(feature, function, list, filter, nil) {
		return nil
	}
	return feature.UpdateData(function, list, filter, nil)
}

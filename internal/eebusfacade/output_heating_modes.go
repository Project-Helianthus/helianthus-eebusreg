package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func attachHeatingMonitoringFeature(entity spineapi.EntityLocalInterface) error {
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeHvac, spinemodel.RoleTypeServer)
	if feature == nil || (entity.EntityType() != spinemodel.EntityTypeTypeDHWCircuit && entity.EntityType() != spinemodel.EntityTypeTypeHvacRoom) {
		return errOutputNode
	}
	for _, function := range []spinemodel.FunctionType{
		spinemodel.FunctionTypeHvacSystemFunctionDescriptionListData,
		spinemodel.FunctionTypeHvacOperationModeDescriptionListData,
		spinemodel.FunctionTypeHvacSystemFunctionOperationModeRelationListData,
		spinemodel.FunctionTypeHvacSystemFunctionListData,
	} {
		feature.AddFunctionType(function, true, false)
	}
	return nil
}

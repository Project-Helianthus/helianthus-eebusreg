package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

// batteryPackFunctions are the readable functions of each server of a pack.
var batteryPackFunctions = map[spinemodel.FeatureTypeType][]spinemodel.FunctionType{
	spinemodel.FeatureTypeTypeMeasurement: {
		spinemodel.FunctionTypeMeasurementDescriptionListData, spinemodel.FunctionTypeMeasurementListData,
	},
	spinemodel.FeatureTypeTypeElectricalConnection: {
		spinemodel.FunctionTypeElectricalConnectionDescriptionListData,
		spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
		spinemodel.FunctionTypeElectricalConnectionCharacteristicListData,
	},
}

// AddBatteryPack adds a Battery entity without a parent, with its measurement
// and electrical connection servers. The device announces an entity once, when
// it is added, so both servers are complete before the device knows the entity.
// A server that cannot be prepared adds nothing. A pack already at the address
// stays as it is; any other entity there is rejected.
func (n *OutputNode) AddBatteryPack(address string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if existing := n.byLetter[address]; existing != nil {
		if !isBatteryPack(existing) {
			return errOutputNode
		}
		return nil
	}
	entity, err := n.newEntityLocked("Battery", address, "")
	if err != nil {
		return err
	}
	n.byLetter[address] = entity
	if _, err := n.addServerFeaturesLocked(address, []string{"measurement", "electrical connection"}); err != nil {
		delete(n.byLetter, address)
		return err
	}
	for featureType, functions := range batteryPackFunctions {
		feature := entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer)
		for _, function := range functions {
			feature.AddFunctionType(function, true, false)
		}
	}
	entity.Device().AddEntity(entity)
	return nil
}

func isBatteryPack(entity spineapi.EntityLocalInterface) bool {
	if entity.EntityType() != spinemodel.EntityTypeTypeBattery || len(entity.Address().Entity) != 1 {
		return false
	}
	for featureType := range batteryPackFunctions {
		if entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer) == nil {
			return false
		}
	}
	return true
}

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

// PrepareBatteryPack returns a Battery entity without a parent, with its
// measurement and electrical connection servers. The device does not know the
// entity yet, so the caller can store its first readings before a peer sees it.
// A server that cannot be prepared changes nothing. A pack already added at the
// address is returned as it is; any other entity there is rejected.
func (n *OutputNode) PrepareBatteryPack(address string) (spineapi.EntityLocalInterface, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if existing := n.byLetter[address]; existing != nil {
		if !isBatteryPack(existing) {
			return nil, errOutputNode
		}
		return existing, nil
	}
	entity, err := n.newEntityLocked("Battery", address, "")
	if err != nil {
		return nil, err
	}
	n.byLetter[address] = entity
	defer delete(n.byLetter, address)
	if _, err := n.addServerFeaturesLocked(address, []string{"measurement", "electrical connection"}); err != nil {
		return nil, err
	}
	for featureType, functions := range batteryPackFunctions {
		feature := entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer)
		for _, function := range functions {
			feature.AddFunctionType(function, true, false)
		}
	}
	return entity, nil
}

// AddBatteryPack adds a pack from PrepareBatteryPack to the device, which
// announces it once with everything it holds. Adding the same pack again does
// nothing.
func (n *OutputNode) AddBatteryPack(address string, pack spineapi.EntityLocalInterface) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if pack == nil || !isBatteryPack(pack) {
		return errOutputNode
	}
	if existing := n.byLetter[address]; existing != nil {
		if existing != pack {
			return errOutputNode
		}
		return nil
	}
	device := n.device()
	number, ok := letterEntityNumber(address)
	path := pack.Address().Entity
	if device == nil || pack.Device() != device || !ok || !entityNumberIs(path, number) || device.Entity(path) != nil {
		return errOutputNode
	}
	n.byLetter[address] = pack
	device.AddEntity(pack)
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

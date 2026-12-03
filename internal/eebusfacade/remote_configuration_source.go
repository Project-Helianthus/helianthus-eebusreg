package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type remoteConfiguration struct {
	keyNames map[spinemodel.DeviceConfigurationKeyIdType]spinemodel.DeviceConfigurationKeyNameType
	values   map[spinemodel.DeviceConfigurationKeyIdType]remoteRetainedValue
}

func (entity *remoteRetainedEntity) recordConfiguration(
	feature spineapi.FeatureRemoteInterface, data any, value remoteRetainedValue,
) {
	if isNilRawRuntimeValue(feature) || feature.Type() != spinemodel.FeatureTypeTypeDeviceConfiguration ||
		feature.Role() != spinemodel.RoleTypeServer {
		return
	}
	address := feature.Address()
	if address == nil || address.Feature == nil {
		return
	}
	configuration := entity.configuration[*address.Feature]
	if configuration == nil {
		configuration = &remoteConfiguration{
			keyNames: make(map[spinemodel.DeviceConfigurationKeyIdType]spinemodel.DeviceConfigurationKeyNameType),
			values:   make(map[spinemodel.DeviceConfigurationKeyIdType]remoteRetainedValue),
		}
		entity.configuration[*address.Feature] = configuration
	}
	switch data := data.(type) {
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType:
		for _, item := range data.DeviceConfigurationKeyValueDescriptionData {
			if item.KeyId != nil && item.KeyName != nil {
				configuration.keyNames[*item.KeyId] = *item.KeyName
			}
		}
	case *spinemodel.DeviceConfigurationKeyValueListDataType:
		configuration.recordValues(data, value)
	}
}

func (configuration *remoteConfiguration) recordValues(
	data *spinemodel.DeviceConfigurationKeyValueListDataType, value remoteRetainedValue,
) {
	for _, item := range data.DeviceConfigurationKeyValueData {
		if item.KeyId == nil || item.Value == nil {
			continue
		}
		switch {
		case item.Value.ScaledNumber != nil && item.Value.ScaledNumber.Number != nil:
			configuration.values[*item.KeyId] = value.asNumber(item.Value.ScaledNumber.GetValue())
		case item.Value.String != nil:
			configuration.values[*item.KeyId] = value.asText(string(*item.Value.String))
		case item.Value.Boolean != nil:
			stored := value
			stored.kind, stored.flag = RemoteMonitoringKindBoolean, *item.Value.Boolean
			configuration.values[*item.KeyId] = stored
		}
	}
}

func (entity *remoteRetainedEntity) configMatches(rule remoteUseCaseRule) []remoteRuleMatch {
	for _, feature := range remoteSortedKeys(entity.configuration) {
		configuration := entity.configuration[feature]
		for _, id := range remoteSortedKeys(configuration.keyNames) {
			retained, ok := configuration.values[id]
			if !ok || configuration.keyNames[id] != rule.configKey {
				continue
			}
			if rule.kind != "" && retained.kind != rule.kind {
				return nil
			}
			return []remoteRuleMatch{{value: retained}}
		}
	}
	return nil
}

package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type remoteConfigurationDescription struct {
	name       spinemodel.DeviceConfigurationKeyNameType
	generation uint64
	valueType  spinemodel.DeviceConfigurationKeyValueTypeType
}

type remoteConfigurationValue struct {
	retained    remoteRetainedValue
	coefficient int64
	exponent10  int8
}

type remoteConfiguration struct {
	keyNames map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationDescription
	values   map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationValue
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
			keyNames: make(map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationDescription),
			values:   make(map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationValue),
		}
		entity.configuration[*address.Feature] = configuration
	}
	switch data := data.(type) {
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType:
		for _, item := range data.DeviceConfigurationKeyValueDescriptionData {
			if item.KeyId != nil && item.KeyName != nil {
				configuration.keyNames[*item.KeyId] = remoteConfigurationDescription{
					name: *item.KeyName, generation: value.session, valueType: remoteDeref(item.ValueType),
				}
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
			native := item.Value.ScaledNumber
			configuration.values[*item.KeyId] = remoteConfigurationValue{
				retained: value.asNumber(native.GetValue()), coefficient: int64(*native.Number), exponent10: int8(remoteDeref(native.Scale)),
			}
		case item.Value.String != nil:
			configuration.values[*item.KeyId] = remoteConfigurationValue{retained: value.asText(string(*item.Value.String))}
		case item.Value.Boolean != nil:
			stored := value
			stored.kind, stored.flag = RemoteMonitoringKindBoolean, *item.Value.Boolean
			configuration.values[*item.KeyId] = remoteConfigurationValue{retained: stored}
		}
	}
}

func (entity *remoteRetainedEntity) configMatches(rule remoteUseCaseRule) []remoteRuleMatch {
	for _, feature := range remoteSortedKeys(entity.configuration) {
		configuration := entity.configuration[feature]
		for _, id := range remoteSortedKeys(configuration.keyNames) {
			stored, ok := configuration.values[id]
			if !ok || configuration.keyNames[id].name != rule.configKey {
				continue
			}
			if rule.kind != "" && stored.retained.kind != rule.kind {
				return nil
			}
			return []remoteRuleMatch{{value: stored.retained}}
		}
	}
	return nil
}

package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type remoteConfigurationDescription struct {
	name       spinemodel.DeviceConfigurationKeyNameType
	generation uint64
	valueType  spinemodel.DeviceConfigurationKeyValueTypeType
	unit       spinemodel.UnitOfMeasurementType
}

type remoteConfigurationValue struct {
	retained    remoteRetainedValue
	coefficient int64
	exponent10  int8
}

type remoteConfiguration struct {
	generation   uint64
	descriptions *spine.FunctionData[spinemodel.DeviceConfigurationKeyValueDescriptionListDataType]
	samples      *spine.FunctionData[spinemodel.DeviceConfigurationKeyValueListDataType]
	keyNames     map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationDescription
	values       map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationValue
}

func (entity *remoteRetainedEntity) recordConfiguration(payload spineapi.EventPayload, value remoteRetainedValue) {
	feature := payload.Feature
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
		configuration = &remoteConfiguration{}
		entity.configuration[*address.Feature] = configuration
	}
	if configuration.generation != value.session || configuration.descriptions == nil {
		configuration.generation = value.session
		configuration.descriptions = spine.NewFunctionData[spinemodel.DeviceConfigurationKeyValueDescriptionListDataType](
			spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
		)
		configuration.samples = spine.NewFunctionData[spinemodel.DeviceConfigurationKeyValueListDataType](
			spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
		)
	}
	switch data := payload.Data.(type) {
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType:
		configuration.recordDescriptions(payload, data, value.session)
	case *spinemodel.DeviceConfigurationKeyValueListDataType:
		configuration.recordValues(payload, data, value)
	}
}

func (configuration *remoteConfiguration) recordDescriptions(
	payload spineapi.EventPayload, data *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType, generation uint64,
) {
	if _, err := configuration.descriptions.UpdateData(false, true, data, payload.FilterPartial, payload.FilterDelete); err != nil {
		return
	}
	descriptions := configuration.descriptions.DataCopy()
	keyNames := make(map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationDescription)
	for _, item := range descriptions.DeviceConfigurationKeyValueDescriptionData {
		if item.KeyId != nil && item.KeyName != nil {
			keyNames[*item.KeyId] = remoteConfigurationDescription{
				name: *item.KeyName, generation: generation, valueType: remoteDeref(item.ValueType), unit: remoteDeref(item.Unit),
			}
		}
	}
	configuration.keyNames = keyNames
}

func (configuration *remoteConfiguration) recordValues(
	payload spineapi.EventPayload, data *spinemodel.DeviceConfigurationKeyValueListDataType, value remoteRetainedValue,
) {
	if _, err := configuration.samples.UpdateData(false, true, data, payload.FilterPartial, payload.FilterDelete); err != nil {
		return
	}
	touched := make(map[spinemodel.DeviceConfigurationKeyIdType]struct{})
	for _, item := range data.DeviceConfigurationKeyValueData {
		if item.KeyId != nil && item.Value != nil {
			touched[*item.KeyId] = struct{}{}
		}
	}
	values := make(map[spinemodel.DeviceConfigurationKeyIdType]remoteConfigurationValue)
	for _, item := range configuration.samples.DataCopy().DeviceConfigurationKeyValueData {
		if item.KeyId == nil || item.Value == nil {
			continue
		}
		entry := configurationValue(item.Value, value)
		if entry.retained.kind == "" {
			continue
		}
		id := *item.KeyId
		old, remembered := configuration.values[id]
		if _, updated := touched[id]; !updated && remembered && entry.sameValue(old) {
			entry = old
		}
		values[id] = entry
	}
	configuration.values = values
}

func configurationValue(data *spinemodel.DeviceConfigurationKeyValueValueType, value remoteRetainedValue) remoteConfigurationValue {
	switch {
	case data.ScaledNumber != nil && data.ScaledNumber.Number != nil:
		return remoteConfigurationValue{
			retained: value.asNumber(data.ScaledNumber.GetValue()), coefficient: int64(*data.ScaledNumber.Number),
			exponent10: int8(remoteDeref(data.ScaledNumber.Scale)),
		}
	case data.String != nil:
		return remoteConfigurationValue{retained: value.asText(string(*data.String))}
	case data.Boolean != nil:
		value.kind, value.flag = RemoteMonitoringKindBoolean, *data.Boolean
		return remoteConfigurationValue{retained: value}
	default:
		return remoteConfigurationValue{}
	}
}

func (value remoteConfigurationValue) sameValue(other remoteConfigurationValue) bool {
	return value.retained.kind == other.retained.kind && value.coefficient == other.coefficient &&
		value.exponent10 == other.exponent10 && value.retained.text == other.retained.text &&
		value.retained.flag == other.retained.flag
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

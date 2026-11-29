package battery

import (
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func (control *controlFeature) onSetpoint(msg *spineapi.Message) {
	control.mu.Lock()
	defer control.mu.Unlock()
	result := rejected("")
	if cem(msg) && msg.Cmd.SetpointListData != nil && len(msg.Cmd.SetpointListData.SetpointData) == 1 {
		item := msg.Cmd.SetpointListData.SetpointData[0]
		if item.SetpointId != nil {
			row, ok := control.setpoints[*item.SetpointId]
			if args := setpointArguments(row, item); ok && args != nil && setpointFilters(msg, *item.SetpointId) {
				result = control.dispatch(row, args)
				if result.ErrorNumber == model.ErrorNumberTypeNoError {
					control.setpointUpdate(msg, item)
				}
			}
		}
	}
	control.ApproveOrDenyWrite(msg, result)
}

func (control *controlFeature) onConfiguration(msg *spineapi.Message) {
	control.mu.Lock()
	defer control.mu.Unlock()
	result := rejected("")
	if cem(msg) && msg.Cmd.DeviceConfigurationKeyValueListData != nil &&
		len(msg.Cmd.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData) == 1 {
		item := msg.Cmd.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData[0]
		if item.KeyId != nil && configFilters(msg, *item.KeyId) {
			row, found := control.keys[*item.KeyId]
			if found && !row.readOnly && control.changeable(*item.KeyId) && item.IsValueChangeable == nil {
				value := configurationArgument(row, item.Value)
				if value.Kind != "" {
					result = control.dispatch(row, []semreg.TypedField{{ID: semreg.DefinitionID(row.element), Value: value}})
					if result.ErrorNumber == model.ErrorNumberTypeNoError {
						control.configurationUpdate(msg, item)
					}
				}
			}
		}
	}
	control.config.ApproveOrDenyWrite(msg, result)
}

func (control *controlFeature) setpointUpdate(msg *spineapi.Message, item model.SetpointDataType) {
	values := localData[model.SetpointListDataType](control, model.FunctionTypeSetpointListData)
	for _, old := range values.SetpointData {
		if old.SetpointId == nil || *old.SetpointId != *item.SetpointId {
			continue
		}
		old.Value, old.IsSetpointActive = item.Value, item.IsSetpointActive
		if msg.FilterDelete != nil {
			old.TimePeriod = nil
		}
		if item.TimePeriod != nil {
			old.TimePeriod = item.TimePeriod
			duration, _ := item.TimePeriod.GetDuration()
			if duration <= 0 {
				old.IsSetpointActive = ptr(false)
			}
		}
		values.SetpointData = put(values.SetpointData, func(row model.SetpointDataType) *model.SetpointIdType { return row.SetpointId }, old)
		break
	}
	msg.Cmd.SetpointListData = values
	msg.FilterPartial, msg.FilterDelete = nil, nil
}

func (control *controlFeature) configurationUpdate(msg *spineapi.Message, item model.DeviceConfigurationKeyValueDataType) {
	values := localData[model.DeviceConfigurationKeyValueListDataType](control.config, model.FunctionTypeDeviceConfigurationKeyValueListData)
	for _, old := range values.DeviceConfigurationKeyValueData {
		if old.KeyId != nil && *old.KeyId == *item.KeyId {
			old.Value = item.Value
			values.DeviceConfigurationKeyValueData = put(values.DeviceConfigurationKeyValueData, configurationKey, old)
			break
		}
	}
	msg.Cmd.DeviceConfigurationKeyValueListData = values
	msg.FilterPartial = nil
}

func cem(msg *spineapi.Message) bool {
	return msg != nil && msg.EntityRemote != nil && msg.EntityRemote.EntityType() == model.EntityTypeTypeCEM &&
		msg.FeatureRemote != nil && msg.FeatureRemote.Role() == model.RoleTypeClient
}

func (control *controlFeature) changeable(id model.DeviceConfigurationKeyIdType) bool {
	values := localData[model.DeviceConfigurationKeyValueListDataType](control.config, model.FunctionTypeDeviceConfigurationKeyValueListData)
	return slices.ContainsFunc(values.DeviceConfigurationKeyValueData, func(row model.DeviceConfigurationKeyValueDataType) bool {
		return row.KeyId != nil && *row.KeyId == id && row.IsValueChangeable != nil && *row.IsValueChangeable
	})
}

func setpointArguments(row controlRow, item model.SetpointDataType) []semreg.TypedField {
	value := scaledValue(item.Value, row.unit)
	if value.Kind == "" || item.Value.Scale == nil || item.IsSetpointActive == nil || item.IsSetpointChangeable != nil ||
		item.ValueMin != nil || item.ValueMax != nil || item.ValueToleranceAbsolute != nil || item.ValueTolerancePercentage != nil {
		return nil
	}
	args := []semreg.TypedField{
		{ID: semreg.DefinitionID(row.element), Value: value},
		{ID: active, Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: item.IsSetpointActive}},
	}
	if item.TimePeriod == nil {
		return args
	}
	if item.TimePeriod.StartTime != nil || item.TimePeriod.EndTime == nil {
		return nil
	}
	duration, err := item.TimePeriod.GetDuration()
	if err != nil || duration < 0 {
		return nil
	}
	return append(args, semreg.TypedField{ID: validity, Value: durationValue(duration)})
}

func configurationArgument(row controlRow, value *model.DeviceConfigurationKeyValueValueType) semreg.Value {
	if value == nil {
		return semreg.Value{}
	}
	switch row.valueType {
	case "scaledNumber":
		if *value == (model.DeviceConfigurationKeyValueValueType{ScaledNumber: value.ScaledNumber}) {
			if value.ScaledNumber != nil && value.ScaledNumber.Scale != nil {
				if !strings.HasPrefix(row.element, "storage.limit.") ||
					(value.ScaledNumber.Number != nil && *value.ScaledNumber.Number > 0) {
					return scaledValue(value.ScaledNumber, row.unit)
				}
			}
		}
	case "string":
		if *value == (model.DeviceConfigurationKeyValueValueType{String: value.String}) && value.String != nil {
			mode := string(*value.String)
			if mode == "power" || mode == "pcc" {
				return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
					Token: mode, Known: true, Namespace: semreg.DefinitionID(row.element),
				}}
			}
		}
	case "duration":
		if *value == (model.DeviceConfigurationKeyValueValueType{Duration: value.Duration}) && value.Duration != nil {
			duration, err := value.Duration.GetTimeDuration()
			if err == nil && duration >= 2*time.Hour && duration <= 24*time.Hour {
				return durationValue(duration)
			}
		}
	}
	return semreg.Value{}
}

func setpointFilters(msg *spineapi.Message, id model.SetpointIdType) bool {
	if msg.FilterPartial != nil && !reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial()) {
		data, err := msg.FilterPartial.Data()
		if err != nil || data.Elements != nil {
			return false
		}
		switch selector := data.Selector.(type) {
		case nil:
		case *model.SetpointListDataSelectorsType:
			if selector.SetpointId == nil || *selector.SetpointId != id {
				return false
			}
		default:
			return false
		}
	}
	if msg.FilterDelete == nil {
		return true
	}
	data, err := msg.FilterDelete.Data()
	if err != nil {
		return false
	}
	selector, ok := data.Selector.(*model.SetpointListDataSelectorsType)
	elements, valid := data.Elements.(*model.SetpointDataElementsType)
	return ok && selector.SetpointId != nil && *selector.SetpointId == id && valid &&
		elements.TimePeriod != nil && elements.TimePeriod.EndTime != nil &&
		*elements == (model.SetpointDataElementsType{TimePeriod: elements.TimePeriod}) &&
		*elements.TimePeriod == (model.TimePeriodElementsType{EndTime: elements.TimePeriod.EndTime})
}

func configFilters(msg *spineapi.Message, id model.DeviceConfigurationKeyIdType) bool {
	if msg.FilterDelete != nil {
		return false
	}
	if msg.FilterPartial == nil || reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial()) {
		return true
	}
	data, err := msg.FilterPartial.Data()
	if err != nil || data.Elements != nil {
		return false
	}
	if data.Selector == nil {
		return true
	}
	selector, ok := data.Selector.(*model.DeviceConfigurationKeyValueListDataSelectorsType)
	return ok && selector.KeyId != nil && *selector.KeyId == id
}

func (control *controlFeature) dispatch(row controlRow, args []semreg.TypedField) model.ErrorType {
	owner := control.route
	ref := operationRef("operation", row.operation)
	outcome, err := owner.Relay.PeerWrite(owner.Context, owner.Operations, owner.Capture, ref, args, owner.Resource, owner.Budget, "CEM", row.clause)
	if err == nil && outcome.Reply == operations.ReplyACK {
		return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
	}
	reason := string(ref.ID)
	if outcome.Reason != "" {
		reason += ": " + outcome.Reason
	}
	return rejected(reason)
}

func rejected(reason string) model.ErrorType {
	description := "Command rejected"
	if reason != "" {
		description += ": " + reason
	}
	return *model.NewErrorType(model.ErrorNumberTypeCommandRejected, description)
}

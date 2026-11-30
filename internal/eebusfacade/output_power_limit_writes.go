package eebusfacade

import (
	"reflect"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

func (record *powerLimitRecord) boundLocked() bool {
	return !record.stopped.Load() && record.node.byLetter[record.address] == record.entity
}

func powerLimitWriteResult[T any](msg *spineapi.Message, stored, written []T) ([]T, bool) {
	if msg.FilterPartial == nil && msg.FilterDelete == nil {
		return written, true
	}
	if msg.FilterPartial != nil && len(written) == 0 {
		return nil, false
	}
	return spinemodel.UpdateList(true, slices.Clone(stored), written, msg.FilterPartial, msg.FilterDelete)
}

func writtenPowerLimitPeriod(msg *spineapi.Message, id spinemodel.LoadControlLimitIdType) *spinemodel.TimePeriodType {
	for _, row := range msg.Cmd.LoadControlLimitListData.LoadControlLimitData {
		if row.LimitId == nil || *row.LimitId == id {
			return row.TimePeriod
		}
	}
	return nil
}

func (record *powerLimitRecord) limitWriteLocked(msg *spineapi.Message) (spinemodel.LoadControlLimitDataType, bool) {
	var limit spinemodel.LoadControlLimitDataType
	if !record.boundLocked() || msg == nil || msg.Cmd.LoadControlLimitListData == nil {
		return limit, false
	}
	id, ok := record.limitID()
	if !ok {
		return limit, false
	}
	feature := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.LoadControlLimitListDataType](feature, spinemodel.FunctionTypeLoadControlLimitListData)
	if err != nil || stored == nil {
		return limit, false
	}

	result, ok := powerLimitWriteResult(msg, stored.LoadControlLimitData, msg.Cmd.LoadControlLimitListData.LoadControlLimitData)
	if !ok || len(result) != len(stored.LoadControlLimitData) {
		return limit, false
	}
	previous := make(map[spinemodel.LoadControlLimitIdType]spinemodel.LoadControlLimitDataType, len(stored.LoadControlLimitData))
	for _, row := range stored.LoadControlLimitData {
		if row.LimitId == nil {
			return limit, false
		}
		previous[*row.LimitId] = row
	}
	for _, row := range result {
		if row.LimitId == nil {
			return limit, false
		}
		key := *row.LimitId
		old, exists := previous[key]
		if !exists {
			return limit, false
		}
		delete(previous, key)
		if key == id {
			if old.IsLimitChangeable == nil || !*old.IsLimitChangeable || !reflect.DeepEqual(old.IsLimitChangeable, row.IsLimitChangeable) {
				return limit, false
			}
			limit = row
		} else if !reflect.DeepEqual(old, row) {
			return limit, false
		}
	}
	return limit, limit.LimitId != nil && len(previous) == 0
}

func (record *powerLimitRecord) configurationNotes(msg *spineapi.Message) ([]powerLimitNote, bool) {
	const function = spinemodel.FunctionTypeDeviceConfigurationKeyValueListData
	feature := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.DeviceConfigurationKeyValueListDataType](feature, function)
	written := msg.Cmd.DeviceConfigurationKeyValueListData
	if err != nil || stored == nil || written == nil {
		return nil, false
	}
	result, ok := powerLimitWriteResult(msg, stored.DeviceConfigurationKeyValueData, written.DeviceConfigurationKeyValueData)
	if !ok || len(result) != len(stored.DeviceConfigurationKeyValueData) {
		return nil, false
	}
	previous := make(map[spinemodel.DeviceConfigurationKeyIdType]spinemodel.DeviceConfigurationKeyValueDataType, len(stored.DeviceConfigurationKeyValueData))
	for _, row := range stored.DeviceConfigurationKeyValueData {
		if row.KeyId == nil {
			return nil, false
		}
		previous[*row.KeyId] = row
	}

	var notes []powerLimitNote
	for _, row := range result {
		if row.KeyId == nil {
			return nil, false
		}
		key := *row.KeyId
		old, exists := previous[key]
		if !exists || !reflect.DeepEqual(old.IsValueChangeable, row.IsValueChangeable) {
			return nil, false
		}
		delete(previous, key)
		if reflect.DeepEqual(old.Value, row.Value) {
			continue
		}
		if old.IsValueChangeable == nil || !*old.IsValueChangeable || row.Value == nil {
			return nil, false
		}
		signal, known := record.signalForKey(key)
		if !known {
			continue
		}
		note := powerLimitNote{signal: signal, changeable: *row.IsValueChangeable}
		switch signal {
		case PowerLimitSignalFailsafeLimit:
			if row.Value.ScaledNumber == nil {
				return nil, false
			}
			note.watts = row.Value.ScaledNumber.GetValue()
		case PowerLimitSignalFailsafeDuration:
			if row.Value.Duration == nil {
				return nil, false
			}
			duration, err := row.Value.Duration.GetTimeDuration()
			if err != nil {
				return nil, false
			}
			note.duration = duration
		}
		notes = append(notes, note)
	}
	return notes, len(previous) == 0
}

func readPowerLimitDuration(entity spineapi.EntityLocalInterface) (spinemodel.DeviceConfigurationKeyValueDataType, bool) {
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		return spinemodel.DeviceConfigurationKeyValueDataType{}, false
	}
	row, err := configuration.GetKeyValueDataForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum),
	})
	if err != nil || row == nil || row.KeyId == nil || row.Value == nil || row.Value.Duration == nil {
		return spinemodel.DeviceConfigurationKeyValueDataType{}, false
	}
	return *row, true
}

func restorePowerLimitDuration(entity spineapi.EntityLocalInterface, duration spinemodel.DeviceConfigurationKeyValueDataType) error {
	const function = spinemodel.FunctionTypeDeviceConfigurationKeyValueListData
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.DeviceConfigurationKeyValueListDataType](feature, function)
	if err != nil || data == nil {
		return errOutputNode
	}
	rows := slices.Clone(data.DeviceConfigurationKeyValueData)
	for i, row := range rows {
		if row.KeyId == nil || *row.KeyId != *duration.KeyId {
			continue
		}
		rows[i] = duration
		if feature.UpdateData(function, &spinemodel.DeviceConfigurationKeyValueListDataType{DeviceConfigurationKeyValueData: rows}, nil, nil) != nil {
			return errOutputNode
		}
		return nil
	}
	return errOutputNode
}

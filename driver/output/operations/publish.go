package operations

import (
	"reflect"
	"sync"
	"time"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

type configurationSurface interface {
	UpdateConfigurationValue(string, model.DeviceConfigurationKeyIdType, model.DeviceConfigurationKeyValueDataType, *model.DeviceConfigurationKeyValueDataElementsType) error
}

func publishFailsafe(surface any, address string, use UseCase, watts *int64, duration *time.Duration) {
	writer, ok := surface.(configurationSurface)
	if !ok {
		return
	}
	entity := surfaceEntity(surface, address)
	if entity == nil {
		return
	}
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		return
	}
	power := model.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit
	if use == UseCaseProduction {
		power = model.DeviceConfigurationKeyNameTypeFailsafeProductionActivePowerLimit
	}
	changeable := true
	write := func(name model.DeviceConfigurationKeyNameType, value model.DeviceConfigurationKeyValueValueType, same func(model.DeviceConfigurationKeyValueValueType) bool) {
		held, err := configuration.GetKeyValueDataForFilter(model.DeviceConfigurationKeyValueDescriptionDataType{KeyName: &name})
		if err != nil || held == nil || held.KeyId == nil || held.Value == nil || same(*held.Value) {
			return
		}
		_ = writer.UpdateConfigurationValue(address, *held.KeyId, model.DeviceConfigurationKeyValueDataType{
			Value: &value, IsValueChangeable: &changeable,
		}, nil)
	}
	if watts != nil {
		value := float64(*watts)
		write(power, model.DeviceConfigurationKeyValueValueType{ScaledNumber: model.NewScaledNumberType(value)},
			func(held model.DeviceConfigurationKeyValueValueType) bool {
				return held.ScaledNumber != nil && held.ScaledNumber.GetValue() == value
			})
	}
	if duration != nil {
		write(model.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum, model.DeviceConfigurationKeyValueValueType{Duration: model.NewDurationType(*duration)},
			func(held model.DeviceConfigurationKeyValueValueType) bool {
				if held.Duration == nil {
					return false
				}
				current, err := held.Duration.GetTimeDuration()
				return err == nil && current == *duration
			})
	}
}

func surfaceEntity(surface any, address string) spineapi.EntityLocalInterface {
	value := reflect.ValueOf(surface)
	if value.Kind() != reflect.Ptr || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil
	}
	mutexField, lettersField := value.Elem().FieldByName("mu"), value.Elem().FieldByName("byLetter")
	if !mutexField.IsValid() || !lettersField.IsValid() {
		return nil
	}
	mutex := (*sync.Mutex)(unsafe.Pointer(mutexField.UnsafeAddr()))
	letters := reflect.NewAt(lettersField.Type(), unsafe.Pointer(lettersField.UnsafeAddr())).Elem()
	mutex.Lock()
	defer mutex.Unlock()
	entity := letters.MapIndex(reflect.ValueOf(address))
	if !entity.IsValid() {
		return nil
	}
	resolved, _ := entity.Interface().(spineapi.EntityLocalInterface)
	return resolved
}

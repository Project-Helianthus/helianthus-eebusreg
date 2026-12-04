package offlinepeer

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

// FamilyConfiguration holds the configuration descriptions and values read
// from an addressed fixture feature.
type FamilyConfiguration struct {
	descriptions model.DeviceConfigurationKeyValueDescriptionListDataType
	values       model.DeviceConfigurationKeyValueListDataType
}

// ReadFamilyConfiguration reads the descriptions followed by the value list.
func ReadFamilyConfiguration(read func(string, any)) FamilyConfiguration {
	var configuration FamilyConfiguration
	read("deviceConfigurationKeyValueDescriptionListData", &configuration.descriptions)
	return configuration.ReadValues(read)
}

// ReadValues reads a fresh value list using the original descriptions.
func (c FamilyConfiguration) ReadValues(read func(string, any)) FamilyConfiguration {
	var values model.DeviceConfigurationKeyValueListDataType
	read("deviceConfigurationKeyValueListData", &values)
	c.values = values
	return c
}

// FamilyConfigurationValue retains the complete native row for comparison
// between peer reads.
type FamilyConfigurationValue struct {
	data model.DeviceConfigurationKeyValueDataType
}

// Key joins a named key description with its addressed value row.
func (c FamilyConfiguration) Key(t *testing.T, name string) (uint, FamilyConfigurationValue) {
	t.Helper()
	for _, description := range c.descriptions.DeviceConfigurationKeyValueDescriptionData {
		if description.KeyId == nil || description.KeyName == nil || string(*description.KeyName) != name {
			continue
		}
		for _, value := range c.values.DeviceConfigurationKeyValueData {
			if value.KeyId != nil && *value.KeyId == *description.KeyId {
				return uint(*description.KeyId), FamilyConfigurationValue{data: value}
			}
		}
	}
	t.Fatalf("missing configuration key %s", name)
	return 0, FamilyConfigurationValue{}
}

// IsReadOnlyNumber checks the explicit changeability flag and scaled value.
func (v FamilyConfigurationValue) IsReadOnlyNumber(number float64) bool {
	value := v.data
	return value.IsValueChangeable != nil && !*value.IsValueChangeable && value.Value != nil &&
		value.Value.ScaledNumber != nil && value.Value.ScaledNumber.GetValue() == number
}

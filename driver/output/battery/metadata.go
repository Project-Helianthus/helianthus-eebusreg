package battery

import (
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func publishMetadata(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	classification := serverFeature(entity, model.FeatureTypeTypeDeviceClassification)
	function := model.FunctionTypeDeviceClassificationManufacturerData
	classification.AddFunctionType(function, true, false)
	data := localData[model.DeviceClassificationManufacturerDataType](classification, function)
	fields := []struct {
		id   string
		dest **model.DeviceClassificationStringType
	}{
		{"product_name", &data.DeviceName},
		{"product_code", &data.DeviceCode},
		{"serial_number", &data.SerialNumber},
		{"software_revision", &data.SoftwareRevision},
		{"hardware_revision", &data.HardwareRevision},
		{"vendor_name", &data.VendorName},
		{"vendor_code", &data.VendorCode},
		{"brand_name", &data.BrandName},
	}
	for _, field := range fields {
		if value, present := identification(facts, field.id, losses); present {
			*field.dest = nil
			if value != nil {
				*field.dest = ptr(model.DeviceClassificationStringType(*value))
			}
		}
	}
	if value, present := identification(facts, "product_label", losses); present {
		data.ManufacturerLabel = nil
		if value != nil {
			data.ManufacturerLabel = ptr(model.LabelType(*value))
		}
	}
	if value, present := identification(facts, "product_description", losses); present {
		data.ManufacturerDescription = nil
		if value != nil {
			data.ManufacturerDescription = ptr(model.DescriptionType(*value))
		}
	}
	if err := writeData(classification, function, data, nil); err != nil {
		return err
	}
	if err := publishDiagnosis(entity, facts, losses); err != nil {
		return err
	}
	return publishBatteryConfiguration(entity, facts, losses)
}

func identification(facts []fact, id string, losses *[]string) (*string, bool) {
	element := "equipment.identification." + id
	item, present := selected(facts, element)
	if !present {
		return nil, false
	}
	if item.Value.Kind != semreg.ValueText || item.Value.Text == nil {
		*losses = append(*losses, element)
		return nil, true
	}
	return item.Value.Text, true
}

var operatingState = []struct {
	element string
	symbols map[string]model.DeviceDiagnosisOperatingStateType
}{
	{"equipment.diagnosis.operating_state", map[string]model.DeviceDiagnosisOperatingStateType{
		"normal_operation": "normalOperation", "standby": "standby", "failure": "failure",
		"temporarily_not_ready": "temporarilyNotReady", "off": "off",
	}},
	{"storage.status.state", map[string]model.DeviceDiagnosisOperatingStateType{
		"normal": "normalOperation", "standby": "standby", "failure": "failure", "off": "off",
	}},
}

func publishDiagnosis(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	feature := serverFeature(entity, model.FeatureTypeTypeDeviceDiagnosis)
	function := model.FunctionTypeDeviceDiagnosisStateData
	feature.AddFunctionType(function, true, false)
	var state model.DeviceDiagnosisOperatingStateType
	var elements []string
	valid := true
	for _, row := range operatingState {
		item, present := selected(facts, row.element)
		if !present {
			continue
		}
		elements = append(elements, row.element)
		mapped := row.symbols[symbol(item.Value, row.element)]
		valid = valid && mapped != "" && (state == "" || state == mapped)
		state = mapped
	}
	if len(elements) == 0 {
		return nil
	}
	data := &model.DeviceDiagnosisStateDataType{}
	if valid {
		data.OperatingState = &state
	} else {
		*losses = append(*losses, elements...)
	}
	return writeData(feature, function, data, nil)
}

var chemistry = map[string]model.DeviceConfigurationKeyValueStringType{
	"lead_acid": "leadAcid", "lithium_iron_phosphate": "liIon", "lithium_nickel_manganese_cobalt": "liIon",
}

func publishBatteryConfiguration(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	feature := serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration)
	const batteryType = "storage.configuration.battery_type"
	if item, present := selected(facts, batteryType); present {
		var value *model.DeviceConfigurationKeyValueValueType
		if name := chemistry[symbol(item.Value, batteryType)]; name != "" {
			value = &model.DeviceConfigurationKeyValueValueType{String: &name}
		} else {
			*losses = append(*losses, batteryType)
		}
		if err := publishKey(feature, "batteryType", "string", "", value, false); err != nil {
			return err
		}
	}
	const maxCycles = "storage.configuration.maximum_cycles_per_day"
	if item, present := selected(facts, maxCycles); present {
		var value *model.DeviceConfigurationKeyValueValueType
		if scaled := convert(item.Value, count, unchanged); scaled != nil {
			value = &model.DeviceConfigurationKeyValueValueType{ScaledNumber: scaled}
		} else {
			*losses = append(*losses, maxCycles)
		}
		return publishKey(feature, "maxCycleCountPerDay", "scaledNumber", "1", value, false)
	}
	return nil
}

func publishKey(feature spineapi.FeatureLocalInterface, name model.DeviceConfigurationKeyNameType, kind model.DeviceConfigurationKeyValueTypeType,
	unit model.UnitOfMeasurementType, value *model.DeviceConfigurationKeyValueValueType, changeable bool) error {
	function := model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData
	descriptions := localData[model.DeviceConfigurationKeyValueDescriptionListDataType](feature, function)
	id, found := configurationID(descriptions, name)
	if !found {
		for _, row := range descriptions.DeviceConfigurationKeyValueDescriptionData {
			if row.KeyId != nil {
				id = max(id, *row.KeyId+1)
			}
		}
		description := model.DeviceConfigurationKeyValueDescriptionDataType{KeyId: &id, KeyName: &name, ValueType: &kind}
		if unit != "" {
			description.Unit = &unit
		}
		if err := writeData(feature, function, &model.DeviceConfigurationKeyValueDescriptionListDataType{
			DeviceConfigurationKeyValueDescriptionData: []model.DeviceConfigurationKeyValueDescriptionDataType{description},
		}, model.NewFilterTypePartial()); err != nil {
			return err
		}
	}
	values := localData[model.DeviceConfigurationKeyValueListDataType](feature, model.FunctionTypeDeviceConfigurationKeyValueListData)
	values.DeviceConfigurationKeyValueData = put(values.DeviceConfigurationKeyValueData, configurationKey,
		model.DeviceConfigurationKeyValueDataType{KeyId: &id, Value: value, IsValueChangeable: &changeable})
	return writeData(feature, model.FunctionTypeDeviceConfigurationKeyValueListData, values, nil)
}

func configurationID(descriptions *model.DeviceConfigurationKeyValueDescriptionListDataType, name model.DeviceConfigurationKeyNameType) (model.DeviceConfigurationKeyIdType, bool) {
	index := slices.IndexFunc(descriptions.DeviceConfigurationKeyValueDescriptionData, func(row model.DeviceConfigurationKeyValueDescriptionDataType) bool {
		return row.KeyId != nil && row.KeyName != nil && *row.KeyName == name
	})
	if index < 0 {
		return 0, false
	}
	return *descriptions.DeviceConfigurationKeyValueDescriptionData[index].KeyId, true
}

func configurationKey(row model.DeviceConfigurationKeyValueDataType) *model.DeviceConfigurationKeyIdType {
	return row.KeyId
}

func symbol(value semreg.Value, namespace string) string {
	if value.Kind == semreg.ValueSymbol && value.Symbol != nil && value.Symbol.Known && value.Symbol.Namespace == semreg.DefinitionID(namespace) {
		return value.Symbol.Token
	}
	return ""
}

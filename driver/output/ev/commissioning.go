// Package ev publishes SemReg vehicle facts and announces supported use cases
// on SPINE EV entities nested under their EVSE.
package ev

import (
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type configRow struct {
	element  string
	scenario model.UseCaseScenarioSupportType
	key      model.DeviceConfigurationKeyNameType
	value    model.DeviceConfigurationKeyValueTypeType
}

var configuration = []configRow{
	{standardElement, 2, model.DeviceConfigurationKeyNameTypeCommunicationsStandard, model.DeviceConfigurationKeyValueTypeTypeString},
	{asymmetryElement, 3, model.DeviceConfigurationKeyNameTypeAsymmetricChargingSupported, model.DeviceConfigurationKeyValueTypeTypeBoolean},
}

func publishCommissioning(entity spineapi.EntityLocalInterface, selected map[factKey]fact, ready map[scenarioKey]bool) ([]string, error) {
	losses, err := publishConfiguration(entity, selected, ready)
	if err != nil {
		return losses, err
	}
	metadataLosses, err := publishManufacturer(entity, selected, ready)
	losses = append(losses, metadataLosses...)
	if err != nil {
		return losses, err
	}

	identificationLosses, err := publishIdentification(entity, selected, ready)
	losses = append(losses, identificationLosses...)
	if err != nil {
		return losses, err
	}

	function := model.FunctionTypeDeviceDiagnosisStateData
	diagnosis := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeServer)
	prior := localData[*model.DeviceDiagnosisStateDataType](diagnosis, function)
	ready[scenarioKey{evcc, 7}] = prior != nil
	input, present := selected[factKey{element: sleepElement}]
	if !present {
		return losses, nil
	}
	state := model.DeviceDiagnosisStateDataType{}
	switch symbol(input, sleepElement) {
	case "awake":
		state.OperatingState = ptr(model.DeviceDiagnosisOperatingStateTypeNormalOperation)
	case "sleeping":
		state.OperatingState = ptr(model.DeviceDiagnosisOperatingStateTypeStandby)
	default:
		losses = append(losses, sleepElement)
		if prior == nil {
			return losses, nil
		}
	}
	diagnosis = serverFeature(entity, model.FeatureTypeTypeDeviceDiagnosis, function)
	ready[scenarioKey{evcc, 7}] = true
	return losses, writeData(diagnosis, function, &state)
}

func publishConfiguration(entity spineapi.EntityLocalInterface, selected map[factKey]fact, ready map[scenarioKey]bool) ([]string, error) {
	const descriptionFunction = model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData
	const valueFunction = model.FunctionTypeDeviceConfigurationKeyValueListData

	feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceConfiguration, model.RoleTypeServer)
	current := localData[*model.DeviceConfigurationKeyValueListDataType](feature, valueFunction)
	if current == nil {
		current = &model.DeviceConfigurationKeyValueListDataType{}
	}
	current.DeviceConfigurationKeyValueData = slices.Clone(current.DeviceConfigurationKeyValueData)
	var losses []string
	descriptions := &model.DeviceConfigurationKeyValueDescriptionListDataType{}
	changed := false
	for index, row := range configuration {
		id := model.DeviceConfigurationKeyIdType(index + 1)
		slot := slices.IndexFunc(current.DeviceConfigurationKeyValueData, func(entry model.DeviceConfigurationKeyValueDataType) bool {
			return entry.KeyId != nil && *entry.KeyId == id
		})
		key := scenarioKey{evcc, row.scenario}
		ready[key] = slot >= 0
		input, present := selected[factKey{element: row.element}]
		if !present {
			continue
		}
		value := configurationValue(row, input)
		if value == nil {
			losses = append(losses, row.element)
			if slot < 0 {
				continue
			}
		}
		entry := model.DeviceConfigurationKeyValueDataType{KeyId: &id, Value: value}
		if slot >= 0 {
			current.DeviceConfigurationKeyValueData[slot] = entry
		} else {
			current.DeviceConfigurationKeyValueData = append(current.DeviceConfigurationKeyValueData, entry)
			descriptions.DeviceConfigurationKeyValueDescriptionData = append(descriptions.DeviceConfigurationKeyValueDescriptionData,
				model.DeviceConfigurationKeyValueDescriptionDataType{KeyId: &id, KeyName: &row.key, ValueType: &row.value})
		}
		ready[key] = true
		changed = true
	}
	if !changed {
		return losses, nil
	}
	feature = serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration, descriptionFunction, valueFunction)
	if len(descriptions.DeviceConfigurationKeyValueDescriptionData) != 0 {
		if err := writePartial(feature, descriptionFunction, descriptions); err != nil {
			return losses, err
		}
	}
	return losses, writeData(feature, valueFunction, current)
}

func configurationValue(row configRow, input fact) *model.DeviceConfigurationKeyValueValueType {
	if input.Assertion != semreg.AssertionObserved {
		return nil
	}
	switch row.element {
	case standardElement:
		if standard, known := communicationStandards[symbol(input, standardElement)]; known {
			return &model.DeviceConfigurationKeyValueValueType{String: &standard}
		}
	case asymmetryElement:
		if input.Value.Kind == semreg.ValueBoolean && input.Value.Boolean != nil {
			return &model.DeviceConfigurationKeyValueValueType{Boolean: input.Value.Boolean}
		}
	}
	return nil
}

func publishIdentification(entity spineapi.EntityLocalInterface, selected map[factKey]fact, ready map[scenarioKey]bool) ([]string, error) {
	function := model.FunctionTypeIdentificationListData
	feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeIdentification, model.RoleTypeServer)
	prior := localData[*model.IdentificationListDataType](feature, function)
	key := scenarioKey{evcc, 4}
	ready[key] = prior != nil && len(prior.IdentificationData) != 0
	input, present := selected[factKey{element: identifierElement}]
	if !present {
		return nil, nil
	}
	data := &model.IdentificationListDataType{}
	var losses []string
	entry, known := identification(input)
	if known {
		data.IdentificationData = []model.IdentificationDataType{entry}
	} else {
		losses = append(losses, identifierElement)
		if !ready[key] {
			return losses, nil
		}
	}
	ready[key] = known
	feature = serverFeature(entity, model.FeatureTypeTypeIdentification, function)
	return losses, writeData(feature, function, data)
}

func identification(input fact) (model.IdentificationDataType, bool) {
	text := input.Value.Text
	if input.Assertion != semreg.AssertionObserved || input.Value.Kind != semreg.ValueText || text == nil {
		return model.IdentificationDataType{}, false
	}
	for _, row := range identificationForms {
		if row.form.MatchString(*text) {
			return model.IdentificationDataType{
				IdentificationId: ptr(model.IdentificationIdType(1)), IdentificationType: ptr(row.kind),
				IdentificationValue: ptr(model.IdentificationValueType(*text)),
			}, true
		}
	}
	return model.IdentificationDataType{}, false
}

func symbol(input fact, namespace string) string {
	value := input.Value
	if input.Assertion != semreg.AssertionObserved || value.Kind != semreg.ValueSymbol ||
		value.Symbol == nil || !value.Symbol.Known || string(value.Symbol.Namespace) != namespace {
		return ""
	}
	return value.Symbol.Token
}

func publishManufacturer(entity spineapi.EntityLocalInterface, selected map[factKey]fact, ready map[scenarioKey]bool) ([]string, error) {
	function := model.FunctionTypeDeviceClassificationManufacturerData
	feature := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceClassification, model.RoleTypeServer)
	prior := localData[*model.DeviceClassificationManufacturerDataType](feature, function)
	key := scenarioKey{evcc, 5}
	ready[key] = prior != nil
	if prior == nil {
		prior = &model.DeviceClassificationManufacturerDataType{}
	}

	rows := []struct {
		element string
		target  **model.DeviceClassificationStringType
	}{
		{"evse.evcc.device_name", &prior.DeviceName},
		{"evse.evcc.device_code", &prior.DeviceCode},
		{"evse.evcc.serial_number", &prior.SerialNumber},
		{"evse.evcc.software_revision", &prior.SoftwareRevision},
		{"evse.evcc.hardware_revision", &prior.HardwareRevision},
		{"evse.evcc.vendor_name", &prior.VendorName},
		{"evse.evcc.vendor_code", &prior.VendorCode},
		{"evse.evcc.brand_name", &prior.BrandName},
	}
	var losses []string
	changed := false
	for _, row := range rows {
		text, present := manufacturerText(selected, row.element, 256)
		if !present {
			continue
		}
		*row.target = nil
		if text == nil {
			losses = append(losses, row.element)
		} else {
			*row.target = ptr(model.DeviceClassificationStringType(*text))
			ready[key] = true
		}
		changed = true
	}
	const label = "evse.evcc.manufacturer_label"
	if text, present := manufacturerText(selected, label, 256); present {
		prior.ManufacturerLabel = nil
		if text == nil {
			losses = append(losses, label)
		} else {
			prior.ManufacturerLabel = ptr(model.LabelType(*text))
			ready[key] = true
		}
		changed = true
	}
	const description = "evse.evcc.manufacturer_description"
	if text, present := manufacturerText(selected, description, 4096); present {
		prior.ManufacturerDescription = nil
		if text == nil {
			losses = append(losses, description)
		} else {
			prior.ManufacturerDescription = ptr(model.DescriptionType(*text))
			ready[key] = true
		}
		changed = true
	}
	if !changed || !ready[key] {
		return losses, nil
	}
	feature = serverFeature(entity, model.FeatureTypeTypeDeviceClassification, function)
	return losses, writeData(feature, function, prior)
}

func manufacturerText(selected map[factKey]fact, element string, limit int) (*string, bool) {
	input, present := selected[factKey{element: element}]
	if !present || input.Assertion != semreg.AssertionObserved || input.Value.Kind != semreg.ValueText || input.Value.Text == nil {
		return nil, present
	}
	text := *input.Value.Text
	if len([]rune(text)) > limit {
		return nil, true
	}
	return &text, true
}

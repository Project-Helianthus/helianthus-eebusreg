package inverter

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func publishMetadata(node *eebusfacade.OutputNode, address string, entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	if err := publishIdentification(entity, facts, losses); err != nil {
		return err
	}
	if err := publishConfiguration(node, address, entity, facts, losses); err != nil {
		return err
	}
	if err := publishNominals(entity, facts, losses); err != nil {
		return err
	}
	if err := publishDetailedStates(entity, facts, losses); err != nil {
		return err
	}
	diagnosis := serverFeature(entity, model.FeatureTypeTypeDeviceDiagnosis)
	diagnosis.AddFunctionType(model.FunctionTypeDeviceDiagnosisStateData, true, false)
	fact, present := selected(facts, "pv.status.operating", "")
	if !present {
		return nil
	}
	state := model.DeviceDiagnosisStateDataType{}
	if fact.Value.Kind == semreg.ValueSymbol && fact.Value.Symbol != nil && fact.Value.Symbol.Known && fact.Value.Symbol.Namespace == "pv.status.operating" {
		switch fact.Value.Symbol.Token {
		case "generating":
			state.OperatingState = ptr(model.DeviceDiagnosisOperatingStateTypeNormalOperation)
		case "standby":
			state.OperatingState = ptr(model.DeviceDiagnosisOperatingStateTypeStandby)
		}
	}
	if state.OperatingState == nil {
		*losses = append(*losses, "pv.status.operating")
	}
	current, _ := spine.LocalFeatureDataCopyOfType[*model.DeviceDiagnosisStateDataType](diagnosis, model.FunctionTypeDeviceDiagnosisStateData)
	if reflect.DeepEqual(current, &state) {
		return nil
	}
	return node.SetDeviceDiagnosisState(address, &state)
}

func publishIdentification(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	feature := serverFeature(entity, model.FeatureTypeTypeDeviceClassification)
	function := model.FunctionTypeDeviceClassificationManufacturerData
	feature.AddFunctionType(function, true, false)
	data, _ := spine.LocalFeatureDataCopyOfType[*model.DeviceClassificationManufacturerDataType](feature, function)
	if data == nil {
		data = &model.DeviceClassificationManufacturerDataType{}
	}
	fields := []struct {
		element string
		target  **model.DeviceClassificationStringType
	}{
		{"equipment.identification.product_name", &data.DeviceName},
		{"equipment.identification.product_code", &data.DeviceCode},
		{"equipment.identification.serial_number", &data.SerialNumber},
		{"equipment.identification.software_revision", &data.SoftwareRevision},
		{"equipment.identification.hardware_revision", &data.HardwareRevision},
		{"equipment.identification.vendor_name", &data.VendorName},
		{"equipment.identification.vendor_code", &data.VendorCode},
		{"equipment.identification.brand_name", &data.BrandName},
	}
	for _, field := range fields {
		if value, present := selected(facts, field.element, ""); present {
			*field.target = nil
			if value.Value.Kind == semreg.ValueText && value.Value.Text != nil {
				*field.target = ptr(model.DeviceClassificationStringType(*value.Value.Text))
			} else {
				*losses = append(*losses, field.element)
			}
		}
	}
	if value, present := selected(facts, "equipment.identification.product_label", ""); present {
		data.ManufacturerLabel = nil
		if value.Value.Kind == semreg.ValueText && value.Value.Text != nil {
			data.ManufacturerLabel = ptr(model.LabelType(*value.Value.Text))
		} else {
			*losses = append(*losses, "equipment.identification.product_label")
		}
	}
	if value, present := selected(facts, "equipment.identification.product_description", ""); present {
		data.ManufacturerDescription = nil
		if value.Value.Kind == semreg.ValueText && value.Value.Text != nil {
			data.ManufacturerDescription = ptr(model.DescriptionType(*value.Value.Text))
		} else {
			*losses = append(*losses, "equipment.identification.product_description")
		}
	}
	return writeData(feature, function, data, nil)
}

var configuration = []struct {
	element string
	name    model.DeviceConfigurationKeyNameType
	symbols map[string]string
}{
	{"pv.configuration.grid_code", "inverterGridCode", nil},
	{"pv.status.string_availability", "pvStringAvailabilityStatus", map[string]string{"available": "available"}},
	{"pv.status.battery_availability", "batteryAvailabilityStatus", map[string]string{"available": "available"}},
	{"pv.status.grid_connection", "gridConnectionStatus", map[string]string{"connected": "connected", "not_connected": "disconnected", "unknown": "unknown"}},
}

func publishConfiguration(node *eebusfacade.OutputNode, address string, entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	feature := serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration)
	function := model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData
	for _, row := range configuration {
		fact, present := selected(facts, row.element, "")
		if !present {
			continue
		}
		feature.AddFunctionType(function, true, false)
		if err := declareConfigurationValues(entity, feature); err != nil {
			return err
		}
		descriptions, _ := spine.LocalFeatureDataCopyOfType[*model.DeviceConfigurationKeyValueDescriptionListDataType](feature, function)
		id, found := configurationID(descriptions, row.name)
		if !found {
			var err error
			id, err = node.AddConfigurationDescription(address, model.DeviceConfigurationKeyValueDescriptionDataType{
				KeyName: ptr(row.name), ValueType: ptr(model.DeviceConfigurationKeyValueTypeTypeString),
			})
			if err != nil {
				return err
			}
		}
		data := model.DeviceConfigurationKeyValueDataType{IsValueChangeable: ptr(false)}
		switch {
		case row.symbols == nil && fact.Value.Kind == semreg.ValueText && fact.Value.Text != nil:
			data.Value = &model.DeviceConfigurationKeyValueValueType{String: ptr(model.DeviceConfigurationKeyValueStringType(*fact.Value.Text))}
		case row.symbols != nil:
			wire := "unknown"
			if fact.Value.Kind == semreg.ValueSymbol && fact.Value.Symbol != nil && fact.Value.Symbol.Known && fact.Value.Symbol.Namespace == semreg.DefinitionID(row.element) {
				if mapped, ok := row.symbols[fact.Value.Symbol.Token]; ok {
					wire = mapped
				}
			}
			data.Value = &model.DeviceConfigurationKeyValueValueType{String: ptr(model.DeviceConfigurationKeyValueStringType(wire))}
			if wire == "unknown" {
				*losses = append(*losses, row.element)
			}
		default:
			*losses = append(*losses, row.element)
		}
		if err := updateConfigurationValue(node, address, feature, id, data); err != nil {
			return err
		}
	}
	return nil
}

func updateConfigurationValue(node *eebusfacade.OutputNode, address string, feature spineapi.FeatureLocalInterface, id model.DeviceConfigurationKeyIdType, data model.DeviceConfigurationKeyValueDataType) error {
	const function = model.FunctionTypeDeviceConfigurationKeyValueListData
	clear := &model.DeviceConfigurationKeyValueDataElementsType{
		Value: &model.DeviceConfigurationKeyValueValueElementsType{String: &model.ElementTagType{}},
	}
	data.KeyId = &id
	list := &model.DeviceConfigurationKeyValueListDataType{
		DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{data},
	}
	deleted := &model.FilterType{
		DeviceConfigurationKeyValueListDataSelectors: &model.DeviceConfigurationKeyValueListDataSelectorsType{KeyId: &id},
		DeviceConfigurationKeyValueDataElements:      clear,
	}
	current, _ := spine.LocalFeatureDataCopyOfType[*model.DeviceConfigurationKeyValueListDataType](feature, function)
	if equalPartialData(function, current, list, model.NewFilterTypePartial(), deleted) {
		return nil
	}
	return node.UpdateConfigurationValue(address, id, data, clear)
}

func configurationID(descriptions *model.DeviceConfigurationKeyValueDescriptionListDataType, name model.DeviceConfigurationKeyNameType) (model.DeviceConfigurationKeyIdType, bool) {
	if descriptions != nil {
		for _, entry := range descriptions.DeviceConfigurationKeyValueDescriptionData {
			if entry.KeyId != nil && entry.KeyName != nil && *entry.KeyName == name {
				return *entry.KeyId, true
			}
		}
	}
	return 0, false
}

func publishNominals(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	feature := serverFeature(entity, model.FeatureTypeTypeElectricalConnection)
	function := model.FunctionTypeElectricalConnectionCharacteristicListData
	list, _ := spine.LocalFeatureDataCopyOfType[*model.ElectricalConnectionCharacteristicListDataType](feature, function)
	if list == nil {
		list = &model.ElectricalConnectionCharacteristicListDataType{}
	}
	list.ElectricalConnectionCharacteristicData = slices.Clone(list.ElectricalConnectionCharacteristicData)
	changed := false
	for _, row := range nominals {
		fact, present := selected(facts, row.element, "")
		if !present {
			continue
		}
		value := quantity(fact.Value, row.unit, row.wireUnit)
		if value == nil || *value.Number < 0 {
			*losses = append(*losses, row.element)
			value = nil
		}
		var id model.ElectricalConnectionCharacteristicIdType
		match := -1
		for index, item := range list.ElectricalConnectionCharacteristicData {
			if item.CharacteristicId == nil {
				continue
			}
			if item.CharacteristicType != nil && *item.CharacteristicType == row.kind &&
				(item.CharacteristicContext == nil || *item.CharacteristicContext == "entity") {
				id, match = *item.CharacteristicId, index
				break
			}
			id = max(id, *item.CharacteristicId+1)
		}
		entry := model.ElectricalConnectionCharacteristicDataType{
			ElectricalConnectionId: ptr(connectionID), ParameterId: ptr(row.parameter), CharacteristicId: &id,
			CharacteristicContext: ptr(model.ElectricalConnectionCharacteristicContextTypeEntity),
			CharacteristicType:    ptr(row.kind), Value: value, Unit: ptr(row.wireUnit),
		}
		changed = true
		if match < 0 {
			list.ElectricalConnectionCharacteristicData = append(list.ElectricalConnectionCharacteristicData, entry)
		} else {
			list.ElectricalConnectionCharacteristicData[match] = entry
		}
	}
	if !changed {
		return nil
	}
	return writeData(feature, function, list, nil)
}

var inverterStates = []struct {
	element, tokenPrefix string
	category             model.StateInformationCategoryType
	names                []model.StateInformationType
}{
	{"pv.status.functional_states", "functional_", "functionality", []model.StateInformationType{
		"externalOverrideFromGrid", "autonomousGridSupport", "islandingMode", "balancing", "trickleCharging",
		"calibration", "commissioningMissing", "sleeping", "starting", "mppt", "throttled", "shuttingDown", "manualShutdown",
	}},
	{"pv.status.failure_states", "failure_", "failure", []model.StateInformationType{
		"inverterDefective", "batteryOvercurrentProtection", "pvStringOvercurrentProtection", "gridFault", "groundFault",
		"acDisconnected", "dcDisconnected", "cabinetOpen", "overTemperature", "underTemperature", "frequencyAboveLimit",
		"frequencyBelowLimit", "acVoltageAboveLimit", "acVoltageBelowLimit", "dcVoltageAboveLimit", "dcVoltageBelowLimit",
		"hardwareTestFailure", "genericInternalError",
	}},
}

func publishDetailedStates(entity spineapi.EntityLocalInterface, facts []fact, losses *[]string) error {
	function := model.FunctionTypeStateInformationListData
	feature := serverFeature(entity, model.FeatureTypeTypeStateInformation)
	if feature == nil {
		feature = spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeStateInformation, model.RoleTypeServer)
		feature.AddFunctionType(function, true, false)
		entity.AddFeature(feature)
	}
	list, _ := spine.LocalFeatureDataCopyOfType[*model.StateInformationListDataType](feature, function)
	if list == nil {
		list = &model.StateInformationListDataType{}
	}
	list.StateInformationData = slices.Clone(list.StateInformationData)
	offset := 0
	for _, group := range inverterStates {
		fact, present := selected(facts, group.element, "")
		start := offset
		offset += len(group.names)
		if !present {
			continue
		}
		list.StateInformationData = slices.DeleteFunc(list.StateInformationData, func(entry model.StateInformationDataType) bool {
			return entry.Category != nil && *entry.Category == group.category
		})
		known := fact.Value.Kind == semreg.ValueSymbols && len(fact.Value.Symbols) > 0
		for _, symbol := range fact.Value.Symbols {
			known = known && symbol.Known && symbol.Namespace == semreg.DefinitionID(group.element)
		}
		if !known {
			*losses = append(*losses, group.element)
		}
		for index, name := range group.names {
			token := fmt.Sprintf("%s%d", group.tokenPrefix, index+1)
			entry := model.StateInformationDataType{
				StateInformationId: ptr(model.StateInformationIdType(start + index + 1)), StateInformation: ptr(name), Category: ptr(group.category),
			}
			if known {
				entry.IsActive = ptr(slices.ContainsFunc(fact.Value.Symbols, func(symbol semreg.Symbol) bool {
					return symbol.Token == token
				}))
			}
			list.StateInformationData = append(list.StateInformationData, entry)
		}
	}
	return writeData(feature, function, list, nil)
}

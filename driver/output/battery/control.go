// Package battery publishes battery monitoring and routes inverter control
// writes to the SemReg operations for the scoped storage resource.
package battery

import (
	"errors"
	"slices"
	"sync"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type route = struct {
	Snapshot  semreg.Snapshot
	Resource  string
	PeerWrite func(snapshot semreg.Snapshot, resource string, operation semreg.DefinitionRef, arguments []semreg.TypedField, actor, scenario string, deadline time.Time) (approved bool, reason string)
}

type controlFeature struct {
	*spine.FeatureLocal
	mu        sync.Mutex
	route     route
	config    spineapi.FeatureLocalInterface
	setpoints map[model.SetpointIdType]controlRow
	keys      map[model.DeviceConfigurationKeyIdType]controlRow
}

// ServeControl publishes Control of Battery on a storage inverter. PeerWrite
// routes writes using the same snapshot and resource used to advertise them.
func ServeControl(surface any, address string, facts []fact, modeChangeable bool, owner route) ([]string, error) {
	node, entity := resolveEntity(surface, address)
	variant := inverterVariant(entity)
	if variant == "" {
		return nil, errors.New("existing storage inverter hierarchy is unavailable")
	}
	if err := node.AddServerFeature(address, "device configuration"); err != nil {
		return nil, err
	}
	control, err := attachControl(entity)
	if err != nil {
		return nil, err
	}
	if err := announce(node, address, "Inverter", "controlOfBattery", controlScenarios,
		[]string{"device configuration", "device diagnosis", "setpoint"}); err != nil {
		return nil, err
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	control.route = owner

	var losses []string
	for index, row := range controlRows {
		if row.variant != "" && row.variant != variant {
			continue
		}
		item, present := selected(facts, row.element)
		if general, ok := generalLimits[row.clause]; ok && !present && !advertised(owner, row) {
			row.operation, row.element = general.operation, general.element
			item, present = selected(facts, row.element)
		}
		id := model.SetpointIdType(index + 1)
		if row.scope != "" {
			if present || advertised(owner, row) {
				if err := control.publishSetpoint(id, row, item.Value, present, &losses); err != nil {
					return losses, err
				}
			}
			continue
		}
		if !present {
			if row.clause == "COB-031" {
				if err := control.updateModeAccess(row, modeChangeable); err != nil {
					return losses, err
				}
			}
			if !advertised(owner, row) {
				continue
			}
		}
		changeable := !row.readOnly && (row.clause != "COB-031" || modeChangeable)
		if err := control.publishConfiguration(row, item.Value, present, changeable, &losses); err != nil {
			return losses, err
		}
	}
	return losses, nil
}

func attachControl(entity spineapi.EntityLocalInterface) (*controlFeature, error) {
	if existing := serverFeature(entity, model.FeatureTypeTypeSetpoint); existing != nil {
		if control, ok := existing.(*controlFeature); ok {
			return control, nil
		}
		return nil, errors.New("existing inverter Setpoint server belongs to another use case")
	}
	feature := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	feature.AddFunctionType(model.FunctionTypeSetpointDescriptionListData, true, false)
	feature.AddFunctionType(model.FunctionTypeSetpointConstraintsListData, true, false)
	feature.AddFunctionType(model.FunctionTypeSetpointListData, true, true)
	control := &controlFeature{
		FeatureLocal: feature, config: serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration),
		setpoints: map[model.SetpointIdType]controlRow{}, keys: map[model.DeviceConfigurationKeyIdType]controlRow{},
	}
	if err := feature.AddWriteApprovalCallback(control.onSetpoint); err != nil {
		return nil, err
	}
	control.config.AddFunctionType(model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, true, false)
	control.config.AddFunctionType(model.FunctionTypeDeviceConfigurationKeyValueListData, true, true)
	entity.AddFeature(control)
	return control, nil
}

func operationRef(prefix, name string) semreg.DefinitionRef {
	const version = "1.1.0"
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: version},
		ID:   semreg.DefinitionID("storage." + prefix + "." + name), Version: version,
	}
}

func advertised(owner route, row controlRow) bool {
	ref := operationRef("capability", row.operation)
	snapshot := owner.Snapshot
	for _, capability := range snapshot.Capabilities {
		if capability.Definition != ref || capability.Qualification != semreg.QualificationQualified || capability.Availability != semreg.AvailabilityAvailable {
			continue
		}
		for _, service := range snapshot.Services {
			if service.InstanceID == capability.ServiceInstance && service.Resource != nil && string(*service.Resource) == owner.Resource &&
				service.Qualification == semreg.QualificationQualified && service.Availability == semreg.AvailabilityAvailable {
				return true
			}
		}
	}
	return false
}

func (control *controlFeature) publishSetpoint(id model.SetpointIdType, row controlRow, value semreg.Value, present bool, losses *[]string) error {
	const function = model.FunctionTypeSetpointListData
	if _, exists := control.setpoints[id]; exists && !present {
		return nil
	}
	if err := writeData(control, model.FunctionTypeSetpointDescriptionListData, &model.SetpointDescriptionListDataType{
		SetpointDescriptionData: []model.SetpointDescriptionDataType{{
			SetpointId: &id, ScopeType: ptr(row.scope), Unit: ptr(model.UnitOfMeasurementTypeW),
			SetpointType: ptr(model.SetpointTypeTypeValueAbsolute),
		}},
	}, model.NewFilterTypePartial()); err != nil {
		return err
	}
	scaled := convert(value, row.unit, unchanged)
	if scaled == nil {
		*losses = append(*losses, row.element)
	}
	values := localData[model.SetpointListDataType](control, function)
	entry := model.SetpointDataType{SetpointId: &id, IsSetpointChangeable: ptr(true), Value: scaled}
	for _, old := range values.SetpointData {
		if old.SetpointId != nil && *old.SetpointId == id {
			entry.IsSetpointActive, entry.TimePeriod = old.IsSetpointActive, old.TimePeriod
			break
		}
	}
	values.SetpointData = put(values.SetpointData, func(old model.SetpointDataType) *model.SetpointIdType { return old.SetpointId }, entry)
	if err := writeData(control, function, values, nil); err != nil {
		return err
	}
	control.setpoints[id] = row
	return nil
}

func (control *controlFeature) publishConfiguration(row controlRow, value semreg.Value, present, changeable bool, losses *[]string) error {
	descriptions := localData[model.DeviceConfigurationKeyValueDescriptionListDataType](control.config, model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData)
	if id, exists := configurationID(descriptions, row.key); exists && !present {
		// A value read from another element is not the value of this one.
		if previous, owned := control.keys[id]; !owned || previous.element == row.element {
			control.keys[id] = row
			return nil
		}
	}
	var native *model.DeviceConfigurationKeyValueValueType
	var unit model.UnitOfMeasurementType
	switch row.valueType {
	case "scaledNumber":
		unit = model.UnitOfMeasurementTypeW
		if scaled := convert(value, row.unit, unchanged); scaled != nil {
			native = &model.DeviceConfigurationKeyValueValueType{ScaledNumber: scaled}
		}
	case "string":
		switch token := symbol(value, row.element); token {
		case "auto", "power", "pcc":
			native = &model.DeviceConfigurationKeyValueValueType{String: ptr(model.DeviceConfigurationKeyValueStringType(token))}
		}
	case "duration":
		if duration := nativeDuration(value); duration != nil {
			native = &model.DeviceConfigurationKeyValueValueType{Duration: duration}
		}
	}
	if native == nil {
		*losses = append(*losses, row.element)
	}
	if err := publishKey(control.config, row.key, row.valueType, unit, native, changeable); err != nil {
		return err
	}
	descriptions = localData[model.DeviceConfigurationKeyValueDescriptionListDataType](control.config, model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData)
	id, found := configurationID(descriptions, row.key)
	if !found {
		return errors.New("published configuration key is unavailable")
	}
	control.keys[id] = row
	return nil
}

func (control *controlFeature) updateModeAccess(row controlRow, changeable bool) error {
	const function = model.FunctionTypeDeviceConfigurationKeyValueListData
	values := localData[model.DeviceConfigurationKeyValueListDataType](control.config, function)
	for i, item := range values.DeviceConfigurationKeyValueData {
		if item.KeyId != nil && control.keys[*item.KeyId].clause == row.clause {
			if item.IsValueChangeable != nil && *item.IsValueChangeable == changeable {
				return nil
			}
			values.DeviceConfigurationKeyValueData = slices.Clone(values.DeviceConfigurationKeyValueData)
			values.DeviceConfigurationKeyValueData[i].IsValueChangeable = &changeable
			return writeData(control.config, function, values, nil)
		}
	}
	return nil
}

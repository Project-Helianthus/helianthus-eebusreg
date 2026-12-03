package ev

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"sync"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type phaseLimitRow struct {
	field     string
	operation string
	scenario  string
	useCase   model.UseCaseNameType
	category  model.LoadControlCategoryType
	scope     model.ScopeTypeType
}

var phaseLimits = []phaseLimitRow{
	{"evse.limit.allocated_current_phase", "set_allocated_current_phase", "OPEV-003", opev, model.LoadControlCategoryTypeObligation, model.ScopeTypeTypeOverloadProtection},
	{"evse.limit.recommended_current_phase", "set_recommended_current_phase", "OSCEV-003", oscev, model.LoadControlCategoryTypeRecommendation, model.ScopeTypeTypeSelfConsumption},
}

type phaseLimit struct {
	row    phaseLimitRow
	target setting
}

type phaseLimitFeature struct {
	spineapi.FeatureLocalInterface
	mu     sync.Mutex
	entity spineapi.EntityLocalInterface
	limits map[model.LoadControlLimitIdType]phaseLimit
}

func evDefinition(id string) semreg.DefinitionRef {
	const version = "1.0.0"
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: version},
		ID:   semreg.DefinitionID(id), Version: version,
	}
}

func hasCapability(target setting, resource, id string) bool {
	return qualifiedVehicleCapability(target, resource, id) != nil
}

func qualifiedVehicleCapability(target setting, resource, id string) *semreg.CapabilityInstance {
	ref := evDefinition("evse.capability." + id)
	snapshot := target.Capture.Snapshot
	var matched *semreg.CapabilityInstance
	for i := range snapshot.Capabilities {
		capability := &snapshot.Capabilities[i]
		if capability.Definition != ref || capability.Availability != semreg.AvailabilityAvailable ||
			capability.Qualification != semreg.QualificationQualified {
			continue
		}
		for _, service := range snapshot.Services {
			if service.InstanceID != capability.ServiceInstance || service.Resource == nil || string(*service.Resource) != resource ||
				service.Availability != semreg.AvailabilityAvailable || service.Qualification != semreg.QualificationQualified {
				continue
			}
			if matched != nil {
				return nil
			}
			matched = capability
		}
	}
	return matched
}

func publishPhaseLimits(entity spineapi.EntityLocalInterface, facts map[factKey]fact, owner routes, ready map[scenarioKey]bool) error {
	connection := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	parameters := localData[*model.ElectricalConnectionParameterDescriptionListDataType](connection, model.FunctionTypeElectricalConnectionParameterDescriptionListData)
	descriptions := &model.LoadControlLimitDescriptionListDataType{}
	values := &model.LoadControlLimitListDataType{}
	limits := map[model.LoadControlLimitIdType]phaseLimit{}
	for index, row := range phaseLimits {
		ready[scenarioKey{row.useCase, 1}] = phaseLimitData(index, row, facts, owner, parameters, descriptions, values, limits)
	}
	prior := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeLoadControl, model.RoleTypeServer)
	if prior == nil && len(values.LoadControlLimitData) == 0 {
		return nil
	}
	feature, ok := prior.(*phaseLimitFeature)
	if prior != nil && !ok {
		return errors.New("existing EV LoadControl server is unavailable")
	}
	if feature == nil {
		local := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeLoadControl, model.RoleTypeServer)
		feature = &phaseLimitFeature{entity: entity, FeatureLocalInterface: local}
		feature.AddFunctionType(model.FunctionTypeLoadControlLimitDescriptionListData, true, false)
		feature.AddFunctionType(model.FunctionTypeLoadControlLimitListData, true, true)
		if err := feature.AddWriteApprovalCallback(feature.onWrite); err != nil {
			return err
		}
		entity.AddFeature(feature)
	}
	return feature.publish(descriptions, values, limits)
}

func phaseLimitData(index int, row phaseLimitRow, facts map[factKey]fact, owner routes, parameters *model.ElectricalConnectionParameterDescriptionListDataType,
	descriptions *model.LoadControlLimitDescriptionListDataType, values *model.LoadControlLimitListDataType, limits map[model.LoadControlLimitIdType]phaseLimit,
) bool {
	var ready bool
	for phaseIndex, phase := range phaseNames[1:] {
		resource := owner.Phases[string(phase)]
		if resource == "" {
			continue
		}
		measurement := phaseCurrentID(parameters, phase)
		if measurement == nil {
			continue
		}
		target := owner.Settings[resource]
		writable := target.Write != nil && hasCapability(target, resource, row.operation)
		active, hasActive := facts[factKey{row.field + "_active", string(phase)}]
		current, hasCurrent := facts[factKey{row.field, string(phase)}]
		if !writable && !hasActive && !hasCurrent {
			continue
		}
		id := model.LoadControlLimitIdType(index*3 + phaseIndex + 1)
		descriptions.LoadControlLimitDescriptionData = append(descriptions.LoadControlLimitDescriptionData, model.LoadControlLimitDescriptionDataType{
			LimitId: &id, LimitType: ptr(model.LoadControlLimitTypeTypeMaxValueLimit), LimitCategory: &row.category,
			ScopeType: &row.scope, Unit: ptr(model.UnitOfMeasurementTypeA), MeasurementId: measurement,
		})
		entry := model.LoadControlLimitDataType{LimitId: &id, IsLimitChangeable: &writable}
		if active.Assertion == semreg.AssertionObserved && active.Value.Kind == semreg.ValueBoolean {
			entry.IsLimitActive = active.Value.Boolean
		}
		if current.Assertion == semreg.AssertionObserved && (entry.IsLimitActive == nil || *entry.IsLimitActive) {
			entry.Value = scaled(current.Value, quantityRow{"unit.ampere", identity})
		}
		values.LoadControlLimitData = append(values.LoadControlLimitData, entry)
		if writable {
			limits[id] = phaseLimit{row, target}
			ready = true
		}
	}
	return ready
}

func (f *phaseLimitFeature) publish(descriptions *model.LoadControlLimitDescriptionListDataType, values *model.LoadControlLimitListDataType, limits map[model.LoadControlLimitIdType]phaseLimit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = limits
	if err := writeData(f, model.FunctionTypeLoadControlLimitDescriptionListData, descriptions); err != nil {
		return err
	}
	return writeData(f, model.FunctionTypeLoadControlLimitListData, values)
}

func phaseCurrentID(parameters *model.ElectricalConnectionParameterDescriptionListDataType, phase model.ElectricalConnectionPhaseNameType) *model.MeasurementIdType {
	if parameters == nil {
		return nil
	}
	for _, entry := range parameters.ElectricalConnectionParameterDescriptionData {
		if entry.AcMeasuredPhases != nil && *entry.AcMeasuredPhases == phase &&
			entry.AcMeasurementVariant != nil && *entry.AcMeasurementVariant == model.ElectricalConnectionMeasurandVariantTypeRms {
			return entry.MeasurementId
		}
	}
	return nil
}

func (f *phaseLimitFeature) onWrite(msg *spineapi.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ApproveOrDenyWrite(msg, f.write(msg))
}

func (f *phaseLimitFeature) write(msg *spineapi.Message) model.ErrorType {
	if !boundEVPeer(f.entity, f, msg) || msg.Cmd.LoadControlLimitListData == nil ||
		len(msg.Cmd.LoadControlLimitListData.LoadControlLimitData) != 1 || msg.FilterDelete != nil ||
		(msg.FilterPartial != nil && !reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial())) {
		return rejected("phase current write")
	}
	item := msg.Cmd.LoadControlLimitListData.LoadControlLimitData[0]
	if item.LimitId == nil || item.IsLimitActive == nil || !reflect.DeepEqual(item, model.LoadControlLimitDataType{
		LimitId: item.LimitId, IsLimitActive: item.IsLimitActive, Value: item.Value,
	}) {
		return rejected("phase current fields")
	}
	route, ok := f.limits[*item.LimitId]
	if !ok {
		return rejected("phase current capability instance")
	}
	actor, permitted := f.phaseWriter(msg.FeatureRemote, route.row)
	if !permitted {
		return rejected("phase current scenario owner")
	}
	args := []semreg.TypedField{{ID: semreg.DefinitionID(route.row.field + "_active"), Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: item.IsLimitActive}}}
	if *item.IsLimitActive || item.Value != nil {
		value := wireQuantity(item.Value, "unit.ampere")
		if value.Quantity == nil || *item.Value.Number < 0 {
			return rejected("phase current value")
		}
		args = append(args, semreg.TypedField{ID: semreg.DefinitionID(route.row.field), Value: value})
	}
	data := localData[*model.LoadControlLimitListDataType](f, model.FunctionTypeLoadControlLimitListData)
	if data == nil {
		return rejected("phase current readback")
	}
	index := slices.IndexFunc(data.LoadControlLimitData, func(old model.LoadControlLimitDataType) bool {
		return old.LimitId != nil && *old.LimitId == *item.LimitId
	})
	if index < 0 {
		return rejected("phase current limit ID")
	}
	outcome := dispatchEVAs(route.target, msg, actor, route.row.operation, route.row.scenario, args)
	if outcome.ErrorNumber != model.ErrorNumberTypeNoError {
		return outcome
	}
	msg.Cmd.LoadControlLimitListData = data
	msg.FilterPartial = nil
	return outcome
}

func boundEVPeer(entity spineapi.EntityLocalInterface, feature spineapi.FeatureLocalInterface, msg *spineapi.Message) bool {
	return msg.EntityRemote != nil && msg.FeatureRemote != nil && msg.FeatureRemote.Role() == model.RoleTypeClient &&
		entity.Device().Entity(entity.Address().Entity) == entity &&
		entity.Device().BindingManager().HasLocalFeatureRemoteBinding(feature.Address(), msg.FeatureRemote.Address())
}

func dispatchCEVC(target setting, feature spineapi.FeatureLocalInterface, msg *spineapi.Message, operation string, role model.UseCaseActorType, scenario model.UseCaseScenarioSupportType, args []semreg.TypedField) model.ErrorType {
	client := msg.FeatureRemote
	if client.Entity() != msg.EntityRemote || client.Device() != msg.DeviceRemote || msg.EntityRemote.EntityType() != model.EntityTypeTypeCEM ||
		!slices.ContainsFunc(feature.Device().BindingManager().BindingsOnFeature(*feature.Address()), func(binding *spineapi.BindingEntry) bool {
			return binding.ServerFeature == feature && binding.ClientFeature.Device() == client.Device() &&
				reflect.DeepEqual(binding.ClientFeature.Address(), client.Address())
		}) {
		return rejected("CEVC writer binding")
	}
	actor := cevcPeerActor(client, role, scenario)
	if actor == "" {
		return rejected("CEVC scenario owner")
	}
	return dispatchEVAs(target, msg, string(actor), operation, "CEVC-sc"+strconv.Itoa(int(scenario)), args)
}

func cevcPeerActor(client spineapi.FeatureRemoteInterface, role model.UseCaseActorType, scenario model.UseCaseScenarioSupportType) model.UseCaseActorType {
	address := client.Address()
	var actor model.UseCaseActorType
	for _, info := range client.Device().UseCases() {
		if info.Address == nil || !slices.Equal(info.Address.Entity, address.Entity) ||
			(info.Address.Device != nil && !reflect.DeepEqual(info.Address.Device, address.Device)) ||
			(info.Address.Feature != nil && !reflect.DeepEqual(info.Address.Feature, address.Feature)) ||
			info.Actor == nil || (*info.Actor != role && *info.Actor != model.UseCaseActorTypeCEM) {
			continue
		}
		if slices.ContainsFunc(info.UseCaseSupport, func(support model.UseCaseSupportType) bool {
			return support.UseCaseName != nil && *support.UseCaseName == cevc &&
				support.UseCaseVersion != nil && *support.UseCaseVersion == "1.0.1" &&
				support.UseCaseAvailable != nil && *support.UseCaseAvailable && slices.Contains(support.ScenarioSupport, scenario)
		}) {
			if actor != "" && actor != *info.Actor {
				return ""
			}
			actor = *info.Actor
		}
	}
	return actor
}

func dispatchEVAs(target setting, msg *spineapi.Message, actor, operation, scenario string, args []semreg.TypedField) model.ErrorType {
	if target.Write == nil {
		return rejected(operation + ": capability instance")
	}
	outcome, err := target.Write(context.Background(), evDefinition("evse.operation."+operation), args,
		operations.Budget{Timeout: msg.FeatureRemote.MaxResponseDelayDuration(), Absolute: msg.WriteApprovalDeadline}, actor, scenario)
	if err != nil || outcome.Reply != operations.ReplyACK {
		return rejected(operation + ": " + outcome.Reason)
	}
	return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
}

func rejected(reason string) model.ErrorType {
	return *model.NewErrorType(model.ErrorNumberTypeCommandRejected, reason)
}

func wireQuantity(number *model.ScaledNumberType, unit semreg.DefinitionID) semreg.Value {
	if number == nil || number.Number == nil {
		return semreg.Value{}
	}
	coefficient := int64(*number.Number)
	var exponent int32
	if number.Scale != nil && coefficient != 0 {
		exponent = int32(*number.Scale)
	}
	for coefficient != 0 && coefficient%10 == 0 {
		coefficient /= 10
		exponent++
	}
	decimal := semreg.Decimal{Coefficient: strconv.FormatInt(coefficient, 10), Exponent10: exponent}
	if decimal.Validate() != nil {
		return semreg.Value{}
	}
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Unit: unit, Number: decimal}}
}

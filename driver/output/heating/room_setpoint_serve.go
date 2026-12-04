package heating

import (
	"errors"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	roomSetpointFunction = model.FunctionTypeSetpointListData
	roomSetpointRelation = model.FunctionTypeHvacSystemFunctionSetPointRelationListData
)

type roomSetpointRoute struct {
	targets map[model.SetpointIdType]roomSetpointTarget
	write   roomModeWrite
}

type roomSetpointFeature struct {
	*spine.FeatureLocal
	route atomic.Pointer[roomSetpointRoute]
}

// ServeRoomSetpoints publishes qualified configuration on one room or DHW circuit.
func ServeRoomSetpoints(surface any, address string, observation any) ([]string, error) {
	cut, _ := observation.(eebusfacade.RoomSetpointCut)
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil || (entity.EntityType() != room && entity.EntityType() != dhw) ||
		(entity.EntityType() == room && !roomParent(entity)) {
		return nil, errors.New("existing heating hierarchy is unavailable")
	}
	hvac, _ := serverFeature(entity, model.FeatureTypeTypeHvac).(*roomModeFeature)
	feature, _ := serverFeature(entity, model.FeatureTypeTypeSetpoint).(*roomSetpointFeature)
	if feature != nil {
		feature.route.Store(nil)
	}
	names, data := qualifiedRoomSetpointData(node, address, hvac, cut)
	var scalarLoss []string
	if entity.EntityType() == room && cut.ScalarAttempted {
		if hvac != nil && cut.Write != nil && names == nil {
			names = make(map[model.UseCaseNameType]bool)
			data.targets = make(map[model.SetpointIdType]roomSetpointTarget)
		}
		switch {
		case cut.Scalar == nil || names == nil || !data.addScalar(hvac, *cut.Scalar):
			scalarLoss = append(scalarLoss, "thermal.room.operation_set_temperature")
		default:
			if !names[model.UseCaseNameTypeConfigurationOfRoomHeatingTemperature] {
				scalarLoss = append(scalarLoss, "thermal.room.setpoint_temperature_setpoint mode relation")
			}
			names[model.UseCaseNameTypeConfigurationOfRoomHeatingTemperature] = true
		}
	}
	if len(names) != 0 && feature == nil {
		if serverFeature(entity, model.FeatureTypeTypeSetpoint) != nil {
			return nil, errors.New("existing Setpoint server belongs to another use case")
		}
		var err error
		feature, err = newRoomSetpointFeature(entity)
		if err != nil {
			return nil, err
		}
	}
	if len(names) != 0 {
		if err := publishRoomSetpointData(hvac, feature, data); err != nil {
			return nil, errors.Join(err, discardRoomSetpointData(node, address, hvac, feature))
		}
		feature.route.Store(&roomSetpointRoute{targets: data.targets, write: cut.Write})
	} else if err := clearRoomSetpointRelation(hvac); err != nil {
		return nil, errors.Join(err, discardRoomSetpointData(node, address, hvac, feature))
	}
	losses, err := updateRoomSetpointUseCases(node, address, model.UseCaseActorType(entity.EntityType()), cut, names)
	if err != nil {
		err = errors.Join(err, discardRoomSetpointData(node, address, hvac, feature))
	}
	return append(losses, scalarLoss...), err
}

func clearRoomSetpointRelation(hvac *roomModeFeature) error {
	if hvac == nil || !hvac.setpointRelation.Swap(false) {
		return nil
	}
	return writeData(hvac, roomSetpointRelation, &model.HvacSystemFunctionSetpointRelationListDataType{})
}

func discardRoomSetpointData(node *eebusfacade.OutputNode, address string, hvac *roomModeFeature, feature *roomSetpointFeature) error {
	var failures []error
	if feature != nil {
		feature.route.Store(nil)
		failures = append(failures, publishSetpointLists(feature, roomSetpoints{}))
	}
	failures = append(failures, clearRoomSetpointRelation(hvac))
	for _, row := range roomSetpointRows {
		if node.HasUseCaseSupport(address, row.actor, row.name) {
			failures = append(failures, node.WithdrawUseCase(address, row.actor, row.name))
		}
	}
	return errors.Join(failures...)
}

func updateRoomSetpointUseCases(node *eebusfacade.OutputNode, address string, actor model.UseCaseActorType, cut eebusfacade.RoomSetpointCut,
	names map[model.UseCaseNameType]bool,
) ([]string, error) {
	for _, row := range roomSetpointRows {
		name := row.name
		if row.actor != actor || !names[name] || node.HasUseCaseSupport(address, row.actor, name) {
			continue
		}
		if _, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
			Actor: row.actor, Name: name,
			Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
			Available: true, Scenarios: []model.UseCaseScenarioSupportType{1}, Features: []string{"hvac", "setpoint"},
		}); err != nil {
			return nil, err
		}
	}
	var losses []string
	for _, row := range roomSetpointRows {
		if row.actor != actor || names[row.name] {
			continue
		}
		published := node.HasUseCaseSupport(address, row.actor, row.name)
		if published || setpointCohort(cut, row.function).Attempted {
			loss := "room " + row.function + " setpoint relation or route"
			if row.actor == model.UseCaseActorTypeDHWCircuit {
				loss = "DHW temperature setpoint relation or route"
			}
			losses = append(losses, loss)
		}
		if published {
			if err := node.WithdrawUseCase(address, row.actor, row.name); err != nil {
				return losses, err
			}
		}
	}
	return losses, nil
}

func publishSetpointLists(setpoint *roomSetpointFeature, data roomSetpoints) error {
	for _, entry := range []struct {
		function model.FunctionType
		value    any
	}{
		{model.FunctionTypeSetpointDescriptionListData, &data.descriptions},
		{model.FunctionTypeSetpointConstraintsListData, &data.constraints},
		{roomSetpointFunction, &data.values},
	} {
		if err := writeData(setpoint, entry.function, entry.value); err != nil {
			return err
		}
	}
	return nil
}

func publishRoomSetpointData(hvac *roomModeFeature, setpoint *roomSetpointFeature, data roomSetpoints) error {
	if err := publishSetpointLists(setpoint, data); err != nil {
		return err
	}
	if err := writeData(hvac, roomSetpointRelation, &data.relations); err != nil {
		return err
	}
	hvac.setpointRelation.Store(true)
	return nil
}

func newRoomSetpointFeature(entity spineapi.EntityLocalInterface) (*roomSetpointFeature, error) {
	raw := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	feature := &roomSetpointFeature{FeatureLocal: raw}
	raw.AddFunctionType(model.FunctionTypeSetpointDescriptionListData, true, false)
	raw.AddFunctionType(model.FunctionTypeSetpointConstraintsListData, true, false)
	raw.AddFunctionType(roomSetpointFunction, true, true)
	if err := raw.AddWriteApprovalCallback(feature.completeSetpointWrite); err != nil {
		return nil, err
	}
	entity.AddFeature(feature)
	return feature, nil
}

func (feature *roomSetpointFeature) AllowsUnboundWrite(function model.FunctionType, peer spineapi.FeatureRemoteInterface) bool {
	return function == roomSetpointFunction && peer.Type() == model.FeatureTypeTypeSetpoint && feature.route.Load() != nil
}

func (feature *roomSetpointFeature) completeSetpointWrite(msg *spineapi.Message) {
	feature.CompleteExternalWrite(msg, feature.dispatchSetpointWrite(msg))
}

func (feature *roomSetpointFeature) dispatchSetpointWrite(msg *spineapi.Message) model.ErrorType {
	route := feature.route.Load()
	if route == nil || !configurationPeer(msg) || msg.FeatureRemote.Type() != model.FeatureTypeTypeSetpoint ||
		feature.Device().Entity(feature.Entity().Address().Entity) != feature.Entity() ||
		feature.Entity().FeatureOfTypeAndRole(model.FeatureTypeTypeSetpoint, model.RoleTypeServer) != feature {
		return reject("temperature setpoint route is unavailable")
	}
	list := msg.Cmd.SetpointListData
	if list == nil || len(list.SetpointData) != 1 || msg.FilterDelete != nil || msg.FilterPartial == nil {
		return reject("temperature setpoint write")
	}
	item := list.SetpointData[0]
	if item.SetpointId == nil || !reflect.DeepEqual(item, model.SetpointDataType{SetpointId: item.SetpointId, Value: item.Value}) ||
		item.Value == nil || item.Value.Scale == nil || !setpointFilter(msg, *item.SetpointId) {
		return reject("temperature setpoint identifier or value")
	}
	target, found := route.targets[*item.SetpointId]
	deadline := msg.WriteApprovalDeadline
	remaining := time.Until(deadline)
	if !found || deadline.IsZero() || remaining <= 0 || feature.route.Load() != route {
		return reject("addressed temperature setpoint is unavailable")
	}
	value := inKelvin(item.Value)
	if value.Quantity == nil {
		return reject("temperature setpoint value cannot be represented")
	}
	budget := operations.Budget{Absolute: deadline, Timeout: remaining}
	actor := string(model.UseCaseActorTypeConfigurationAppliance)
	var outcome operations.Outcome
	var err error
	if target.function == "scalar" {
		row := systems[0].setpoint
		outcome, err = route.write(thermalRef(row.operation), []semreg.TypedField{{ID: semreg.DefinitionID(row.element), Value: value}}, budget, actor, row.scenario)
	} else {
		row := roomSetpointRowFor(target.function)
		args := []semreg.TypedField{
			{ID: semreg.DefinitionID(row.namespace + ".key_" + target.function + "_setpoint"), Value: target.record.Selector},
			{ID: semreg.DefinitionID(row.namespace + ".setpoint_" + target.function + "_value"), Value: value},
		}
		outcome, err = route.write(thermalRef(row.namespace+".operation_set_"+target.function+"_setpoint"), args, budget, actor, row.scenario)
	}
	if err != nil || outcome.Reply != operations.ReplyACK {
		return reject("temperature setpoint was not accepted")
	}
	return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
}

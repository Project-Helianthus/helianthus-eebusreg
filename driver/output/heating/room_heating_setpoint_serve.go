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
	roomHeatingConfiguration = model.UseCaseNameTypeConfigurationOfRoomHeatingTemperature
	roomSetpointFunction     = model.FunctionTypeSetpointListData
	roomSetpointRelation     = model.FunctionTypeHvacSystemFunctionSetPointRelationListData
)

type roomHeatingSetpointRoute struct {
	selectors map[model.SetpointIdType]semreg.Value
	write     roomModeWrite
}

type roomHeatingSetpointFeature struct {
	*spine.FeatureLocal
	route atomic.Pointer[roomHeatingSetpointRoute]
}

// ServeRoomHeatingSetpoints publishes qualified CRHT scenario 1 for the exact existing room.
func ServeRoomHeatingSetpoints(surface any, address string, observation any, supported []string, write roomModeWrite, attempted bool) ([]string, error) {
	records, _ := observation.([]eebusfacade.RoomHeatingSetpoint)
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	entity := outputEntity(node, address)
	if entity == nil || entity.EntityType() != room || !roomParent(entity) {
		return nil, errors.New("existing room hierarchy is unavailable")
	}
	hvac, _ := serverFeature(entity, model.FeatureTypeTypeHvac).(*roomModeFeature)
	feature, _ := serverFeature(entity, model.FeatureTypeTypeSetpoint).(*roomHeatingSetpointFeature)
	if feature != nil {
		feature.route.Store(nil)
	}
	for _, row := range systems {
		if row.monitoringUseCase != model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction {
			continue
		}
		data, valid := prepareRoomHeatingSetpoints(row, records, supported)
		if !valid || write == nil || hvac == nil {
			return withdrawRoomHeatingSetpoints(node, address, hvac, attempted || len(records) != 0)
		}
		if feature == nil {
			if serverFeature(entity, model.FeatureTypeTypeSetpoint) != nil {
				return nil, errors.New("existing Setpoint server belongs to another use case")
			}
			var err error
			feature, err = newRoomHeatingSetpointFeature(entity)
			if err != nil {
				return nil, err
			}
		}
		if err := publishRoomHeatingSetpointData(hvac, feature, data); err != nil {
			return nil, err
		}
		feature.route.Store(&roomHeatingSetpointRoute{selectors: data.selectors, write: write})
		if node.HasUseCaseSupport(address, model.UseCaseActorTypeHVACRoom, roomHeatingConfiguration) {
			return nil, nil
		}
		_, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
			Actor: model.UseCaseActorTypeHVACRoom, Name: roomHeatingConfiguration,
			Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
			Available: true, Scenarios: []model.UseCaseScenarioSupportType{1}, Features: []string{"hvac", "setpoint"},
		})
		if err != nil {
			feature.route.Store(nil)
			hvac.heatingSetpointRelation.Store(false)
		}
		return nil, err
	}
	return nil, errors.New("room heating function is unavailable")
}

func withdrawRoomHeatingSetpoints(node *eebusfacade.OutputNode, address string, hvac *roomModeFeature, attempted bool) ([]string, error) {
	if hvac != nil && hvac.heatingSetpointRelation.Swap(false) {
		if err := writeData(hvac, roomSetpointRelation, &model.HvacSystemFunctionSetpointRelationListDataType{}); err != nil {
			return nil, err
		}
	}
	var losses []string
	if attempted || node.HasUseCaseSupport(address, model.UseCaseActorTypeHVACRoom, roomHeatingConfiguration) {
		losses = []string{"room heating setpoint relation or route"}
	}
	if node.HasUseCaseSupport(address, model.UseCaseActorTypeHVACRoom, roomHeatingConfiguration) {
		return losses, node.WithdrawUseCase(address, model.UseCaseActorTypeHVACRoom, roomHeatingConfiguration)
	}
	return losses, nil
}

func publishRoomHeatingSetpointData(hvac *roomModeFeature, setpoint *roomHeatingSetpointFeature, data roomHeatingSetpoints) error {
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
	if err := writeData(hvac, roomSetpointRelation, &data.relations); err != nil {
		return err
	}
	hvac.heatingSetpointRelation.Store(true)
	return nil
}

func newRoomHeatingSetpointFeature(entity spineapi.EntityLocalInterface) (*roomHeatingSetpointFeature, error) {
	raw := spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeSetpoint, model.RoleTypeServer)
	feature := &roomHeatingSetpointFeature{FeatureLocal: raw}
	raw.AddFunctionType(model.FunctionTypeSetpointDescriptionListData, true, false)
	raw.AddFunctionType(model.FunctionTypeSetpointConstraintsListData, true, false)
	raw.AddFunctionType(roomSetpointFunction, true, true)
	if err := raw.AddWriteApprovalCallback(feature.completeSetpointWrite); err != nil {
		return nil, err
	}
	entity.AddFeature(feature)
	return feature, nil
}

func (feature *roomHeatingSetpointFeature) AllowsUnboundWrite(function model.FunctionType, peer spineapi.FeatureRemoteInterface) bool {
	return function == roomSetpointFunction && peer.Type() == model.FeatureTypeTypeSetpoint && feature.route.Load() != nil
}

func (feature *roomHeatingSetpointFeature) completeSetpointWrite(msg *spineapi.Message) {
	feature.CompleteExternalWrite(msg, feature.dispatchSetpointWrite(msg))
}

func (feature *roomHeatingSetpointFeature) dispatchSetpointWrite(msg *spineapi.Message) model.ErrorType {
	route := feature.route.Load()
	if route == nil || !configurationPeer(msg) || msg.FeatureRemote.Type() != model.FeatureTypeTypeSetpoint ||
		feature.Device().Entity(feature.Entity().Address().Entity) != feature.Entity() ||
		feature.Entity().FeatureOfTypeAndRole(model.FeatureTypeTypeSetpoint, model.RoleTypeServer) != feature {
		return reject("room heating setpoint route is unavailable")
	}
	list := msg.Cmd.SetpointListData
	if list == nil || len(list.SetpointData) != 1 || msg.FilterDelete != nil || msg.FilterPartial == nil {
		return reject("room heating setpoint write")
	}
	item := list.SetpointData[0]
	if item.SetpointId == nil || !reflect.DeepEqual(item, model.SetpointDataType{SetpointId: item.SetpointId, Value: item.Value}) ||
		item.Value == nil || item.Value.Scale == nil || !setpointFilter(msg, *item.SetpointId) {
		return reject("room heating setpoint identifier or value")
	}
	selector, found := route.selectors[*item.SetpointId]
	deadline := msg.WriteApprovalDeadline
	remaining := time.Until(deadline)
	if !found || deadline.IsZero() || remaining <= 0 || feature.route.Load() != route {
		return reject("addressed room heating setpoint is unavailable")
	}
	value := inKelvin(item.Value)
	if value.Quantity == nil {
		return reject("room heating setpoint value cannot be represented")
	}
	args := []semreg.TypedField{
		{ID: "thermal.room.key_heating_setpoint", Value: selector},
		{ID: "thermal.room.setpoint_heating_value", Value: value},
	}
	outcome, err := route.write(thermalRef("thermal.room.operation_set_heating_setpoint"), args,
		operations.Budget{Absolute: deadline, Timeout: remaining}, string(model.UseCaseActorTypeConfigurationAppliance), "CRHT-sc1")
	if err != nil || outcome.Reply != operations.ReplyACK {
		return reject("room heating setpoint was not accepted")
	}
	return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
}

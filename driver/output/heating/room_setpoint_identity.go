package heating

import (
	"cmp"
	"reflect"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type roomSetpointTarget struct {
	function string
	record   eebusfacade.RoomSetpoint
}

type roomSetpointRow struct {
	function, scenario string
	actor              model.UseCaseActorType
	namespace          string
	name, monitoring   model.UseCaseNameType
}

var roomSetpointRows = [...]roomSetpointRow{
	{"heating", "CRHT-sc1", model.UseCaseActorTypeHVACRoom, "thermal.room", model.UseCaseNameTypeConfigurationOfRoomHeatingTemperature, model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction},
	{"cooling", "CRCT-sc1", model.UseCaseActorTypeHVACRoom, "thermal.room", model.UseCaseNameTypeConfigurationOfRoomCoolingTemperature, model.UseCaseNameTypeMonitoringOfRoomCoolingSystemFunction},
	{"temperature", "CDT-sc1", model.UseCaseActorTypeDHWCircuit, "thermal.dhw", model.UseCaseNameTypeConfigurationOfDhwTemperature, model.UseCaseNameTypeMonitoringOfDhwSystemFunction},
}

func roomSetpointRowFor(function string) roomSetpointRow {
	for _, row := range roomSetpointRows {
		if row.function == function {
			return row
		}
	}
	return roomSetpointRow{}
}

type roomSetpointIdentity struct {
	binding  semreg.NativeBindingID
	source   semreg.SourceID
	producer semdriver.NodeRef
	path     string
	selector semreg.Decimal
}

func setpointIdentity(record eebusfacade.RoomSetpoint) roomSetpointIdentity {
	return roomSetpointIdentity{
		binding: record.Route.BindingID, source: record.Route.SourceID,
		producer: record.Owner.Producer, path: record.Owner.PathKey, selector: record.Selector.Quantity.Number,
	}
}

func setpointCohort(cut eebusfacade.RoomSetpointCut, function string) eebusfacade.RoomSetpointCohort {
	for _, cohort := range cut.Cohorts {
		if cohort.Function == function {
			return cohort
		}
	}
	return eebusfacade.RoomSetpointCohort{}
}

func qualifiedRoomSetpointData(node *eebusfacade.OutputNode, address string, hvac *roomModeFeature,
	cut eebusfacade.RoomSetpointCut,
) (map[model.UseCaseNameType]bool, roomSetpoints) {
	if hvac == nil || cut.Write == nil {
		return nil, roomSetpoints{}
	}
	names := map[model.UseCaseNameType]bool{}
	data := roomSetpoints{targets: map[model.SetpointIdType]roomSetpointTarget{}}
	if hvac.setpointIDs == nil {
		hvac.setpointIDs = map[roomSetpointIdentity]model.SetpointIdType{}
	}
	for _, row := range roomSetpointRows {
		cohort := setpointCohort(cut, row.function)
		if !node.HasUseCaseSupport(address, row.actor, row.monitoring) {
			continue
		}
		for _, system := range systems {
			if system.monitoringUseCase != row.monitoring {
				continue
			}
			if _, valid := prepareRoomSetpoints(system, cohort.Records, cohort.Supported, nil, row.function); !valid {
				continue
			}
			ids := assignRoomSetpointIDs(hvac.setpointIDs, cohort.Records)
			segment, valid := prepareRoomSetpoints(system, cohort.Records, cohort.Supported, ids, row.function)
			if !valid || !data.merge(segment) {
				return nil, roomSetpoints{}
			}
			names[row.name] = true
		}
	}
	return names, data
}

func assignRoomSetpointIDs(retained map[roomSetpointIdentity]model.SetpointIdType, records []eebusfacade.RoomSetpoint) map[model.SetpointIdType]model.SetpointIdType {
	used := map[model.SetpointIdType]bool{}
	for _, id := range retained {
		used[id] = true
	}
	ordered := slices.Clone(records)
	slices.SortFunc(ordered, func(a, b eebusfacade.RoomSetpoint) int {
		left, _ := roomSetpointID(a.Selector)
		right, _ := roomSetpointID(b.Selector)
		return cmp.Compare(left, right)
	})
	wires := make(map[model.SetpointIdType]model.SetpointIdType, len(records))
	for _, record := range ordered {
		selector, _ := roomSetpointID(record.Selector)
		identity := setpointIdentity(record)
		id, found := retained[identity]
		if !found {
			id = selector
			if used[id] {
				id = 1
				for used[id] {
					id++
				}
			}
			retained[identity] = id
			used[id] = true
		}
		wires[selector] = id
	}
	return wires
}

func (data *roomSetpoints) merge(segment roomSetpoints) bool {
	for index, item := range segment.values.SetpointData {
		id := *item.SetpointId
		target := segment.targets[id]
		if previous, found := data.targets[id]; found {
			if !sameObservedSetpoint(previous.record, target.record) {
				return false
			}
			continue
		}
		data.targets[id] = target
		data.descriptions.SetpointDescriptionData = append(data.descriptions.SetpointDescriptionData, segment.descriptions.SetpointDescriptionData[index])
		data.constraints.SetpointConstraintsData = append(data.constraints.SetpointConstraintsData, segment.constraints.SetpointConstraintsData[index])
		data.values.SetpointData = append(data.values.SetpointData, item)
	}
	data.relations.HvacSystemFunctionSetpointRelationData = append(data.relations.HvacSystemFunctionSetpointRelationData, segment.relations.HvacSystemFunctionSetpointRelationData...)
	return true
}

func sameObservedSetpoint(left, right eebusfacade.RoomSetpoint) bool {
	return setpointIdentity(left) == setpointIdentity(right) &&
		left.Route.ServiceInstance == right.Route.ServiceInstance && left.Route.SourceEpochID == right.Route.SourceEpochID && left.Route.DriverGeneration == right.Route.DriverGeneration &&
		reflect.DeepEqual(left.Value, right.Value) && reflect.DeepEqual(left.Minimum, right.Minimum) &&
		reflect.DeepEqual(left.Maximum, right.Maximum) && reflect.DeepEqual(left.Step, right.Step)
}

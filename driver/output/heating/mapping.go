package heating

import model "github.com/Project-Helianthus/helianthus-spine-go/model"

const (
	room            = model.EntityTypeTypeHvacRoom
	dhw             = model.EntityTypeTypeDHWCircuit
	outdoor         = model.EntityTypeTypeTemperatureSensor
	circuit         = model.EntityTypeTypeHeatingCircuit
	zone            = model.EntityTypeTypeHeatingZone
	roomTemperature = model.ScopeTypeTypeRoomAirTemperature
	dhwTemperature  = model.ScopeTypeTypeDhwTemperature
	celsius         = model.UnitOfMeasurementTypedegC
)

type measurementRow struct {
	entity    model.EntityTypeType
	element   string
	dimension string
	scope     model.ScopeTypeType
	commodity model.CommodityTypeType
}

var measurements = []measurementRow{
	{room, "thermal.room.measurement_air_temperature", "thermal.dimension.room", roomTemperature, model.CommodityTypeTypeAir},
	{dhw, "thermal.measurement.dhw_temperature", "thermal.dimension.dhw", dhwTemperature, model.CommodityTypeTypeDomestichotwater},
	{outdoor, "thermal.measurement.outdoor_air_temperature", "thermal.dimension.system", model.ScopeTypeTypeOutsideAirTemperature, model.CommodityTypeTypeAir},
	{zone, "thermal.measurement.air_temperature", "thermal.dimension.zone", roomTemperature, model.CommodityTypeTypeAir},
	{circuit, "thermal.measurement.circuit_flow_temperature", "thermal.dimension.circuit", model.ScopeTypeTypeFlowTemperature, ""},
}

// sensorObservations are readings of equipment on a sensor entity of its own.
// No eeBUS use case names them, so the entity announces the measurement alone.
// The air reading has no scope: the available air scopes are the room and the
// outside, and a terminal unit states neither.
var sensorObservations = []measurementRow{
	{outdoor, "thermal.measurement.terminal_unit_air_temperature", "thermal.dimension.terminal_unit", "", model.CommodityTypeTypeAir},
	{outdoor, "thermal.measurement.heat_generator_flow_temperature", "thermal.dimension.heat_generator", model.ScopeTypeTypeFlowTemperature, ""},
}

type settingRow struct {
	element, operation, capability, scenario string
}

type systemRow struct {
	entity            model.EntityTypeType
	dimension         string
	id                model.HvacSystemFunctionIdType
	systemFunction    model.HvacSystemFunctionTypeType
	monitoringUseCase model.UseCaseNameType
	setpoint          settingRow
	mode              settingRow
	minimum, maximum  string
}

var systems = []systemRow{
	{room, "thermal.dimension.room", 1, model.HvacSystemFunctionTypeTypeHeating, model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction,
		settingRow{"thermal.room.setpoint_temperature_setpoint", "thermal.room.operation_set_temperature", "thermal.room.capability_set_temperature", "CRHT-sc1"},
		settingRow{"thermal.room.mode_zone", "thermal.room.operation_set_zone_mode", "thermal.room.capability_set_zone_mode", "CRHSF-sc1"},
		"thermal.room.limit_minimum_heating_setpoint", "thermal.room.limit_maximum_heating_setpoint"},
	{room, "thermal.dimension.room", 2, model.HvacSystemFunctionTypeTypeCooling, model.UseCaseNameTypeMonitoringOfRoomCoolingSystemFunction,
		settingRow{"thermal.room.setpoint_occupied_cooling", "thermal.room.operation_set_occupied_cooling", "thermal.room.capability_set_occupied_cooling", "CRCT-sc1"},
		settingRow{"thermal.room.mode_zone_cooling", "thermal.room.operation_set_zone_cooling_mode", "thermal.room.capability_set_zone_cooling_mode", "CRCSF-sc1"},
		"thermal.room.limit_minimum_cooling_setpoint", "thermal.room.limit_maximum_cooling_setpoint"},
	{dhw, "thermal.dimension.dhw", 1, model.HvacSystemFunctionTypeTypeDhw, model.UseCaseNameTypeMonitoringOfDhwSystemFunction,
		settingRow{"thermal.setpoint.dhw_temperature_setpoint", "thermal.operation.set_dhw_temperature", "thermal.capability.set_dhw_temperature", "CDT-sc1"},
		settingRow{"thermal.mode.dhw", "thermal.operation.set_dhw_mode", "thermal.capability.set_dhw_mode", "CDSF-sc1"}, "", ""},
}

type scenario struct {
	number     model.UseCaseScenarioSupportType
	obligation byte
	served     bool
}

type useCase struct {
	actor     model.UseCaseActorType
	name      model.UseCaseNameType
	scenarios []scenario
	features  []string
}

var useCases = map[model.EntityTypeType][]useCase{
	room: {
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeMonitoringOfRoomTemperature, []scenario{{1, 'M', true}}, []string{"measurement"}},
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction, []scenario{{1, 'M', true}}, nil},
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeMonitoringOfRoomCoolingSystemFunction, []scenario{{1, 'M', true}}, nil},
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomHeatingTemperature, []scenario{{1, 'M', true}}, []string{"setpoint"}},
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomCoolingTemperature, []scenario{{1, 'M', true}}, []string{"setpoint"}},
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomHeatingSystemFunction, []scenario{{1, 'M', true}}, nil},
		{model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomCoolingSystemFunction, []scenario{{1, 'M', true}}, nil},
	},
	dhw: {
		{model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeMonitoringOfDhwTemperature, []scenario{{1, 'M', true}}, []string{"measurement"}},
		{model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeMonitoringOfDhwSystemFunction, []scenario{{1, 'M', true}, {2, 'R', false}}, nil},
		{model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeConfigurationOfDhwTemperature, []scenario{{1, 'M', true}}, []string{"setpoint"}},
		{model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeConfigurationOfDhwSystemFunction, []scenario{{1, 'O', true}, {2, 'O', false}, {3, 'O', false}}, nil},
	},
	outdoor: {
		{model.UseCaseActorTypeOutdoorTemperatureSensor, model.UseCaseNameTypeMonitoringOfOutdoorTemperature, []scenario{{1, 'M', true}}, []string{"measurement"}},
	},
}

var modeNames = [...]model.HvacOperationModeTypeType{
	model.HvacOperationModeTypeTypeAuto, model.HvacOperationModeTypeTypeOn,
	model.HvacOperationModeTypeTypeOff, model.HvacOperationModeTypeTypeEco,
}

const dhwSupported = "thermal.mode.dhw_supported"

package ev

import (
	"regexp"

	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type conversion uint8

const (
	identity conversion = iota
	ratioToPercent
	jouleToWattHour
)

type quantityRow struct {
	unit       string
	conversion conversion
}

type measurementRow struct {
	element  string
	kind     model.MeasurementTypeType
	scope    model.ScopeTypeType
	wireUnit model.UnitOfMeasurementType
	scenario model.UseCaseScenarioSupportType
	phases   bool
	quantity quantityRow
}

var measurements = []measurementRow{
	{"evse.vehicle.state_of_charge", model.MeasurementTypeTypePercentage, model.ScopeTypeTypeStateOfCharge, "pct", 1, false, quantityRow{"unit.ratio", ratioToPercent}},
	{"evse.vehicle.state_of_health", model.MeasurementTypeTypePercentage, model.ScopeTypeTypeStateOfHealth, "pct", 3, false, quantityRow{"unit.ratio", ratioToPercent}},
	{"evse.vehicle.travel_range", model.MeasurementTypeTypeDistance, model.ScopeTypeTypeTravelRange, "m", 4, false, quantityRow{"unit.metre", identity}},
	{"evse.ac.current", model.MeasurementTypeTypeCurrent, model.ScopeTypeTypeACCurrent, "A", 1, true, quantityRow{"unit.ampere", identity}},
	{"evse.ac.active_power", model.MeasurementTypeTypePower, model.ScopeTypeTypeACPower, "W", 2, true, quantityRow{"unit.watt", identity}},
	{"evse.energy.session", model.MeasurementTypeTypeEnergy, model.ScopeTypeTypeCharge, "Wh", 3, false, quantityRow{"unit.joule", jouleToWattHour}},
}

var communicationStandards = map[string]model.DeviceConfigurationKeyValueStringType{
	"iec_61851":    model.DeviceConfigurationKeyValueStringTypeIEC61851,
	"iso_15118_2":  model.DeviceConfigurationKeyValueStringTypeISO151182ED1,
	"iso_15118_20": model.DeviceConfigurationKeyValueStringTypeISO151182ED2,
}

var identificationForms = []struct {
	form *regexp.Regexp
	kind model.IdentificationTypeType
}{
	{regexp.MustCompile(`^[0-9A-F]{2}(-[0-9A-F]{2}){5}$`), model.IdentificationTypeTypeEui48},
	{regexp.MustCompile(`^[0-9A-F]{2}(-[0-9A-F]{2}){7}$`), model.IdentificationTypeTypeEui64},
}

const (
	activePowerElement     = "evse.ac.active_power"
	capacityElement        = "evse.vehicle.battery_capacity"
	connectedPhasesElement = "evse.ac.connected_phases"
	standardElement        = "evse.session.communication_standard"
	asymmetryElement       = "evse.session.asymmetric_charging"
	sleepElement           = "evse.vehicle.sleep"
	identifierElement      = "evse.vehicle.identifier"
	minimumPowerElement    = "evse.vehicle.minimum_power"
	maximumPowerElement    = "evse.vehicle.maximum_power"
	standbyPowerElement    = "evse.vehicle.standby_power"

	evcc  = model.UseCaseNameTypeEVCommissioningAndConfiguration
	evcem = model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging
	evsoc = model.UseCaseNameTypeEVStateOfCharge
	opev  = model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment
	oscev = model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging
	cevc  = model.UseCaseNameTypeCoordinatedEVCharging
)

const (
	sessionEnergyParameterID model.ElectricalConnectionParameterIdType = 21
	chargingPowerParameterID model.ElectricalConnectionParameterIdType = 25
)

type obligation uint8

const (
	optional obligation = iota
	recommended
	mandatory
)

type scenarioRow struct {
	number     model.UseCaseScenarioSupportType
	obligation obligation
	loss       string
}

type useCaseRow struct {
	name       model.UseCaseNameType
	version    model.SpecificationVersionType
	revision   string
	scenarios  []scenarioRow
	atLeastOne bool
}

var commissioningScenarios = []scenarioRow{
	{1, mandatory, ""},
	{2, mandatory, standardElement},
	{3, mandatory, asymmetryElement},
	{4, recommended, "typed EV identification"},
	{5, recommended, "EV manufacturer data"},
	{6, recommended, minimumPowerElement},
	{7, recommended, sleepElement},
	{8, mandatory, ""},
}

var measurementScenarios = []scenarioRow{
	{1, recommended, "requires evse.ac.current and " + connectedPhasesElement},
	{2, optional, "evse.ac.active_power"},
	{3, optional, "evse.energy.session"},
}

var chargeScenarios = []scenarioRow{
	{1, mandatory, "evse.vehicle.state_of_charge"},
	{2, optional, capacityElement},
	{3, optional, "evse.vehicle.state_of_health"},
	{4, optional, "evse.vehicle.travel_range"},
}

var overloadScenarios = []scenarioRow{
	{1, mandatory, "evse.operation.set_allocated_current_phase"},
	{2, mandatory, "Energy Guard heartbeat"},
	{3, mandatory, "Energy Guard diagnosis"},
}

var selfConsumptionScenarios = []scenarioRow{
	{1, mandatory, "evse.operation.set_recommended_current_phase"},
	{2, mandatory, "CEM heartbeat"},
	{3, mandatory, "CEM diagnosis"},
}

var coordinatedScenarios = []scenarioRow{
	{1, recommended, "EV charging-energy demand"},
	{2, mandatory, "EV maximum-power limitation curve operation"},
	{3, mandatory, "EV incentive table operation"},
	{4, mandatory, "EV charging plan"},
	{5, mandatory, "Energy Guard heartbeat"},
	{6, mandatory, "Energy Broker heartbeat"},
	{7, mandatory, "Energy Guard diagnosis"},
	{8, mandatory, "Energy Broker diagnosis"},
}

var useCases = []useCaseRow{
	{evcem, "1.0.1", model.UseCaseDocumentSubRevisionRelease, measurementScenarios, true},
	{evsoc, "1.0.0", "RC1", chargeScenarios, false},
	{opev, "1.0.1", model.UseCaseDocumentSubRevisionRelease, overloadScenarios, false},
	{oscev, "1.0.1", model.UseCaseDocumentSubRevisionRelease, selfConsumptionScenarios, false},
	{cevc, "1.0.1", model.UseCaseDocumentSubRevisionRelease, coordinatedScenarios, false},
	{evcc, "1.0.1", model.UseCaseDocumentSubRevisionRelease, commissioningScenarios, false},
}

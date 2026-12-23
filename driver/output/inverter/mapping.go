package inverter

import model "github.com/Project-Helianthus/helianthus-spine-go/model"

type scenario struct {
	number     model.UseCaseScenarioSupportType
	obligation string
}

var inverterScenarios = []scenario{
	{1, "mandatory"},
	{2, "mandatory"},
	{3, "mandatory"},
	{4, "mandatory"},
	{5, "mandatory"},
	{6, "mandatory"},
	{7, "optional"},
}

var powerScenarios = []scenario{
	{1, "mandatory"},
	{2, "optional"},
	{3, "recommended"},
	{4, "optional"},
	{5, "optional"},
}

type measurementRow struct {
	element  string
	scope    model.ScopeTypeType
	kind     model.MeasurementTypeType
	unit     string
	wireUnit model.UnitOfMeasurementType
	acType   model.ElectricalConnectionAcMeasurementTypeType
	phased   bool
	positive model.EnergyDirectionType
	follows  string
	produced bool
}

const (
	aggregatePower = "pv.ac.aggregate_active_power"
	phasePower     = "pv.ac.active_power"

	wireDirection = model.EnergyDirectionTypeConsume
	generation    = model.EnergyDirectionTypeProduce
)

var measurements = []measurementRow{
	{aggregatePower, "acPowerTotal", "power", "unit.watt", "W", "real", false, generation, "", false},
	{"pv.ac.aggregate_apparent_power", "acPowerApparentTotal", "power", "unit.volt_ampere", "VA", "apparent", false, "", "", false},
	{"pv.ac.aggregate_reactive_power", "acPowerReactiveTotal", "power", "unit.volt_ampere_reactive", "var", "reactive", false, generation, "", false},
	{"pv.ac.aggregate_current", "acCurrentTotal", "current", "unit.ampere", "A", "real", false, generation, aggregatePower, false},
	{phasePower, "acPower", "power", "unit.watt", "W", "real", true, generation, "", false},
	{"pv.ac.apparent_power", "acPowerApparent", "power", "unit.volt_ampere", "VA", "apparent", true, "", "", false},
	{"pv.ac.reactive_power", "acPowerReactive", "power", "unit.volt_ampere_reactive", "var", "reactive", true, generation, "", false},
	{"pv.ac.current", "acCurrent", "current", "unit.ampere", "A", "real", true, generation, phasePower, false},
	{"pv.ac.voltage", "acVoltage", "voltage", "unit.volt", "V", "apparent", true, "", "", false},
	{"pv.ac.frequency", "acFrequency", "frequency", "unit.hertz", "Hz", "real", false, "", "", false},
	{"pv.ac.power_factor", "acCosPhi", "powerFactor", "unit.ratio", "1", "phase", false, generation, "", false},
	{"pv.ac.phase_power_factor", "acCosPhi", "powerFactor", "unit.ratio", "1", "phase", true, generation, "", false},
	{"pv.energy.generated", "acEnergyProduced", "energy", "unit.joule", "Wh", "real", false, "", "", true},
	{"pv.energy.consumed", "acEnergyConsumed", "energy", "unit.joule", "Wh", "real", false, "", "", false},
	{"pv.moi.ac_yield_total", "acYieldTotal", "energy", "unit.joule", "Wh", "real", false, "", "", false},
	{"pv.moi.ac_yield_day", "acYieldDay", "energy", "unit.joule", "Wh", "real", false, "", "", false},
	{"pv.moi.ac_yield_month", "acYieldMonth", "energy", "unit.joule", "Wh", "real", false, "", "", false},
	{"pv.moi.ac_yield_year", "acYieldYear", "energy", "unit.joule", "Wh", "real", false, "", "", false},
	{"pv.temperature.inverter", "componentTemperature", "temperature", "unit.kelvin", "degC", "", false, "", "", false},
}

type phaseRow struct {
	key       string
	measured  model.ElectricalConnectionPhaseNameType
	reference model.ElectricalConnectionPhaseNameType
}

var phases = []phaseRow{
	{},
	{"a", "a", "neutral"},
	{"b", "b", "neutral"},
	{"c", "c", "neutral"},
	{"ab", "a", "b"},
	{"bc", "b", "c"},
	{"ca", "c", "a"},
}

type characteristicRow struct {
	element   string
	kind      model.ElectricalConnectionCharacteristicTypeType
	unit      string
	wireUnit  model.UnitOfMeasurementType
	parameter model.ElectricalConnectionParameterIdType
}

var nominals = []characteristicRow{
	{"pv.nameplate.production_nominal_maximum", "powerProductionNominalMax", "unit.watt", "W", 1},
	{"pv.nameplate.consumption_nominal_maximum", "powerConsumptionNominalMax", "unit.watt", "W", 1},
	{"pv.nameplate.apparent_production_nominal_maximum", "apparentPowerProductionNominalMax", "unit.volt_ampere", "VA", 8},
	{"pv.nameplate.apparent_consumption_nominal_maximum", "apparentPowerConsumptionNominalMax", "unit.volt_ampere", "VA", 8},
}

var unmappedElements = []string{
	"pv.ac.aggregate_voltage",
	"pv.energy.yield_day",
	"pv.energy.yield_month",
	"pv.energy.yield_year",
	"pv.energy.yield_history",
	"pv.moi.ac_yield_day_historical",
	"pv.moi.ac_yield_month_historical",
	"pv.moi.ac_yield_year_historical",
}

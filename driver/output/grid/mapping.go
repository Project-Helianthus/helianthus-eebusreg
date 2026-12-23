// Package grid serves grid and meter monitoring from admitted SemReg values.
package grid

import model "github.com/Project-Helianthus/helianthus-spine-go/model"

type scenario struct {
	number     model.UseCaseScenarioSupportType
	obligation string
}

var gridScenarios = []scenario{
	{1, "optional"}, {2, "mandatory"}, {3, "mandatory"}, {4, "mandatory"},
	{5, "recommended"}, {6, "optional"}, {7, "optional"},
}

var meterScenarios = []scenario{
	{1, "mandatory"}, {2, "optional"}, {3, "recommended"}, {4, "optional"}, {5, "optional"},
}

type conversion uint8

const (
	identity conversion = iota
	wattHours
	percent
)

type quantityRow struct {
	element    string
	unit       string
	conversion conversion
}

type measurementRow struct {
	quantityRow
	scope    model.ScopeTypeType
	typ      model.MeasurementTypeType
	wireUnit model.UnitOfMeasurementType
	phase    phaseScope
	acType   model.ElectricalConnectionAcMeasurementTypeType
	positive model.EnergyDirectionType
	follows  string
	produced bool
}

type phaseScope uint8

const (
	aggregate phaseScope = iota
	phaseOnly
	phaseToNeutral
	lineToLine
)

const (
	importEnergy     = "infrastructure.energy.import"
	exportEnergy     = "infrastructure.energy.export"
	phaseActivePower = "infrastructure.ac.active_power"

	wireDirection = model.EnergyDirectionTypeConsume
	consumption   = model.EnergyDirectionTypeConsume
)

var gridMeasurements = []measurementRow{
	{quantityRow{"infrastructure.power.pcc", "unit.watt", identity}, "acPowerTotal", "power", "W", aggregate, "real", consumption, "", false},
	{quantityRow{exportEnergy, "unit.joule", wattHours}, "gridFeedIn", "energy", "Wh", aggregate, "real", "", "", true},
	{quantityRow{importEnergy, "unit.joule", wattHours}, "gridConsumption", "energy", "Wh", aggregate, "real", "", "", false},
	{quantityRow{"infrastructure.ac.current", "unit.ampere", identity}, "acCurrent", "current", "A", phaseOnly, "real", consumption, phaseActivePower, false},
	{quantityRow{"infrastructure.ac.voltage", "unit.volt", identity}, "acVoltage", "voltage", "V", phaseToNeutral, "apparent", "", "", false},
	{quantityRow{"infrastructure.ac.voltage_line_line", "unit.volt", identity}, "acVoltage", "voltage", "V", lineToLine, "apparent", "", "", false},
	{quantityRow{"infrastructure.ac.frequency", "unit.hertz", identity}, "acFrequency", "frequency", "Hz", aggregate, "", "", "", false},
}

var meterMeasurements = []measurementRow{
	{quantityRow{"infrastructure.mpc.ac_power", "unit.watt", identity}, "acPowerTotal", "power", "W", aggregate, "real", consumption, "", false},
	{quantityRow{phaseActivePower, "unit.watt", identity}, "acPower", "power", "W", phaseOnly, "real", consumption, "", false},
	{quantityRow{exportEnergy, "unit.joule", wattHours}, "acEnergyProduced", "energy", "Wh", aggregate, "real", "", "", true},
	{quantityRow{importEnergy, "unit.joule", wattHours}, "acEnergyConsumed", "energy", "Wh", aggregate, "real", "", "", false},
	{quantityRow{"infrastructure.ac.current", "unit.ampere", identity}, "acCurrent", "current", "A", phaseOnly, "real", consumption, phaseActivePower, false},
	{quantityRow{"infrastructure.ac.voltage", "unit.volt", identity}, "acVoltage", "voltage", "V", phaseToNeutral, "apparent", "", "", false},
	{quantityRow{"infrastructure.ac.voltage_line_line", "unit.volt", identity}, "acVoltage", "voltage", "V", lineToLine, "apparent", "", "", false},
	{quantityRow{"infrastructure.ac.frequency", "unit.hertz", identity}, "acFrequency", "frequency", "Hz", aggregate, "", "", "", false},
}

var curtailmentFactor = quantityRow{"infrastructure.limit.pv_curtailment_factor", "unit.ratio", percent}

type phaseRow struct {
	key       string
	scope     phaseScope
	measured  model.ElectricalConnectionPhaseNameType
	reference model.ElectricalConnectionPhaseNameType
}

var phases = []phaseRow{
	{"", aggregate, "", ""},
	{"a", phaseOnly, "a", ""}, {"b", phaseOnly, "b", ""}, {"c", phaseOnly, "c", ""},
	{"a", phaseToNeutral, "a", "neutral"}, {"b", phaseToNeutral, "b", "neutral"}, {"c", phaseToNeutral, "c", "neutral"},
	{"ab", lineToLine, "a", "b"}, {"bc", lineToLine, "b", "c"}, {"ca", lineToLine, "c", "a"},
}

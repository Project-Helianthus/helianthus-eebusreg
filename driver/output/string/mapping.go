// Package string maps string-scoped SemReg facts to eeBUS PV string monitoring data.
package string

import model "github.com/Project-Helianthus/helianthus-spine-go/model"

var scenarios = []struct {
	number     model.UseCaseScenarioSupportType
	obligation string
}{
	{1, "mandatory"},
	{2, "mandatory"},
	{3, "mandatory"},
	{4, "recommended"},
	{5, "optional"},
	{6, "optional"},
}

var measurements = []struct {
	element  string
	scope    model.ScopeTypeType
	kind     model.MeasurementTypeType
	unit     string
	wireUnit model.UnitOfMeasurementType
	produced bool
}{
	{"pv.string.power", "dcPower", "power", "unit.watt", "W", true},
	{"pv.string.current", "dcCurrent", "current", "unit.ampere", "A", true},
	{"pv.string.voltage", "dcVoltage", "voltage", "unit.volt", "V", false},
	{"pv.dc.energy", "dcEnergy", "energy", "unit.joule", "Wh", true},
	{"pv.string.insulation_resistance", "insulationResistance", "resistance", "unit.ohm", "Ohm", false},
	{"pv.string.temperature", "componentTemperature", "temperature", "unit.kelvin", "degC", false},
}

var unsupportedAngleElements = []string{"pv.string.tilt", "pv.string.azimuth"}

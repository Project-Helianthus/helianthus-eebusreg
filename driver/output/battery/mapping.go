package battery

import model "github.com/Project-Helianthus/helianthus-spine-go/model"

type scenario struct {
	number     model.UseCaseScenarioSupportType
	obligation string
}

var monitoringScenarios = []scenario{
	{1, "recommended"},
	{2, "mandatory"},
	{3, "mandatory"},
	{4, "mandatory"},
	{5, "mandatory"},
	{6, "recommended"},
	{7, "recommended"},
	{8, "mandatory"},
	{9, "optional"},
}

var controlScenarios = []scenario{
	{1, "mandatory"},
	{2, "mandatory"},
	{3, "mandatory"},
	{4, "mandatory"},
	{5, "mandatory"},
}

type conversion uint8

const (
	unchanged conversion = iota
	wattHours
	celsius
	percent
)

const (
	watt     = "unit.watt"
	joule    = "unit.joule"
	second   = "unit.second"
	ratio    = "unit.ratio"
	kelvin   = "unit.kelvin"
	count    = "unit.one"
	active   = "storage.setpoint.active"
	validity = "storage.setpoint.duration"
)

var measurements = []struct {
	element, unit string
	scope         model.ScopeTypeType
	kind          model.MeasurementTypeType
	wireUnit      model.UnitOfMeasurementType
	conversion    conversion
	electricity   bool
	parameter     model.ElectricalConnectionParameterIdType
	dc            bool
}{
	{"storage.state.soc", ratio, "stateOfCharge", "percentage", "pct", percent, true, 0, false},
	{"storage.state.soh", ratio, "stateOfHealth", "percentage", "pct", percent, false, 0, false},
	{"storage.energy.remaining", joule, "stateOfEnergy", "energy", "Wh", wattHours, true, 0, false},
	{"storage.energy.usable_capacity", joule, "useableCapacity", "capacity", "Wh", wattHours, true, 1, false},
	{"storage.pack.power", watt, "dcPower", "power", "W", unchanged, true, 2, true},
	{"storage.pack.current", "unit.ampere", "dcCurrent", "current", "A", unchanged, true, 3, true},
	{"storage.pack.voltage", "unit.volt", "dcVoltage", "voltage", "V", unchanged, true, 4, true},
	{"storage.energy.charged", joule, "dcChargeEnergy", "energy", "Wh", wattHours, true, 5, true},
	{"storage.energy.discharged", joule, "dcDischargeEnergy", "energy", "Wh", wattHours, true, 6, true},
	{"storage.state.cycle_count", count, "loadCycleCount", "count", "1", unchanged, false, 0, false},
	{"storage.temperature.pack", kelvin, "componentTemperature", "temperature", "degC", celsius, false, 0, false},
}

var characteristics = []struct {
	element, unit string
	kind          model.ElectricalConnectionCharacteristicTypeType
	wireUnit      model.UnitOfMeasurementType
	conversion    conversion
	parameter     model.ElectricalConnectionParameterIdType
}{
	{"storage.energy.nominal_capacity", joule, "energyCapacityNominalMax", "Wh", wattHours, 1},
	{"storage.nameplate.dc_charge_power_maximum", watt, "powerConsumptionNominalMax", "W", unchanged, 2},
	{"storage.nameplate.dc_discharge_power_maximum", watt, "powerProductionNominalMax", "W", unchanged, 2},
}

type controlRow struct {
	clause, operation, element, unit string
	variant                          model.EntityTypeType
	scope                            model.ScopeTypeType
	key                              model.DeviceConfigurationKeyNameType
	valueType                        model.DeviceConfigurationKeyValueTypeType
	readOnly                         bool
}

const (
	storage = model.EntityTypeTypeElectricalStorage
	hybrid  = model.EntityTypeTypePVESHybrid
)

var controlRows = []controlRow{
	{"COB-011", "set_ac_power", "storage.setpoint.ac_power", watt, storage, "batteryAcPower", "", "", false},
	{"COB-012", "set_dc_power", "storage.setpoint.dc_power", watt, hybrid, "batteryDcPower", "", "", false},
	{"COB-021", "set_pcc_power", "storage.setpoint.pcc_power", watt, "", "pccPower", "", "", false},
	{"COB-022", "set_ac_charge_power_limit", "storage.limit.ac_charge_power", watt, storage, "", "maxAcChargePower", "scaledNumber", false},
	{"COB-023", "set_ac_discharge_power_limit", "storage.limit.ac_discharge_power", watt, storage, "", "maxAcDischargePower", "scaledNumber", false},
	{"COB-024", "set_dc_charge_power_limit", "storage.limit.dc_charge_power", watt, hybrid, "", "maxDcChargePower", "scaledNumber", false},
	{"COB-025", "set_dc_discharge_power_limit", "storage.limit.dc_discharge_power", watt, hybrid, "", "maxDcDischargePower", "scaledNumber", false},
	{"COB-031", "set_control_mode", "storage.configuration.control_mode", "", "", "", "batteryActiveControlMode", "string", false},
	{"COB-032", "set_default_ac_power", "storage.configuration.default_ac_power", watt, storage, "", "defaultAcPower", "scaledNumber", true},
	{"COB-033", "set_default_dc_power", "storage.configuration.default_dc_power", watt, hybrid, "", "defaultDcPower", "scaledNumber", true},
	{"COB-034", "set_default_pcc_power", "storage.configuration.default_pcc_power", watt, "", "", "defaultPccPower", "scaledNumber", true},
	{"COB-041", "set_failsafe_ac_power", "storage.configuration.failsafe_ac_power", watt, storage, "", "failsafeAcPowerSetpoint", "scaledNumber", false},
	{"COB-042", "set_failsafe_dc_power", "storage.configuration.failsafe_dc_power", watt, hybrid, "", "failsafeDcPowerSetpoint", "scaledNumber", false},
	{"COB-043", "set_failsafe_pcc_power", "storage.configuration.failsafe_pcc_power", watt, "", "", "failsafePccPowerSetpoint", "scaledNumber", false},
	{"COB-044", "set_failsafe_duration_minimum", "storage.configuration.failsafe_duration_minimum", second, "", "", "failsafeDurationMinimum", "duration", false},
}

// generalLimits holds the storage limit without a side of the inverter that
// fills the key of a clause when the device does not offer its specific limit.
var generalLimits = map[string]struct{ operation, element string }{
	"COB-022": {"set_charge_limit", "storage.limit.charge_power"},
	"COB-023": {"set_discharge_limit", "storage.limit.discharge_power"},
	"COB-024": {"set_charge_limit", "storage.limit.charge_power"},
	"COB-025": {"set_discharge_limit", "storage.limit.discharge_power"},
}

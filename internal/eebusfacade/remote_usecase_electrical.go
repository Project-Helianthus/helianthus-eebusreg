package eebusfacade

import spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"

type remoteUseCaseRule struct {
	useCase     spinemodel.UseCaseNameType
	actor       spinemodel.UseCaseActorType
	scenario    uint
	name        string
	measurement spinemodel.MeasurementTypeType
	scope       spinemodel.ScopeTypeType
	unit        string
	perPhase    bool
	configKey   spinemodel.DeviceConfigurationKeyNameType
	kind        string
	named       string
	derive      string
	limit       string
	sourceUnit  string
	anyCommod   bool
}

var batterySOCRule = remoteUseCaseRule{
	useCase: spinemodel.UseCaseNameTypeMonitoringOfBattery, actor: spinemodel.UseCaseActorTypeBattery,
	scenario: 2, name: "stateOfCharge", measurement: spinemodel.MeasurementTypeTypePercentage,
	scope: spinemodel.ScopeTypeTypeStateOfCharge, unit: "pct",
}

var monitoringUseCaseRules = []remoteUseCaseRule{
	batterySOCRule,
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 1, name: "powerLimitationFactor", unit: "%", configKey: spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 2, name: "power", measurement: spinemodel.MeasurementTypeTypePower, scope: spinemodel.ScopeTypeTypeACPowerTotal, unit: "W"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 3, name: "energyFeedIn", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeGridFeedIn, unit: "Wh"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 4, name: "energyConsumed", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeGridConsumption, unit: "Wh"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 5, name: "currentPerPhase", measurement: spinemodel.MeasurementTypeTypeCurrent, scope: spinemodel.ScopeTypeTypeACCurrent, unit: "A", perPhase: true},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 6, name: "voltagePerPhase", measurement: spinemodel.MeasurementTypeTypeVoltage, scope: spinemodel.ScopeTypeTypeACVoltage, unit: "V", perPhase: true},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint, actor: spinemodel.UseCaseActorTypeGridConnectionPoint, scenario: 7, name: "frequency", measurement: spinemodel.MeasurementTypeTypeFrequency, scope: spinemodel.ScopeTypeTypeACFrequency, unit: "Hz"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 1, name: "power", measurement: spinemodel.MeasurementTypeTypePower, scope: spinemodel.ScopeTypeTypeACPowerTotal, unit: "W"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 1, name: "powerPerPhase", measurement: spinemodel.MeasurementTypeTypePower, scope: spinemodel.ScopeTypeTypeACPower, unit: "W", perPhase: true},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 2, name: "energyConsumed", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeACEnergyConsumed, unit: "Wh"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 2, name: "energyProduced", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeACEnergyProduced, unit: "Wh"},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 3, name: "currentPerPhase", measurement: spinemodel.MeasurementTypeTypeCurrent, scope: spinemodel.ScopeTypeTypeACCurrent, unit: "A", perPhase: true},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 4, name: "voltagePerPhase", measurement: spinemodel.MeasurementTypeTypeVoltage, scope: spinemodel.ScopeTypeTypeACVoltage, unit: "V", perPhase: true},
	{useCase: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, actor: spinemodel.UseCaseActorTypeMonitoredUnit, scenario: 5, name: "frequency", measurement: spinemodel.MeasurementTypeTypeFrequency, scope: spinemodel.ScopeTypeTypeACFrequency, unit: "Hz"},
}

var manufacturerFields = []string{
	"deviceName", "deviceCode", "serialNumber", "softwareRevision", "hardwareRevision",
	"vendorName", "vendorCode", "brandName", "manufacturerLabel", "manufacturerDescription",
}

func chargingUseCaseRules() []remoteUseCaseRule {
	evse, ev := spinemodel.UseCaseActorTypeEVSE, spinemodel.UseCaseActorTypeEV
	evsecc, evcc := spinemodel.UseCaseNameTypeEVSECommissioningAndConfiguration, spinemodel.UseCaseNameTypeEVCommissioningAndConfiguration
	evcem, evsoc := spinemodel.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, spinemodel.UseCaseNameTypeEVStateOfCharge
	text := RemoteMonitoringKindText
	rules := []remoteUseCaseRule{
		{useCase: evsecc, actor: evse, scenario: 2, name: "operatingState", named: "operatingState", kind: text},
		{useCase: evsecc, actor: evse, scenario: 2, name: "lastErrorCode", named: "lastErrorCode", kind: text},
		{useCase: evcc, actor: ev, scenario: 1, name: "connected", derive: "connected", kind: RemoteMonitoringKindBoolean},
		{useCase: evcc, actor: ev, scenario: 2, name: "communicationStandard", kind: text,
			configKey: spinemodel.DeviceConfigurationKeyNameTypeCommunicationsStandard},
		{useCase: evcc, actor: ev, scenario: 3, name: "asymmetricChargingSupported", kind: RemoteMonitoringKindBoolean,
			configKey: spinemodel.DeviceConfigurationKeyNameTypeAsymmetricChargingSupported},
		{useCase: evcc, actor: ev, scenario: 4, name: "identification", named: "identification", kind: text},
		{useCase: evcc, actor: ev, scenario: 6, name: "minimumChargingPower", limit: "min", unit: "W"},
		{useCase: evcc, actor: ev, scenario: 6, name: "maximumChargingPower", limit: "max", unit: "W"},
		{useCase: evcc, actor: ev, scenario: 6, name: "standbyChargingPower", limit: "standby", unit: "W"},
		{useCase: evcc, actor: ev, scenario: 7, name: "chargeState", named: "operatingState", kind: text},
		{useCase: evcc, actor: ev, scenario: 7, name: "sleepMode", derive: "sleepMode", kind: RemoteMonitoringKindBoolean},
		{useCase: evcem, actor: ev, scenario: 1, name: "phasesConnected", named: "phasesConnected"},
		{useCase: evcem, actor: ev, scenario: 1, name: "currentPerPhase", measurement: spinemodel.MeasurementTypeTypeCurrent,
			scope: spinemodel.ScopeTypeTypeACCurrent, unit: "A", perPhase: true},
		{useCase: evcem, actor: ev, scenario: 2, name: "powerPerPhase", measurement: spinemodel.MeasurementTypeTypePower,
			scope: spinemodel.ScopeTypeTypeACPower, unit: "W", perPhase: true},
		{useCase: evcem, actor: ev, scenario: 3, name: "energyCharged", measurement: spinemodel.MeasurementTypeTypeEnergy,
			scope: spinemodel.ScopeTypeTypeCharge, unit: "Wh"},
		{useCase: evsoc, actor: ev, scenario: 1, name: "stateOfCharge", measurement: spinemodel.MeasurementTypeTypePercentage,
			scope: spinemodel.ScopeTypeTypeStateOfCharge, unit: "%", sourceUnit: "pct"},
		{useCase: evsoc, actor: ev, scenario: 2, name: "nominalCapacity", named: "nominalCapacity", unit: "Wh"},
		{useCase: evsoc, actor: ev, scenario: 3, name: "stateOfHealth", measurement: spinemodel.MeasurementTypeTypePercentage,
			scope: spinemodel.ScopeTypeTypeStateOfHealth, unit: "%", sourceUnit: "pct", anyCommod: true},
		{useCase: evsoc, actor: ev, scenario: 4, name: "travelRange", measurement: spinemodel.MeasurementTypeTypeDistance,
			scope: spinemodel.ScopeTypeTypeTravelRange, unit: "m", anyCommod: true},
	}
	for _, field := range manufacturerFields {
		rules = append(rules,
			remoteUseCaseRule{useCase: evsecc, actor: evse, scenario: 1, name: field, named: field, kind: text},
			remoteUseCaseRule{useCase: evcc, actor: ev, scenario: 5, name: field, named: field, kind: text})
	}
	return rules
}

func visualizationUseCaseRules() []remoteUseCaseRule {
	battery, pv := spinemodel.UseCaseActorTypeBatterySystem, spinemodel.UseCaseActorTypePVSystem
	vabdName, vapdName := spinemodel.UseCaseNameTypeVisualizationOfAggregatedBatteryData, spinemodel.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData
	return []remoteUseCaseRule{
		{useCase: vabdName, actor: battery, scenario: 1, name: "power", measurement: spinemodel.MeasurementTypeTypePower, scope: spinemodel.ScopeTypeTypeACPowerTotal, unit: "W"},
		{useCase: vabdName, actor: battery, scenario: 2, name: "energyCharged", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeCharge, unit: "Wh"},
		{useCase: vabdName, actor: battery, scenario: 3, name: "energyDischarged", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeDischarge, unit: "Wh"},
		{useCase: vabdName, actor: battery, scenario: 4, name: "stateOfCharge", measurement: spinemodel.MeasurementTypeTypePercentage, scope: spinemodel.ScopeTypeTypeStateOfCharge, unit: "%", sourceUnit: "pct"},
		{useCase: vapdName, actor: pv, scenario: 1, name: "nominalPeakPower", unit: "W", configKey: spinemodel.DeviceConfigurationKeyNameTypePeakPowerOfPVSystem},
		{useCase: vapdName, actor: pv, scenario: 2, name: "power", measurement: spinemodel.MeasurementTypeTypePower, scope: spinemodel.ScopeTypeTypeACPowerTotal, unit: "W"},
		{useCase: vapdName, actor: pv, scenario: 3, name: "yieldTotal", measurement: spinemodel.MeasurementTypeTypeEnergy, scope: spinemodel.ScopeTypeTypeACYieldTotal, unit: "Wh"},
	}
}

var remoteUseCaseRules = append(append(append([]remoteUseCaseRule(nil), monitoringUseCaseRules...), chargingUseCaseRules()...), visualizationUseCaseRules()...)

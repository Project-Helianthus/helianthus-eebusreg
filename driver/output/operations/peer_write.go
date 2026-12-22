package operations

import semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

const (
	packStorage    = "helianthus.pack.storage"
	storageVersion = "1.1.0"
	packThermal    = "helianthus.pack.thermal"
	packEnergy     = "helianthus.pack.energy_management"

	reasonPeerActor    = "peer actor"
	reasonPeerScenario = "peer scenario"
	reasonPeerAccess   = "peer write access"
)

type peerWriter struct {
	pack       string
	scenario   string
	capability string
}

var peerWriters = map[semreg.DefinitionID]peerWriter{
	"evse.operation.set_allocated_current_phase":       {packEVSE, "OPEV-003", "evse.capability.set_allocated_current_phase"},
	"evse.operation.set_recommended_current_phase":     {packEVSE, "OSCEV-003", "evse.capability.set_recommended_current_phase"},
	"evse.operation.change_vehicle_power_curve":        {packEVSE, "CEVC-sc2", "evse.capability.change_vehicle_power_curve"},
	"evse.operation.change_vehicle_tariff_description": {packEVSE, "CEVC-sc3", "evse.capability.change_vehicle_tariff_description"},
	"evse.operation.change_vehicle_incentives":         {packEVSE, "CEVC-sc3", "evse.capability.change_vehicle_incentives"},
	"storage.operation.set_ac_power":                   {packStorage, "COB-011", "storage.capability.set_ac_power"},
	"storage.operation.set_dc_power":                   {packStorage, "COB-012", "storage.capability.set_dc_power"},
	"storage.operation.set_pcc_power":                  {packStorage, "COB-021", "storage.capability.set_pcc_power"},
	"storage.operation.set_ac_charge_power_limit":      {packStorage, "COB-022", "storage.capability.set_ac_charge_power_limit"},
	"storage.operation.set_ac_discharge_power_limit":   {packStorage, "COB-023", "storage.capability.set_ac_discharge_power_limit"},
	"storage.operation.set_dc_charge_power_limit":      {packStorage, "COB-024", "storage.capability.set_dc_charge_power_limit"},
	"storage.operation.set_dc_discharge_power_limit":   {packStorage, "COB-025", "storage.capability.set_dc_discharge_power_limit"},
	"storage.operation.set_control_mode":               {packStorage, "COB-031", "storage.capability.set_control_mode"},
	"storage.operation.set_default_ac_power":           {packStorage, "COB-032", "storage.capability.set_default_ac_power"},
	"storage.operation.set_default_dc_power":           {packStorage, "COB-033", "storage.capability.set_default_dc_power"},
	"storage.operation.set_default_pcc_power":          {packStorage, "COB-034", "storage.capability.set_default_pcc_power"},
	"storage.operation.set_failsafe_ac_power":          {packStorage, "COB-041", "storage.capability.set_failsafe_ac_power"},
	"storage.operation.set_failsafe_dc_power":          {packStorage, "COB-042", "storage.capability.set_failsafe_dc_power"},
	"storage.operation.set_failsafe_pcc_power":         {packStorage, "COB-043", "storage.capability.set_failsafe_pcc_power"},
	"storage.operation.set_failsafe_duration_minimum":  {packStorage, "COB-044", "storage.capability.set_failsafe_duration_minimum"},
	"storage.operation.set_charge_limit":               {packStorage, "COB-022", "storage.capability.set_charge_limit"},
	"storage.operation.set_discharge_limit":            {packStorage, "COB-023", "storage.capability.set_discharge_limit"},
	"thermal.room.operation_set_temperature":           {packThermal, "CRHT-sc1", "thermal.room.capability_set_temperature"},
	"thermal.room.operation_set_heating_setpoint":      {packThermal, "CRHT-sc1", "thermal.room.capability_set_heating_setpoint"},
	"thermal.room.operation_set_cooling_setpoint":      {packThermal, "CRCT-sc1", "thermal.room.capability_set_cooling_setpoint"},
	"thermal.room.operation_set_occupied_cooling":      {packThermal, "CRCT-sc1", "thermal.room.capability_set_occupied_cooling"},
	"thermal.room.operation_set_zone_mode":             {packThermal, "CRHSF-sc1", "thermal.room.capability_set_zone_mode"},
	"thermal.room.operation_set_zone_cooling_mode":     {packThermal, "CRCSF-sc1", "thermal.room.capability_set_zone_cooling_mode"},
	"thermal.operation.set_dhw_temperature":            {packThermal, "CDT-sc1", "thermal.capability.set_dhw_temperature"},
	"thermal.dhw.operation_set_temperature_setpoint":   {packThermal, "CDT-sc1", "thermal.dhw.capability_set_temperature_setpoint"},
	"thermal.dhw.operation_start_one_time_overrun":     {packThermal, "CDSF-sc2", "thermal.dhw.capability_start_one_time_overrun"},
	"thermal.dhw.operation_stop_one_time_overrun":      {packThermal, "CDSF-sc3", "thermal.dhw.capability_stop_one_time_overrun"},
	"thermal.operation.set_dhw_mode":                   {packThermal, "CDSF-sc1", "thermal.capability.set_dhw_mode"},
	"energy.operation.set_consumption_limit":           {packEnergy, "LPC-sc1", "energy.capability.set_consumption_limit"},
}

// hybridScenarios holds the scenario of a general storage limit on a hybrid
// inverter. Its peerWriters row holds the scenario on a storage inverter.
var hybridScenarios = map[semreg.DefinitionID]string{
	"storage.operation.set_charge_limit":    "COB-024",
	"storage.operation.set_discharge_limit": "COB-025",
}

func peerDefinition(pack, id string) semreg.DefinitionRef {
	ref := definitionRef(pack, id)
	if pack == packStorage {
		ref.Pack.Version = storageVersion
		ref.Version = storageVersion
	}
	return ref
}

func peerCapability(operation semreg.DefinitionRef, arguments []semreg.TypedField, actorAndScenario []string) (string, Outcome, bool) {
	writer, known := peerWriters[operation.ID]
	if !known || operation != peerDefinition(writer.pack, string(operation.ID)) {
		if capability, ok := knownCapability(operation); ok && len(actorAndScenario) == 0 {
			return capability, Outcome{}, false
		}
		return "", unknownOutcome(reasonCapability), true
	}
	if len(actorAndScenario) == 0 {
		return "", unknownOutcome(reasonCapability), true
	}
	if len(actorAndScenario) != 2 {
		return "", unknownOutcome(reasonPeerScenario), true
	}
	hybrid, general := hybridScenarios[operation.ID]
	if scenario := actorAndScenario[1]; scenario != writer.scenario && (!general || scenario != hybrid) {
		return "", unknownOutcome(reasonPeerScenario), true
	}
	actor := actorAndScenario[0]
	configurationOnly := operation.ID == "thermal.room.operation_set_heating_setpoint" ||
		operation.ID == "thermal.room.operation_set_cooling_setpoint" ||
		operation.ID == "thermal.dhw.operation_set_temperature_setpoint" ||
		writer.scenario == "CDSF-sc2" || writer.scenario == "CDSF-sc3"
	if actor == "" || (writer.pack == packStorage && actor != "CEM") ||
		(writer.pack == packEnergy && actor != "EnergyGuard") ||
		(configurationOnly && actor != "ConfigurationAppliance") {
		return "", unknownOutcome(reasonPeerActor), true
	}
	switch writer.scenario {
	case "OPEV-003", "CEVC-sc2":
		if actor != "CEM" && actor != "EnergyGuard" {
			return "", unknownOutcome(reasonPeerActor), true
		}
	case "OSCEV-003":
		if actor != "CEM" {
			return "", unknownOutcome(reasonPeerActor), true
		}
	case "CEVC-sc3":
		if actor != "CEM" && actor != "EnergyBroker" {
			return "", unknownOutcome(reasonPeerActor), true
		}
	case "COB-032", "COB-033", "COB-034":
		return "", refusedOutcome(reasonPeerAccess), true
	case "COB-031":
		for _, field := range arguments {
			if field.ID == "storage.configuration.control_mode" && field.Value.Symbol != nil && field.Value.Symbol.Token == "auto" {
				return "", refusedOutcome(reasonPeerAccess), true
			}
		}
	case "COB-011", "COB-012", "COB-021":
		for _, field := range arguments {
			if field.ID == "storage.setpoint.active" && field.Value.Kind == semreg.ValueBoolean && field.Value.Boolean != nil {
				return writer.capability, Outcome{}, false
			}
		}
		return "", refusedOutcome(reasonArguments), true
	}
	return writer.capability, Outcome{}, false
}

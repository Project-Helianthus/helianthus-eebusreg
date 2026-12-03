package base

import (
	"slices"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func familyFor(kind, id string, facts []graph.LensFact) string {
	switch kind {
	case "resource.thermal_system":
		for _, fact := range facts {
			if elementID(fact) == "thermal.measurement.outdoor_air_temperature" &&
				dimensionText(fact.Key, "thermal.dimension.system") == id {
				return "outdoor temperature"
			}
		}
	case "resource.terminal_unit":
		for _, fact := range facts {
			if elementID(fact) != "thermal.configuration.ac_type" ||
				dimensionText(fact.Key, "thermal.dimension.terminal_unit") != id {
				continue
			}
			value, _, ok := promotedValue(fact)
			if !ok || value.Kind != semreg.ValueSymbol || value.Symbol == nil || !value.Symbol.Known ||
				value.Symbol.Namespace != fact.Definition.ID {
				continue
			}
			switch value.Symbol.Token {
			case "thermal.configuration.ac_type.heat_pump_fixed", "thermal.configuration.ac_type.heat_pump_inverter":
				return "heat pump"
			}
		}
	}
	return outputFamilies[kind]
}

var roomObservationElements = []string{
	"thermal.room.measurement_air_temperature",
	"thermal.room.mode_zone", "thermal.room.mode_zone_supported",
	"thermal.room.mode_zone_cooling", "thermal.room.mode_zone_cooling_supported",
}

func heatingModeScope(element string) (family, dimension string) {
	switch element {
	case "thermal.mode.dhw", "thermal.mode.dhw_supported", "thermal.dhw.one_time_overrun":
		return "dhw", "thermal.dimension.dhw"
	case "thermal.room.mode_zone", "thermal.room.mode_zone_supported",
		"thermal.room.mode_zone_cooling", "thermal.room.mode_zone_cooling_supported":
		return "room", "thermal.dimension.room"
	}
	return "", ""
}

func retainsObservationHierarchy(result eebusruntime.LensResult, grouping string) bool {
	return grouping == "missing" && (result.Family == "room" || result.Family == "pv string" && !result.InputDimension)
}

func hasRetainedHierarchyObservation(result eebusruntime.LensResult) bool {
	if result.Family == "pv string" {
		return len(result.Facts) > 0 || len(result.MissingElements) > 0
	}
	for _, element := range roomObservationElements {
		if slices.Contains(result.Elements, element) || slices.Contains(result.MissingElements, element) {
			return true
		}
	}
	return false
}

func noteAbsentObservations(result *eebusruntime.LensResult) {
	var elements []string
	switch result.Family {
	case "room":
		elements = roomObservationElements
	case "dhw":
		elements = []string{"thermal.measurement.dhw_temperature", "thermal.mode.dhw", "thermal.mode.dhw_supported", "thermal.dhw.one_time_overrun"}
	case "pv string":
		if result.InputDimension {
			return
		}
		elements = []string{
			"pv.string.power", "pv.string.current", "pv.string.voltage",
			"pv.dc.energy", "pv.string.insulation_resistance", "pv.string.temperature",
		}
	}
	for _, element := range elements {
		if !slices.Contains(result.Elements, element) && !slices.Contains(result.MissingElements, element) {
			result.MissingElements = append(result.MissingElements, element)
		}
	}
}

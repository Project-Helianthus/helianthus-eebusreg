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

func retainsObservationHierarchy(result eebusruntime.LensResult, grouping string) bool {
	return result.Family == "room" || result.Family == "pv string" && !result.InputDimension && grouping == "missing"
}

func hasRetainedHierarchyObservation(result eebusruntime.LensResult) bool {
	if result.Family == "pv string" {
		return len(result.Facts) > 0 || len(result.MissingElements) > 0
	}
	const temperature = "thermal.room.measurement_air_temperature"
	return slices.Contains(result.Elements, temperature) || slices.Contains(result.MissingElements, temperature)
}

func noteAbsentObservations(result *eebusruntime.LensResult) {
	var elements []string
	switch result.Family {
	case "room":
		elements = []string{"thermal.room.measurement_air_temperature"}
	case "dhw":
		elements = []string{"thermal.measurement.dhw_temperature", "thermal.mode.dhw", "thermal.mode.dhw_supported"}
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

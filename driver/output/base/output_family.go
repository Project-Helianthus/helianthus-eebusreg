package base

import (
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

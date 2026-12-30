package base

import (
	"slices"
	"strings"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	familyHeatPump     = "heat pump"
	familyTerminalUnit = "terminal unit temperature"
	terminalUnitType   = "thermal.configuration.ac_type"
	terminalDimension  = "thermal.dimension.terminal_unit"
)

// thermalObservation names the temperature served for one resource kind on a
// sensor entity of that resource. The composition and hierarchy lenses do not
// carry these facts, so lens names the view that holds the element.
type thermalObservation struct {
	family, lens, element, dimension string
}

var thermalObservations = map[string]thermalObservation{
	"resource.terminal_unit": {
		familyTerminalUnit, lensThermal,
		"thermal.measurement.terminal_unit_air_temperature", terminalDimension,
	},
	"resource.heat_generator": {
		"heat generator temperature", "lens.hydraulic",
		"thermal.measurement.heat_generator_flow_temperature", "thermal.dimension.heat_generator",
	},
}

func (o thermalObservation) reads(fact graph.LensFact, id string) bool {
	return elementID(fact) == o.element && dimensionText(fact.Key, o.dimension) == id
}

// terminalClassification returns the local token of the unit type. The pack
// admits a token with and without its namespace. Its unknown symbol states no
// classification.
func terminalClassification(fact graph.LensFact, id string) (token string, known bool) {
	if elementID(fact) != terminalUnitType || dimensionText(fact.Key, terminalDimension) != id {
		return "", false
	}
	value, _, ok := promotedValue(fact)
	if !ok || value.Kind != semreg.ValueSymbol || value.Symbol == nil || !value.Symbol.Known ||
		value.Symbol.Namespace != fact.Definition.ID {
		return "", false
	}
	token = strings.TrimPrefix(value.Symbol.Token, terminalUnitType+".")
	return token, token != "unknown"
}

// familyFacts returns the output family of a resource and the facts it carries.
// observed holds the facts read for a kind in thermalObservations.
func familyFacts(kind, id string, facts, observed []graph.LensFact, complete bool) (string, []graph.LensFact) {
	observation, thermal := thermalObservations[kind]
	if !thermal {
		return familyFor(kind, id, facts), facts
	}
	family := familyFor(kind, id, observed)
	if family == observation.family {
		facts = observationFacts(kind, id, observed, complete)
	}
	return family, facts
}

// noteReclassification tells the binding that an incomplete cut classifies a
// terminal unit without a reading as another type than a heat pump. The unit is
// no output resource then, so the result names it only as the parent. It ends an
// earlier heat pump and leaves a sensor with its last reading.
func (p *preparedCut) noteReclassification(id string, observed []graph.LensFact, enabled bool) {
	if slices.ContainsFunc(observed, func(fact graph.LensFact) bool {
		_, known := terminalClassification(fact, id)
		return known
	}) {
		p.results = append(p.results, eebusruntime.LensResult{
			Family: familyTerminalUnit, ParentResourceID: id, LensAdmitted: true, RuntimeEnabled: enabled,
		})
	}
}

func (o *Output) recordThermalReclassifications(state *feedState, results []eebusruntime.LensResult, lines []ResourceLine) []ResourceLine {
	if o.binding == nil {
		return lines
	}
	for _, result := range results {
		id := result.ParentResourceID
		_, applied := state.applied[id]
		if result.ResourceID != "" || result.Family != familyTerminalUnit || !applied {
			continue
		}
		if !o.binding.EntityPresent(id) {
			lines, _ = o.withdrawBranch(state, id, lines)
		} else if !slices.ContainsFunc(lines, func(line ResourceLine) bool { return line.ResourceID == id }) {
			lines = append(lines, ResourceLine{ResourceID: id, Announced: true, Losses: o.binding.MonitoringLoss(id)})
		}
	}
	return lines
}

// observationFacts returns the served reading of a resource. In an incomplete
// cut an unread terminal unit classification stays with the reading as a fact
// without a value: the binding must not turn a heat pump into a sensor then.
func observationFacts(kind, id string, facts []graph.LensFact, complete bool) []graph.LensFact {
	observation := thermalObservations[kind]
	var selected []graph.LensFact
	classified := complete || kind != "resource.terminal_unit"
	for _, fact := range facts {
		if observation.reads(fact, id) {
			selected = append(selected, fact)
		}
		if _, known := terminalClassification(fact, id); known {
			classified = true
		}
	}
	if !classified {
		selected = append(selected, graph.LensFact{Definition: semreg.DefinitionRef{ID: terminalUnitType}})
	}
	return selected
}

package base

import (
	"context"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	batteryPackKind = "resource.battery_pack"
	packTemperature = "storage.temperature.pack"
)

var packMeasurements = []semreg.DefinitionID{
	"storage.state.soc", "storage.state.soh", "storage.state.cycle_count",
	"storage.pack.power", "storage.pack.current", "storage.pack.voltage",
	"storage.energy.remaining", "storage.energy.usable_capacity", "storage.energy.charged", "storage.energy.discharged",
	packTemperature,
}

// readPackObservations adds one result for each pack with an observation of its
// own. A pack stays outside the entity hierarchy: its relations neither move the
// measuring point to a battery nor decide whether the pack is served.
func (p *preparedCut) readPackObservations(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, cuts []graph.CutRef,
	resources []graph.LensResource, facts []graph.LensFact, enabled bool,
) error {
	for _, resource := range resources {
		if resource.Resource.Kind != batteryPackKind {
			continue
		}
		id := string(resource.Resource.ResourceID)
		page, err := readLens(ctx, input, ref, lensRequest(lensEnergy, 0, graph.EntryPoint{Kind: graph.EntryResource, Resource: resource.Resource.ResourceID}))
		if err != nil && ctx.Err() != nil {
			return err
		}
		energyUnavailable := err != nil || !sameCut(ref, page.Cut) || resourceKinds(currentResources(page.Resources, nil))[id] != batteryPackKind
		if p.packEnergy == nil {
			p.packEnergy = make(map[string]bool)
		}
		p.packEnergy[id] = !energyUnavailable
		measurements := packMeasurements
		if energyUnavailable {
			// Keep earlier energy readings and qualify temperature against the
			// pack from the accepted cut, independently of the failed page.
			p.note = "battery pack lens read failed"
			page = graph.LensResult{Resources: []graph.LensResource{resource}}
			measurements = []semreg.DefinitionID{packTemperature}
		}
		omissions := omissionsOf(append(slices.Clone(cuts), page.Cut)...)
		incomplete := energyUnavailable || p.partial || len(omissions) != 0
		selected := selectPackFacts(page, id, facts, omissionSet(omissions), measurements)
		if len(selected) == 0 {
			if incomplete {
				p.seen[id] = struct{}{}
			}
			continue
		}
		result, _, _ := convertDraft(draft{id: id, kind: batteryPackKind, family: "battery", facts: selected}, "", false, enabled, nil)
		for index := range result.Facts {
			result.Facts[index].Pack = id
		}
		result.RetainParent = incomplete
		p.assets[id], p.seen[id] = string(resource.AssetID), struct{}{}
		p.results = append(p.results, result)
	}
	return nil
}

// selectPackFacts keeps the pack's measurements from its energy page and from
// the diagnostic facts of the composition lens.
func selectPackFacts(page graph.LensResult, pack string, facts []graph.LensFact, omitted map[string]struct{}, measurements []semreg.DefinitionID) []graph.LensFact {
	page.Facts = appendFacts(slices.Clone(page.Facts), facts)
	var selected []graph.LensFact
	for _, element := range measurements {
		row := outputEnergyFact{storagePack, element, "storage.dimension.pack"}
		selected = append(selected, row.selectFacts(page, pack, batteryPackKind, omitted)...)
	}
	return selected
}

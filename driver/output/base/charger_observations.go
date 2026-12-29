package base

import (
	"context"
	"slices"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	kindStation = "resource.charging_station"
	kindEVSE    = "resource.evse"
)

var stationEnergyFacts = func() []outputEnergyFact {
	pack := semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}
	return []outputEnergyFact{
		{pack, "evse.energy.station_lifetime_charged", "evse.dimension.asset"},
		{pack, "evse.energy.station_lifetime_discharged", "evse.dimension.asset"},
	}
}()

func isStationCounter(element string) bool {
	return slices.ContainsFunc(stationEnergyFacts, func(row outputEnergyFact) bool {
		return string(row.element) == element
	})
}

func (p *preparedCut) prepareVehiclePhases(item *draft, vehicle *vehicleCut, evse string, relations []graph.LensRelation, energy graph.LensResult, omitted map[string]struct{}, admitted bool) {
	vehicle.preserveOmitted = vehicle.preserveOmitted || len(omitted) != 0
	facts, targets, connector := vehicleConnectorFacts(item.id, evse, relations, energy, omitted)
	item.facts = append(item.facts, facts...)
	vehicle.connector = connector
	vehicle.phases = make(map[string]string, len(targets))
	phaseAssets := make(map[string]string, len(targets))
	for letter, resource := range targets {
		id, asset := string(resource.Resource.ResourceID), string(resource.AssetID)
		vehicle.phases[letter] = id
		phaseAssets[id] = asset
		if admitted {
			p.assets[id] = asset
		}
	}
	if p.vehiclePhaseAssets == nil {
		p.vehiclePhaseAssets = map[string]map[string]string{}
	}
	p.vehiclePhaseAssets[item.id] = phaseAssets
}

func (p *preparedCut) recordChargerSettingAdmission(result eebusruntime.LensResult, applied *appliedResource) {
	if result.Family != "charger" && result.Family != "ev" {
		return
	}
	id := result.ResourceID
	_, observationOnly := p.observationOnly[id]
	applied.settingsAdmitted = applied.captured && !observationOnly
	applied.vehicleConnector = p.vehicles[id].connector
	applied.vehiclePhaseAssets = p.vehiclePhaseAssets[id]
}

// A retained station link preserves setting admission for its point and
// vehicle. The captures and capabilities still come from the new cut.
func (p *preparedCut) retainChargerSettings(result *eebusruntime.LensResult, applied appliedResource, captured *capturedFacts, retainedChargers map[string]struct{}) {
	id := result.ResourceID
	if _, observationOnly := p.observationOnly[id]; !observationOnly || !applied.settingsAdmitted ||
		applied.asset != p.assets[id] || !captured.holdsResource(applied.asset, id) {
		return
	}
	switch result.Family {
	case "charger":
		if _, retained := retainedChargers[id]; !retained {
			return
		}
	case "ev":
		if _, retained := retainedChargers[applied.parent]; !retained || !result.ContainsCited ||
			result.ParentResourceID != applied.parent || p.vehicles[id].connector != applied.vehicleConnector {
			return
		}
		if _, observationOnly := p.observationOnly[applied.parent]; observationOnly {
			return
		}
		for phase, asset := range p.vehiclePhaseAssets[id] {
			if applied.vehiclePhaseAssets[phase] != asset {
				delete(p.vehiclePhaseAssets[id], phase)
				continue
			}
			p.assets[phase] = asset
		}
	default:
		return
	}
	snapshot := captured.snapshots[applied.asset]
	result.Operations = operationsFor(id, snapshot.Services, snapshot.Capabilities)
	delete(p.observationOnly, id)
}

// The charger replaces its measurement table on every cut. Carry forward
// omitted suppliers' facts so their counters stay in that table.
func (c *capturedFacts) restoreOmittedStationCounter(result *eebusruntime.LensResult, scope readingScope, source servedReading) servedReading {
	source.supplies = slices.DeleteFunc(slices.Clone(source.supplies), func(supply suppliedFact) bool {
		return !omissionHas(c.omissions, supply.asset)
	})
	if len(source.supplies) == 0 {
		return source
	}
	keepReading(result, scope)
	for index := len(source.supplies) - 1; index >= 0; index-- {
		result.Facts = append(result.Facts, source.supplies[index].fact)
	}
	if !slices.Contains(result.Elements, scope.element) {
		result.Elements = append(result.Elements, scope.element)
	}
	return source
}

func (p *preparedCut) readStationEnergy(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, cuts []graph.CutRef, drafts []draft) error {
	for index := range drafts {
		item := &drafts[index]
		if item.kind != kindStation {
			continue
		}
		page, err := readLens(ctx, input, ref, lensRequest(lensEnergy, 0, graph.EntryPoint{
			Kind: graph.EntryResource, Resource: semreg.ResourceID(item.id),
		}))
		if err != nil {
			return err
		}
		omissions := omissionsOf(append(cuts[:len(cuts):len(cuts)], page.Cut)...)
		if !sameCut(ref, page.Cut) {
			p.omissions = omissions
			return errCutMismatch
		}
		omitted := omissionSet(omissions)
		for _, row := range stationEnergyFacts {
			item.facts = appendFacts(item.facts, row.selectFacts(page, item.id, item.kind, omitted))
		}
	}
	return nil
}

func readHierarchyAndComposition(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, snapshots []semreg.Snapshot) ([]graph.LensResult, []AssetGap, error) {
	pages := make([]graph.LensResult, 0, 2)
	for _, root := range []struct {
		lens  string
		depth int
	}{{lensHierarchy, depthHierarchy}, {lensComposition, depthComposition}} {
		page, err := readLens(ctx, input, ref, lensRequest(root.lens, root.depth, graph.EntryPoint{
			Kind: graph.EntryLensRoots, Lens: semreg.DefinitionID(root.lens),
		}))
		if err != nil {
			return nil, nil, err
		}
		pages = append(pages, page)
	}
	if !sameCut(ref, pages[0].Cut, pages[1].Cut) {
		return nil, omissionsOf(cutsOf(ref, pages)...), errCutMismatch
	}
	chargers, err := readUnlinkedChargers(ctx, input, ref, unionBodies(pages...).resources, snapshots)
	pages = append(pages, chargers...)
	if err != nil {
		return nil, omissionsOf(cutsOf(ref, pages)...), err
	}
	return pages, nil, nil
}

func readUnlinkedChargers(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, reached []graph.LensResource, snapshots []semreg.Snapshot) ([]graph.LensResult, error) {
	known := resourceKinds(reached)
	omitted := omissionSet(omissionsOf(ref))
	var pages []graph.LensResult
	for _, snapshot := range snapshots {
		if _, skip := omitted[string(snapshot.AssetID)]; skip {
			continue
		}
		for _, resource := range snapshot.Resources {
			id := string(resource.ResourceID)
			if resource.Kind != kindEVSE || resource.State != semreg.ResourceCurrent || known[id] != "" {
				continue
			}
			known[id] = kindEVSE
			entry := graph.EntryPoint{Kind: graph.EntryResource, Resource: resource.ResourceID}
			for _, request := range []graph.LensRequest{
				lensRequest(lensHierarchy, depthHierarchy, entry), lensRequest(lensComposition, depthComposition, entry),
			} {
				page, err := readLens(ctx, input, ref, request)
				if err != nil {
					return pages, err
				}
				pages = append(pages, page)
				if !sameCut(ref, page.Cut) {
					return pages, errCutMismatch
				}
			}
		}
	}
	return pages, nil
}

func cutsOf(ref graph.CutRef, pages []graph.LensResult) []graph.CutRef {
	cuts := []graph.CutRef{ref}
	for _, page := range pages {
		cuts = append(cuts, page.Cut)
	}
	return cuts
}

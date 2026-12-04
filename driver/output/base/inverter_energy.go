package base

import (
	"context"
	"slices"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

var (
	inverterArray = semreg.PackElement(semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.pv", Version: "1.0.0"}, ID: "pv.relation.inverter_array", Version: "1.0.0",
	})
	storageCoupling = semreg.CoreElement("relation.storage_coupling", "1.0.0")
)

type inverterEnergy struct {
	hybrid     bool
	incomplete bool
}

func readOutputEnergy(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, cuts []graph.CutRef, drafts []draft,
	kinds map[string]string, omitted map[string]struct{}, prepared *preparedCut,
) (map[string]graph.LensResult, error) {
	energyByEVSE := map[string]graph.LensResult{}
	prepared.inverters = map[string]inverterEnergy{}
	prepared.batteryParent = map[string]string{}
	prepared.batteryOwners = map[string]batteryOwnerCut{}
	for index := range drafts {
		item := &drafts[index]
		depth := depthEnergy
		switch item.kind {
		case "resource.inverter":
			depth = 1
		case "resource.evse":
		default:
			continue
		}
		request := lensRequest(lensEnergy, depth, graph.EntryPoint{Kind: graph.EntryResource, Resource: semreg.ResourceID(item.id)})
		energy, err := readLens(ctx, input, ref, request)
		if err != nil {
			return nil, err
		}
		if !sameCut(ref, energy.Cut) {
			prepared.omissions = omissionsOf(append(cuts, energy.Cut)...)
			return nil, errCutMismatch
		}
		if item.kind == "resource.inverter" {
			prepared.retainInverterEnergy(item.id, energy, omissionsOf(append(cuts, energy.Cut)...))
			continue
		}
		energyByEVSE[item.id] = energy
		selected := energyFacts(energy, item.id, kinds, omitted)
		rewritePhaseDimensions(selected, phaseLetters(energy.Resources))
		item.facts = appendFacts(item.facts, selected)
		item.sumOmissions = omissionsOf(ref, energy.Cut)
		sum, err := input.SumMembers(ctx, ref, request, activePowerDefinition(item.facts), semreg.ResourceID(item.id))
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			item.sumErr = true
			continue
		}
		item.sum = &sum
	}
	return energyByEVSE, nil
}

func (p *preparedCut) retainInverterEnergy(inverter string, page graph.LensResult, omissions []AssetGap) {
	omitted := omissionSet(omissions)
	resources := currentResources(page.Resources, omitted)
	kinds := resourceKinds(resources)
	if kinds[inverter] != "resource.inverter" {
		p.inverters[inverter] = inverterEnergy{incomplete: len(omissions) != 0}
		return
	}
	hasArray, hasBattery := false, false
	unresolvedCoupling := false
	var interfaces []string
	for _, relation := range page.Relations {
		if relation.CoreType != graph.CoreSupplies || string(relation.From) != inverter {
			continue
		}
		target := string(relation.To)
		coupling := relation.Definition == storageCoupling && relation.Orientation == graph.OrientationAsCore
		_, excluded := omitted[string(relation.AssetID)]
		if _, _, qualified := relationEnds(relation); !qualified || excluded {
			if coupling && relation.State == semreg.LinkQualified &&
				(excluded || relation.Coherence == graph.CoherenceOutsideCut || relation.Coherence == graph.CoherenceExcluded) {
				unresolvedCoupling = true
			}
			continue
		}
		switch {
		case relation.Definition == inverterArray && relation.Orientation == graph.OrientationInverse && kinds[target] == "resource.pv_array":
			hasArray = true
		case coupling:
			switch kinds[target] {
			case "":
				unresolvedCoupling = true
			case "resource.battery":
				hasBattery = true
				prior, seen := p.batteryParent[target]
				if !seen {
					p.batteryParent[target] = inverter
				} else if prior != inverter {
					p.batteryParent[target] = ""
				}
			case "resource.storage_interface":
				if !slices.Contains(interfaces, target) {
					interfaces = append(interfaces, target)
				}
			}
		}
	}
	truncated := slices.ContainsFunc(page.Frontier, func(entry graph.FrontierEntry) bool {
		return string(entry.ResourceID) == inverter && entry.NotFollowed > 0
	})
	incomplete := truncated || len(omissions) != 0
	p.inverters[inverter] = inverterEnergy{hybrid: hasArray && hasBattery, incomplete: incomplete}
	// The inverter's asset publishes its outgoing couplings. An omitted asset
	// affects owner selection only if the lens leaves a coupling unresolved.
	if len(interfaces) != 1 || truncated || unresolvedCoupling {
		return
	}
	target := interfaces[0]
	for _, resource := range resources {
		if string(resource.Resource.ResourceID) != target {
			continue
		}
		p.assets[target] = string(resource.AssetID)
		p.batteryOwners[inverter] = batteryOwnerCut{resource: target, facts: batteryFacts(page.Facts, target, omitted)}
		break
	}
}

func batteryFacts(facts []graph.LensFact, target string, omitted map[string]struct{}) []batteryFact {
	pack := semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}
	var selected []batteryFact
	for _, fact := range factsFor(facts, target, omitted) {
		if fact.Definition.Pack != pack || fact.Definition.Version != pack.Version ||
			fact.Key.PackID != pack.ID || fact.Key.PackVersion != pack.Version || fact.Key.FactID != fact.Definition.ID ||
			!resourceDimension(fact.Key, "storage.dimension.interface", target) {
			continue
		}
		value, quality, _ := promotedValue(fact)
		selected = append(selected, batteryFact{Element: string(fact.Definition.ID), Value: value, Assertion: quality.Assertion})
	}
	return selected
}

func (p *preparedCut) energyParent(item draft, parent string, cited bool, grouping string) (string, bool, string) {
	if item.kind == "resource.battery" && grouping == "missing" {
		if inverter := p.batteryParent[item.id]; p.inverters[inverter].hybrid {
			return inverter, true, ""
		}
	}
	return parent, cited, grouping
}

func (p *preparedCut) projectHybrid(item draft, enabled bool, result *eebusruntime.LensResult) {
	energy, inverter := p.inverters[item.id]
	if !inverter {
		return
	}
	id := "~pves-hybrid:" + item.id
	if !energy.hybrid {
		result.RetainParent = p.partial || energy.incomplete
		if result.RetainParent {
			p.seen[id] = struct{}{}
		}
		return
	}
	p.results = append(p.results, eebusruntime.LensResult{Family: "pv storage hybrid", ResourceID: id, RuntimeEnabled: enabled, LensAdmitted: true})
	p.assets[id] = item.asset
	p.seen[id] = struct{}{}
	result.ParentResourceID = id
	result.ContainsCited = true
}

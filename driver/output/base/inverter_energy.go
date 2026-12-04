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
	arrayString = semreg.PackElement(semreg.DefinitionRef{
		Pack: inverterArray.Owner.Pack, ID: "pv.relation.array_string", Version: "1.0.0",
	})
	storagePack = semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}
	batteryPack = semreg.PackElement(semreg.DefinitionRef{
		Pack: storagePack, ID: "storage.relation.battery_pack", Version: "1.1.0",
	})
	storageCoupling = semreg.CoreElement("relation.storage_coupling", "1.0.0")
)

type outputEnergyFact struct {
	pack      semreg.PackRef
	element   semreg.DefinitionID
	dimension semreg.DefinitionID
}

var outputEnergyFacts = map[string]outputEnergyFact{
	"resource.inverter":        {inverterArray.Owner.Pack, "pv.ac.frequency", "pv.dimension.inverter"},
	"resource.battery":         {storagePack, "storage.state.soc", "storage.dimension.pack"},
	"resource.grid_connection": {semreg.PackRef{ID: "helianthus.pack.infrastructure", Version: "1.0.0"}, "infrastructure.ac.frequency", "infrastructure.dimension.grid_connection"},
	"resource.meter":           {semreg.PackRef{ID: "helianthus.pack.infrastructure", Version: "1.0.0"}, "infrastructure.energy.import", "infrastructure.dimension.meter"},
	"resource.vehicle":         {semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}, "evse.vehicle.state_of_charge", "evse.dimension.vehicle"},
}

type inverterEnergy struct {
	hybrid     bool
	incomplete bool
}

func readOutputEnergy(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, cuts []graph.CutRef, drafts []draft,
	kinds, parentKinds map[string]string, relations []graph.LensRelation, omitted map[string]struct{},
	inverterPages map[string]graph.LensResult, prepared *preparedCut,
) (map[string]graph.LensResult, error) {
	energyByEVSE := map[string]graph.LensResult{}
	for index := range drafts {
		item := &drafts[index]
		row, measurement := outputEnergyFacts[item.kind]
		subject, depth := item.id, 0
		switch item.kind {
		case "resource.evse":
			depth = depthEnergy
		case "resource.battery":
			subject = batteryPackSubject(item.id, relations, parentKinds)
			if subject == "" {
				continue
			}
		default:
			if !measurement {
				continue
			}
		}
		request := lensRequest(lensEnergy, depth, graph.EntryPoint{Kind: graph.EntryResource, Resource: semreg.ResourceID(subject)})
		energy, cached := inverterPages[subject]
		if !cached {
			var err error
			energy, err = readLens(ctx, input, ref, request)
			if err != nil {
				return nil, err
			}
		}
		if !sameCut(ref, energy.Cut) {
			prepared.omissions = omissionsOf(append(cuts, energy.Cut)...)
			return nil, errCutMismatch
		}
		energyOmissions := omissionsOf(append(cuts, energy.Cut)...)
		if measurement {
			subjectKind := item.kind
			if item.kind == "resource.battery" {
				subjectKind = "resource.battery_pack"
			}
			selected := row.selectFacts(energy, subject, subjectKind, omissionSet(energyOmissions))
			item.facts = appendFacts(selected, item.facts)
		}
		if item.kind != "resource.evse" {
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

func (p *preparedCut) readInverterEnergy(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, cuts []graph.CutRef,
	resources []graph.LensResource,
) (map[string]graph.LensResult, error) {
	p.inverters = map[string]inverterEnergy{}
	p.arrayInverters = map[string][]string{}
	p.batteryParent = map[string]string{}
	p.batteryOwners = map[string]batteryOwnerCut{}
	pages := map[string]graph.LensResult{}
	for _, resource := range resources {
		if resource.Resource.Kind != "resource.inverter" {
			continue
		}
		id := resource.Resource.ResourceID
		request := lensRequest(lensEnergy, 1, graph.EntryPoint{Kind: graph.EntryResource, Resource: id})
		page, err := readLens(ctx, input, ref, request)
		if err != nil {
			return nil, err
		}
		omissions := omissionsOf(append(cuts, page.Cut)...)
		if !sameCut(ref, page.Cut) {
			p.omissions = omissions
			return nil, errCutMismatch
		}
		pages[string(id)] = page
		p.retainInverterEnergy(string(id), page, omissions)
	}
	return pages, nil
}

func (p *preparedCut) readArrayComposition(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, cuts []graph.CutRef) ([]graph.LensResult, error) {
	p.stringArrayAssets = map[string][]string{}
	arrays := make([]string, 0, len(p.arrayInverters))
	for array := range p.arrayInverters {
		arrays = append(arrays, array)
	}
	slices.Sort(arrays)
	pages := make([]graph.LensResult, 0, len(arrays))
	for _, array := range arrays {
		request := lensRequest(lensComposition, 1, graph.EntryPoint{Kind: graph.EntryResource, Resource: semreg.ResourceID(array)})
		page, err := readLens(ctx, input, ref, request)
		if err != nil {
			return nil, err
		}
		omissions := omissionsOf(append(cuts, page.Cut)...)
		if !sameCut(ref, page.Cut) {
			p.omissions = omissions
			return nil, errCutMismatch
		}
		omitted := omissionSet(omissions)
		resources := currentResources(page.Resources, omitted)
		kinds := resourceKinds(resources)
		selected := graph.LensResult{Cut: page.Cut}
		if kinds[array] == "resource.pv_array" {
			subjects := make(map[string]struct{})
			for _, relation := range page.Relations {
				_, excluded := omitted[string(relation.AssetID)]
				parent, child, qualified := relationEnds(relation)
				if !excluded && qualified && pvArrayString(relation) && parent == array && kinds[child] == "resource.pv_string" {
					selected.Relations = append(selected.Relations, relation)
					subjects[child] = struct{}{}
				}
			}
			var arrayAsset string
			for _, resource := range resources {
				id := string(resource.Resource.ResourceID)
				if id == array {
					arrayAsset = string(resource.AssetID)
				}
				if _, stringSubject := subjects[id]; id == array || stringSubject {
					selected.Resources = append(selected.Resources, resource)
				}
			}
			for subject := range subjects {
				p.stringArrayAssets[subject] = append(p.stringArrayAssets[subject], arrayAsset)
			}
			selected.Facts = factsForSubjects(page.Facts, subjects, omitted)
		}
		pages = append(pages, selected)
	}
	return pages, nil
}

func pvArrayString(relation graph.LensRelation) bool {
	return relation.Definition == arrayString && relation.CoreType == graph.CoreContains &&
		relation.Orientation == graph.OrientationAsCore
}

func pvStringParents(id string, relations []graph.LensRelation, kinds map[string]string, arrayInverters map[string][]string) []string {
	parents := containsParents(id, relations, kinds, "resource.inverter")
	for _, relation := range relations {
		if !pvArrayString(relation) || string(relation.To) != id {
			continue
		}
		array, _, qualified := relationEnds(relation)
		if !qualified || kinds[array] != "resource.pv_array" {
			continue
		}
		for _, inverter := range arrayInverters[array] {
			if kinds[inverter] == "resource.inverter" && !slices.Contains(parents, inverter) {
				parents = append(parents, inverter)
			}
		}
	}
	return parents
}

func inverterParents(child string, relations []graph.LensRelation, kinds map[string]string) []string {
	var parents []string
	for _, relation := range relations {
		parent, hosted, ok := relationEnds(relation)
		if !ok || hosted != child || parent == child {
			continue
		}
		kind := kinds[parent]
		contains := relation.CoreType == graph.CoreContains && (kind == "resource.pv_system" || kind == "resource.storage_system")
		pvGroup := relation.CoreType == graph.CoreGroups && kind == "resource.pv_system" &&
			definitionID(relation.Definition) == "pv.relation.system_inverter"
		if (contains || pvGroup) && !slices.Contains(parents, parent) {
			parents = append(parents, parent)
		}
	}
	return parents
}

func (row outputEnergyFact) selectFacts(page graph.LensResult, subject, kind string, omitted map[string]struct{}) []graph.LensFact {
	if !slices.ContainsFunc(page.Resources, func(resource graph.LensResource) bool {
		_, excluded := omitted[string(resource.AssetID)]
		return !excluded && string(resource.Resource.ResourceID) == subject &&
			string(resource.Resource.Kind) == kind && resource.Resource.State == semreg.ResourceCurrent
	}) {
		return nil
	}
	definition := semreg.DefinitionRef{Pack: row.pack, ID: row.element, Version: row.pack.Version}
	var selected []graph.LensFact
	for _, fact := range page.Facts {
		if string(fact.Subject) != subject || fact.Definition != definition ||
			fact.Key.PackID != row.pack.ID || fact.Key.PackVersion != row.pack.Version ||
			fact.Key.FactID != row.element || !resourceDimension(fact.Key, row.dimension, subject) {
			continue
		}
		if _, skip := omitted[string(fact.AssetID)]; !skip {
			selected = append(selected, fact)
		}
	}
	return selected
}

func batteryPackSubject(battery string, relations []graph.LensRelation, kinds map[string]string) string {
	var packs []string
	for _, relation := range relations {
		if relation.Definition != batteryPack || relation.CoreType != graph.CoreContains ||
			relation.Orientation != graph.OrientationAsCore || string(relation.From) != battery ||
			kinds[string(relation.To)] != "resource.battery_pack" {
			continue
		}
		if _, pack, ok := relationEnds(relation); ok && !slices.Contains(packs, pack) {
			packs = append(packs, pack)
		}
	}
	if len(packs) != 1 {
		return ""
	}
	pack := packs[0]
	for _, relation := range relations {
		if relation.Definition == batteryPack && relation.CoreType == graph.CoreContains &&
			relation.Orientation == graph.OrientationAsCore && string(relation.To) == pack &&
			string(relation.From) != battery && kinds[string(relation.From)] == "resource.battery" {
			if _, _, ok := relationEnds(relation); ok {
				return ""
			}
		}
	}
	return pack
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
			if !slices.Contains(p.arrayInverters[target], inverter) {
				p.arrayInverters[target] = append(p.arrayInverters[target], inverter)
			}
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
	pack := storagePack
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

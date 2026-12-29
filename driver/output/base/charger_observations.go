package base

import (
	"context"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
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
	for letter, resource := range targets {
		id := string(resource.Resource.ResourceID)
		vehicle.phases[letter] = id
		if admitted {
			p.assets[id] = string(resource.AssetID)
		}
	}
}

// retainSettings opens the write routes of the cut. A resource that only the
// per-resource charger reads reach gets none.
func (o *Output) retainSettings(cut semdriver.SemanticCut, session *outputSession, prepared *preparedCut) {
	settings := *prepared
	if len(prepared.observationOnly) != 0 {
		settings.assets = maps.Clone(prepared.assets)
		for id := range prepared.observationOnly {
			delete(settings.assets, id)
		}
	}
	o.withState(func(state *feedState) { state.heldSettings.Store(&prepared.heldSettings) })
	session.retain(cut, settings)
	if current := session.current.Load(); current != nil {
		prepared.settings = current.byResource
	}
}

func (p *preparedCut) recordChargerSettings(result eebusruntime.LensResult, applied *appliedResource) {
	if result.Family != "charger" && result.Family != "ev" {
		return
	}
	if _, held := p.heldSettings[result.ResourceID]; held {
		return
	}
	ids := []string{result.ResourceID}
	for _, phase := range p.vehicles[result.ResourceID].phases {
		ids = append(ids, phase)
	}
	applied.settings = map[string]operations.Capture{}
	for _, id := range ids {
		if capture, ok := p.settings[id]; ok {
			applied.settings[id] = capture
		}
	}
}

// holdChargerSettings keeps the controls of a point and its vehicle announced
// while the source of their station is omitted. The cut does not state the
// station link, so chargerOutputSession refuses every write to them.
func (p *preparedCut) holdChargerSettings(result eebusruntime.LensResult, applied appliedResource, retainedChargers map[string]struct{}) {
	id, charger := result.ResourceID, result.ResourceID
	if result.Family == "ev" && result.ContainsCited && result.ParentResourceID == applied.parent {
		charger = applied.parent
	}
	_, observationOnly := p.observationOnly[id]
	_, retained := retainedChargers[charger]
	if !observationOnly || !retained || applied.asset != p.assets[id] {
		return
	}
	if p.heldSettings == nil {
		p.heldSettings = map[string]operations.Capture{}
	}
	maps.Copy(p.heldSettings, applied.settings)
}

// chargerOutputSession answers for the held controls of the cut being served
// and leaves every other resource to the retained session.
type chargerOutputSession struct {
	retainedOutputSession
	settings *atomic.Pointer[map[string]operations.Capture]
}

func (o *Output) chargerSession(session retainedOutputSession) chargerOutputSession {
	served := chargerOutputSession{retainedOutputSession: session}
	o.withState(func(state *feedState) { served.settings = &state.heldSettings })
	return served
}

func (s chargerOutputSession) held(resource string) (operations.Capture, bool) {
	settings := s.settings.Load()
	if settings == nil {
		return operations.Capture{}, false
	}
	capture, ok := (*settings)[resource]
	return capture, ok
}

func heldSettingOutcome() operations.Outcome {
	return operations.Outcome{
		Result: operations.RouteResultUnknown, Report: operations.ReportUnknown, Reply: operations.ReplyNACK,
		Delivery: operation.DeliveryNotSent, Held: true, Reason: settingTargetReason,
	}
}

func (s chargerOutputSession) PowerLimitFor(resource string, use operations.UseCase) (operations.Capture, func(operations.LimitWrite, time.Time) (operations.Outcome, error)) {
	capture, held := s.held(resource)
	if !held {
		return s.retainedOutputSession.PowerLimitFor(resource, use)
	}
	return capture, func(operations.LimitWrite, time.Time) (operations.Outcome, error) {
		return heldSettingOutcome(), nil
	}
}

func (s chargerOutputSession) PowerLimitOwnerFor(resource string, use operations.UseCase) (context.Context, string, func(context.Context, operations.LimitWrite) (operations.Outcome, error)) {
	capture, held := s.held(resource)
	if !held {
		return s.retainedOutputSession.PowerLimitOwnerFor(resource, use)
	}
	owner, ok := capture.PowerLimitOwnerKey(resource, use)
	if !ok {
		return nil, "", nil
	}
	return s.ctx, owner, func(context.Context, operations.LimitWrite) (operations.Outcome, error) {
		return heldSettingOutcome(), nil
	}
}

func (s chargerOutputSession) VehicleFor(lens *eebusruntime.LensResult) ([]vehicleFact, map[string]string, string, bool, settingFeed) {
	facts, phases, connector, partial, feed := s.retainedOutputSession.VehicleFor(lens)
	if feed == nil {
		return facts, phases, connector, partial, nil
	}
	return facts, phases, connector, partial, func(resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
		capture, held := s.held(resource)
		if !held {
			return feed(resource)
		}
		return s.port, capture, func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
			return heldSettingOutcome(), nil
		}
	}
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

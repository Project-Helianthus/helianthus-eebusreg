package inbound

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	linkStateLinked         = "linked"
	linkStateWaiting        = "waiting"
	linkStateNotGranted     = "not_granted"
	linkStateNotLinked      = "not_linked"
	linkStateLevelNotLinked = "level_not_linked"

	linkProbeInterval = time.Minute
	linkRetryInterval = 5 * time.Second
	stationKind       = "resource.charging_station"
	phaseKind         = "resource.phase"
)

// ObservationCommit commits an observation batch of a granted resource. A
// non-nil binding is declared with an identity link that names the resource.
type ObservationCommit func(context.Context, driver.ObservationPublication, driver.NodeRef, semreg.ResourceID,
	semreg.PublicationBatch, *semreg.NativeBinding) error

// Link names the entity of a paired device that is the same thing as a resource
// of another driver. Phase names one phase of the entity and is empty otherwise.
type Link struct {
	SKI      string
	Entity   []uint64
	Phase    string
	Resource semreg.ResourceID
}

// LinkStatus says whether a link or a grant is in effect, and why not.
type LinkStatus struct {
	Resource string `json:"resource,omitempty"`
	SKI      string `json:"ski,omitempty"`
	Entity   string `json:"entity,omitempty"`
	Level    string `json:"level,omitempty"`
	Phase    string `json:"phase,omitempty"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
}

type entityLink struct {
	ski, entity, phase string
	resource           semreg.ResourceID
}

type linkedUnit struct{ ski, entity string }

type linkPlan struct {
	commit    ObservationCommit
	links     []entityLink
	excluded  map[semreg.ResourceID]bool
	granted   map[semreg.ResourceID]bool
	kinds     map[semreg.ResourceID]string
	started   time.Time
	captured  time.Time
	published map[semreg.ResourceID]*linkedPublication
	status    []LinkStatus
}

type linkOwner struct {
	asset  semreg.AssetID
	source semreg.SourceID
	epoch  semreg.SourceEpochID
}

type linkedPublication struct {
	owner     linkOwner
	bound     bool
	described bool
	started   semreg.TimePoint
	revisions map[semreg.CandidateID]uint64
	// live holds the signature of each published candidate. It is empty when a
	// commit failed and the host may or may not hold the candidate.
	live    map[semreg.CandidateID]string
	refused map[semreg.CandidateID]bool
}

// SetLinks sets the links before the first publication. The excluded resources
// have grants that another publisher of the instance uses.
func (p *Publisher) SetLinks(links []Link, excluded []semreg.ResourceID, commit ObservationCommit) {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	plan := &linkPlan{
		commit: commit, started: time.Now(), excluded: map[semreg.ResourceID]bool{}, granted: map[semreg.ResourceID]bool{},
		kinds: map[semreg.ResourceID]string{}, published: map[semreg.ResourceID]*linkedPublication{},
	}
	for _, link := range links {
		plan.links = append(plan.links, entityLink{ski: link.SKI, entity: entityText(link.Entity), phase: link.Phase, resource: link.Resource})
	}
	for _, resource := range excluded {
		plan.excluded[resource] = true
	}
	p.linking = plan
}

// SyncLinks brings the observations of the linked resources up to date. Each
// publication does the same; a call without one follows the resource owners.
func (p *Publisher) SyncLinks(ctx context.Context, session driver.Session) {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	p.syncLinks(ctx, session)
}

// LinkStatus returns the state found by the latest synchronization.
func (p *Publisher) LinkStatus() []LinkStatus {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	if p.linking == nil {
		return nil
	}
	return slices.Clone(p.linking.status)
}

func (plan *linkPlan) grant(observer driver.ObservationSession, resource semreg.ResourceID) bool {
	if plan.granted[resource] {
		return true
	}
	_, err := observer.OpenObservation(resource)
	var refusal *semreg.Error
	if err != nil && !errors.As(err, &refusal) {
		return false
	}
	plan.granted[resource] = true
	return true
}

func (plan *linkPlan) linkedUnits(session driver.Session) map[linkedUnit]bool {
	if plan == nil {
		return nil
	}
	observer, ok := session.(driver.ObservationSession)
	if !ok {
		return nil
	}
	units := map[linkedUnit]bool{}
	for _, link := range plan.links {
		unit := linkedUnit{link.ski, link.entity}
		if _, seen := units[unit]; !seen {
			units[unit] = true
		}
		if !plan.grant(observer, link.resource) {
			units[unit] = false
		}
	}
	maps.DeleteFunc(units, func(_ linkedUnit, linked bool) bool { return !linked })
	return units
}

func (w *world) deviceSKI(node placedNode) string {
	if node.ski != "" {
		return node.ski
	}
	for _, other := range w.nodes {
		if other.device == node.device && other.ski != "" {
			return other.ski
		}
	}
	return ""
}

func (w *world) omittedSlots(units map[linkedUnit]bool) map[string]bool {
	omitted := map[string]bool{}
	if len(units) == 0 {
		return omitted
	}
	for slot, node := range w.nodes {
		if node.entity != "" && units[linkedUnit{w.deviceSKI(node), node.entity}] {
			omitted[slot] = true
		}
	}
	for grown := true; grown; {
		grown = false
		for slot, node := range w.nodes {
			if !omitted[slot] && omitted[node.parentSlot] {
				omitted[slot], grown = true, true
			}
		}
	}
	for slot, station := range w.nodes {
		if station.kind != stationKind {
			continue
		}
		children, kept := 0, 0
		for child, node := range w.nodes {
			if node.parentSlot != slot {
				continue
			}
			children++
			if !omitted[child] {
				kept++
			}
		}
		if children > 0 && kept == 0 {
			omitted[slot] = true
		}
	}
	return omitted
}

func (w *world) without(omitted map[string]bool) *world {
	next := w.clone()
	for slot := range omitted {
		delete(next.nodes, slot)
	}
	maps.DeleteFunc(next.facts, func(_ string, fact placedFact) bool { return omitted[fact.slot] })
	next.commands = slices.DeleteFunc(next.commands, func(command commandRoute) bool { return omitted[command.slot] })
	return next
}

func (w *world) belongs(node placedNode, unit linkedUnit) bool {
	if node.kind == stationKind {
		for _, child := range w.nodes {
			if child.parentSlot == node.slot && child.entity == unit.entity && w.deviceSKI(child) == unit.ski {
				return true
			}
		}
		return false
	}
	return node.entity == unit.entity && w.deviceSKI(node) == unit.ski
}

func (w *world) linkNodes(link entityLink, kind string) []string {
	var slots []string
	for slot, node := range w.nodes {
		if node.incomplete || node.retired || node.kind != kind || !w.belongs(node, linkedUnit{link.ski, link.entity}) {
			continue
		}
		phase := ""
		if node.kind == phaseKind {
			phase = node.name
		}
		if phase == link.phase {
			slots = append(slots, slot)
		}
	}
	return slots
}

func (w *world) linkFacts(slot string) []placedFact {
	best := map[string]placedFact{}
	for _, fact := range w.facts {
		if fact.slot != slot || !admittedSample(fact) ||
			fact.availability != semreg.AvailabilityAvailable || fact.freshness != semreg.FreshnessFresh {
			continue
		}
		prior, ok := best[fact.fact]
		if !ok || cmp.Or(cmp.Compare(fact.priority, prior.priority), cmp.Compare(fact.observed, prior.observed), cmp.Compare(prior.path, fact.path)) > 0 {
			best[fact.fact] = fact
		}
	}
	out := make([]placedFact, 0, len(best))
	for _, id := range sortedKeys(best) {
		out = append(out, best[id])
	}
	return out
}

func (p *Publisher) captureLinkResources(ctx context.Context, session driver.Session, observer driver.ObservationSession) {
	plan := p.linking
	known := true
	for _, link := range plan.links {
		if _, ok := plan.kinds[link.resource]; !ok && plan.granted[link.resource] {
			known = false
		}
	}
	age := time.Since(plan.captured)
	starting := time.Since(plan.started) < linkProbeInterval
	if !plan.captured.IsZero() && !starting && age < linkProbeInterval && (known || age < linkRetryInterval) {
		return
	}
	input := session.SemanticInput()
	if input == nil {
		return
	}
	cut, err := input.Capture(ctx, driver.Filter{})
	if err != nil {
		return
	}
	plan.captured = time.Now()
	clear(plan.kinds)
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if resource.State == semreg.ResourceCurrent {
				plan.kinds[resource.ResourceID] = string(resource.Kind)
			}
		}
	}
}

func (p *Publisher) unlinkedGrants(observer driver.ObservationSession) []LinkStatus {
	plan := p.linking
	named := map[semreg.ResourceID]bool{}
	for _, link := range plan.links {
		named[link.resource] = true
	}
	var out []LinkStatus
	for _, resource := range sortedKeys(plan.kinds) {
		if !named[resource] && !plan.excluded[resource] && plan.grant(observer, resource) {
			out = append(out, LinkStatus{Resource: string(resource), State: linkStateNotLinked,
				Reason: "an observation grant names the resource and no remote link does"})
		}
	}
	return out
}

func (p *Publisher) syncLinks(ctx context.Context, session driver.Session) {
	plan := p.linking
	if plan == nil || session == nil || session.Native() == nil {
		return
	}
	observer, ok := session.(driver.ObservationSession)
	var statuses []LinkStatus
	defer func() { plan.status = statuses }()
	if !ok {
		for _, link := range plan.links {
			statuses = append(statuses, link.report(linkStateNotGranted, "the host offers no observation grants"))
		}
		return
	}
	units := plan.linkedUnits(session)
	p.captureLinkResources(ctx, session, observer)
	omitted := p.world.omittedSlots(units)
	claimed := map[string]bool{}
	for _, link := range plan.links {
		statuses = append(statuses, p.syncLink(ctx, session, observer, link, units, omitted, claimed))
	}
	left := make([]string, 0, len(omitted))
	for slot := range omitted {
		left = append(left, slot)
	}
	slices.SortFunc(left, p.world.compareSlots)
	for _, slot := range left {
		node := p.world.nodes[slot]
		if claimed[slot] || node.incomplete || node.retired {
			continue
		}
		status := LinkStatus{SKI: p.world.deviceSKI(node), Entity: node.entity, Level: node.kind, State: linkStateLevelNotLinked,
			Reason: "the entity is linked and no remote link names this level, so it is not published"}
		if node.kind == phaseKind {
			status.Phase = node.name
		}
		statuses = append(statuses, status)
	}
	statuses = append(statuses, p.unlinkedGrants(observer)...)
}

func (link entityLink) report(state, reason string) LinkStatus {
	return LinkStatus{Resource: string(link.resource), SKI: link.ski, Entity: link.entity, Phase: link.phase, State: state, Reason: reason}
}

func (p *Publisher) syncLink(ctx context.Context, session driver.Session, observer driver.ObservationSession, link entityLink,
	units map[linkedUnit]bool, omitted, claimed map[string]bool,
) LinkStatus {
	plan := p.linking
	if !plan.grant(observer, link.resource) {
		return link.report(linkStateNotGranted, "no observation grant names the resource, so the entity keeps its own resources")
	}
	if !units[linkedUnit{link.ski, link.entity}] {
		return link.report(linkStateNotLinked, "another link of the entity has no observation grant, so the entity keeps its own resources")
	}
	kind, known := plan.kinds[link.resource]
	var slots []string
	if known {
		slots = p.world.linkNodes(link, kind)
	}
	var facts []placedFact
	if len(slots) == 1 && omitted[slots[0]] {
		claimed[slots[0]] = true
		facts = p.world.linkFacts(slots[0])
	}
	publication, err := observer.OpenObservation(link.resource)
	if err != nil {
		return link.report(linkStateWaiting, "the resource is not available from its owner")
	}
	refused, err := p.publishLink(ctx, session, publication, link, facts)
	switch {
	case err != nil:
		return link.report(linkStateWaiting, "the host did not accept the observation")
	case !known:
		return link.report(linkStateWaiting, "the resource is not available from its owner")
	case len(slots) == 0:
		return link.report(linkStateWaiting, "the entity reports no level of the resource's kind")
	case len(slots) > 1:
		return link.report(linkStateWaiting, "several levels of the entity have the resource's kind")
	case !omitted[slots[0]]:
		return link.report(linkStateWaiting, "the level is shared with an entity that is not linked")
	case refused:
		return link.report(linkStateLinked, "the grant does not name every observed fact")
	}
	return link.report(linkStateLinked, "")
}

func (p *Publisher) linkCandidates(batch semreg.PublicationBatch, link entityLink, binding semreg.NativeBindingID,
	policy semreg.FreshnessPolicy, facts []placedFact,
) ([]semreg.FactCandidate, error) {
	var out []semreg.FactCandidate
	for _, fact := range facts {
		sample, err := sampleOf(p.scope, p.world.timed(fact), driver.Source{}, link.resource)
		if err != nil {
			return nil, err
		}
		candidates := []semreg.FactCandidate{sample.Candidate}
		if choices, ok := roomChoiceSample(fact, sample); ok {
			choices.Candidate.Key = factKey(string(choices.Candidate.Key.FactID), link.resource)
			candidates = append(candidates, choices.Candidate)
		}
		for _, candidate := range candidates {
			bound, epoch, generation, sourceID := binding, batch.SourceEpochID, batch.DriverGeneration, batch.SourceID
			candidate.CandidateID = semreg.CandidateID(opaqueID("candidate.", string(binding), string(candidate.Key.FactID)))
			candidate.BindingID, candidate.SourceEpochID, candidate.DriverGeneration = &bound, &epoch, &generation
			candidate.Origin = semreg.OriginRef{
				OriginID: semreg.OriginID(opaqueID("origin.", string(candidate.CandidateID))), Kind: semreg.OriginNativeObservation,
				SourceID: &sourceID, SourceEpochID: &epoch, BindingID: &bound, Evidence: candidate.Evidence,
			}
			candidate.FreshnessPolicy = policy
			candidate.Revision = ""
			out = append(out, candidate)
		}
	}
	return out, nil
}

func (p *Publisher) publishLink(ctx context.Context, session driver.Session, publication driver.ObservationPublication,
	link entityLink, facts []placedFact,
) (bool, error) {
	plan := p.linking
	batch, err := publication.Prepare(nil)
	if err != nil {
		return false, err
	}
	owner := linkOwner{batch.AssetID, batch.SourceID, batch.SourceEpochID}
	state := plan.published[link.resource]
	if state == nil || state.owner != owner {
		state = &linkedPublication{
			owner: owner, revisions: map[semreg.CandidateID]uint64{},
			live: map[semreg.CandidateID]string{}, refused: map[semreg.CandidateID]bool{},
		}
		plan.published[link.resource] = state
	}
	// A restarted owner opens a new observation source, and a binding stays with
	// the source that declared it.
	binding := semreg.NativeBindingID(opaqueID("binding.", p.scope.Installation, p.scope.Instance, "link",
		link.ski, link.entity, link.phase, string(link.resource), string(owner.source)))
	proof, err := proofFor(link.ski+"\n"+link.entity+"\n"+link.phase+"\n"+string(link.resource), "operator.remote_link")
	if err != nil {
		return false, err
	}
	candidates, err := p.linkCandidates(batch, link, binding, publication.FreshnessPolicy(), facts)
	if err != nil {
		return false, err
	}
	var upserts []semreg.FactCandidate
	signatures := map[semreg.CandidateID]string{}
	desired := map[semreg.CandidateID]bool{}
	refused := false
	for _, candidate := range candidates {
		desired[candidate.CandidateID] = true
		if state.refused[candidate.CandidateID] {
			refused = true
			continue
		}
		signature, err := json.Marshal(candidate)
		if err != nil {
			return refused, err
		}
		if state.live[candidate.CandidateID] == string(signature) {
			continue
		}
		signatures[candidate.CandidateID] = string(signature)
		candidate.Revision = semreg.Uint64(strconv.FormatUint(state.revisions[candidate.CandidateID]+1, 10))
		upserts = append(upserts, candidate)
	}
	var withdrawals []semreg.CandidateID
	for _, id := range sortedKeys(state.live) {
		if !desired[id] {
			withdrawals = append(withdrawals, id)
		}
	}
	commit := func(upserts []semreg.FactCandidate, withdrawals []semreg.CandidateID) error {
		batch, err := publication.Prepare(nil)
		if err != nil {
			return err
		}
		var declare *semreg.NativeBinding
		if len(upserts) > 0 {
			batch.FactUpserts = slices.Clone(upserts)
			if !state.bound {
				declare = &semreg.NativeBinding{BindingID: binding, NativeResource: proof}
			}
			if !state.described {
				source, err := sourceDescriptor()
				if err != nil {
					return err
				}
				if state.started == (semreg.TimePoint{}) {
					state.started = batch.ObservedAt
				}
				source.StartedAt = state.started
				batch.SourceUpserts = []semreg.SourceDescriptor{source}
			}
		}
		batch.FactWithdrawals = slices.Clone(withdrawals)
		if err := plan.commit(ctx, publication, session.Native().Root(), link.resource, batch, declare); err != nil {
			return err
		}
		if len(upserts) > 0 {
			state.bound, state.described = true, true
		}
		return nil
	}
	if err := withdrawLinked(state, withdrawals, commit); err != nil {
		return refused, err
	}
	if len(upserts) == 0 {
		return refused, nil
	}
	accept := func(candidate semreg.FactCandidate) {
		state.revisions[candidate.CandidateID] = revisionOf(candidate)
		state.live[candidate.CandidateID] = signatures[candidate.CandidateID]
	}
	pending := func(candidates []semreg.FactCandidate) {
		for _, candidate := range candidates {
			state.live[candidate.CandidateID] = ""
		}
	}
	err = commit(upserts, nil)
	if err == nil {
		for _, candidate := range upserts {
			accept(candidate)
		}
		return refused, nil
	}
	if !outsideGrant(err) && !revisionConflict(err) {
		pending(upserts)
		return refused, err
	}
	for index, candidate := range upserts {
		err := commit([]semreg.FactCandidate{candidate}, nil)
		// A failed commit can have been applied, which leaves the host one
		// revision ahead.
		if signature, held := state.live[candidate.CandidateID]; held && signature == "" && revisionConflict(err) {
			candidate.Revision = semreg.Uint64(strconv.FormatUint(revisionOf(candidate)+1, 10))
			err = commit([]semreg.FactCandidate{candidate}, nil)
		}
		switch {
		case err == nil:
			accept(candidate)
		case outsideGrant(err):
			state.refused[candidate.CandidateID] = true
			refused = true
		default:
			pending(upserts[index:])
			return refused, err
		}
	}
	return refused, nil
}

// withdrawLinked withdraws the candidates. A candidate stays in the state until
// the host has withdrawn it or says that it does not hold it.
func withdrawLinked(state *linkedPublication, ids []semreg.CandidateID,
	commit func([]semreg.FactCandidate, []semreg.CandidateID) error,
) error {
	if len(ids) == 0 {
		return nil
	}
	err := commit(nil, ids)
	if err == nil {
		for _, id := range ids {
			delete(state.live, id)
		}
		return nil
	}
	if !outsideGrant(err) {
		return err
	}
	for _, id := range ids {
		if err := commit(nil, []semreg.CandidateID{id}); err != nil && !outsideGrant(err) {
			return err
		}
		delete(state.live, id)
	}
	return nil
}

// outsideGrant reports the host's refusal of a record that the grant does not
// cover. It has no error type. Every other failure can pass on a later attempt.
func outsideGrant(err error) bool {
	return err != nil && strings.Contains(err.Error(), "outside the grant")
}

func revisionConflict(err error) bool {
	var refusal *semreg.Error
	return errors.As(err, &refusal) && refusal.ID == semreg.RevisionConflict
}

// revisionOf reads a revision that this publisher formatted.
func revisionOf(candidate semreg.FactCandidate) uint64 {
	revision, _ := strconv.ParseUint(string(candidate.Revision), 10, 64)
	return revision
}

func sortedKeys[K cmp.Ordered, V any](values map[K]V) []K {
	keys := make([]K, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

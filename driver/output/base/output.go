package base

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// Output is the SemReg feed of one output instance.
type Output struct {
	binding   *eebusruntime.OutputBinding
	enabled   bool
	fallbacks []eebusruntime.OutputPowerLimitFallback
}

// feedState is the mutable part of one feed. It stays off Output because an
// exported value cannot carry a sync type.
type feedState struct {
	reason  Reason
	applied map[string]appliedResource
	// The binding reads heldSettings under its own lock, so it is not read
	// through withState, which calls the binding.
	heldSettings atomic.Pointer[map[string]operations.Capture]
}

type appliedResource struct {
	asset       string
	arrayAssets []string
	family      string
	parent      string
	captured    bool
	pack        bool
	readings    map[readingScope]servedReading
	settings    map[string]operations.Capture // last admitted captures of a charger, or of a vehicle and its phases
}

// servedReading names the resource whose fact supplied a reading, and the
// facts that the output selected for it. The state of charge of a battery is
// a fact of its pack.
type servedReading struct {
	resource string
	supplies []suppliedFact
}

// suppliedFact is one selected fact and the asset that the
// lens took it from.
type suppliedFact struct {
	asset string
	fact  eebusruntime.LensFact
}

type readingScope struct {
	element   string
	phase     string
	connector string
}

var (
	stateMu sync.Mutex
	states  = map[*Output]*feedState{}
)

func (o *Output) withState(fn func(*feedState)) {
	if o == nil {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	state := states[o]
	if state == nil {
		state = &feedState{applied: map[string]appliedResource{}}
		states[o] = state
	}
	fn(state)
}

func (o *Output) dropState() {
	if o == nil {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	delete(states, o)
}

// Reason is the manager reason of the latest committed cut: each resource's
// announcement or loss, and the summary of published resources and losses.
type Reason struct {
	Resources []ResourceLine
	Published int
	Losses    int
	Omissions []AssetGap
	Note      string
}

// ResourceLine is one resource of the latest committed cut.
type ResourceLine struct {
	ResourceID     string
	Announced      bool
	Losses         []string
	SumWithheld    bool
	SumCoefficient string
	SumExponent    int32
	SumUnit        string
	SumReason      string
	NotIncluded    []AssetGap
	Withdrawn      bool
	Grouping       string
}

// AssetGap is one asset a cut did not include, with the reason.
type AssetGap struct {
	Asset  string
	Reason string
}

// New returns the feed for binding. enabled is this instance's configured
// enablement. fallbacks are copied.
func New(binding *eebusruntime.OutputBinding, enabled bool, fallbacks []eebusruntime.OutputPowerLimitFallback) *Output {
	return &Output{
		binding:   binding,
		enabled:   enabled,
		fallbacks: append([]eebusruntime.OutputPowerLimitFallback(nil), fallbacks...),
	}
}

// Reason returns a copy of the manager reason.
func (o *Output) Reason() Reason {
	if o == nil {
		return Reason{}
	}
	var reason Reason
	o.withState(func(state *feedState) {
		reason = copyReason(state.reason)
	})
	return reason
}

// StartOutput reads SemReg until ctx is cancelled. Each committed cut is
// applied on its own. A lens read failure records a loss and applies nothing
// from that cut. A capture failure returns.
func (o *Output) StartOutput(ctx context.Context, input semdriver.SemanticInput, operations semdriver.ScopedOperations) error {
	if o == nil {
		return errors.New("output is unavailable")
	}
	defer o.dropState()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	session := newOutputSession(operations)
	session.ctx = ctx
	if o.binding != nil {
		feed := retainedSettingSession{session}
		if operations == nil {
			o.binding.RetainSession(feed, o.fallbacks)
		} else {
			o.binding.RetainSession(o.chargerSession(retainedOutputSession{feed, ctx}), o.fallbacks)
		}
		defer session.current.Store(nil)
	}
	if input == nil {
		<-ctx.Done()
		return ctx.Err()
	}
	cut, err := input.Capture(ctx, semdriver.Filter{})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if err := o.applyCut(ctx, input, cut, session, false); err != nil {
		return err
	}
	var cursor semdriver.Cursor
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		changes, err := input.Resume(ctx, cursor, semdriver.Filter{})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		cursor = changes.Cursor
		if changes.Resync {
			cut, err = input.Capture(ctx, semdriver.Filter{})
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			if err := o.applyCut(ctx, input, cut, session, false); err != nil {
				return err
			}
			cursor = semdriver.Cursor{}
			continue
		}
		for _, commit := range changes.Commits {
			if err := o.applyCut(ctx, input, commit, session, true); err != nil {
				return err
			}
		}
	}
}

func (o *Output) applyCut(ctx context.Context, input semdriver.SemanticInput, cut semdriver.SemanticCut, session *outputSession, live bool) error {
	session.current.Store(nil)
	reads := &lensReads{SemanticInput: input, pages: map[lensPage]graph.LensResult{}, unavailable: map[resourceReading]struct{}{}}
	prepared, err := prepareCut(ctx, reads, cut.Ref, o.enabled, cut.Snapshots...)
	var suppliers map[string][]string
	if err == nil {
		suppliers, err = reads.suppliers(ctx, cut.Ref, o.enabled, cut.Snapshots)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		o.noteReadFailure(prepared.omissions)
		return nil
	}
	prepared.include(reads, cut.Ref)
	captured := captureFacts(cut, prepared.omissions, reads.unavailable)
	captured.suppliers = suppliers
	o.retireReadings(&prepared, captured)
	// Record the prepared lines before Apply. Apply is the long section that
	// makes entity addresses visible, and a reader of those addresses must
	// already see this cut's member sum. The second record settles losses
	// and withdrawals after Apply returns.
	o.record(prepared, nil, false)
	losses := [][]string(nil)
	if o.binding != nil {
		for _, overrun := range prepared.overruns {
			overrun.Live = live
		}
		o.retainSettings(cut, session, &prepared)
		losses = o.binding.ApplyCut(prepared.results)
	}
	if blockBeforeRecord != nil {
		blockBeforeRecord()
	}
	o.record(prepared, losses, true)
	return nil
}

// blockBeforeRecord lets a test read the manager reason after addresses
// exist and before the settling record. Production leaves it nil.
var blockBeforeRecord func()

func (o *Output) noteReadFailure(omissions []AssetGap) {
	o.withState(func(state *feedState) {
		state.reason = Reason{
			Published: len(state.applied),
			Losses:    1 + len(omissions),
			Omissions: append([]AssetGap(nil), omissions...),
			Note:      "lens read failed",
		}
	})
}

func (o *Output) record(prepared preparedCut, losses [][]string, settle bool) {
	o.withState(func(state *feedState) {
		lines := make([]ResourceLine, 0, len(prepared.results))
		for index, result := range prepared.results {
			if result.ResourceID == "" {
				continue
			}
			line := ResourceLine{
				ResourceID: result.ResourceID,
				Grouping:   prepared.grouping[result.ResourceID],
			}
			if index < len(losses) {
				line.Losses = append([]string(nil), losses[index]...)
			}
			if o.binding != nil && o.binding.EntityPresent(result.ResourceID) {
				line.Announced = true
				applied := state.applied[result.ResourceID]
				applied.asset = prepared.assets[result.ResourceID]
				if settle {
					applied.family = result.Family
					_, applied.captured = prepared.captured[result.ResourceID]
					_, applied.pack = prepared.packEnergy[result.ResourceID]
					prepared.recordChargerSettings(result, &applied)
				}
				if settle && !result.RetainParent {
					applied.parent = result.ParentResourceID
					applied.arrayAssets = nil
					if result.ContainsCited {
						applied.arrayAssets = prepared.stringArrayAssets[result.ResourceID]
					}
				}
				state.applied[result.ResourceID] = applied
			}
			if result.MemberSum != nil {
				line.SumWithheld = result.MemberSum.Withheld
				line.SumCoefficient = result.MemberSum.Coefficient
				line.SumExponent = result.MemberSum.Exponent
				line.SumUnit = result.MemberSum.Unit
				line.SumReason = result.MemberSum.Reason
				line.NotIncluded = gapsFrom(result.MemberSum.NotIncluded)
			}
			lines = append(lines, line)
		}
		if settle {
			lines = o.recordThermalReclassifications(state, prepared.results, lines)
			for id, applied := range state.applied {
				if readings, updated := prepared.readings[id]; updated {
					applied.readings = readings
					state.applied[id] = applied
				}
				if _, present := prepared.seen[id]; present {
					continue
				}
				_, ended := prepared.ended[id]
				if !ended && prepared.retains(applied) {
					continue
				}
				lines, _ = o.withdrawBranch(state, id, lines)
			}
		}
		lossCount := 0
		if prepared.note != "" {
			lossCount++
		}
		lossCount += len(prepared.omissions)
		for _, line := range lines {
			if len(line.Losses) > 0 || line.Withdrawn || line.Grouping != "" || line.SumReason != "" {
				lossCount++
			}
		}
		state.reason = Reason{
			Resources: lines,
			Published: len(state.applied),
			Losses:    lossCount,
			Omissions: append([]AssetGap(nil), prepared.omissions...),
			Note:      prepared.note,
		}
	})
}

// retains reports whether a resource that the cut does not hold stays served,
// because the cut could not reach every source of it.
func (prepared *preparedCut) retains(applied appliedResource) bool {
	return prepared.partial || omissionHas(prepared.omissions, applied.asset) || slices.ContainsFunc(applied.arrayAssets, func(asset string) bool {
		return omissionHas(prepared.omissions, asset)
	})
}

// withdrawBranch removes id after the entities below it. An entity address
// contains the address of its parent, so none of them can outlive id, even if
// the cut omits their own assets.
func (o *Output) withdrawBranch(state *feedState, id string, lines []ResourceLine) ([]ResourceLine, bool) {
	if o.binding != nil {
		if address := o.binding.EntityAddress(id); address != "" {
			for child := range state.applied {
				if !o.binding.EntityPresent(child) || o.binding.ParentAddress(child) != address {
					continue
				}
				var removed bool
				if lines, removed = o.withdrawBranch(state, child, lines); !removed {
					return lines, false
				}
			}
		}
		if err := o.binding.Withdraw(id); err != nil {
			return append(lines, ResourceLine{ResourceID: id, Losses: []string{"existing_node"}}), false
		}
	}
	for index := range lines {
		if lines[index].ResourceID == id {
			lines[index].Announced = false
		}
	}
	delete(state.applied, id)
	return append(lines, ResourceLine{ResourceID: id, Withdrawn: true, Losses: []string{"withdrawn"}}), true
}

func gapsFrom(items []eebusruntime.LensNotIncluded) []AssetGap {
	if len(items) == 0 {
		return nil
	}
	gaps := make([]AssetGap, len(items))
	for index, item := range items {
		gaps[index] = AssetGap{Asset: item.Asset, Reason: item.Reason}
	}
	return gaps
}

func omissionHas(omissions []AssetGap, asset string) bool {
	if asset == "" {
		return false
	}
	for _, omission := range omissions {
		if omission.Asset == asset {
			return true
		}
	}
	return false
}

func copyReason(reason Reason) Reason {
	reason.Resources = append([]ResourceLine(nil), reason.Resources...)
	for index := range reason.Resources {
		reason.Resources[index].Losses = append([]string(nil), reason.Resources[index].Losses...)
		reason.Resources[index].NotIncluded = append([]AssetGap(nil), reason.Resources[index].NotIncluded...)
	}
	reason.Omissions = append([]AssetGap(nil), reason.Omissions...)
	return reason
}

// preparedCut is one captured cut turned into lens results. seen is the set
// of output resources the cut still holds. partial cuts do not withdraw the
// resources they omit.
type preparedCut struct {
	results           []eebusruntime.LensResult
	inverters         map[string]inverterEnergy
	arrayInverters    map[string][]string
	stringArrayAssets map[string][]string
	batteryParent     map[string]string
	batteryOwners     map[string]batteryOwnerCut
	vehicles          map[string]vehicleCut
	overruns          map[string]*eebusfacade.DHWOverrunObservation
	roomSetpoints     map[string][]roomSetpointObservations
	roomScalars       map[string][]graph.LensFact
	grouping          map[string]string
	assets            map[string]string
	observationOnly   map[string]struct{}
	settings          map[string]operations.Capture // captures that admit writes in this cut
	heldSettings      map[string]operations.Capture // captures of announced controls that refuse writes
	seen              map[string]struct{}
	omissions         []AssetGap
	partial           bool
	note              string
	readings          map[string]map[readingScope]servedReading
	packs             map[string]string
	packEnergy        map[string]bool // packs read in this cut, with true for an available energy lens
	captured          map[string]struct{}
	ended             map[string]struct{}
}

type resourceReading struct {
	resource string
	scope    readingScope
}

type heldFact struct {
	asset string
	fact  graph.LensFact
}

type capturedFacts struct {
	snapshots   map[string]*semreg.Snapshot
	held        map[resourceReading][]heldFact
	unavailable map[resourceReading]struct{}
	omissions   []AssetGap
	suppliers   map[string][]string // the asset of each fact of a result, in the order of its facts
	packs       map[string]string
	packEnergy  map[string]bool
}

// lensReads notes what every lens read of one cut left out or could not give.
type lensReads struct {
	semdriver.SemanticInput
	pages       map[lensPage]graph.LensResult
	cuts        []graph.CutRef
	topology    []graph.LensResult
	unavailable map[resourceReading]struct{}
}

// lensPage is one page that prepareCut asks for.
type lensPage struct {
	lens  semreg.DefinitionID
	entry graph.EntryPoint
	depth int
	token string
}

func (reads *lensReads) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	key := lensPage{request.Lens, request.Entry, request.Depth, request.PageToken}
	if page, read := reads.pages[key]; read {
		return page, nil
	}
	page, err := reads.SemanticInput.RetrieveLens(ctx, ref, request)
	if err != nil {
		return page, err
	}
	reads.pages[key] = page
	reads.cuts = append(reads.cuts, page.Cut)
	if request.Lens == lensHierarchy || request.Lens == lensComposition {
		reads.topology = append(reads.topology, page)
	}
	for _, fact := range page.Facts {
		element := elementID(fact)
		if (request.Lens == lensEnergy || element == batteryCharge) && !readsEnergyFact(element, fact.Definition, fact.Key) {
			continue
		}
		candidate := promotedCandidate(fact)
		if candidate == nil || element == "thermal.dhw.one_time_overrun" &&
			(candidate.Quality.Assertion != semreg.AssertionObserved || effectiveFreshness(fact, candidate) != semreg.FreshnessFresh) {
			reads.unavailable[resourceReading{string(fact.Subject), scopeOf(element, fact.Key)}] = struct{}{}
		}
	}
	return page, nil
}

// supplierReads gives the pages that were already read, with the asset of each
// fact in the place of its validity.
type supplierReads struct{ *lensReads }

func (reads supplierReads) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	page, err := reads.lensReads.RetrieveLens(ctx, ref, request)
	page.Facts = slices.Clone(page.Facts)
	for index := range page.Facts {
		fact := &page.Facts[index]
		fact.Candidates = slices.Clone(fact.Candidates)
		for at := range fact.Candidates {
			fact.Candidates[at].Quality.Validity = semreg.Validity(fact.AssetID)
		}
	}
	return page, err
}

// SumMembers is not asked again, because a sum names no supplier.
func (supplierReads) SumMembers(context.Context, graph.CutRef, graph.LensRequest, semreg.DefinitionRef, semreg.ResourceID) (graph.MemberSum, error) {
	return graph.MemberSum{Withheld: true}, nil
}

// suppliers names the asset of each fact that the cut selects. The lenses can
// give one reading from several assets, also with equal values, so the asset
// goes through the same selection as the fact. Only the names are used.
func (reads *lensReads) suppliers(ctx context.Context, ref graph.CutRef, enabled bool, snapshots []semreg.Snapshot) (map[string][]string, error) {
	named, err := prepareCut(ctx, supplierReads{reads}, ref, enabled, snapshots...)
	if err != nil {
		return nil, err
	}
	suppliers := make(map[string][]string, len(named.results))
	for _, result := range named.results {
		for _, fact := range result.Facts {
			suppliers[result.ResourceID] = append(suppliers[result.ResourceID], fact.Quality.Validity)
		}
	}
	return suppliers, nil
}

// batteryCharge is read from the pack of a battery and only in the energy lens.
var batteryCharge = string(outputEnergyFacts["resource.battery"].element)

// readsEnergyFact reports whether the energy reader of this element accepts
// the definition and the key. Other elements have no such reader.
func readsEnergyFact(element string, definition semreg.DefinitionRef, key semreg.FactKey) bool {
	for _, row := range outputEnergyFacts {
		if string(row.element) == element {
			return definition == (semreg.DefinitionRef{Pack: row.pack, ID: row.element, Version: row.pack.Version}) &&
				key.PackID == row.pack.ID && key.PackVersion == row.pack.Version && key.FactID == row.element
		}
	}
	return true
}

// batteryPacks names the pack that supplies each battery, selected as for the
// served state of charge.
func (reads *lensReads) batteryPacks(omissions []AssetGap) map[string]string {
	omitted := omissionSet(omissions)
	body := unionBodies(reads.topology...)
	kinds := resourceKinds(currentResources(body.resources, omitted))
	relations := currentRelations(body.relations, kinds, omitted)
	packs := map[string]string{}
	for id, kind := range kinds {
		if kind == "resource.battery" {
			packs[id] = batteryPackSubject(id, relations, kinds)
		}
	}
	return packs
}

// include adds the omissions of every lens read to the cut, and names each
// unavailable phase reading as its vehicle serves it: by the phase letter
// instead of the native phase resource.
func (prepared *preparedCut) include(reads *lensReads, ref graph.CutRef) {
	complete := !prepared.partial && len(prepared.omissions) == 0
	prepared.packs = reads.batteryPacks(prepared.omissions)
	prepared.omissions = omissionsOf(append([]graph.CutRef{ref}, reads.cuts...)...)
	late := complete && len(prepared.omissions) != 0
	if late {
		for pack := range prepared.packEnergy {
			prepared.seen[pack] = struct{}{}
		}
		prepared.retainUnread(reads)
	}
	for id, vehicle := range prepared.vehicles {
		if late {
			vehicle.preserveOmitted = true
			prepared.vehicles[id] = vehicle
		}
		for letter, phase := range vehicle.phases {
			for reading := range reads.unavailable {
				if reading.resource == phase && reading.scope.phase == phase {
					scope := reading.scope
					scope.phase = letter
					reads.unavailable[resourceReading{id, scope}] = struct{}{}
				}
			}
		}
	}
}

// retainUnread corrects a cut that was prepared as one without omissions, after
// a later lens read reported one. What the cut lacks can belong to the omitted
// asset, so it keeps its place as in a cut whose omission is known at the start.
func (prepared *preparedCut) retainUnread(reads *lensReads) {
	for _, resource := range currentResources(unionBodies(reads.topology...).resources, nil) {
		if resource.Resource.Kind == "resource.thermal_system" {
			prepared.seen[string(resource.Resource.ResourceID)] = struct{}{}
		}
	}
	results := prepared.results
	prepared.results = make([]eebusruntime.LensResult, 0, len(results))
	for _, result := range results {
		result.MissingElements = slices.DeleteFunc(result.MissingElements, func(element string) bool {
			_, unavailable := reads.unavailable[resourceReading{result.ResourceID, readingScope{element: element}}]
			return !unavailable
		})
		grouping := prepared.grouping[result.ResourceID]
		switch {
		case retainsObservationHierarchy(result, grouping):
			prepared.seen[result.ResourceID] = struct{}{}
			if !hasRetainedHierarchyObservation(result) {
				continue
			}
			result.RetainParent = true
		case result.Family == "battery" && grouping == "missing":
			result.RetainParent = true
		case result.Family == "inverter" && !prepared.inverters[result.ResourceID].hybrid:
			result.RetainParent = true
			prepared.seen[hybridPrefix+result.ResourceID] = struct{}{}
		}
		prepared.results = append(prepared.results, result)
	}
}

func scopeOf(element string, key semreg.FactKey) readingScope {
	return readingScope{element: element, phase: dimensionText(key, dimensionPhase), connector: dimensionText(key, dimensionConnector)}
}

func captureFacts(cut semdriver.SemanticCut, omissions []AssetGap, unavailable map[resourceReading]struct{}) *capturedFacts {
	captured := &capturedFacts{
		snapshots:   map[string]*semreg.Snapshot{},
		held:        map[resourceReading][]heldFact{},
		unavailable: unavailable,
		omissions:   omissions,
	}
	for index := range cut.Snapshots {
		snapshot := &cut.Snapshots[index]
		asset := string(snapshot.AssetID)
		if asset == "" {
			continue
		}
		if !omissionHas(omissions, asset) {
			captured.snapshots[asset] = snapshot
		}
		for _, envelope := range snapshot.Facts {
			element := string(envelope.Key.FactID)
			if !readsEnergyFact(element, semreg.DefinitionRef{
				Pack: semreg.PackRef{ID: envelope.Key.PackID, Version: envelope.Key.PackVersion}, ID: envelope.Key.FactID, Version: envelope.Key.PackVersion,
			}, envelope.Key) {
				continue
			}
			scope := scopeOf(element, envelope.Key)
			held := heldFact{asset: asset, fact: graph.LensFact{Candidates: envelope.Candidates, Conflicts: envelope.Conflicts}}
			for _, dimension := range envelope.Key.Dimensions {
				if dimension.Value.Kind == semreg.ValueText && dimension.Value.Text != nil {
					key := resourceReading{*dimension.Value.Text, scope}
					captured.held[key] = append(captured.held[key], held)
				}
			}
		}
	}
	return captured
}

// sourceOf names the fact that supplied a shown reading. The asset is known
// only if its snapshot holds the reading, so that its end can be seen there.
func (c *capturedFacts) sourceOf(resource string, scope readingScope, shown eebusruntime.LensFact, asset string) servedReading {
	source := servedReading{resource: resource}
	if pack := c.packs[resource]; pack != "" && scope.element == batteryCharge {
		source.resource = pack
	}
	if slices.ContainsFunc(c.held[resourceReading{source.resource, scope}], func(held heldFact) bool {
		return held.asset == asset && promotedCandidate(held.fact) != nil
	}) {
		source.supplies = []suppliedFact{{asset, shown}}
	}
	return source
}

// hybridPrefix starts the ID of the entity above a hybrid inverter. No snapshot
// holds this entity, so it is present for as long as its inverter is.
const hybridPrefix = "~pves-hybrid:"

func (c *capturedFacts) holdsResource(asset, resource string) bool {
	resource = strings.TrimPrefix(resource, hybridPrefix)
	snapshot := c.snapshots[asset]
	return snapshot != nil && slices.ContainsFunc(snapshot.Resources, func(item semreg.Resource) bool {
		return string(item.ResourceID) == resource && item.State == semreg.ResourceCurrent
	})
}

// retainedReading keeps a selected supplier that still reports the fact. Once
// all selected suppliers have ended it, the first captured supplier of the
// same value takes over the reading and its future retirement.
func (c *capturedFacts) retainedReading(source servedReading, scope readingScope) (servedReading, bool) {
	key := resourceReading{source.resource, scope}
	if _, unavailable := c.unavailable[key]; unavailable {
		return source, false
	}
	if len(source.supplies) == 0 || slices.ContainsFunc(source.supplies, func(supply suppliedFact) bool {
		return c.snapshots[supply.asset] == nil
	}) {
		return source, true
	}
	var replacement suppliedFact
	for _, held := range c.held[key] {
		candidate := promotedCandidate(held.fact)
		if c.snapshots[held.asset] == nil || candidate == nil {
			continue
		}
		if slices.ContainsFunc(source.supplies, func(supply suppliedFact) bool { return supply.asset == held.asset }) {
			return source, true
		}
		if replacement.asset != "" {
			continue
		}
		value, unit := lensValue(scope.element, *candidate.Value), quantityUnit(*candidate.Value)
		if index := slices.IndexFunc(source.supplies, func(supply suppliedFact) bool {
			return supply.fact.Unit == unit && reflect.DeepEqual(supply.fact.Value, value)
		}); index >= 0 {
			replacement = suppliedFact{held.asset, source.supplies[index].fact}
		}
	}
	if replacement.asset == "" {
		return source, false
	}
	source.supplies = []suppliedFact{replacement}
	return source, true
}

func (c *capturedFacts) omitsSource(source servedReading) bool {
	return slices.ContainsFunc(source.supplies, func(supply suppliedFact) bool { return omissionHas(c.omissions, supply.asset) })
}

// missingReading reports an unphased reading that the lens holds on another
// resource than the one serving it, such as the session of a vehicle.
func (c *capturedFacts) missingReading(missing []string, scope readingScope) bool {
	if scope != (readingScope{element: scope.element}) || !slices.Contains(missing, scope.element) {
		return false
	}
	for reading := range c.unavailable {
		if reading.scope == scope {
			return true
		}
	}
	return false
}

// clearsOnlyEndedReadings reports whether the output of a family keeps the
// readings that an update leaves out, so that one reading can end alone. A
// charger replaces all its readings, a vehicle needs its connector and a heat
// pump serves no reading.
func clearsOnlyEndedReadings(family string) bool {
	return family != "charger" && family != "ev" && family != "heat pump"
}

func (o *Output) retireReadings(prepared *preparedCut, captured *capturedFacts) {
	complete := !prepared.partial && len(prepared.omissions) == 0
	captured.packs = prepared.packs
	captured.packEnergy = prepared.packEnergy
	prepared.readings = map[string]map[readingScope]servedReading{}
	prepared.captured = map[string]struct{}{}
	prepared.ended = map[string]struct{}{}
	o.withState(func(state *feedState) {
		present := map[string]struct{}{}
		retainedChargers := map[string]struct{}{}
		for index := range prepared.results {
			result := &prepared.results[index]
			present[result.ResourceID] = struct{}{}
			if captured.holdsResource(prepared.assets[result.ResourceID], result.ResourceID) {
				prepared.captured[result.ResourceID] = struct{}{}
			}
			applied := state.applied[result.ResourceID]
			if result.Family == "charger" && !result.ContainsCited && prepared.grouping[result.ResourceID] == "" {
				// A point can still report readings when its station source is omitted.
				parent := state.applied[applied.parent]
				if parent.family == "charger" && omissionHas(prepared.omissions, parent.asset) &&
					o.binding != nil && o.binding.ParentAddress(result.ResourceID) != "" {
					result.RetainParent = true
					retainedChargers[result.ResourceID] = struct{}{}
				}
			}
			prepared.holdChargerSettings(*result, applied, retainedChargers)
			prepared.readings[result.ResourceID] = retireResult(result, applied.readings, captured, complete)
		}
		absent := make([]string, 0, len(state.applied))
		for id := range state.applied {
			if _, applied := present[id]; !applied {
				absent = append(absent, id)
			}
		}
		slices.Sort(absent)
		for _, id := range absent {
			applied := state.applied[id]
			if _, retained := prepared.seen[id]; !retained {
				if applied.captured && captured.snapshots[applied.asset] != nil && !captured.holdsResource(applied.asset, id) {
					prepared.ended[id] = struct{}{}
					continue
				}
				// A reading can have another source than its resource.
				if !prepared.retains(applied) || !clearsOnlyEndedReadings(applied.family) || o.binding != nil && !o.binding.EntityPresent(id) {
					continue
				}
			}
			if _, read := prepared.packEnergy[id]; applied.pack && !read {
				continue
			}
			result := eebusruntime.LensResult{
				Family: applied.family, ResourceID: id, ParentResourceID: applied.parent, ContainsCited: applied.parent != "",
				RetainParent: true, ReadingsOnly: true, LensAdmitted: true, RuntimeEnabled: o.enabled,
			}
			readings := retireResult(&result, applied.readings, captured, complete)
			prepared.readings[id] = readings
			if len(result.Facts) == 0 {
				continue
			}
			prepared.assets[id] = applied.asset
			if applied.captured {
				prepared.captured[id] = struct{}{}
			}
			prepared.results = append(prepared.results, result)
		}
	})
}

func retireResult(result *eebusruntime.LensResult, served map[readingScope]servedReading, captured *capturedFacts, complete bool) map[readingScope]servedReading {
	energyAvailable, pack := captured.packEnergy[result.ResourceID]
	var packID string
	if pack {
		packID = result.ResourceID
		complete = complete && energyAvailable
		result.RetainParent = result.RetainParent || !complete
	}
	readings := make(map[readingScope]servedReading, len(result.Facts))
	unavailable := map[readingScope]struct{}{}
	suppliers := captured.suppliers[result.ResourceID]
	for index, fact := range result.Facts {
		scope := readingScope{fact.Element, fact.Phase, fact.Connector}
		if fact.Value.Kind == "" {
			unavailable[scope] = struct{}{}
			continue
		}
		var supplier string
		if index < len(suppliers) {
			supplier = suppliers[index]
		}
		source := captured.sourceOf(result.ResourceID, scope, fact, supplier)
		// Facts that differ in another dimension share one scope.
		source.supplies = append(source.supplies, readings[scope].supplies...)
		readings[scope] = source
	}
	for scope, source := range served {
		if _, current := readings[scope]; current {
			continue
		}
		if result.Family == "charger" && isStationCounter(scope.element) {
			if retained := captured.restoreOmittedStationCounter(result, scope, source); len(retained.supplies) != 0 {
				readings[scope] = retained
			}
			continue
		}
		readings[scope] = source
		if pack && !energyAvailable && scope.element != packTemperature {
			continue
		}
		if captured.omitsSource(source) {
			// What another asset reports cannot end this value.
			keepReading(result, scope)
			continue
		}
		if _, cleared := unavailable[scope]; cleared {
			continue
		}
		if !complete && !captured.missingReading(result.MissingElements, scope) {
			if retained, keep := captured.retainedReading(source, scope); keep {
				readings[scope] = retained
				continue
			}
		}
		result.Facts = append(result.Facts, eebusruntime.LensFact{Element: scope.element, Phase: scope.phase, Connector: scope.connector, Pack: packID})
	}
	return readings
}

func keepReading(result *eebusruntime.LensResult, scope readingScope) {
	result.Facts = slices.DeleteFunc(result.Facts, func(fact eebusruntime.LensFact) bool {
		return fact.Value.Kind == "" && scope == readingScope{fact.Element, fact.Phase, fact.Connector}
	})
	if scope == (readingScope{element: scope.element}) {
		result.MissingElements = slices.DeleteFunc(result.MissingElements, func(element string) bool { return element == scope.element })
	}
}

type retainedSettingSession struct {
	*outputSession
}

type retainedOutputSession struct {
	retainedSettingSession
	ctx context.Context
}

func (s retainedSettingSession) SettingFor(resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
	return s.settingFor(resource)
}

func (s retainedSettingSession) VehicleFor(lens *eebusruntime.LensResult) ([]vehicleFact, map[string]string, string, bool, settingFeed) {
	return s.vehicleFor(lens)
}

func (s retainedOutputSession) PowerLimitFor(resource string, use operations.UseCase) (operations.Capture, func(operations.LimitWrite, time.Time) (operations.Outcome, error)) {
	cut := s.current.Load()
	if cut == nil {
		return operations.Capture{}, nil
	}
	capture, ok := cut.byResource[resource]
	if !ok {
		return operations.Capture{}, nil
	}
	dispatch := settingDispatch{ScopedOperations: s.port, session: s.outputSession, cut: cut}
	return capture, func(write operations.LimitWrite, deadline time.Time) (operations.Outcome, error) {
		return s.relay.PeerLimit(s.ctx, dispatch, capture, resource, use, write, deadline)
	}
}

// ObservePowerLimitSession lets the relay follow the charging session of
// resource in the current cut when no limit can be written.
func (s retainedOutputSession) ObservePowerLimitSession(resource string) {
	cut := s.current.Load()
	if cut == nil {
		return
	}
	capture, ok := cut.byResource[resource]
	if !ok {
		return
	}
	// An inactive inputs-only check follows the session and sends nothing.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _ = s.relay.CallBoundLimit(ctx, nil, capture, resource, operations.UseCaseConsumption, operations.LimitWrite{InputsOnly: true})
}

// PowerLimitOwnerFor binds a local timer write to the owner in the current cut.
// The binding chooses the lifespan of the individual in-process call.
func (s retainedOutputSession) PowerLimitOwnerFor(resource string, use operations.UseCase) (context.Context, string, func(context.Context, operations.LimitWrite) (operations.Outcome, error)) {
	cut := s.current.Load()
	if cut == nil {
		return nil, "", nil
	}
	capture, ok := cut.byResource[resource]
	if !ok {
		return nil, "", nil
	}
	owner, ok := capture.PowerLimitOwnerKey(resource, use)
	if !ok {
		return nil, "", nil
	}
	dispatch := settingDispatch{ScopedOperations: s.port, session: s.outputSession, cut: cut}
	return s.ctx, owner, func(ctx context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		outcome, err := s.relay.CallBoundLimit(ctx, dispatch, capture, resource, use, write)
		if outcome.Reason == settingTargetReason {
			outcome.Held = true
		}
		return outcome, err
	}
}

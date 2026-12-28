package inbound

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type world struct {
	nodes            map[string]placedNode
	ids              map[string]semreg.ResourceID
	facts            map[string]placedFact
	extras           map[string]map[string]string
	notes            []note
	stopped          map[string]map[uint64]struct{}
	revoked          map[string]struct{}
	pairings         map[string]pairedGeneration
	retiredPairings  map[peerLineage]struct{}
	withdrawn        []builtLink
	writes           map[string]writeCall
	offered          map[settingKey]offeredSetting
	settings         map[string]heatingSetting
	commands         []commandRoute
	curveWithdrawals []semreg.CandidateID
	targets          map[string]callTarget
	// publishedAt maps the time of each held observation to the time under which
	// it is published.
	publishedAt      map[int64]int64
	curvePublishedAt map[int64]int64
}

type pairedGeneration struct {
	lineage    [32]byte
	generation uint64
}

type peerLineage struct {
	ski     string
	lineage [32]byte
}

type note struct {
	device string
	text   string
}

type placedNode struct {
	kind          string
	slot          string
	device        string
	entity        string
	entityType    string
	parent        string
	ski           string
	name          string
	brand         string
	vendor        string
	manufacturer  string
	serial        string
	identityToken string
	incomplete    bool
	missing       string
	anchor        semreg.AnchorClass
	parentSlot    string
	anchorSlot    string
	vehicleSlot   string
	retired       bool
	identity      bool
	generation    uint64
}

func (node placedNode) publishedSlot() string {
	if node.anchorSlot != "" {
		return node.anchorSlot
	}
	return node.slot
}

func (w *world) compareSlots(a, b string) int {
	published := func(slot string) string {
		if node, ok := w.nodes[slot]; ok {
			return node.publishedSlot()
		}
		return slot
	}
	return cmp.Or(strings.Compare(published(a), published(b)), strings.Compare(a, b))
}

type placedFact struct {
	path           string
	ski            string
	device         string
	slot           string
	kind           string
	fact           string
	rank           string
	priority       int32
	generation     uint64
	carrier        string
	native         string
	unit           string
	quantity       *semreg.Quantity
	symbol         *semreg.Symbol
	availability   semreg.Availability
	freshness      semreg.Freshness
	observed       int64
	withdrawn      bool
	operation      string
	feature        string
	revision       uint64
	choiceRevision uint64
	boolean        *bool
	text           *string
	policy         string

	directionUnstated bool
	withdrawOnStop    bool
	withdrawOnAbsence bool
}

func freshWorld() *world {
	return &world{
		nodes:           map[string]placedNode{},
		facts:           map[string]placedFact{},
		extras:          map[string]map[string]string{},
		stopped:         map[string]map[uint64]struct{}{},
		revoked:         map[string]struct{}{},
		pairings:        map[string]pairedGeneration{},
		retiredPairings: map[peerLineage]struct{}{},
		writes:          map[string]writeCall{},
		settings:        map[string]heatingSetting{},
		targets:         map[string]callTarget{},
	}
}

func (w *world) clone() *world {
	next := freshWorld()
	for slot, node := range w.nodes {
		next.nodes[slot] = node
	}
	for path, fact := range w.facts {
		next.facts[path] = copyFact(fact)
	}
	for slot, locals := range w.extras {
		next.extras[slot] = map[string]string{}
		for local, value := range locals {
			next.extras[slot][local] = value
		}
	}
	next.notes = append([]note(nil), w.notes...)
	for ski, generations := range w.stopped {
		next.stopped[ski] = map[uint64]struct{}{}
		for generation := range generations {
			next.stopped[ski][generation] = struct{}{}
		}
	}
	next.revoked = maps.Clone(w.revoked)
	next.pairings = maps.Clone(w.pairings)
	next.retiredPairings = maps.Clone(w.retiredPairings)
	for key, call := range w.writes {
		next.writes[key] = call
	}
	next.commands = append([]commandRoute(nil), w.commands...)
	maps.Copy(next.settings, w.settings)
	for path, target := range w.targets {
		next.targets[path] = target
	}
	next.publishedAt = maps.Clone(w.publishedAt)
	next.curvePublishedAt = maps.Clone(w.curvePublishedAt)
	return next
}

func copyFact(fact placedFact) placedFact {
	if fact.quantity != nil {
		quantity := *fact.quantity
		fact.quantity = &quantity
	}
	if fact.symbol != nil {
		symbol := *fact.symbol
		fact.symbol = &symbol
	}
	if fact.boolean != nil {
		value := *fact.boolean
		fact.boolean = &value
	}
	if fact.text != nil {
		value := *fact.text
		fact.text = &value
	}
	return fact
}

func (w *world) settleFactRevisions(previous *world) {
	for path, fact := range w.facts {
		prior, ok := previous.facts[path]
		if ok && fact.revision > prior.revision+1 {
			fact.revision = prior.revision
			if !sameObservation(prior, fact) {
				fact.revision++
			}
		}
		fact.choiceRevision = prior.choiceRevision
		modes, priorModes := w.settings[path].modes, previous.settings[path].modes
		if _, hasChoice := modeChoice(fact.operation, factValue(fact), modes); admittedSample(fact) && hasChoice {
			_, hadChoice := modeChoice(prior.operation, factValue(prior), priorModes)
			if fact.choiceRevision == 0 || !hadChoice || !admittedSample(prior) ||
				fact.revision != prior.revision || !slices.Equal(modes, priorModes) {
				fact.choiceRevision++
			}
		}
		w.facts[path] = fact
	}
}

// settleObservationTimes keeps reading receipts at or before the host clock.
// A correction to a held reading advances its revision so the host can replace
// the candidate without a new reading from the remote.
func (w *world) settleObservationTimes(previous *world, host semreg.TimePoint) {
	now, err := strconv.ParseInt(string(host.UnixNanoseconds), 10, 64)
	if err != nil {
		return
	}
	publishedAt := map[int64]int64{}
	for path, fact := range w.facts {
		at := fact.observed
		if held, ok := previous.publishedAt[fact.observed]; ok {
			at = held
		}
		publishedAt[fact.observed] = min(at, now)
		prior, ok := previous.facts[path]
		if at > now && ok && fact.observed == prior.observed && fact.revision == prior.revision {
			fact.revision++
			w.facts[path] = fact
		}
	}
	w.publishedAt = publishedAt
	// Curve slot candidates use the command observation time as their revision.
	curvePublishedAt := map[int64]int64{}
	for _, command := range w.commands {
		if command.scoped != nil {
			observed := command.scoped.Observed
			at, held := previous.curvePublishedAt[observed]
			if !held {
				at = min(observed, now)
			}
			curvePublishedAt[observed] = at
		}
	}
	w.curvePublishedAt = curvePublishedAt
}

// timed returns the fact with the observation time under which it is published.
func (w *world) timed(fact placedFact) placedFact {
	if at, ok := w.publishedAt[fact.observed]; ok {
		fact.observed = at
	}
	return fact
}

func (w *world) extra(slot, local, value string) {
	if w.extras[slot] == nil {
		w.extras[slot] = map[string]string{}
	}
	w.extras[slot][local] = value
}

func (w *world) note(device, text string) {
	w.notes = append(w.notes, note{device: device, text: text})
}

func (w *world) clearDevice(device string) {
	for slot, node := range w.nodes {
		if node.device != device {
			continue
		}
		delete(w.extras, slot)
		if node.incomplete {
			delete(w.nodes, slot)
		}
	}
	kept := w.notes[:0]
	for _, item := range w.notes {
		if item.device != device {
			kept = append(kept, item)
		}
	}
	w.notes = append([]note(nil), kept...)
	w.clearOperations(device)
}

func (w *world) dropScopedCommands(ski string, generation uint64) {
	w.commands = slices.DeleteFunc(w.commands, func(route commandRoute) bool {
		return route.scoped != nil && route.ski == ski && route.generation == generation
	})
}

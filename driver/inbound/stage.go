package inbound

import (
	"context"
	"errors"
	"slices"
	"sort"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type matchAdmission interface {
	AdmitMatch(driver.MatchClaim) error
}

func stage(ctx context.Context, session driver.Session, publisher *Publisher, full, current *world, result *Result) error {
	if session == nil || session.Publisher() == nil || session.Native() == nil {
		return errors.New("inbound: session publisher and namespace are required")
	}
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	scope := publisher.scope
	resources, err := current.resources(scope)
	if err != nil {
		return fail(ctx, tx, err)
	}
	relations, err := current.relations(scope)
	if err != nil {
		return fail(ctx, tx, err)
	}
	withdrawals, err := current.relationWithdrawals()
	if err != nil {
		return fail(ctx, tx, err)
	}
	leaving, devices, err := publisher.kept.leaving(scope, full, current, publisher.linking.linkedUnits(session))
	if err != nil {
		return fail(ctx, tx, err)
	}
	clock, err := session.Prepare(nil)
	if err != nil {
		return fail(ctx, tx, err)
	}
	full.settleObservationTimes(publisher.world, clock.ObservedAt)
	current.publishedAt = full.publishedAt
	current.curvePublishedAt = full.curvePublishedAt
	if current != full {
		for path := range current.facts {
			current.facts[path] = full.facts[path]
		}
	}
	attached, err := publicationRecords(scope, current, publisher.revisions)
	if err != nil {
		return fail(ctx, tx, err)
	}
	if err := attached.keepDevices(scope, devices); err != nil {
		return fail(ctx, tx, err)
	}
	declared, err := publisher.declarations(result.Routes, attached.capabilities)
	if err != nil {
		return fail(ctx, tx, err)
	}
	result.Routes = declared.routes
	attached.capabilities = declared.capabilities
	if err := attached.endReads(scope, publisher.shown, publisher.revisions, declared.withdrawn); err != nil {
		return fail(ctx, tx, err)
	}
	source, err := sourceDescriptor()
	if err != nil {
		return fail(ctx, tx, err)
	}
	batch, err := session.Prepare(func(batch *semreg.PublicationBatch) {
		resources = publisher.kept.resources(resources, leaving, batch.SourceEpochID)
		withdrawals = append(withdrawals, publisher.kept.relationWithdrawals(leaving)...)
		if len(resources) > 0 {
			batch.ResourceUpserts = resources
		}
		if len(relations) > 0 {
			batch.RelationUpserts = relations
		}
		if len(withdrawals) > 0 {
			batch.RelationWithdrawals = withdrawals
		}
		attached.apply(batch)
		if len(declared.withdrawn) > 0 {
			batch.CapabilityWithdrawals = append(batch.CapabilityWithdrawals, declared.withdrawn...)
		}
		batch.FactWithdrawals = append(batch.FactWithdrawals, current.factWithdrawals(scope, publisher.shown)...)
		if current != full || len(batch.ResourceUpserts) > 0 || len(batch.FactUpserts) > 0 || len(batch.BindingUpserts) > 0 || len(batch.RelationUpserts) > 0 {
			source.SourceID = batch.SourceID
			source.SourceEpochID = batch.SourceEpochID
			batch.SourceUpserts = []semreg.SourceDescriptor{source}
		}
	})
	if err != nil {
		return fail(ctx, tx, err)
	}
	if err := tx.Stage(batch); err != nil {
		return fail(ctx, tx, err)
	}
	if err := current.stageFacts(tx, scope, publisher.revisions); err != nil {
		return fail(ctx, tx, err)
	}
	if err := current.stageLinks(tx, scope); err != nil {
		return fail(ctx, tx, err)
	}
	for _, claim := range result.Serials {
		if err := tx.AdmitManufacturerSerial(claim); err != nil {
			return fail(ctx, tx, err)
		}
	}
	if admission, ok := tx.(matchAdmission); ok {
		for _, claim := range result.Matches {
			if err := admission.AdmitMatch(claim); err != nil {
				return fail(ctx, tx, err)
			}
		}
	}
	if err := publisher.bindExecutors(session, tx, declared); err != nil {
		return fail(ctx, tx, err)
	}
	if err := publisher.stageMembers(session.Native(), full, current, result); err != nil {
		return fail(ctx, tx, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(ctx, tx, err)
	}
	publisher.recordDeclarations(declared)
	return nil
}

func fail(ctx context.Context, tx driver.PublicationTransaction, err error) error {
	if abort := tx.Abort(ctx); abort != nil {
		return errors.Join(err, abort)
	}
	return err
}

func (w *world) resources(scope Scope) ([]semreg.Resource, error) {
	ids := w.ids
	var records []semreg.Resource
	for _, node := range w.nodes {
		if node.incomplete || node.kind == "" {
			continue
		}
		record, err := resourceRecord(scope, node, ids[node.slot], ids[node.parentSlot])
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ResourceID < records[j].ResourceID })
	return records, nil
}

func (w *world) relations(scope Scope) ([]semreg.RelationInstance, error) {
	ids := w.ids
	var records []semreg.RelationInstance
	for _, link := range w.links() {
		if _, ok := relationClass(link); !ok {
			continue
		}
		if ids[link.from] == "" || ids[link.to] == "" {
			return nil, errors.New("inbound: a relation names a missing resource")
		}
		record, err := relationRecord(scope, link, ids[link.from], ids[link.to])
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Definition.ID != records[j].Definition.ID {
			return records[i].Definition.ID < records[j].Definition.ID
		}
		if records[i].From != records[j].From {
			return records[i].From < records[j].From
		}
		return records[i].To < records[j].To
	})
	return records, nil
}

func (w *world) relationWithdrawals() ([]semreg.RelationKey, error) {
	if len(w.withdrawn) == 0 {
		return nil, nil
	}
	ids := w.ids
	var keys []semreg.RelationKey
	for _, link := range w.withdrawn {
		if _, ok := relationClass(link); !ok {
			continue
		}
		if ids[link.from] == "" || ids[link.to] == "" {
			return nil, errors.New("inbound: a withdrawn relation names a missing resource")
		}
		keys = append(keys, semreg.RelationKey{Definition: semreg.PackElement(thermalRef(link.relation)), From: ids[link.from], To: ids[link.to]})
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Definition.ID != keys[j].Definition.ID {
			return keys[i].Definition.ID < keys[j].Definition.ID
		}
		if keys[i].From != keys[j].From {
			return keys[i].From < keys[j].From
		}
		return keys[i].To < keys[j].To
	})
	return keys, nil
}

// A withdrawal targets a fact from the previous successful publication.
func (w *world) factWithdrawals(scope Scope, previous *world) []semreg.CandidateID {
	var ids []semreg.CandidateID
	for path, fact := range w.facts {
		old, published := previous.facts[path]
		if !published || !admittedSample(old) {
			continue
		}
		id := factCandidateID(scope, path)
		if fact.withdrawn {
			ids = append(ids, id)
		}
		if _, had := modeChoice(old.operation, factValue(old), previous.settings[path].modes); had {
			_, kept := modeChoice(fact.operation, factValue(fact), w.settings[path].modes)
			if fact.withdrawn || (!kept && admittedSample(fact)) {
				ids = append(ids, roomChoiceCandidateID(id))
			}
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (w *world) stageFacts(tx driver.PublicationTransaction, scope Scope, revisions map[semreg.CapabilityInstanceID]uint64) error {
	ids := w.ids
	paths := make([]string, 0, len(w.facts))
	for path := range w.facts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		fact := w.facts[path]
		if !admittedSample(fact) {
			continue
		}
		source := w.sourceOf(scope, fact, ids)
		if err := tx.DeclareSource(source); err != nil {
			return err
		}
		sample, err := w.boundSample(scope, fact, source, revisions)
		if err != nil {
			return err
		}
		if err := tx.StageSample(sample); err != nil {
			return err
		}
		if choices, ok := modeChoiceSample(fact, sample, w.settings[path].modes); ok {
			if err := tx.DeclareSource(choices.From); err != nil {
				return err
			}
			if err := tx.StageSample(choices); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *world) stageLinks(tx driver.PublicationTransaction, scope Scope) error {
	ids := w.ids
	for _, link := range w.links() {
		proof, err := proofFor(link.from+"\n"+link.to, link.relation)
		if err != nil {
			return err
		}
		claim := driver.LinkClaim{
			Key:   driver.LinkKey{Type: thermalRef(link.relation), From: scope.ref(ids[link.from]), To: scope.ref(ids[link.to])},
			Basis: []semreg.EvidenceRef{proof},
		}
		if err := tx.StageLink(claim); err != nil {
			return err
		}
	}
	return nil
}

func (p *Publisher) stageMembers(native driver.NativeRegistry, current, shown *world, result *Result) error {
	ids := shown.ids
	slots := make([]string, 0, len(current.extras))
	for slot := range current.extras {
		slots = append(slots, slot)
	}
	slices.SortFunc(slots, current.compareSlots)
	for _, slot := range slots {
		node, ok := current.nodes[slot]
		if !ok {
			continue
		}
		ref, err := p.nodeRef(native, node, ids[slot])
		if err != nil {
			return err
		}
		locals := make([]string, 0, len(current.extras[slot]))
		for local := range current.extras[slot] {
			locals = append(locals, local)
		}
		sort.Strings(locals)
		for _, local := range locals {
			if err := p.readMember(native, ref, slot, local); err != nil {
				return err
			}
		}
	}
	if err := p.stageWrites(native, shown, ids); err != nil {
		return err
	}
	p.stampMembers(result)
	return nil
}

func (p *Publisher) nodeRef(native driver.NativeRegistry, node placedNode, id semreg.ResourceID) (driver.NodeRef, error) {
	if ref, ok := p.nodes[node.slot]; ok {
		return ref, nil
	}
	root := native.Root()
	kind := node.kind
	if kind == "" || node.incomplete {
		kind = "native.incomplete"
	}
	local := node.publishedSlot()
	if _, taken := p.locals[local]; taken {
		local += "/" + kind
	}
	spec := driver.NodeSpec{
		Parent: &root, Kind: semreg.DefinitionID(kind), Local: driver.NodeID(local), Contract: "eebus.inbound/v1",
	}
	if !node.incomplete && id != "" {
		subject := p.scope.ref(id)
		spec.Subject = &subject
	}
	ref, err := native.Node(spec)
	if err != nil {
		return driver.NodeRef{}, err
	}
	if p.nodes == nil {
		p.nodes, p.locals = map[string]driver.NodeRef{}, map[string]struct{}{}
	}
	p.nodes[node.slot], p.locals[local] = ref, struct{}{}
	return ref, nil
}

func (p *Publisher) readMember(native driver.NativeRegistry, ref driver.NodeRef, slot, local string) error {
	key := slot + "\n" + local
	if _, ok := p.members[key]; ok {
		return nil
	}
	member := driver.MemberSpec{Local: driver.MemberID(local), Schema: "native.text", Mode: "read", Scope: "instance"}
	if err := native.ReadMember(ref, member, p.memberReader(slot, local)); err != nil {
		return err
	}
	if p.members == nil {
		p.members = map[string]struct{}{}
	}
	p.members[key] = struct{}{}
	return nil
}

func (p *Publisher) memberReader(slot, local string) driver.NativeReader {
	return func(context.Context) ([]byte, error) {
		p.pass <- struct{}{}
		defer func() { <-p.pass }()
		if p.world.extras[slot] == nil {
			return []byte{}, nil
		}
		return []byte(p.world.extras[slot][local]), nil
	}
}

func (p *Publisher) stampMembers(result *Result) {
	if result == nil {
		return
	}
	for i := range result.Members {
		slot := string(result.Members[i].Member.Key.Node)
		ref, ok := p.nodes[slot]
		if !ok {
			continue
		}
		result.Members[i].Member.Key.Node = driver.NodeID(ref.ID)
	}
}

func (w *world) sourceOf(scope Scope, fact placedFact, ids map[string]semreg.ResourceID) driver.Source {
	device := deviceSlot(fact.device)
	producer := ids[device]
	if w.nodes[device].kind == "resource.thermal_system" {
		grid := entitySlot(fact.device, w.nodes[fact.slot].entity)
		if w.nodes[grid].kind == "resource.grid_connection" {
			producer = ids[grid]
		}
	}
	if station := ids[stationSlot(fact.device)]; station != "" && w.nodes[fact.slot].anchor != "" {
		producer = station
	}
	if producer == "" {
		producer = ids[w.identitySlot(fact.device)]
	}
	if producer == "" {
		producer = ids[fact.slot]
	}
	return driver.Source{
		For:      driver.Element{Subject: scope.ref(ids[fact.slot]), Key: factKey(fact.fact, ids[fact.slot])},
		Producer: scope.ref(producer),
		PathKey:  fact.path,
		Priority: fact.priority,
	}
}

package inbound

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type attachedBatch struct {
	facts        []semreg.FactCandidate
	bindings     []semreg.NativeBinding
	services     []semreg.ServiceInstance
	capabilities []semreg.CapabilityInstance
	links        []semreg.IdentityLink
	withdrawals  []semreg.CandidateID
	endedReads   []semreg.ServiceInstanceID
}

func (a attachedBatch) apply(batch *semreg.PublicationBatch) {
	asset, source, epoch, generation := batch.AssetID, batch.SourceID, batch.SourceEpochID, batch.DriverGeneration
	a.nameReadServices()
	for i := range a.bindings {
		a.bindings[i].AssetID = asset
		a.bindings[i].SourceID = source
		a.bindings[i].SourceEpochID = epoch
		a.bindings[i].DriverGeneration = generation
	}
	for i := range a.services {
		a.services[i].AssetID = asset
		a.services[i].SourceEpochID = epoch
		a.services[i].DriverGeneration = generation
	}
	for i := range a.capabilities {
		a.capabilities[i].AssetID = asset
		a.capabilities[i].SourceEpochID = epoch
		a.capabilities[i].DriverGeneration = generation
	}
	if len(a.facts) > 0 {
		batch.FactUpserts = a.facts
	}
	batch.FactWithdrawals = append(batch.FactWithdrawals, a.withdrawals...)
	if len(a.bindings) > 0 {
		batch.BindingUpserts = a.bindings
	}
	if len(a.services) > 0 {
		batch.ServiceUpserts = a.services
	}
	batch.ServiceWithdrawals = append(batch.ServiceWithdrawals, a.endedReads...)
	if len(a.capabilities) > 0 {
		batch.CapabilityUpserts = a.capabilities
	}
	if len(a.links) > 0 {
		batch.IdentityLinkUpserts = a.links
	}
}

func publicationRecords(scope Scope, current *world, revisions map[semreg.CapabilityInstanceID]uint64) (attachedBatch, error) {
	ids := current.ids
	facts, bindings, links, err := factRecords(scope, current, ids, revisions)
	if err != nil {
		return attachedBatch{}, err
	}
	services, capabilities, extra, err := operationRecords(scope, current, ids, revisions, links)
	if err != nil {
		return attachedBatch{}, err
	}
	for id, binding := range extra {
		if _, ok := bindings[id]; !ok {
			bindings[id] = binding
		}
	}
	for _, command := range current.commands {
		if command.scoped == nil {
			continue
		}
		id := featureBinding(scope, command.device, command.operation, command.feature, command.slot)
		if _, published := extra[id]; published {
			if err := putLink(links, id, ids[command.slot], command.device); err != nil {
				return attachedBatch{}, err
			}
			if command.operation == withdrawCurveSlot {
				fact, err := curveSlotCandidate(scope, current, command, ids[command.slot])
				if err != nil {
					return attachedBatch{}, err
				}
				facts = append(facts, fact)
			}
		}
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].CandidateID < facts[j].CandidateID })
	return attachedBatch{
		withdrawals: current.curveWithdrawals,
		facts:       facts, bindings: sortedBindings(bindings), services: services, capabilities: capabilities, links: sortedLinks(links),
	}, nil
}

func curveSlotCandidate(scope Scope, current *world, command commandRoute, vehicle semreg.ResourceID) (semreg.FactCandidate, error) {
	series, err := seriesIndexDimension(curveSeriesDim, command.scoped.Series)
	if err != nil {
		return semreg.FactCandidate{}, err
	}
	slot, err := seriesIndexDimension(curveSlotDim, *command.scoped.Slot)
	if err != nil {
		return semreg.FactCandidate{}, err
	}
	observed := command.scoped.Observed
	if at, ok := current.curvePublishedAt[observed]; ok {
		observed = at
	}
	sample, err := sampleOf(scope, placedFact{
		path: command.path, device: command.device, slot: command.slot, fact: curveSlotKey,
		feature: command.feature, operation: command.operation, generation: command.generation,
		native: strconv.FormatUint(*command.scoped.Slot, 10), unit: "unit.one", quantity: slot.Value.Quantity,
		availability: semreg.AvailabilityAvailable, freshness: semreg.FreshnessFresh,
		observed: observed, revision: uint64(command.scoped.Observed), policy: "policy.eebus_aggregate",
	}, driver.Source{}, vehicle)
	sample.Candidate.Key.Dimensions = append([]semreg.Dimension{series, slot}, sample.Candidate.Key.Dimensions...)
	return sample.Candidate, err
}

func factRecords(scope Scope, current *world, ids map[string]semreg.ResourceID, revisions map[semreg.CapabilityInstanceID]uint64) ([]semreg.FactCandidate, map[semreg.NativeBindingID]semreg.NativeBinding, map[semreg.NativeBindingID]semreg.IdentityLink, error) {
	bindings := map[semreg.NativeBindingID]semreg.NativeBinding{}
	links := map[semreg.NativeBindingID]semreg.IdentityLink{}
	if err := putDeviceBindings(scope, current, bindings); err != nil {
		return nil, nil, nil, err
	}
	paths := make([]string, 0, len(current.facts))
	for path := range current.facts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var facts []semreg.FactCandidate
	for _, path := range paths {
		fact := current.facts[path]
		if !admittedSample(fact) {
			continue
		}
		sample, err := current.boundSample(scope, fact, current.sourceOf(scope, fact, ids), revisions)
		if err != nil {
			return nil, nil, nil, err
		}
		facts = append(facts, sample.Candidate)
		if choices, ok := modeChoiceSample(fact, sample, current.settings[path].modes); ok {
			facts = append(facts, choices.Candidate)
		}
		if sample.Candidate.BindingID != nil {
			if err := putSlotBinding(bindings, scope, *sample.Candidate.BindingID, fact); err != nil {
				return nil, nil, nil, err
			}
			if err := putLink(links, *sample.Candidate.BindingID, ids[fact.slot], fact.device); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].CandidateID < facts[j].CandidateID })
	return facts, bindings, links, nil
}

func operationConstraints(operationID, argument string, value *semreg.Value, listed []string) ([]semreg.TypedField, bool) {
	if operationID == roomModeOperation || operationID == dhwModeOperation {
		choice, ok := modeChoice(operationID, value, listed)
		return []semreg.TypedField{choice}, ok
	}
	if operationID == withdrawCurveSlot || strings.HasPrefix(operationID, "energy.") {
		return []semreg.TypedField{}, true
	}
	if value == nil {
		return nil, false
	}
	return []semreg.TypedField{{ID: semreg.DefinitionID(argument), Value: copyConstraint(*value)}}, true
}

func copyConstraint(value semreg.Value) semreg.Value {
	if value.Quantity != nil {
		quantity := *value.Quantity
		value.Quantity = &quantity
	}
	if value.Symbol != nil {
		symbol := *value.Symbol
		value.Symbol = &symbol
	}
	if value.Boolean != nil {
		flag := *value.Boolean
		value.Boolean = &flag
	}
	if value.Text != nil {
		text := *value.Text
		value.Text = &text
	}
	return value
}

func operationRecords(scope Scope, current *world, ids map[string]semreg.ResourceID,
	revisions map[semreg.CapabilityInstanceID]uint64, links map[semreg.NativeBindingID]semreg.IdentityLink,
) ([]semreg.ServiceInstance, []semreg.CapabilityInstance, map[semreg.NativeBindingID]semreg.NativeBinding, error) {
	services := map[semreg.ServiceInstanceID]semreg.ServiceInstance{}
	capabilities := map[semreg.CapabilityInstanceID]semreg.CapabilityInstance{}
	bindings := map[semreg.NativeBindingID]semreg.NativeBinding{}
	add := func(device, slot, operationID, feature string, generation uint64, value *semreg.Value, selector string, listed []string) error {
		spec, ok := operationSpec(operationID)
		node, placed := current.nodes[slot]
		if !ok || !placed || ids[slot] == "" || generation == 0 || feature == "" || !serviceAdmitted(spec.service, node) {
			return nil
		}
		constraints, ok := operationConstraints(operationID, spec.argument, value, listed)
		if !ok {
			return nil
		}
		binding := featureBinding(scope, device, operationID, feature, slot)
		if err := putBinding(bindings, binding, device); err != nil {
			return err
		}
		proof, err := proofFor(operationID, feature)
		if err != nil {
			return err
		}
		serviceID, capabilityID := settingInstances(operationID, slot, selector)
		resource := ids[slot]
		if _, ok := services[serviceID]; !ok {
			services[serviceID] = semreg.ServiceInstance{
				InstanceID: serviceID, AssetID: "asset.pending", Definition: thermalRef(spec.service),
				BindingID: binding, SourceEpochID: "epoch.pending", DriverGeneration: "1",
				Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
				Revision: "1", Resource: &resource,
			}
		}
		if _, exists := capabilities[capabilityID]; !exists {
			capabilities[capabilityID] = semreg.CapabilityInstance{
				InstanceID: capabilityID, AssetID: "asset.pending", ServiceInstance: serviceID,
				Definition: thermalRef(spec.capability), BindingID: binding, SourceEpochID: "epoch.pending",
				DriverGeneration: "1", Qualification: semreg.QualificationQualified,
				Availability: semreg.AvailabilityAvailable, Constraints: constraints,
				ActivationEvidence: []semreg.EvidenceRef{proof}, Revision: "1",
			}
		}
		return nil
	}
	paths := make([]string, 0, len(current.facts))
	for path := range current.facts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		fact := current.facts[path]
		if !current.routableFact(fact) || !admittedSample(fact) {
			continue
		}
		if err := add(fact.device, fact.slot, fact.operation, fact.feature, fact.generation, factValue(fact), "", current.settings[path].modes); err != nil {
			return nil, nil, nil, err
		}
	}
	for _, command := range current.commands {
		var value *semreg.Value
		selector := ""
		if command.scoped != nil {
			selector = command.feature
			if command.scoped.Current != nil {
				value = &semreg.Value{Kind: semreg.ValueQuantity, Quantity: command.scoped.Current}
			}
		}
		if err := add(command.device, command.slot, command.operation, command.feature, command.generation, value, selector, nil); err != nil {
			return nil, nil, nil, err
		}
	}
	if err := chargerReadRecords(scope, current, revisions, services, capabilities, bindings, links); err != nil {
		return nil, nil, nil, err
	}
	return sortedServices(services), sortedCapabilities(capabilities), bindings, nil
}

// chargerReads names the read service and capability of each charger dimension.
// The catalog declares no read capability for a station.
var chargerReads = map[string]struct{ service, capability string }{
	"evse.dimension.evse":      {"evse.service.evse", "evse.capability.read.evse"},
	"evse.dimension.connector": {"evse.service.connector", "evse.capability.read.connector"},
	"evse.dimension.phase":     {"evse.service.phase", "evse.capability.read.phase"},
	"evse.dimension.session":   {"evse.service.session", "evse.capability.read.session"},
	"evse.dimension.vehicle":   {"evse.service.vehicle", "evse.capability.read.vehicle"},
}

const readCapabilityPrefix = "capability.read."

// chargerReadOf returns the read of the resource of a published charger
// observation, before any revision of its capability.
func (w *world) chargerReadOf(scope Scope, fact placedFact) (service, capability string, id semreg.CapabilityInstanceID, ok bool) {
	read, ok := chargerReads[factDimension(fact.fact)]
	if !ok || w.ids[fact.slot] == "" || !admittedSample(fact) || !serviceAdmitted(read.service, w.nodes[fact.slot]) {
		return "", "", "", false
	}
	return read.service, read.capability,
		semreg.CapabilityInstanceID(opaqueID(readCapabilityPrefix, scope.Installation, scope.Instance, read.capability, fact.slot)), true
}

// readBinding returns the binding of a slot for one revision of its read. The
// registry removes the instances of an ended read only together with their
// binding, so a read that returns has a new binding too.
func readBinding(scope Scope, fact placedFact, revision uint64) semreg.NativeBindingID {
	binding := subjectBinding(scope, fact.device, fact.slot)
	if revision == 0 {
		return binding
	}
	return semreg.NativeBindingID(opaqueID("subject.", string(binding), strconv.FormatUint(revision, 10)))
}

// putSlotBinding adds a binding that names the same native resource in every
// revision of a read.
func putSlotBinding(bindings map[semreg.NativeBindingID]semreg.NativeBinding, scope Scope, id semreg.NativeBindingID, fact placedFact) error {
	if err := putBinding(bindings, id, fact.device); err != nil {
		return err
	}
	if id == featureBinding(scope, fact.device, fact.operation, fact.feature, fact.slot) {
		return nil
	}
	proof, err := proofFor(fact.device, string(subjectBinding(scope, fact.device, fact.slot)))
	if err != nil {
		return err
	}
	binding := bindings[id]
	binding.NativeResource = proof
	bindings[id] = binding
	return nil
}

// boundSample returns the sample of a fact on the binding of the read of its slot.
func (w *world) boundSample(scope Scope, fact placedFact, source driver.Source, revisions map[semreg.CapabilityInstanceID]uint64) (driver.Sample, error) {
	sample, err := sampleOf(scope, w.timed(fact), source, w.ids[fact.slot])
	if err != nil || *sample.Candidate.BindingID != subjectBinding(scope, fact.device, fact.slot) {
		return sample, err
	}
	if _, _, read, ok := w.chargerReadOf(scope, fact); ok {
		binding := readBinding(scope, fact, revisions[read])
		sample.Candidate.BindingID, sample.Candidate.Origin.BindingID = &binding, &binding
	}
	return sample, nil
}

// chargerReadRecords adds one read for each resource with a published charger
// observation, on the binding of that observation. An unavailable or stale
// observation keeps its read, because the fact states its own quality.
func chargerReadRecords(scope Scope, current *world, revisions map[semreg.CapabilityInstanceID]uint64,
	services map[semreg.ServiceInstanceID]semreg.ServiceInstance,
	capabilities map[semreg.CapabilityInstanceID]semreg.CapabilityInstance,
	bindings map[semreg.NativeBindingID]semreg.NativeBinding,
	links map[semreg.NativeBindingID]semreg.IdentityLink,
) error {
	for _, fact := range current.facts {
		service, capability, capabilityID, ok := current.chargerReadOf(scope, fact)
		if _, listed := capabilities[capabilityID]; !ok || listed {
			continue
		}
		resource := current.ids[fact.slot]
		binding := readBinding(scope, fact, revisions[capabilityID])
		if err := putSlotBinding(bindings, scope, binding, fact); err != nil {
			return err
		}
		if err := putLink(links, binding, resource, fact.device); err != nil {
			return err
		}
		proof, err := proofFor(capability, fact.slot)
		if err != nil {
			return err
		}
		serviceID := readServiceID(capabilityID)
		services[serviceID] = semreg.ServiceInstance{
			InstanceID: serviceID, AssetID: "asset.pending", Definition: thermalRef(service),
			BindingID: binding, SourceEpochID: "epoch.pending", DriverGeneration: "1",
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			Revision: "1", Resource: &resource,
		}
		capabilities[capabilityID] = semreg.CapabilityInstance{
			InstanceID: capabilityID, AssetID: "asset.pending", ServiceInstance: serviceID,
			Definition: thermalRef(capability), BindingID: binding, SourceEpochID: "epoch.pending",
			DriverGeneration: "1", Qualification: semreg.QualificationQualified,
			Availability: semreg.AvailabilityAvailable, Constraints: []semreg.TypedField{},
			ActivationEvidence: []semreg.EvidenceRef{proof}, Revision: "1",
		}
	}
	return nil
}

func readServiceID(capability semreg.CapabilityInstanceID) semreg.ServiceInstanceID {
	return semreg.ServiceInstanceID(opaqueID("service.", string(capability)))
}

// nameReadServices gives the service of each read the revision of its
// capability. A withdrawn instance is not available again, so a read that
// returns has a new capability and a new service.
func (a attachedBatch) nameReadServices() {
	for i, capability := range a.capabilities {
		read, ok := chargerReads[strings.Replace(string(capability.Definition.ID), "evse.capability.read.", "evse.dimension.", 1)]
		if !ok || read.capability != string(capability.Definition.ID) {
			continue
		}
		revised := readServiceID(capability.InstanceID)
		for j := range a.services {
			if a.services[j].InstanceID == capability.ServiceInstance {
				a.services[j].InstanceID = revised
			}
		}
		a.capabilities[i].ServiceInstance = revised
	}
	sort.Slice(a.services, func(i, j int) bool { return a.services[i].InstanceID < a.services[j].InstanceID })
}

// endReads withdraws the service of each withdrawn read capability and the
// identity link of its binding. An available service must name a current
// resource, and a resource can end with its last observation. The registry
// removes a binding whose link is withdrawn, with its ended instances, in the
// next batch. shown is the world of the last committed batch.
func (a *attachedBatch) endReads(scope Scope, shown *world, revisions map[semreg.CapabilityInstanceID]uint64, withdrawn []semreg.CapabilityInstanceID) error {
	ended := map[semreg.NativeBindingID]semreg.IdentityLink{}
	services := map[semreg.ServiceInstanceID]bool{}
	for _, fact := range shown.facts {
		_, _, base, ok := shown.chargerReadOf(scope, fact)
		id := revisedInstance(base, revisions[base])
		if !ok || !slices.Contains(withdrawn, id) {
			continue
		}
		services[readServiceID(id)] = true
		if err := putLink(ended, readBinding(scope, fact, revisions[base]), shown.ids[fact.slot], fact.device); err != nil {
			return err
		}
	}
	for id := range services {
		a.endedReads = append(a.endedReads, id)
	}
	slices.Sort(a.endedReads)
	for _, link := range ended {
		link.State, link.Revision = semreg.LinkWithdrawn, "2"
		a.links = append(a.links, link)
	}
	slices.SortFunc(a.links, func(x, y semreg.IdentityLink) int { return strings.Compare(string(x.BindingID), string(y.BindingID)) })
	return nil
}

func putDeviceBindings(scope Scope, current *world, bindings map[semreg.NativeBindingID]semreg.NativeBinding) error {
	for _, node := range current.nodes {
		if node.device == "" || node.incomplete {
			continue
		}
		_, _, id := deviceBinding(scope, node.device)
		if err := putBinding(bindings, id, node.device); err != nil {
			return err
		}
	}
	return nil
}

func sourceDescriptor() (semreg.SourceDescriptor, error) {
	proof, err := proofFor("eebus-inbound", "protocol.eebus")
	if err != nil {
		return semreg.SourceDescriptor{}, err
	}
	return semreg.SourceDescriptor{
		ProtocolID: "protocol.eebus", ProfileID: "profile.eebus-inbound", ProfileVersion: "1",
		RegistryEvidence: proof, StartedAt: timePoint(0), State: semreg.SourceCurrent, Revision: "1",
	}, nil
}

func putBinding(bindings map[semreg.NativeBindingID]semreg.NativeBinding, id semreg.NativeBindingID, device string) error {
	if _, ok := bindings[id]; ok {
		return nil
	}
	proof, err := proofFor(device, string(id))
	if err != nil {
		return err
	}
	bindings[id] = semreg.NativeBinding{
		BindingID: id, AssetID: "asset.pending", SourceID: "source.pending", SourceEpochID: "epoch.pending",
		DriverGeneration: "1", NativeResource: proof, State: semreg.BindingCurrent, Revision: "1",
	}
	return nil
}

func sortedBindings(in map[semreg.NativeBindingID]semreg.NativeBinding) []semreg.NativeBinding {
	if len(in) == 0 {
		return nil
	}
	out := make([]semreg.NativeBinding, 0, len(in))
	for _, binding := range in {
		out = append(out, binding)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BindingID < out[j].BindingID })
	return out
}

func sortedServices(in map[semreg.ServiceInstanceID]semreg.ServiceInstance) []semreg.ServiceInstance {
	if len(in) == 0 {
		return nil
	}
	out := make([]semreg.ServiceInstance, 0, len(in))
	for _, service := range in {
		out = append(out, service)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InstanceID < out[j].InstanceID })
	return out
}

func sortedCapabilities(in map[semreg.CapabilityInstanceID]semreg.CapabilityInstance) []semreg.CapabilityInstance {
	if len(in) == 0 {
		return nil
	}
	out := make([]semreg.CapabilityInstance, 0, len(in))
	for _, capability := range in {
		out = append(out, capability)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InstanceID < out[j].InstanceID })
	return out
}

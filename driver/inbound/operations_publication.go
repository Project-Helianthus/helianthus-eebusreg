package inbound

import (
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
}

func (a attachedBatch) apply(batch *semreg.PublicationBatch) {
	asset, source, epoch, generation := batch.AssetID, batch.SourceID, batch.SourceEpochID, batch.DriverGeneration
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
	if len(a.capabilities) > 0 {
		batch.CapabilityUpserts = a.capabilities
	}
	if len(a.links) > 0 {
		batch.IdentityLinkUpserts = a.links
	}
}

func publicationRecords(scope Scope, current *world) (attachedBatch, error) {
	ids := current.ids
	facts, bindings, links, err := factRecords(scope, current, ids)
	if err != nil {
		return attachedBatch{}, err
	}
	services, capabilities, extra, err := operationRecords(scope, current, ids)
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
				fact, err := curveSlotCandidate(scope, command, ids[command.slot])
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

func curveSlotCandidate(scope Scope, command commandRoute, vehicle semreg.ResourceID) (semreg.FactCandidate, error) {
	series, err := seriesIndexDimension(curveSeriesDim, command.scoped.Series)
	if err != nil {
		return semreg.FactCandidate{}, err
	}
	slot, err := seriesIndexDimension(curveSlotDim, *command.scoped.Slot)
	if err != nil {
		return semreg.FactCandidate{}, err
	}
	sample, err := sampleOf(scope, placedFact{
		path: command.path, device: command.device, slot: command.slot, fact: curveSlotKey,
		feature: command.feature, operation: command.operation, generation: command.generation,
		native: strconv.FormatUint(*command.scoped.Slot, 10), unit: "unit.one", quantity: slot.Value.Quantity,
		availability: semreg.AvailabilityAvailable, freshness: semreg.FreshnessFresh,
		observed: command.scoped.Observed, revision: uint64(command.scoped.Observed), policy: "policy.eebus_aggregate",
	}, driver.Source{}, vehicle)
	sample.Candidate.Key.Dimensions = append([]semreg.Dimension{series, slot}, sample.Candidate.Key.Dimensions...)
	return sample.Candidate, err
}

func factRecords(scope Scope, current *world, ids map[string]semreg.ResourceID) ([]semreg.FactCandidate, map[semreg.NativeBindingID]semreg.NativeBinding, map[semreg.NativeBindingID]semreg.IdentityLink, error) {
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
		sample, err := sampleOf(scope, fact, current.sourceOf(scope, fact, ids), ids[fact.slot])
		if err != nil {
			return nil, nil, nil, err
		}
		facts = append(facts, sample.Candidate)
		if choices, ok := modeChoiceSample(fact, sample, current.settings[path].modes); ok {
			facts = append(facts, choices.Candidate)
		}
		if sample.Candidate.BindingID != nil {
			if err := putBinding(bindings, *sample.Candidate.BindingID, fact.device); err != nil {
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

func temperatureSetting(operation string) bool {
	return operation == "thermal.operation.set_dhw_temperature" || operation == "thermal.operation.set_temperature"
}

func temperatureCapability(id semreg.DefinitionID) bool {
	return id == "thermal.capability.set_dhw_temperature" || id == "thermal.capability.set_temperature"
}

// Keep the declaration and last observation while the peer requalifies its temperature setting.
func (out declarations) keepUnavailableTemperatures(capabilities []semreg.CapabilityInstance) []semreg.CapabilityInstance {
	present := make(map[semreg.CapabilityInstanceID]bool, len(capabilities))
	for _, capability := range capabilities {
		present[capability.InstanceID] = true
	}
	for id, previous := range out.published {
		if previous.temperature == nil || present[id] || previous.temperature.Availability == semreg.AvailabilityUnavailable {
			continue
		}
		unavailable := *previous.temperature
		unavailable.Availability = semreg.AvailabilityUnavailable
		capabilities = append(capabilities, unavailable)
	}
	return capabilities
}

func operationRecords(scope Scope, current *world, ids map[string]semreg.ResourceID) ([]semreg.ServiceInstance, []semreg.CapabilityInstance, map[semreg.NativeBindingID]semreg.NativeBinding, error) {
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
	return sortedServices(services), sortedCapabilities(capabilities), bindings, nil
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

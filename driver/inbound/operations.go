package inbound

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type writeCall struct {
	slot, device, ski, field, feature, entity string
	generation                                uint64
	limits                                    *driver.ValueLimits
}

type commandRoute struct {
	token, operation, feature, slot, device, ski, entity, path string
	generation                                                 uint64
	scoped                                                     *scopedCommand
}

type callTarget struct {
	ski, operation, feature, entity, path, kind string
	generation                                  uint64
	scoped                                      *scopedCommand
}

type settingKey struct {
	device, entity, field string
}

type offeredSetting struct {
	operation, minimum, maximum, step string
	modes                             []string
	execute                           func(context.Context, string) (bool, *uint)
}

type heatingSetting struct {
	device, operation string
	modes             []string
	limits            *driver.ValueLimits
	execute           func(context.Context, string) (bool, *uint)
}

func (w *world) offerSettings(source inboundSettingSource, remotes []Remote) {
	w.offered = map[settingKey]offeredSetting{}
	for _, remote := range remotes {
		if !remote.Ready || remote.Generation == 0 || remote.Device == "" {
			continue
		}
		source.VisitInboundSettings(remote.SKI, remote.Device, remote.Generation,
			func(operation, field string, entity []uint64, modes []string, minimum, maximum, step string,
				execute func(context.Context, string) (bool, *uint)) {
				w.offered[settingKey{remote.Device, entityText(entity), field}] = offeredSetting{operation, minimum, maximum, step, modes, execute}
			})
	}
}

func (w *world) admitSetting(remote Remote, row heatingRow, reading Reading, entity string, fact *placedFact) {
	offer, ok := w.offered[settingKey{remote.Device, entity, reading.Field}]
	if !ok || offer.execute == nil || reading.Feature == "" || fact.generation != remote.Generation {
		return
	}
	setting := heatingSetting{device: remote.Device, operation: offer.operation, execute: offer.execute}
	for _, mode := range offer.modes {
		if token, known := row.Symbols[mode]; known {
			setting.modes = append(setting.modes, token)
		}
	}
	if len(offer.modes) != 0 && len(setting.modes) == 0 {
		return
	}
	fact.operation, fact.feature = offer.operation, reading.Feature
	if offer.minimum != "" || offer.maximum != "" || offer.step != "" {
		limits, ok := settingLimits(row, *fact, offer, reading.Unit)
		if !ok {
			fact.operation, fact.feature = "", ""
			return
		}
		setting.limits = limits
	}
	w.settings[fact.path] = setting
}

func settingLimits(row heatingRow, fact placedFact, offer offeredSetting, unit string) (*driver.ValueLimits, bool) {
	if fact.quantity == nil {
		return nil, false
	}
	limits := &driver.ValueLimits{Origin: driver.LimitDeviceQuery}
	for _, bound := range []struct {
		text   string
		target **semreg.Quantity
	}{{offer.minimum, &limits.Min}, {offer.maximum, &limits.Max}} {
		if bound.text == "" {
			continue
		}
		number, err := convertTemperature(row, bound.text, unit)
		if err != nil {
			return nil, false
		}
		*bound.target = &semreg.Quantity{Number: number, Unit: fact.quantity.Unit}
	}
	if offer.step != "" {
		step, err := parseDecimal(offer.step)
		if err != nil || step.Coefficient == "0" || strings.HasPrefix(step.Coefficient, "-") {
			return nil, false
		}
		limits.Step = &semreg.Quantity{Number: step, Unit: fact.quantity.Unit}
	}
	if limits.Min != nil && limits.Max != nil {
		lower, lowerErr := decimalRat(limits.Min.Number)
		upper, upperErr := decimalRat(limits.Max.Number)
		if lowerErr != nil || upperErr != nil || lower.Cmp(upper) > 0 {
			return nil, false
		}
	}
	// Route evidence identifies the limits. The executor checks the connection generation separately.
	proof, err := proofFor(strings.Join([]string{fact.path, fact.ski, fact.feature,
		offer.minimum, offer.maximum, offer.step}, "\n"), unit)
	if err != nil {
		return nil, false
	}
	limits.Evidence = []semreg.EvidenceRef{proof}
	return limits, limits.Validate() == nil
}

func scopedLimits(path string, command *scopedCommand) *driver.ValueLimits {
	if command == nil || (command.Minimum == nil && command.Maximum == nil) {
		return nil
	}
	text := []string{path}
	for _, bound := range []*semreg.Quantity{command.Minimum, command.Maximum} {
		if bound == nil {
			text = append(text, "")
			continue
		}
		text = append(text, bound.Number.Coefficient+"e"+strconv.FormatInt(int64(bound.Number.Exponent10), 10))
	}
	proof, err := proofFor(strings.Join(text, "\n"), "unit.ampere")
	if err != nil {
		return nil
	}
	limits := copyLimits(&driver.ValueLimits{
		Min: command.Minimum, Max: command.Maximum, Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{proof},
	})
	if limits.Validate() != nil {
		return nil
	}
	return limits
}

func copyLimits(limits *driver.ValueLimits) *driver.ValueLimits {
	out := *limits
	for _, bound := range []**semreg.Quantity{&out.Min, &out.Max, &out.Step} {
		if *bound != nil {
			quantity := **bound
			*bound = &quantity
		}
	}
	out.Evidence = append([]semreg.EvidenceRef(nil), limits.Evidence...)
	return &out
}

func (w *world) routeLimits(fact placedFact) *driver.ValueLimits {
	if setting, ok := w.settings[fact.path]; ok {
		return setting.limits
	}
	return w.currentRoomSetpointLimits(fact)
}

func (setting heatingSetting) argument(value semreg.Value) (string, bool) {
	switch {
	case value.Kind == semreg.ValueQuantity && value.Quantity != nil && value.Quantity.Unit == "unit.kelvin":
		kelvin, err := decimalRat(value.Quantity.Number)
		if err != nil {
			return "", false
		}
		offset, err := decimalRat(celsiusAffine().Add)
		if err != nil {
			return "", false
		}
		celsius, err := canonicalDecimal(kelvin.Sub(kelvin, offset))
		if err != nil {
			return "", false
		}
		return celsius.Coefficient + "e" + strconv.FormatInt(int64(celsius.Exponent10), 10), true
	case value.Kind == semreg.ValueSymbol && value.Symbol != nil:
		token := strings.TrimPrefix(value.Symbol.Token, string(value.Symbol.Namespace)+".")
		return token, len(setting.modes) == 0 || slices.Contains(setting.modes, token)
	}
	return "", false
}

type opSpec struct {
	argument, capability, service string
}

const (
	phaseAllocation     = "evse.operation.set_allocated_current_phase"
	phaseRecommendation = "evse.operation.set_recommended_current_phase"
	modifySeriesSlot    = "energy.operation.modify_series_slot"
	withdrawCurveSlot   = "evse.operation.change_vehicle_power_curve"
	curveSlotKey        = "evse.coordination.key.series_slot"
	curveSlotPresent    = "evse.coordination.curve.slot_present"
	curveSeriesDim      = "evse.dimension.coordination_series"
	curveSlotDim        = "evse.dimension.coordination_series_slot"
)

var operationSpecs = map[string]opSpec{
	roomSetpointOperation:                          {"thermal.room.setpoint_temperature_setpoint", "thermal.room.capability_set_temperature", "thermal.service.room"},
	"thermal.room.operation_set_zone_mode":         {"thermal.room.mode_zone", "thermal.room.capability_set_zone_mode", "thermal.service.room"},
	"thermal.operation.set_dhw_temperature":        {"thermal.setpoint.dhw_temperature_setpoint", "thermal.capability.set_dhw_temperature", "thermal.service.dhw"},
	"thermal.operation.set_dhw_mode":               {"thermal.mode.dhw", "thermal.capability.set_dhw_mode", "thermal.service.dhw"},
	"thermal.operation.set_temperature":            {"thermal.setpoint.temperature_setpoint", "thermal.capability.set_temperature", "thermal.service.zone"},
	"thermal.operation.set_zone_mode":              {"thermal.mode.zone", "thermal.capability.set_zone_mode", "thermal.service.zone"},
	"thermal.operation.set_overrun_one_time_dhw":   {"thermal.overrun.one_time_dhw", "thermal.capability.set_overrun_one_time_dhw", "thermal.service.system"},
	"evse.operation.set_allocated_current":         {"evse.limit.allocated_current", "evse.capability.set_allocated_current", "evse.service.connector"},
	phaseAllocation:                                {"evse.limit.allocated_current_phase", "evse.capability.set_allocated_current_phase", "evse.service.phase"},
	withdrawCurveSlot:                              {"evse.coordination.curve.slots_present", "evse.capability.change_vehicle_power_curve", "evse.service.vehicle"},
	modifySeriesSlot:                               {"energy.series.slot_power_maximum", "energy.capability.modify_series_slot", "energy.service.subject"},
	"evse.operation.set_recommended_current_phase": {"evse.limit.recommended_current_phase", "evse.capability.set_recommended_current_phase", "evse.service.phase"},
	"energy.operation.write_incentive_slot":        {"energy.incentive.incentive_value", "energy.capability.write_incentive_slot", "energy.service.tariff"},
}

func operationSpec(id string) (opSpec, bool) {
	spec, ok := operationSpecs[id]
	return spec, ok
}

func operationArgument(id string) string {
	spec, ok := operationSpec(id)
	if !ok {
		return ""
	}
	return spec.argument
}

func factSubject(id string) (semreg.GraphFactSubject, bool) {
	catalog, err := graph.Embedded()
	if err != nil {
		return semreg.GraphFactSubject{}, false
	}
	pack, version := packOf(id)
	return catalog.FactSubject(semreg.PackRef{ID: semreg.DefinitionID(pack), Version: semreg.SemanticVersion(version)}, semreg.DefinitionID(id))
}

func factDimension(id string) string {
	subject, ok := factSubject(id)
	if !ok || !subject.Resolved || subject.Dimension == "" || subject.Disposition != semreg.GraphMember {
		return ""
	}
	return string(subject.Dimension)
}

func catalogFact(id string) bool {
	subject, ok := factSubject(id)
	return ok && subject.Disposition == semreg.GraphMember
}

func serviceAdmitted(serviceID string, node placedNode) bool {
	catalog, err := graph.Embedded()
	if err != nil {
		return false
	}
	kind, classes, ok := catalog.ServiceSubject(thermalRef(serviceID))
	if !ok {
		return false
	}
	if kind != "" {
		return string(kind) == node.kind
	}
	for _, class := range classes {
		if class == node.anchor {
			return true
		}
	}
	return false
}

func (w *world) addWrite(slot string, remote Remote, reading Reading, entity string) {
	if slot == "" || reading.Field == "" {
		return
	}
	if w.writes == nil {
		w.writes = map[string]writeCall{}
	}
	generation := reading.Generation
	if generation == 0 {
		generation = remote.Generation
	}
	local := "write." + reading.Field
	w.writes[slot+"\n"+local] = writeCall{
		slot: slot, device: remote.Device, ski: remote.SKI, field: reading.Field,
		feature: reading.Feature, entity: entity, generation: generation,
	}
}

func (w *world) clearOperations(device string) {
	for path, setting := range w.settings {
		if setting.device == device {
			delete(w.settings, path)
		}
	}
	for key, call := range w.writes {
		if call.device == device {
			delete(w.writes, key)
		}
	}
	kept := w.commands[:0]
	for _, command := range w.commands {
		if command.device != device {
			kept = append(kept, command)
		}
	}
	w.commands = append([]commandRoute(nil), kept...)
}

func (w *world) dropRemote(ski string) {
	for key, call := range w.writes {
		if call.ski == ski {
			delete(w.writes, key)
		}
	}
	kept := w.commands[:0]
	for _, command := range w.commands {
		if command.ski != ski {
			kept = append(kept, command)
		}
	}
	w.commands = append([]commandRoute(nil), kept...)
}

func (w *world) admitCommands(remote Remote) {
	if !remote.Ready || remote.Generation == 0 {
		return
	}
	w.admitRoomSetpointLimits(remote)
	for _, token := range remote.Commands {
		switch token {
		case "overload_protection":
			phases := w.kindNodes(remote.Device, "resource.phase")
			if !slices.ContainsFunc(phases, func(phase placedNode) bool {
				parent, live := w.liveNode(phase.parentSlot)
				return live && parent.kind == "resource.connector"
			}) {
				w.note(remote.Device, "command_subject_missing:"+token)
				continue
			}
			w.note(remote.Device, "command_implementation_pending:evse.operation.set_allocated_current_phase:LoadControl")
		case "self_consumption":
			nodes := w.kindNodes(remote.Device, "resource.phase")
			if len(nodes) == 0 {
				w.note(remote.Device, "command_subject_missing:"+token)
				continue
			}
			for _, node := range nodes {
				w.addCommand(remote, token, "evse.operation.set_recommended_current_phase", "LoadControl", node)
			}
		case "coordinated_charging":
			nodes := w.kindNodes(remote.Device, "resource.charging_session")
			if len(nodes) == 0 {
				node, ok := w.oneKind(remote.Device, "resource.connector")
				if !ok {
					w.note(remote.Device, "command_subject_missing:"+token)
					continue
				}
				nodes = []placedNode{node}
			}
			w.note(remote.Device, "command_implementation_pending:energy.operation.modify_series_slot:TimeSeries")
			for _, node := range nodes {
				w.addCommand(remote, token, "energy.operation.write_incentive_slot", "IncentiveTable", node)
			}
		default:
			w.note(remote.Device, "command_unknown:"+token)
		}
	}
}

const roomSetpointOperation = "thermal.room.operation_set_temperature"

func (w *world) admitRoomSetpointLimits(remote Remote) {
	row, _ := findRow("HVACRoom", "room_temperature_setpoint")
	seen := map[string]bool{}
	for _, entity := range remote.Entities {
		if entity.Type != "HVACRoom" {
			continue
		}
		address := entityText(entity.Address)
		for _, reading := range entity.Readings {
			if reading.Field != row.Field || reading.Text == "" {
				continue
			}
			path := sourcePath(reading.Rank, remote.Device, address, row.Fact, "")
			if seen[path] {
				delete(w.writes, path)
				continue
			}
			seen[path] = true
			fact := w.facts[path]
			if !reading.Writable || reading.Generation != remote.Generation || fact.operation != roomSetpointOperation ||
				fact.ski != remote.SKI || fact.generation != reading.Generation || fact.feature != reading.Feature ||
				fact.native != reading.Text || fact.unit != reading.Unit || fact.observed != reading.ObservedUnix ||
				fact.carrier != reading.Carrier || fact.rank != "producer" {
				continue
			}
			if limits := roomSetpointLimits(row, fact, reading); limits != nil {
				w.writes[path] = writeCall{device: remote.Device, ski: remote.SKI, limits: limits}
			}
		}
	}
}

func roomSetpointLimits(row heatingRow, fact placedFact, reading Reading) *driver.ValueLimits {
	native := reading.RoomSetpointLimits
	min, minErr := convertTemperature(row, native.Minimum, reading.Unit)
	max, maxErr := convertTemperature(row, native.Maximum, reading.Unit)
	if minErr != nil || maxErr != nil || fact.quantity == nil {
		return nil
	}
	lower, _ := decimalRat(min)
	upper, _ := decimalRat(max)
	observed, _ := decimalRat(fact.quantity.Number)
	if lower.Cmp(observed) > 0 || upper.Cmp(observed) < 0 {
		return nil
	}
	unit := fact.quantity.Unit
	limits := &driver.ValueLimits{
		Min:    &semreg.Quantity{Number: min, Unit: unit},
		Max:    &semreg.Quantity{Number: max, Unit: unit},
		Origin: driver.LimitDeviceQuery,
	}
	if native.Step != "" {
		step, err := parseDecimal(native.Step)
		if err != nil || step.Coefficient == "0" || strings.HasPrefix(step.Coefficient, "-") {
			return nil
		}
		limits.Step = &semreg.Quantity{Number: step, Unit: unit}
	}
	proof, err := proofFor(strings.Join([]string{fact.path, fact.ski, fact.feature,
		native.Minimum, native.Maximum, native.Step}, "\n"), reading.Unit)
	if err != nil {
		return nil
	}
	limits.Evidence = []semreg.EvidenceRef{proof}
	if limits.Validate() != nil {
		return nil
	}
	return limits
}

func (w *world) currentRoomSetpointLimits(fact placedFact) *driver.ValueLimits {
	if fact.operation != roomSetpointOperation || fact.availability != semreg.AvailabilityAvailable ||
		fact.freshness != semreg.FreshnessFresh {
		return nil
	}
	return w.writes[fact.path].limits
}

func (w *world) addCommand(remote Remote, token, operationID, feature string, node placedNode) {
	if _, ok := operationSpec(operationID); !ok {
		return
	}
	path := "command/" + token + "/" + operationID + "/" + node.slot
	for _, existing := range w.commands {
		if existing.path == path {
			return
		}
	}
	w.commands = append(w.commands, commandRoute{
		token: token, operation: operationID, feature: feature, slot: node.slot,
		device: remote.Device, ski: remote.SKI, entity: node.entity, path: path, generation: remote.Generation,
	})
}

func (w *world) kindNodes(device, kind string) []placedNode {
	var nodes []placedNode
	for _, node := range w.nodes {
		if node.device != device || node.kind != kind || node.incomplete || node.retired {
			continue
		}
		nodes = append(nodes, node)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].slot < nodes[j].slot })
	return nodes
}

func (w *world) indexTargets() {
	w.targets = map[string]callTarget{}
	for _, fact := range w.facts {
		if !w.routableFact(fact) {
			continue
		}
		w.targets[fact.path] = callTarget{
			ski: fact.ski, operation: fact.operation, feature: fact.feature, entity: entityOfPath(fact.path),
			path: fact.path, kind: "semreg", generation: fact.generation,
		}
	}
	for _, command := range w.commands {
		w.targets[command.path] = callTarget{
			ski: command.ski, operation: command.operation, feature: command.feature, entity: command.entity,
			path: command.path, kind: "semreg", generation: command.generation, scoped: command.scoped,
		}
	}
}

func entityOfPath(path string) string {
	const mark = "/entity/"
	at := strings.Index(path, mark)
	if at < 0 {
		return ""
	}
	rest := path[at+len(mark):]
	if end := strings.Index(rest, "/fact/"); end >= 0 {
		return rest[:end]
	}
	return rest
}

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

type publishedCapability struct {
	content  string
	revision uint64
}

type declarations struct {
	routes    []driver.SettingRoute
	known     []bool
	withdrawn []semreg.CapabilityInstanceID
	declared  map[string]string
	published map[semreg.CapabilityInstanceID]publishedCapability
	revisions map[semreg.CapabilityInstanceID]uint64
}

func revisedInstance(base semreg.CapabilityInstanceID, revision uint64) semreg.CapabilityInstanceID {
	if revision == 0 {
		return base
	}
	return semreg.CapabilityInstanceID(opaqueID("capability.", string(base), strconv.FormatUint(revision, 10)))
}

func declarationText(route driver.SettingRoute, instance semreg.CapabilityInstanceID) (string, string, error) {
	key, err := semreg.CanonicalJSON(route.For)
	if err != nil {
		return "", "", err
	}
	content := []string{route.Owner.PathKey, string(route.Route.ServiceInstance)}
	if limits := route.Limits; limits != nil {
		content = append(content, string(limits.Origin))
		for _, bound := range []*semreg.Quantity{limits.Min, limits.Max, limits.Step} {
			if bound == nil {
				content = append(content, "")
				continue
			}
			content = append(content, bound.Number.Coefficient+"e"+strconv.FormatInt(int64(bound.Number.Exponent10), 10)+" "+string(bound.Unit))
		}
	}
	return strings.Join([]string{string(instance), string(route.Operation.ID), string(route.Route.BindingID), string(key)}, "\n"),
		strings.Join(content, "\n"), nil
}

func (p *Publisher) declarations(routes []driver.SettingRoute, capabilities []semreg.CapabilityInstance) (declarations, error) {
	out := declarations{
		declared: maps.Clone(p.declared), published: maps.Clone(p.published), revisions: maps.Clone(p.revisions),
	}
	if out.declared == nil {
		out.declared = map[string]string{}
		out.published = map[semreg.CapabilityInstanceID]publishedCapability{}
		out.revisions = map[semreg.CapabilityInstanceID]uint64{}
	}
	changed := map[semreg.CapabilityInstanceID]bool{}
	for _, route := range routes {
		base := route.Route.CapabilityInstance
		key, content, err := declarationText(route, revisedInstance(base, p.revisions[base]))
		if err != nil {
			return declarations{}, err
		}
		if previous, ok := p.declared[key]; ok && previous != content {
			changed[base] = true
		}
	}
	for base := range changed {
		previous := revisedInstance(base, out.revisions[base])
		if _, published := out.published[previous]; published {
			out.withdrawn = append(out.withdrawn, previous)
			delete(out.published, previous)
		}
		out.revisions[base]++
	}
	slices.Sort(out.withdrawn)
	for _, route := range routes {
		base := route.Route.CapabilityInstance
		route.Route.CapabilityInstance = revisedInstance(base, out.revisions[base])
		key, content, err := declarationText(route, route.Route.CapabilityInstance)
		if err != nil {
			return declarations{}, err
		}
		_, known := out.declared[key]
		out.declared[key] = content
		out.routes = append(out.routes, route)
		out.known = append(out.known, known)
	}
	for i := range capabilities {
		base := capabilities[i].InstanceID
		capabilities[i].InstanceID = revisedInstance(base, out.revisions[base])
		revised := capabilities[i]
		revised.Revision = "1"
		content, err := semreg.CanonicalJSON(revised)
		if err != nil {
			return declarations{}, err
		}
		published, ok := out.published[revised.InstanceID]
		if !ok || published.content != string(content) {
			published = publishedCapability{content: string(content), revision: published.revision + 1}
			out.published[revised.InstanceID] = published
		}
		capabilities[i].Revision = semreg.Uint64(strconv.FormatUint(published.revision, 10))
	}
	slices.SortFunc(capabilities, func(a, b semreg.CapabilityInstance) int {
		return strings.Compare(string(a.InstanceID), string(b.InstanceID))
	})
	return out, nil
}

func (p *Publisher) recordDeclarations(out declarations) {
	p.declared, p.published, p.revisions = out.declared, out.published, out.revisions
}

func (p *Publisher) bindExecutors(session driver.Session, tx driver.PublicationTransaction, declared declarations) error {
	for _, cancel := range p.cancels {
		if cancel != nil {
			cancel()
		}
	}
	p.cancels = nil
	root := session.Native().Root()
	for i, route := range declared.routes {
		owned := route
		owned.Owner.Producer = root
		if !declared.known[i] {
			if err := tx.DeclareSettingRoute(owned); err != nil {
				return err
			}
		}
		executor := nativeExecutor{publisher: p, session: session, path: route.Owner.PathKey, argument: route.For.Key.FactID, setting: route.For.Key, operation: route.Operation.ID}
		if route.Limits != nil {
			executor.limitProof = route.Limits.Evidence[0].Digest
			executor.generation = route.Route.DriverGeneration
		}
		cancel, err := session.RegisterExecutor(owned, executor)
		if err != nil {
			return err
		}
		p.cancels = append(p.cancels, cancel)
	}
	return nil
}

func (p *Publisher) remember(remotes []Remote) {
	if p.commands == nil {
		p.commands = map[string]func(kind, operation, feature, entity, value string) error{}
	}
	for _, remote := range remotes {
		if remote.SKI == "" {
			continue
		}
		if _, revoked := p.world.revoked[remote.SKI]; revoked || remote.Command == nil {
			delete(p.commands, remote.SKI)
			continue
		}
		p.commands[remote.SKI] = remote.Command
	}
}

func (p *Publisher) stageWrites(native driver.NativeRegistry, current *world) error {
	if len(current.writes) == 0 {
		return nil
	}
	keys := make([]string, 0, len(current.writes))
	for key := range current.writes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	ids := current.ids
	for _, key := range keys {
		call := current.writes[key]
		if call.limits != nil {
			continue
		}
		node, ok := current.nodes[call.slot]
		if !ok {
			continue
		}
		ref, err := p.nodeRef(native, node, ids[call.slot])
		if err != nil {
			return err
		}
		local := "write." + call.field
		mark := call.slot + "\n" + local
		if _, seen := p.methods[mark]; seen {
			continue
		}
		spec := driver.MethodSpec{Local: driver.MemberID(local), Schema: "native.text", Scope: "instance"}
		if err := native.Method(ref, spec, p.writeMethod(call.slot, local)); err != nil {
			return err
		}
		if p.methods == nil {
			p.methods = map[string]struct{}{}
		}
		p.methods[mark] = struct{}{}
	}
	return nil
}

func (p *Publisher) writeMethod(slot, local string) driver.NativeMethod {
	return func(ctx context.Context, arg []byte) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.pass <- struct{}{}
		call, ok := p.world.writes[slot+"\n"+local]
		command := p.commands[call.ski]
		blocked := !ok || call.feature == "" || command == nil
		if ok {
			if _, stopped := p.world.stopped[call.ski][call.generation]; stopped {
				blocked = true
			}
			if _, revoked := p.world.revoked[call.ski]; revoked {
				blocked = true
			}
		}
		<-p.pass
		if blocked {
			return nil, errors.New("inbound: write was not sent")
		}
		if err := command("namespace", local, call.feature, call.entity, string(arg)); err != nil {
			return nil, errors.New("inbound: write was not sent")
		}
		return arg, nil
	}
}

type nativeExecutor struct {
	publisher  *Publisher
	session    driver.Session
	path       string
	argument   semreg.DefinitionID
	limitProof semreg.Digest
	generation semreg.Uint64
	setting    semreg.FactKey
	operation  semreg.DefinitionID
}

func (e nativeExecutor) Execute(ctx context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
	if ctx.Err() != nil || !guardMatches(dispatch) {
		return notSent(dispatch.AdmittedAt)
	}
	var selected *semreg.TypedField
	for i := range dispatch.Request.Arguments {
		field := &dispatch.Request.Arguments[i]
		if field.ID != e.argument {
			continue
		}
		if selected != nil {
			return notSent(dispatch.AdmittedAt)
		}
		selected = field
	}
	if selected == nil && e.operation != phaseAllocation && e.operation != phaseRecommendation {
		return notSent(dispatch.AdmittedAt)
	}
	e.publisher.pass <- struct{}{}
	target, ok := e.publisher.world.targets[e.path]
	command := e.publisher.commands[target.ski]
	setting, offered := e.publisher.world.settings[e.path]
	offered = offered && setting.operation == target.operation
	blocked := !ok || (command == nil && target.scoped == nil && !offered)
	if e.limitProof != "" {
		var limits *driver.ValueLimits
		if target.scoped != nil {
			limits = scopedLimits(e.path, target.scoped)
		} else {
			limits = e.publisher.world.routeLimits(e.publisher.world.facts[e.path])
			blocked = blocked || semreg.Uint64(strconv.FormatUint(target.generation, 10)) != e.generation
		}
		blocked = blocked || limits == nil || limits.Evidence[0].Digest != e.limitProof
	}
	if ok {
		if _, stopped := e.publisher.world.stopped[target.ski][target.generation]; stopped {
			blocked = true
		}
		if _, revoked := e.publisher.world.revoked[target.ski]; revoked {
			blocked = true
		}
	}
	<-e.publisher.pass
	if blocked {
		return notSent(dispatch.AdmittedAt)
	}
	answer := ctx
	if dispatch.Request.Timeout > 0 {
		var cancel context.CancelFunc
		answer, cancel = context.WithTimeout(ctx, dispatch.Request.Timeout)
		defer cancel()
	}
	if target.scoped != nil {
		effect := e.setting
		if e.operation == phaseAllocation || e.operation == phaseRecommendation {
			effect.FactID += "_active"
		}
		rule := strings.Replace(string(e.operation), ".operation.", ".effect.", 1)
		if e.operation == withdrawCurveSlot {
			effect.FactID = curveSlotPresent
			slot, err := seriesIndexDimension(curveSlotDim, *target.scoped.Slot)
			if err != nil || len(effect.Dimensions) != 2 || dispatch.ExpectedEffect.Operator != semreg.PredicateEqual ||
				dispatch.ExpectedEffect.Expected.Boolean == nil || *dispatch.ExpectedEffect.Expected.Boolean {
				return notSent(dispatch.AdmittedAt)
			}
			effect.Dimensions = append([]semreg.Dimension{effect.Dimensions[0], slot}, effect.Dimensions[1:]...)
		}
		if dispatch.Request.Operation.ID != e.operation || dispatch.ExpectedEffect.Rule != thermalRef(rule) ||
			!reflect.DeepEqual(dispatch.ExpectedEffect.Fact, effect) {
			return notSent(dispatch.AdmittedAt)
		}
		delivered, reply := target.scoped.Execute(answer, dispatch.Request.Arguments)
		if !delivered {
			return notSent(dispatch.AdmittedAt)
		}
		return answered(dispatch.AdmittedAt, target.operation, reply)
	}
	if selected == nil {
		return notSent(dispatch.AdmittedAt)
	}
	if offered {
		native, ok := setting.argument(selected.Value)
		if !ok || dispatch.Request.Operation.ID != e.operation {
			return notSent(dispatch.AdmittedAt)
		}
		delivered, reply := setting.execute(answer, native)
		if !delivered {
			return notSent(dispatch.AdmittedAt)
		}
		return answered(dispatch.AdmittedAt, target.operation, reply)
	}
	value := commandedText(selected.Value)
	if err := command("semreg", target.operation, target.feature, target.entity, value); err != nil {
		return notSent(dispatch.AdmittedAt)
	}
	_ = e.publisher.applyCommanded(ctx, e.session, e.path, selected.Value)
	return sent(dispatch.AdmittedAt, target.operation, value)
}

func (p *Publisher) applyCommanded(ctx context.Context, session driver.Session, path string, value semreg.Value) error {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	_, err := p.publish(ctx, session, func(next *world) error {
		fact, ok := next.facts[path]
		if !ok || fact.withdrawn {
			return nil
		}
		applyValue(&fact, value)
		fact.revision++
		next.facts[path] = fact
		return nil
	})
	return err
}

func applyValue(fact *placedFact, value semreg.Value) {
	fact.quantity, fact.symbol, fact.boolean, fact.text = nil, nil, nil, nil
	switch value.Kind {
	case semreg.ValueQuantity:
		if value.Quantity == nil {
			return
		}
		quantity := *value.Quantity
		fact.quantity = &quantity
		fact.native = commandedText(value)
		fact.unit = string(quantity.Unit)
	case semreg.ValueSymbol:
		if value.Symbol == nil {
			return
		}
		symbol := *value.Symbol
		fact.symbol = &symbol
		fact.native = symbol.Token
	case semreg.ValueBoolean:
		if value.Boolean == nil {
			return
		}
		flag := *value.Boolean
		fact.boolean = &flag
		fact.native = "false"
		if flag {
			fact.native = "true"
		}
	case semreg.ValueText:
		if value.Text == nil {
			return
		}
		text := *value.Text
		fact.text = &text
		fact.native = text
	}
}

func commandedText(value semreg.Value) string {
	switch value.Kind {
	case semreg.ValueQuantity:
		if value.Quantity != nil {
			number := value.Quantity.Number
			if exact, err := decimalRat(number); err == nil {
				return exact.FloatString(int(max(-number.Exponent10, 0)))
			}
		}
	case semreg.ValueSymbol:
		if value.Symbol != nil {
			return value.Symbol.Token
		}
	case semreg.ValueBoolean:
		if value.Boolean != nil && *value.Boolean {
			return "true"
		}
		if value.Boolean != nil {
			return "false"
		}
	case semreg.ValueText:
		if value.Text != nil {
			return *value.Text
		}
	}
	return ""
}

func guardMatches(dispatch driver.Dispatch) bool {
	guard, route := dispatch.Guard, dispatch.Route
	return guard.BindingID == route.BindingID && guard.SourceID == route.SourceID && guard.SourceEpochID == route.SourceEpochID &&
		guard.DriverGeneration == route.DriverGeneration && guard.CapabilityInstance == route.CapabilityInstance &&
		guard.ServiceInstance == route.ServiceInstance
}

func answered(at semreg.TimePoint, operationID string, reply *uint) (driver.Completion, error) {
	if reply != nil && *reply != 0 {
		result, err := sent(at, operationID, "native refusal "+strconv.FormatUint(uint64(*reply), 10))
		if err != nil {
			return driver.Completion{}, err
		}
		result.Outcome = operation.OutcomeNoEffect
		result.Acknowledgement.State = operation.AckRejected
		return result, nil
	}
	result, err := sent(at, operationID, "native write")
	if reply == nil {
		result.Outcome = operation.OutcomeIndeterminate
		result.Acknowledgement = nil
	}
	return result, err
}

func notSent(at semreg.TimePoint) (driver.Completion, error) {
	return completion(false, at, "not_sent", "inbound")
}

func sent(at semreg.TimePoint, operationID, value string) (driver.Completion, error) {
	return completion(true, at, operationID, value)
}

func completion(delivered bool, at semreg.TimePoint, text, unit string) (driver.Completion, error) {
	proof, err := proofFor(text, unit)
	if err != nil {
		return driver.Completion{}, err
	}
	if at.Validate() != nil {
		at = timePoint(0)
	}
	evidence := []semreg.EvidenceRef{proof}
	started := semreg.EvaluationContext{EvaluatedAt: at, EvaluateMonotonic: monotonic(0)}
	out := driver.Completion{
		Outcome: operation.OutcomeFailedNoContact,
		Dispatch: &operation.DispatchEvidence{
			AttemptID: "attempt.inbound", Started: started, Delivery: operation.DeliveryNotSent, Evidence: evidence,
		},
		OutcomeEvidence: evidence,
	}
	if delivered {
		out.Outcome = operation.OutcomeAcknowledgedUnverified
		out.Dispatch.Delivery = operation.DeliverySent
		out.Dispatch.PossibleSideEffect = true
		out.Acknowledgement = &operation.Acknowledgement{State: operation.AckAccepted, At: at, Evidence: evidence}
	}
	return out, nil
}

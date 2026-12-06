package inbound

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type builtLink struct {
	relation string
	from     string
	to       string
	basis    string
}

func packOf(id string) (string, string) {
	switch {
	case strings.HasPrefix(id, "infrastructure."):
		return "helianthus.pack.infrastructure", "1.0.0"
	case strings.HasPrefix(id, "evse."):
		return "helianthus.pack.evse", "1.0.0"
	case strings.HasPrefix(id, "pv."):
		return "helianthus.pack.pv", "1.0.0"
	case strings.HasPrefix(id, "storage."):
		return "helianthus.pack.storage", "1.1.0"
	case strings.HasPrefix(id, "energy."):
		return "helianthus.pack.energy_management", "1.0.0"
	default:
		return "helianthus.pack.thermal", "1.0.0"
	}
}

func thermalRef(id string) semreg.DefinitionRef {
	pack, version := packOf(id)
	return semreg.DefinitionRef{
		Pack:    semreg.PackRef{ID: semreg.DefinitionID(pack), Version: semreg.SemanticVersion(version)},
		ID:      semreg.DefinitionID(id),
		Version: semreg.SemanticVersion(version),
	}
}

func (scope Scope) ref(id semreg.ResourceID) driver.NodeRef {
	return driver.NodeRef{Bridge: driver.BridgeID(scope.Bridge), ID: id}
}

func (scope Scope) nodeID(node placedNode) semreg.ResourceID {
	return semreg.ResourceID(opaqueID("resource.", scope.Installation, scope.Instance, driverKind, node.kind, node.slot))
}

func (scope Scope) nodeKey(node placedNode) driver.NodeKey {
	return driver.NodeKey{
		Installation: scope.Installation,
		Driver:       driverKind,
		Instance:     driver.InstanceKey(scope.Instance),
		Kind:         semreg.DefinitionID(node.kind),
		Anchor:       driver.AnchorKey{Slot: node.slot},
	}
}

func deviceBinding(scope Scope, device string) (semreg.SourceID, semreg.SourceEpochID, semreg.NativeBindingID) {
	return semreg.SourceID(opaqueID("source.", scope.Installation, scope.Instance, device)),
		semreg.SourceEpochID(opaqueID("epoch.", scope.Installation, scope.Instance, device)),
		semreg.NativeBindingID(opaqueID("binding.", scope.Installation, scope.Instance, device))
}

func featureBinding(scope Scope, device, operationID, feature, slot string) semreg.NativeBindingID {
	return semreg.NativeBindingID(opaqueID("feature.", scope.Installation, scope.Instance, device, operationID, feature, slot))
}

func subjectBinding(scope Scope, device, slot string) semreg.NativeBindingID {
	return semreg.NativeBindingID(opaqueID("subject.", scope.Installation, scope.Instance, device, slot))
}

func (w *world) links() []builtLink {
	systems := map[string]placedNode{}
	entities := map[string]placedNode{}
	for _, node := range w.nodes {
		if node.incomplete {
			continue
		}
		if node.kind == "resource.thermal_system" {
			systems[node.device] = node
		}
		if node.entity != "" {
			entities[node.device+"\n"+node.entity] = node
		}
	}
	var out []builtLink
	for _, node := range w.nodes {
		out = append(out, membership(node, systems, entities)...)
	}
	out = append(out, electricalLinks(w.nodes)...)
	for _, command := range w.commands {
		if command.operation != withdrawCurveSlot {
			continue
		}
		// Only a native parent establishes a vehicle link from discovery.
		// Separate entities need a qualified topology relation from configuration.
		owner, vehicle := command.scoped.Connector, command.scoped.Entity
		if len(owner) >= len(vehicle) || !slices.Equal(owner, vehicle[:len(owner)]) {
			continue
		}
		connector := entitySlot(command.device, entityText(owner)) + "/connector"
		if _, live := w.liveNode(connector); live {
			if _, live := w.liveNode(command.slot); live {
				out = append(out, builtLink{relation: "evse.relation.connector_vehicle", from: connector, to: command.slot, basis: string(semreg.RelationGateRule)})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].relation != out[j].relation {
			return out[i].relation < out[j].relation
		}
		if out[i].from != out[j].from {
			return out[i].from < out[j].from
		}
		return out[i].to < out[j].to
	})
	return dedupeLinks(out)
}

func putLink(links map[semreg.NativeBindingID]semreg.IdentityLink, id semreg.NativeBindingID, resource semreg.ResourceID, device string) error {
	if _, ok := links[id]; ok || resource == "" {
		return nil
	}
	proof, err := proofFor(device, string(resource))
	if err != nil {
		return err
	}
	subject := resource
	links[id] = semreg.IdentityLink{
		AssetID: "asset.pending", BindingID: id, State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{proof}, Revision: "1", Resource: &subject,
	}
	return nil
}

func sortedLinks(in map[semreg.NativeBindingID]semreg.IdentityLink) []semreg.IdentityLink {
	if len(in) == 0 {
		return nil
	}
	out := make([]semreg.IdentityLink, 0, len(in))
	for _, link := range in {
		out = append(out, link)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BindingID < out[j].BindingID })
	return out
}

func membership(node placedNode, systems, entities map[string]placedNode) []builtLink {
	if node.incomplete {
		return nil
	}
	var out []builtLink
	if system, ok := systems[node.device]; ok && isSystemMember(node.kind) {
		out = append(out, builtLink{relation: "thermal.relation.system_member", from: system.slot, to: node.slot})
	}
	if node.parent == "" {
		return out
	}
	parent, ok := entities[node.device+"\n"+node.parent]
	if !ok {
		return out
	}
	switch {
	case node.kind == "resource.zone" && parent.kind == "resource.thermal_circuit":
		out = append(out, builtLink{relation: "thermal.relation.circuit_zone", from: parent.slot, to: node.slot})
	case node.kind == "resource.room" && parent.kind == "resource.thermal_circuit":
		out = append(out, builtLink{relation: "thermal.relation.circuit_room", from: parent.slot, to: node.slot})
	case node.kind == "resource.room" && parent.kind == "resource.zone":
		out = append(out, builtLink{relation: "thermal.relation.zone_room", from: parent.slot, to: node.slot})
	}
	return out
}

func isSystemMember(kind string) bool {
	return kind == "resource.zone" || kind == "resource.domestic_hot_water" || kind == "resource.thermal_circuit"
}

func (w *world) noteUnpublishableRelations(device string) {
	seen := map[string]struct{}{}
	for _, link := range w.links() {
		if deviceFromSlot(link.from) != device {
			continue
		}
		if _, ok := relationClass(link); ok {
			continue
		}
		if _, dup := seen[link.relation]; dup {
			continue
		}
		seen[link.relation] = struct{}{}
		w.note(device, "configuration_only_relation:"+link.relation)
	}
}

func dedupeLinks(links []builtLink) []builtLink {
	if len(links) == 0 {
		return nil
	}
	out := []builtLink{links[0]}
	for _, link := range links[1:] {
		last := out[len(out)-1]
		if last.relation == link.relation && last.from == link.from && last.to == link.to {
			continue
		}
		out = append(out, link)
	}
	return out
}

func (w *world) view(scope Scope) (Result, error) {
	result := Result{}
	ids := map[string]semreg.ResourceID{}
	for _, node := range w.nodes {
		if node.incomplete || node.kind == "" {
			continue
		}
		id := scope.nodeID(node)
		ids[node.slot] = id
		state := string(semreg.ResourceCurrent)
		if node.retired {
			state = string(semreg.ResourceRetired)
		}
		result.Nodes = append(result.Nodes, NodeView{Key: scope.nodeKey(node), ID: id, State: state})
	}
	sort.Slice(result.Nodes, func(i, j int) bool {
		if result.Nodes[i].Key.Kind != result.Nodes[j].Key.Kind {
			return result.Nodes[i].Key.Kind < result.Nodes[j].Key.Kind
		}
		return result.Nodes[i].Key.Anchor.Slot < result.Nodes[j].Key.Anchor.Slot
	})
	for _, link := range w.links() {
		view := LinkView{
			Key:      driver.LinkKey{Type: thermalRef(link.relation), From: scope.ref(ids[link.from]), To: scope.ref(ids[link.to])},
			FromSlot: link.from, ToSlot: link.to,
		}
		result.Links = append(result.Links, view)
	}
	result.Facts = w.factViews()
	for _, fact := range result.Facts {
		if fact.Carrier == "notify" {
			result.LastNotified = append(result.LastNotified, fact)
		}
	}
	result.Members = w.memberViews(scope)
	serials, matches, gaps, err := w.claims(scope, ids)
	if err != nil {
		return Result{}, err
	}
	result.Serials, result.Matches = serials, matches
	w.indexTargets()
	routes, err := w.routes(scope, ids)
	if err != nil {
		return Result{}, err
	}
	result.Routes = routes
	result.Gaps = uniqueSorted(append(gaps, w.noteGaps()...))
	return result, nil
}

func (w *world) factViews() []FactView {
	best := map[elementKey]int32{}
	for _, fact := range w.facts {
		if fact.withdrawn {
			continue
		}
		key := elementKey{fact.slot, fact.fact}
		if priority, ok := best[key]; !ok || fact.priority > priority {
			best[key] = fact.priority
		}
	}
	views := make([]FactView, 0, len(w.facts))
	for _, fact := range w.facts {
		views = append(views, factView(fact, best))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Path < views[j].Path })
	return views
}

func factView(fact placedFact, best map[elementKey]int32) FactView {
	view := FactView{
		SubjectSlot: fact.slot, SubjectKind: fact.kind, FactID: fact.fact, Native: fact.native, NativeUnit: fact.unit,
		Availability: string(fact.availability), Freshness: string(fact.freshness), Priority: fact.priority,
		Path: fact.path, Carrier: fact.carrier, Withdrawn: fact.withdrawn, Generation: fact.generation, ObservedUnix: fact.observed,
		Authoritative: !fact.withdrawn && fact.priority == best[elementKey{fact.slot, fact.fact}],
	}
	if fact.text != nil {
		view.Text = *fact.text
	}
	if fact.boolean != nil {
		view.Flagged = true
		view.Flag = *fact.boolean
	}
	if fact.quantity != nil {
		view.Coefficient = fact.quantity.Number.Coefficient
		view.Exponent = fact.quantity.Number.Exponent10
		view.Unit = string(fact.quantity.Unit)
	}
	if fact.symbol != nil {
		view.SymbolNamespace = string(fact.symbol.Namespace)
		view.SymbolToken = fact.symbol.Token
		view.SymbolKnown = fact.symbol.Known
	}
	return view
}

func (w *world) memberViews(scope Scope) []MemberView {
	var views []MemberView
	for slot, locals := range w.extras {
		for local, value := range locals {
			views = append(views, MemberView{Member: driver.Member{
				Key: driver.MemberKey{
					Namespace: driver.NamespaceID(driverKind), Instance: driver.InstanceKey(scope.Instance),
					Node: driver.NodeID(slot), Local: driver.MemberID(local),
				},
				Schema: "native.text", Mode: "read", Scope: "instance",
			}, Value: value})
		}
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Member.Key.Node != views[j].Member.Key.Node {
			return views[i].Member.Key.Node < views[j].Member.Key.Node
		}
		return views[i].Member.Key.Local < views[j].Member.Key.Local
	})
	return views
}

func (w *world) claims(scope Scope, ids map[string]semreg.ResourceID) ([]driver.ManufacturerSerialClaim, []driver.MatchClaim, []string, error) {
	var serials []driver.ManufacturerSerialClaim
	var matches []driver.MatchClaim
	var gaps []string
	slots := make([]string, 0, len(w.nodes))
	for slot := range w.nodes {
		slots = append(slots, slot)
	}
	sort.Strings(slots)
	for _, slot := range slots {
		node := w.nodes[slot]
		if !node.identity || node.incomplete {
			continue
		}
		gaps = append(gaps, identityGaps(node)...)
		if node.manufacturer != "" && node.serial != "" {
			proof, err := proofFor(node.manufacturer+"\n"+node.serial, "device.classification")
			if err != nil {
				return nil, nil, nil, err
			}
			serials = append(serials, driver.ManufacturerSerialClaim{Member: scope.ref(ids[slot]), Manufacturer: node.manufacturer, Serial: node.serial, Proof: []semreg.EvidenceRef{proof}})
		}
		scheme, ok := schemeForToken(node.identityToken)
		if !ok {
			continue
		}
		key, err := identityDigest(scheme, node.identityToken)
		if err != nil {
			return nil, nil, nil, err
		}
		proof, err := proofFor(scheme+"\n"+node.identityToken, "identity.token")
		if err != nil {
			return nil, nil, nil, err
		}
		matches = append(matches, driver.MatchClaim{Member: scope.ref(ids[slot]), Scheme: scheme, Key: key, Proof: []semreg.EvidenceRef{proof}})
	}
	return serials, matches, gaps, nil
}

func identityGaps(node placedNode) []string {
	var gaps []string
	if node.ski != "" {
		if _, ok := schemeForToken(node.ski); !ok {
			gaps = append(gaps, "ship_ski_scheme_unlisted:"+node.device)
		}
	}
	switch {
	case node.manufacturer == "" && node.serial == "":
		gaps = append(gaps, "identification_missing:"+node.device)
	case node.manufacturer == "":
		gaps = append(gaps, "manufacturer_missing:"+node.device)
	case node.serial == "":
		gaps = append(gaps, "serial_missing:"+node.device)
	}
	if node.identityToken != "" {
		if _, ok := schemeForToken(node.identityToken); !ok {
			gaps = append(gaps, "identity_token_unlisted:"+node.device)
		}
	}
	return gaps
}

func (w *world) routableFact(fact placedFact) bool {
	if fact.withdrawn || fact.operation == "" || fact.feature == "" || fact.generation == 0 {
		return false
	}
	// Addressed native Setpoints require limits for this exact observation.
	if fact.operation == roomSetpointOperation && strings.HasPrefix(fact.feature, "setpoint/") {
		return w.currentRoomSetpointLimits(fact) != nil
	}
	return true
}

func (w *world) routes(scope Scope, ids map[string]semreg.ResourceID) ([]driver.SettingRoute, error) {
	var routes []driver.SettingRoute
	paths := make([]string, 0, len(w.facts))
	for path := range w.facts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		fact := w.facts[path]
		if !w.routableFact(fact) {
			continue
		}
		route := settingRoute(scope, ids, fact.device, fact.slot, fact.fact, fact.operation, fact.feature, fact.path, fact.generation)
		if limits := w.currentRoomSetpointLimits(fact); limits != nil {
			route.Limits = copyRoomSetpointLimits(limits)
		}
		routes = append(routes, route)
	}
	for _, command := range w.commands {
		argument := operationArgument(command.operation)
		if command.generation == 0 || ids[command.slot] == "" || argument == "" {
			continue
		}
		route := settingRoute(scope, ids, command.device, command.slot, argument, command.operation, command.feature, command.path, command.generation)
		if command.scoped != nil {
			spec, _ := operationSpec(command.operation)
			if !serviceAdmitted(spec.service, w.nodes[command.slot]) {
				continue
			}
			route.Route.ServiceInstance, route.Route.CapabilityInstance = settingInstances(command.operation, command.slot, command.feature)
			switch command.operation {
			case modifySeriesSlot:
				slot, err := parseDecimal(strconv.FormatUint(*command.scoped.Slot, 10))
				if err != nil {
					return nil, err
				}
				route.For.Key.Dimensions = append([]semreg.Dimension{
					{ID: "energy.dimension.series", Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "energy.dimension.series", Token: "consumption_limit_curve", Known: true}}},
					{ID: "energy.dimension.slot", Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: slot, Unit: "unit.one"}}},
				}, route.For.Key.Dimensions...)
				route.Owner.For = route.For
			case withdrawCurveSlot:
				series, err := seriesIndexDimension(curveSeriesDim, command.scoped.Series)
				if err != nil {
					return nil, err
				}
				route.For.Key.Dimensions = append([]semreg.Dimension{series}, route.For.Key.Dimensions...)
				route.Owner.For = route.For
			}
		}
		routes = append(routes, route)
	}
	return routes, nil
}

func seriesIndexDimension(id semreg.DefinitionID, index uint64) (semreg.Dimension, error) {
	number, err := parseDecimal(strconv.FormatUint(index, 10))
	return semreg.Dimension{ID: id, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: number, Unit: "unit.one"}}}, err
}

func copyRoomSetpointLimits(limits *driver.ValueLimits) *driver.ValueLimits {
	copy := *limits
	min, max := *limits.Min, *limits.Max
	copy.Min, copy.Max = &min, &max
	if limits.Step != nil {
		step := *limits.Step
		copy.Step = &step
	}
	copy.Evidence = append([]semreg.EvidenceRef(nil), limits.Evidence...)
	return &copy
}

func settingInstances(operationID, slot, selector string) (semreg.ServiceInstanceID, semreg.CapabilityInstanceID) {
	parts := []string{operationID, slot}
	if selector != "" {
		parts = append(parts, selector)
	}
	return semreg.ServiceInstanceID(opaqueID("service.", parts...)), semreg.CapabilityInstanceID(opaqueID("capability.", parts...))
}

func settingRoute(scope Scope, ids map[string]semreg.ResourceID, device, slot, elementFact, operationID, feature, path string, generation uint64) driver.SettingRoute {
	sourceID, epoch, _ := deviceBinding(scope, device)
	element := driver.Element{Subject: scope.ref(ids[slot]), Key: factKey(elementFact, ids[slot])}
	producer := scope.ref(ids[deviceSlot(device)])
	source := driver.SourceRef{For: element, Producer: producer, PathKey: path}
	return driver.SettingRoute{
		For: element, Operation: thermalRef(operationID), Owner: source,
		Route: operation.Route{
			CapabilityInstance: semreg.CapabilityInstanceID(opaqueID("capability.", operationID, slot)),
			ServiceInstance:    semreg.ServiceInstanceID(opaqueID("service.", operationID, slot)),
			BindingID:          featureBinding(scope, device, operationID, feature, slot),
			SourceID:           sourceID,
			SourceEpochID:      epoch,
			DriverGeneration:   semreg.Uint64(strconv.FormatUint(generation, 10)),
		},
	}
}

func factKey(id string, subject semreg.ResourceID) semreg.FactKey {
	pack, version := packOf(id)
	dimensions := []semreg.Dimension{}
	if dimension := factDimension(id); dimension != "" && subject != "" {
		text := string(subject)
		dimensions = []semreg.Dimension{{
			ID: semreg.DefinitionID(dimension), Value: semreg.Value{Kind: semreg.ValueText, Text: &text},
		}}
	}
	return semreg.FactKey{
		PackID: semreg.DefinitionID(pack), PackVersion: semreg.SemanticVersion(version),
		FactID: semreg.DefinitionID(id), Dimensions: dimensions,
	}
}

func (w *world) keepWithdrawals(previous []builtLink) {
	w.withdrawn = disappeared(previous, w.links())
}

func disappeared(previous, current []builtLink) []builtLink {
	seen := map[string]struct{}{}
	for _, link := range current {
		seen[linkID(link)] = struct{}{}
	}
	var gone []builtLink
	for _, link := range previous {
		if _, ok := seen[linkID(link)]; !ok {
			gone = append(gone, link)
		}
	}
	sort.Slice(gone, func(i, j int) bool {
		if gone[i].relation != gone[j].relation {
			return gone[i].relation < gone[j].relation
		}
		if gone[i].from != gone[j].from {
			return gone[i].from < gone[j].from
		}
		return gone[i].to < gone[j].to
	})
	return gone
}

func linkID(link builtLink) string {
	return link.relation + "\n" + link.from + "\n" + link.to
}

func (w *world) noteGaps() []string {
	gaps := make([]string, 0, len(w.notes))
	for _, item := range w.notes {
		if item.device == "" {
			gaps = append(gaps, item.text)
			continue
		}
		gaps = append(gaps, item.device+":"+item.text)
	}
	return gaps
}

func uniqueSorted(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	sort.Strings(values)
	out := []string{values[0]}
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func (w *world) admitScopedCommands(remote Remote, commands []scopedCommand) {
	if _, stopped := w.stopped[remote.SKI][remote.Generation]; stopped {
		return
	}
	for _, command := range commands {
		if command.Execute == nil || command.Feature == "" {
			continue
		}
		entity := entityText(command.Entity)
		node, ok := w.liveNode(entitySlot(remote.Device, entity))
		if !ok || node.ski != remote.SKI {
			continue
		}
		owner := entityText(command.Connector)
		if (node.kind != "resource.vehicle" && node.kind != "resource.evse") || owner == "" ||
			(node.kind == "resource.evse" && owner != entity) {
			continue
		}
		connector, ok := w.liveNode(entitySlot(remote.Device, owner) + "/connector")
		if !ok || connector.kind != "resource.connector" || connector.ski != remote.SKI {
			continue
		}

		subject := connector
		switch command.Operation {
		case phaseAllocation, phaseRecommendation:
			if command.Current == nil || command.Current.Unit != "unit.ampere" || command.Current.Validate() != nil ||
				strings.HasPrefix(command.Current.Number.Coefficient, "-") ||
				(command.Phase != "a" && command.Phase != "b" && command.Phase != "c") {
				continue
			}
			subject, ok = w.ensurePhase(remote, connector, command.Phase)
			if !ok {
				continue
			}
		case modifySeriesSlot:
			if command.Slot == nil {
				continue
			}
		case withdrawCurveSlot:
			if node.kind != "resource.vehicle" || command.Slot == nil || command.Observed <= 0 {
				continue
			}
			subject = node
		default:
			continue
		}
		feature := fmt.Sprintf("%d/%s", remote.Generation, command.Feature)
		path := fmt.Sprintf("command/%s/%s/%s", command.Operation, subject.slot, feature)
		w.commands = append(w.commands, commandRoute{
			operation: command.Operation, feature: feature, slot: subject.slot, device: remote.Device, ski: remote.SKI,
			entity: entity, path: path, generation: remote.Generation, scoped: &command,
		})
	}
}

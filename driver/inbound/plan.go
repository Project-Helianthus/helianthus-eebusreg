package inbound

import (
	"errors"
	"fmt"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func resourceKind(entityType string) (string, bool) {
	switch entityType {
	case "HeatingZone":
		return "resource.zone", true
	case "DHWCircuit":
		return "resource.domestic_hot_water", true
	case "HeatingCircuit":
		return "resource.thermal_circuit", true
	case "HVACRoom":
		return "resource.room", true
	default:
		return "", false
	}
}

func priorityOf(rank string) (int32, error) {
	switch rank {
	case "", "producer":
		return PriorityProducer, nil
	case "secondary":
		return PrioritySecondary, nil
	case "relayed":
		return PriorityRelayed, nil
	default:
		return 0, fmt.Errorf("inbound: rank %q is not producer, secondary or relayed", rank)
	}
}

func rankName(rank string) string {
	if rank == "" {
		return "producer"
	}
	return rank
}

func sourcePath(rank, device, entity, fact, phase string) string {
	path := "rank/" + rankName(rank) + "/device/" + device + "/entity/" + entity + "/fact/" + fact
	if phase != "" {
		path += "/phase/" + phase
	}
	return path
}

func (w *world) ingest(remotes []Remote) error {
	for _, remote := range remotes {
		if err := w.ingestRemote(remote); err != nil {
			return err
		}
	}
	return w.equalPriorities()
}

func (w *world) ingestRemote(remote Remote) error {
	if !remote.Ready {
		w.markUnavailable(remote.SKI)
		return nil
	}
	if remote.Device == "" {
		w.note(remote.Device, "missing_identity:device")
		return nil
	}
	w.clearDevice(remote.Device)
	if electricalOnly(remote) {
		return w.ingestElectrical(remote)
	}
	system := w.placeSystem(remote)
	if system.incomplete {
		return nil
	}
	w.identityMembers(system)
	w.clearElectricalIdentity(remote.Device, system.slot)
	heating, electrical := splitEntities(remote)
	updated := map[string]struct{}{}
	if err := w.ingestHeating(heating, updated); err != nil {
		return err
	}
	if err := w.ingestElectricalEntities(electrical, updated); err != nil {
		return err
	}
	w.omitAbsent(remote.SKI, updated)
	w.admitCommands(remote)
	return nil
}

func (w *world) clearElectricalIdentity(device, system string) {
	for slot, node := range w.nodes {
		if node.device == device && slot != system && node.identity {
			node.identity = false
			w.nodes[slot] = node
		}
	}
}

func splitEntities(remote Remote) (Remote, Remote) {
	heating, electrical := remote, remote
	heating.Entities, electrical.Entities = nil, nil
	for _, entity := range remote.Entities {
		switch electricalEntityType(entity) {
		case "GridConnectionPointOfPremises":
			entity.Readings = slices.Clone(entity.Readings)
			for index := range entity.Readings {
				if entity.Readings[index].Field == "powerLimitationFactor" {
					entity.Readings[index].WithdrawOnStop = true
				}
			}
			electrical.Entities = append(electrical.Entities, entity)
		case "HeatPumpAppliance", "Inverter", "PVSystem", "Battery", "BatterySystem", "EVSE", "EV":
			electrical.Entities = append(electrical.Entities, entity)
		default:
			if monitoredUnit(entity) {
				electrical.Entities = append(electrical.Entities, entity)
			} else {
				heating.Entities = append(heating.Entities, entity)
			}
		}
	}
	return heating, electrical
}

func monitoredUnit(entity Entity) bool {
	entityType := electricalEntityType(entity)
	if _, heating := resourceKind(entityType); heating || entityType == "TemperatureSensor" || len(entity.Readings) == 0 {
		return false
	}
	if _, _, known := electricalKind(entityType); known {
		return false
	}
	for _, reading := range entity.Readings {
		if _, electrical := findElectricalRow(entityType, reading.Field); !electrical {
			return false
		}
	}
	return true
}

func (w *world) ingestHeating(remote Remote, updated map[string]struct{}) error {
	for _, entity := range remote.Entities {
		placed, ok := w.placeEntity(remote, entity)
		if !ok {
			continue
		}
		if placed.name != "" && placed.kind == "resource.zone" {
			w.extra(placed.slot, "zone_name", placed.name)
		}
		for _, reading := range entity.Readings {
			if err := w.ingestReading(remote, entity.Type, entityText(entity.Address), reading, updated); err != nil {
				return err
			}
		}
	}
	for _, reading := range remote.Readings {
		if err := w.ingestReading(remote, "", "", reading, updated); err != nil {
			return err
		}
	}
	w.noteUnresolved(remote.Device)
	w.noteUnpublishableRelations(remote.Device)
	return nil
}

func (w *world) placeSystem(remote Remote) placedNode {
	node := placedNode{
		kind: "resource.thermal_system", slot: deviceSlot(remote.Device), device: remote.Device,
		entityType: "device", ski: remote.SKI, brand: remote.Brand, vendor: remote.Vendor,
		manufacturer: trim(remote.Manufacturer), serial: trim(remote.Serial), identityToken: trim(remote.IdentityToken),
		identity: true, generation: remote.Generation,
	}
	if len(node.slot) > 128 {
		node.incomplete = true
		node.missing = "slot"
		w.note(remote.Device, "missing_identity:slot")
	}
	w.nodes[node.slot] = node
	return node
}

func (w *world) identityMembers(system placedNode) {
	if system.ski != "" {
		w.extra(system.slot, "ship_ski", system.ski)
	}
	if system.brand != "" {
		w.extra(system.slot, "gateway_brand", system.brand)
	}
	if system.vendor != "" {
		w.extra(system.slot, "gateway_vendor", system.vendor)
	}
}

func (w *world) placeEntity(remote Remote, entity Entity) (placedNode, bool) {
	text := entityText(entity.Address)
	if text == "" {
		slot := "missing/" + remote.Device + "/" + entity.Type
		w.nodes[slot] = placedNode{slot: slot, device: remote.Device, entityType: entity.Type, ski: remote.SKI, incomplete: true, missing: "entity"}
		w.extra(slot, "missing_identity", "entity")
		w.note(remote.Device, "missing_identity:"+slot)
		return placedNode{}, false
	}
	kind, ok := resourceKind(entity.Type)
	if !ok {
		if entity.Type != "TemperatureSensor" {
			w.note(remote.Device, "entity_type:"+entity.Type)
			return placedNode{}, false
		}
		return placedNode{device: remote.Device, entity: text, entityType: entity.Type, ski: remote.SKI}, true
	}
	node := placedNode{
		kind: kind, slot: entitySlot(remote.Device, text), device: remote.Device, entity: text,
		entityType: entity.Type, parent: entityText(entity.Parent), ski: remote.SKI, name: entity.Name, generation: remote.Generation,
	}
	if len(node.slot) > 128 {
		node.incomplete = true
		node.missing = "slot"
		w.nodes[node.slot] = node
		w.note(remote.Device, "missing_identity:"+node.slot)
		return placedNode{}, false
	}
	w.nodes[node.slot] = node
	return node, true
}

func (w *world) noteUnresolved(device string) {
	for _, node := range w.nodes {
		if node.device != device || node.incomplete || node.parent == "" {
			continue
		}
		if _, ok := w.nodes[entitySlot(device, node.parent)]; !ok {
			w.note(device, "parent_unresolved:"+node.entity)
		}
	}
}

func (w *world) markUnavailable(ski string) {
	current := w.pairings[ski]
	for path, fact := range w.facts {
		if fact.ski != ski || fact.withdrawn || (current.generation != 0 && fact.generation != current.generation) {
			continue
		}
		if fact.withdrawOnAbsence {
			w.facts[path] = withdrawFact(fact)
			continue
		}
		if fact.availability == semreg.AvailabilityUnavailable {
			continue
		}
		fact.availability = semreg.AvailabilityUnavailable
		fact.revision++
		w.facts[path] = fact
	}
	w.dropPeerMembers(ski, current.generation)
}

func (w *world) dropPeerMembers(ski string, generation uint64) {
	for slot, node := range w.nodes {
		if node.ski != ski || (generation != 0 && node.generation != generation) {
			continue
		}
		for _, local := range []string{"gateway_brand", "gateway_vendor", "zone_name", "mode_changeable", "power_total", "frequency", "energy_produced", "energy_consumed"} {
			delete(w.extras[slot], local)
		}
	}
}

func (w *world) omitAbsent(ski string, updated map[string]struct{}) {
	for path, fact := range w.facts {
		if fact.ski != ski || fact.withdrawn {
			continue
		}
		if _, seen := updated[path]; seen {
			continue
		}
		if _, stopped := w.stopped[ski][fact.generation]; stopped {
			continue
		}
		if fact.withdrawOnAbsence {
			w.facts[path] = withdrawFact(fact)
			continue
		}
		if fact.availability == semreg.AvailabilityUnavailable {
			continue
		}
		fact.availability = semreg.AvailabilityUnavailable
		fact.revision++
		w.facts[path] = fact
	}
}

func (w *world) stop(ski string, generation uint64) {
	if w.stopped[ski] == nil {
		w.stopped[ski] = map[uint64]struct{}{}
	}
	w.stopped[ski][generation] = struct{}{}
	for path, fact := range w.facts {
		if fact.ski != ski || fact.generation != generation || fact.withdrawn {
			continue
		}
		if fact.withdrawOnStop {
			w.facts[path] = withdrawFact(fact)
			continue
		}
		if fact.freshness == semreg.FreshnessStale {
			continue
		}
		fact.freshness = semreg.FreshnessStale
		fact.revision++
		w.facts[path] = fact
	}
	w.dropPeerMembers(ski, generation)
}

func (w *world) revoke(ski string) {
	w.revoked[ski] = struct{}{}
	if current, ok := w.pairings[ski]; ok {
		w.retiredPairings[peerLineage{ski, current.lineage}] = struct{}{}
	}
	for path, fact := range w.facts {
		if fact.ski != ski || fact.withdrawn {
			continue
		}
		w.facts[path] = withdrawFact(fact)
	}
	w.dropPeerMembers(ski, 0)
	w.dropRemote(ski)
}

func withdrawFact(fact placedFact) placedFact {
	fact.withdrawn = true
	fact.availability = semreg.AvailabilityWithdrawn
	fact.revision++
	return fact
}

type elementKey struct {
	slot string
	fact string
}

type rankedElement struct {
	elementKey
	priority int32
}

func (w *world) equalPriorities() error {
	seen := map[rankedElement]placedFact{}
	for _, fact := range w.facts {
		if fact.withdrawn {
			continue
		}
		key := rankedElement{elementKey{fact.slot, fact.fact}, fact.priority}
		previous, ok := seen[key]
		if !ok {
			seen[key] = fact
			continue
		}
		previousCurrent, current := currentFact(previous), currentFact(fact)
		if previous.ski == "" || previous.ski != fact.ski || previousCurrent == current {
			return errors.New("inbound: two sources of one element declare the same priority")
		}
		if current {
			previous, fact = fact, previous
		}
		if previous.generation < fact.generation {
			return errors.New("inbound: a predecessor cannot replace a newer source")
		}
		seen[key] = previous
		w.facts[fact.path] = withdrawFact(fact)
	}
	return nil
}

func currentFact(fact placedFact) bool {
	return fact.availability == semreg.AvailabilityAvailable && fact.freshness != semreg.FreshnessStale
}

func trim(value string) string {
	start, end := 0, len(value)
	for start < end && (value[start] == ' ' || value[start] == '\t') {
		start++
	}
	for end > start && (value[end-1] == ' ' || value[end-1] == '\t') {
		end--
	}
	return value[start:end]
}

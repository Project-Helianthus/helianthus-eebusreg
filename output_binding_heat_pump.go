package eebusruntime

import (
	"errors"
	"slices"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/heating"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type heatPumpLimitWrite = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type heatPumpLimitFeed interface {
	HeatPumpLimitFor(string) (operations.Capture, heatPumpLimitWrite)
}

func (b *OutputBinding) serveHeatPump(resource string, overlapping bool) error {
	if err := b.installThermalEntity(resource, familyHeatPump); err != nil {
		return err
	}
	node, ok := b.node.(*eebusfacade.OutputNode)
	if !ok {
		return nil
	}
	entity := b.byResource[resource]
	entity.render = func() error {
		owner := struct {
			Snapshot       semreg.Snapshot
			Resource       string
			PeerWrite      func(semreg.Snapshot, string, semreg.DefinitionRef, []semreg.TypedField, string, string) (bool, string)
			PeerLimitWrite func(semreg.DefinitionRef, []semreg.TypedField, string, string, time.Time) bool
		}{Resource: resource}
		if feed, ok := b.retainedSession().operations.(heatPumpLimitFeed); ok && !overlapping {
			capture, write := feed.HeatPumpLimitFor(resource)
			owner.Snapshot = capture.Snapshot
			if write != nil {
				owner.PeerLimitWrite = func(ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string, deadline time.Time) bool {
					outcome, err := write(ref, args, operations.Budget{Absolute: deadline, Timeout: time.Until(deadline)}, actor, scenario)
					return err == nil && outcome.Reply == operations.ReplyACK
				}
			}
		}
		loss, err := heating.Serve(node, entity.address, nil, owner)
		delete(b.gaps, resource)
		b.recordGaps(resource, loss)
		return err
	}
	b.byResource[resource] = entity
	return entity.render()
}

// MonitoringLoss returns the missing elements, scenarios and server features
// recorded when the binding last applied the resource's use cases.
func (b *OutputBinding) MonitoringLoss(resourceID string) []string {
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	if b.liveNodeLocked() == nil {
		return nil
	}
	return slices.Clone(b.gaps[resourceID])
}

func (b *OutputBinding) recordGaps(resourceID string, loss []string) {
	if len(loss) == 0 {
		return
	}
	if b.gaps == nil {
		b.gaps = map[string][]string{}
	}
	b.gaps[resourceID] = append([]string(nil), loss...)
}

const (
	familyHeatPump                 = "heat pump"
	familyOutdoorTemperature       = "outdoor temperature"
	familyTerminalUnitTemperature  = "terminal unit temperature"
	familyHeatGeneratorTemperature = "heat generator temperature"
	terminalUnitTypeElement        = "thermal.configuration.ac_type"
)

var sensorTemperatureElements = map[string]string{
	familyOutdoorTemperature:       "thermal.measurement.outdoor_air_temperature",
	familyTerminalUnitTemperature:  "thermal.measurement.terminal_unit_air_temperature",
	familyHeatGeneratorTemperature: "thermal.measurement.heat_generator_flow_temperature",
}

// thermalSubjectKey addresses the family whose entity was last installed for a
// resource. A resource identifier holds no space, so the key names no resource.
// The record outlives a withdrawal, as the stored address does.
func thermalSubjectKey(resource string) string { return "subject of " + resource }

func (b *OutputBinding) installedFamily(resource string) string {
	return b.byResource[thermalSubjectKey(resource)].kind
}

func terminalUnitFamily(family string) bool {
	return family == familyHeatPump || family == familyTerminalUnitTemperature
}

// admitThermalEntity prepares the entity of a resource for a result of a sensor
// or heat pump family. A terminal unit may change between its heat pump and its
// sensor. An unread classification or a reading retirement leaves the installed
// terminal unit family in place. Outdoor, heat generator and terminal unit
// entities stay with their subjects after withdrawal. ensureEntity reports any
// merge, and Apply reports any prohibition.
func (b *OutputBinding) admitThermalEntity(result LensResult) bool {
	installed := b.installedFamily(result.ResourceID)
	if installed == "" || installed == result.Family || b.prohibitedDeviceType(result) != nil {
		return true
	}
	if !terminalUnitFamily(installed) || !terminalUnitFamily(result.Family) {
		// ensureEntity refuses an entity without a kind before it changes the node.
		b.requestKind(result.ResourceID, "")
		return true
	}
	if result.ReadingsOnly || !b.byResource[result.ResourceID].withdrawn && slices.Contains(result.MissingElements, terminalUnitTypeElement) {
		return false
	}
	b.requestKind(result.ResourceID, outputEntityKinds[result.Family])
	return true
}

// requestKind sets the kind that ensureEntity compares for the current result.
// The node still has the installed entity, so its render stays with the record.
func (b *OutputBinding) requestKind(resource, kind string) {
	entity, record := b.byResource[resource], b.byResource[thermalSubjectKey(resource)]
	record.render = entity.render
	entity.kind, entity.render = kind, nil
	b.byResource[resource], b.byResource[thermalSubjectKey(resource)] = entity, record
}

// settleThermalEntities returns every entity to its installed kind when the
// result that requested another one did not install it.
func (b *OutputBinding) settleThermalEntities() {
	for _, resource := range b.order {
		record, installed := b.byResource[thermalSubjectKey(resource)]
		entity := b.byResource[resource]
		if !installed || entity.kind == outputEntityKinds[record.kind] {
			continue
		}
		entity.kind = outputEntityKinds[record.kind]
		if !entity.withdrawn {
			entity.render = record.render
		}
		b.byResource[resource] = entity
	}
}

// installThermalEntity puts the entity of the family on the node and records the
// family. Readings of another family do not pass to the new entity.
func (b *OutputBinding) installThermalEntity(resource, family string) error {
	if terminalUnitFamily(family) {
		if err := b.presentTerminalUnit(resource); err != nil {
			return err
		}
	}
	if b.installedFamily(resource) != family {
		entity := b.byResource[resource]
		entity.heatingFacts = nil
		b.byResource[resource] = entity
		b.byResource[thermalSubjectKey(resource)] = boundEntity{kind: family, withdrawn: true}
	}
	return nil
}

// presentTerminalUnit replaces the entity on the node when it is not of the
// wanted kind. The stored address stays. The node accepts an entity that it has
// already and refuses another kind at the same address.
func (b *OutputBinding) presentTerminalUnit(resource string) error {
	entity := b.byResource[resource]
	if b.node.AddEntity(entity.kind, entity.address, b.byResource[entity.parent].address) == nil {
		return nil
	}
	if b.removeEntity(b.node, resource) != nil {
		return errExistingNode
	}
	delete(b.gaps, resource)
	return b.addEntity(resource, entity)
}

// endReclassifiedHeatPump removes the heat pump of a terminal unit that is
// classified as another type while its temperature is unknown. Such a result
// names the unit only as the parent. The address stays reserved. A failed lookup
// or removal keeps the heat pump for the next result.
func (b *OutputBinding) endReclassifiedHeatPump(result LensResult) {
	if result.Family != familyTerminalUnitTemperature || b.prohibitedDeviceType(result) != nil || b.liveNodeLocked() == nil {
		return
	}
	resource := result.ParentResourceID
	entity := b.byResource[resource]
	if b.installedFamily(resource) != familyHeatPump || entity.withdrawn || b.removeEntity(b.node, resource) != nil {
		return
	}
	b.byResource[resource] = boundEntity{kind: entity.kind, address: entity.address, parent: entity.parent, withdrawn: true}
	delete(b.gaps, resource)
}

type heatingTemperatureFact = struct {
	Element   string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

func publishesHeatingTemperature(family string) bool {
	switch family {
	case "room", "dhw", familyOutdoorTemperature, familyTerminalUnitTemperature, familyHeatGeneratorTemperature:
		return true
	}
	return false
}

func (b *OutputBinding) serveHeatingTemperature(result LensResult) error {
	if err := b.installThermalEntity(result.ResourceID, result.Family); err != nil {
		return err
	}
	update := slices.Clone(result.Facts)
	for _, element := range result.MissingElements {
		update = append(update, LensFact{Element: element})
	}
	if element := sensorTemperatureElements[result.Family]; element != "" {
		update = slices.DeleteFunc(update, func(item LensFact) bool { return item.Element != element })
	}
	entity := b.byResource[result.ResourceID]
	entity.heatingFacts = retainScopedFacts(entity.heatingFacts, update)
	var stamp *eebusfacade.DHWOverrunObservation
	if feed, ok := b.retainedSession().operations.(interface {
		DHWOverrunFor(string) any
	}); ok && result.Family == "dhw" {
		stamp, _ = feed.DHWOverrunFor(result.ResourceID).(*eebusfacade.DHWOverrunObservation)
	}
	completion := entity.observeDHWOverrun(result, stamp)
	facts := make([]heatingTemperatureFact, 0, len(entity.heatingFacts))
	for _, item := range entity.heatingFacts {
		if item.Element == dhwOverrunElement && item.Quality.Freshness != "fresh" {
			continue
		}
		facts = append(facts, heatingTemperatureFact{
			Element: item.Element, Value: lensFactValue(item),
			Assertion: semreg.AssertionKind(item.Quality.Assertion),
		})
	}
	roomWrites := b.roomModeWrites(result)
	render := func(notifyCompletion bool) error {
		loss, err := heating.ServeTemperature(b.node, entity.address, facts)
		var modeLoss []string
		var modeErr error
		switch result.Family {
		case "room":
			modeLoss, modeErr = heating.ServeRoomModes(b.node, entity.address, facts, roomWrites)
		case "dhw":
			controls := b.dhwControls(result, roomWrites["thermal.mode.dhw"])
			modeLoss, modeErr = heating.ServeDHWSystemFunction(b.node, entity.address, facts, controls, notifyCompletion)
		}
		if result.Family == "room" || result.Family == "dhw" {
			setpointLoss, setpointErr := b.serveRoomSetpoints(result.ResourceID, entity.address, result.Overlapping)
			modeLoss = append(modeLoss, setpointLoss...)
			modeErr = errors.Join(modeErr, setpointErr)
		}
		loss = append(loss, modeLoss...)
		err = errors.Join(err, modeErr)
		delete(b.gaps, result.ResourceID)
		b.recordGaps(result.ResourceID, loss)
		return err
	}
	entity.render = func() error { return render(false) }
	b.byResource[result.ResourceID] = entity
	return render(completion)
}

func (b *OutputBinding) serveRoomSetpoints(resource, address string, overlapping bool) ([]string, error) {
	var cut any
	if feed, ok := b.retainedSession().operations.(interface{ RoomSetpointsFor(string) any }); ok && !overlapping {
		cut = feed.RoomSetpointsFor(resource)
	}
	return heating.ServeRoomSetpoints(b.node, address, cut)
}

const dhwOverrunElement = "thermal.dhw.one_time_overrun"

type dhwOverrunLineage struct {
	Binding    string
	Epoch      string
	Generation string
	Candidate  string
	Revision   string
	ClockEpoch string
	Symbol     string
	ReceiptNS  uint64
	Live       bool
}

type dhwOverrunState struct {
	observation dhwOverrunLineage
	finished    bool
}

func (entity *boundEntity) observeDHWOverrun(result LensResult, stamp *eebusfacade.DHWOverrunObservation) bool {
	if result.Family != "dhw" {
		return false
	}
	if slices.Contains(result.MissingElements, dhwOverrunElement) {
		entity.dhwOverrun = nil
		return false
	}
	matches := func(fact LensFact) bool { return fact.Element == dhwOverrunElement }
	index := slices.IndexFunc(result.Facts, matches)
	if index < 0 {
		return false
	}
	fact := result.Facts[index]
	if slices.ContainsFunc(result.Facts[index+1:], matches) || stamp == nil ||
		fact.Quality.Assertion != "observed" || fact.Quality.Freshness != "fresh" || fact.Value.Kind != "symbol" || fact.Value.Symbol != stamp.Symbol {
		entity.dhwOverrun = nil
		return false
	}
	current := dhwOverrunLineage(*stamp)
	finished := fact.Value.Symbol == "finished"
	previous := entity.dhwOverrun
	entity.dhwOverrun = &dhwOverrunState{observation: current, finished: finished}
	return finished && current.Live && previous != nil && !previous.finished &&
		newDHWOverrunObservation(previous.observation, current)
}

func newDHWOverrunObservation(previous, current dhwOverrunLineage) bool {
	return current.Binding == previous.Binding && current.Epoch == previous.Epoch &&
		current.Generation == previous.Generation && current.ClockEpoch == previous.ClockEpoch &&
		current.ReceiptNS > previous.ReceiptNS &&
		(current.Candidate != previous.Candidate || current.Revision != previous.Revision)
}

type roomModeWrite = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

func (b *OutputBinding) roomModeWrites(result LensResult) map[string]roomModeWrite {
	if (result.Family != "room" && result.Family != "dhw") || result.Overlapping {
		return nil
	}
	feed, ok := b.retainedSession().operations.(interface {
		RoomModeFor(string, string) roomModeWrite
	})
	if !ok {
		return nil
	}
	writes := make(map[string]roomModeWrite, 2)
	for _, element := range []string{"thermal.room.mode_zone", "thermal.room.mode_zone_cooling", "thermal.mode.dhw"} {
		if hasCurrentRoomModes(result.Facts, element) {
			if writer := feed.RoomModeFor(result.ResourceID, element); writer != nil {
				writes[element] = writer
			}
		}
	}
	return writes
}

func (b *OutputBinding) dhwControls(result LensResult, mode roomModeWrite) heating.DHWControls {
	controls := heating.DHWControls{Mode: mode}
	if result.Overlapping {
		return controls
	}
	if feed, ok := b.retainedSession().operations.(interface {
		DHWOverrunWriteFor(string, semreg.DefinitionID) roomModeWrite
	}); ok {
		controls.StartLoading = feed.DHWOverrunWriteFor(result.ResourceID, "thermal.dhw.operation_start_one_time_overrun")
		controls.StopLoading = feed.DHWOverrunWriteFor(result.ResourceID, "thermal.dhw.operation_stop_one_time_overrun")
	}
	return controls
}

func hasCurrentRoomModes(facts []LensFact, element string) bool {
	var observed, supported int
	for _, item := range facts {
		if item.Quality.Freshness != "fresh" {
			continue
		}
		switch item.Element {
		case element:
			if item.Quality.Assertion == "observed" {
				observed++
			}
		case element + "_supported":
			supported++
		}
	}
	return observed == 1 && supported == 1
}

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
	node, ok := b.node.(*eebusfacade.OutputNode)
	if !ok {
		return nil
	}
	if err := b.presentTerminalUnit(resource); err != nil {
		return err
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
	familyTerminalUnitTemperature  = "terminal unit temperature"
	familyHeatGeneratorTemperature = "heat generator temperature"
	terminalUnitTypeElement        = "thermal.configuration.ac_type"
	terminalUnitAirElement         = "thermal.measurement.terminal_unit_air_temperature"
)

// sensorFamilyElements names the reading of each family on a temperature sensor.
var sensorFamilyElements = map[string]string{
	"outdoor temperature":          "thermal.measurement.outdoor_air_temperature",
	familyTerminalUnitTemperature:  terminalUnitAirElement,
	familyHeatGeneratorTemperature: "thermal.measurement.heat_generator_flow_temperature",
}

// admitTerminalUnit lets a terminal unit change between its heat pump and its
// sensor entity when its classification changes. It changes only the wanted kind:
// Apply has not checked the live node yet, and presentTerminalUnit replaces the
// entity after that check. A result that does not know the classification leaves
// an existing heat pump in place. A prohibited replacement changes nothing, and
// Apply reports the prohibition. An entity of any other resource stays, and
// ensureEntity reports the merge.
func (b *OutputBinding) admitTerminalUnit(result LensResult) bool {
	entity, known := b.byResource[result.ResourceID]
	kind := outputEntityKinds[result.Family]
	if !known || entity.kind == kind || !entity.presentsTerminalUnit() || b.prohibitedDeviceType(result) != nil {
		return true
	}
	if !entity.withdrawn && slices.Contains(result.MissingElements, terminalUnitTypeElement) {
		return false
	}
	entity.kind, entity.render = kind, nil
	if result.Family == familyTerminalUnitTemperature {
		// The sensor stays known as the one of a terminal unit until it is served.
		entity.heatingFacts = []LensFact{{Element: terminalUnitAirElement}}
	}
	b.byResource[result.ResourceID] = entity
	return true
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
	entity.heatingFacts = nil
	return b.addEntity(resource, entity)
}

// presentsTerminalUnit reports whether the entity is the heat pump or the sensor
// of a terminal unit. Outdoor and heat generator readings use the same sensor
// kind, so a served sensor is known by its element. A withdrawn one has no facts.
func (entity boundEntity) presentsTerminalUnit() bool {
	switch entity.kind {
	case outputEntityKinds[familyHeatPump]:
		return true
	case outputEntityKinds[familyTerminalUnitTemperature]:
		return entity.withdrawn || entity.holdsReading(terminalUnitAirElement)
	}
	return false
}

func (entity boundEntity) holdsReading(element string) bool {
	return slices.ContainsFunc(entity.heatingFacts, func(fact LensFact) bool { return fact.Element == element })
}

// presentsOtherSensor reports whether the entity is the temperature sensor of
// another family than the given one.
func (entity boundEntity) presentsOtherSensor(family string) bool {
	if sensorFamilyElements[family] == "" {
		return false
	}
	for other, element := range sensorFamilyElements {
		if other != family && entity.holdsReading(element) {
			return true
		}
	}
	return false
}

type heatingTemperatureFact = struct {
	Element   string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

func publishesHeatingTemperature(family string) bool {
	switch family {
	case "room", "dhw", "outdoor temperature", familyTerminalUnitTemperature, familyHeatGeneratorTemperature:
		return true
	}
	return false
}

func (b *OutputBinding) serveHeatingTemperature(result LensResult) error {
	if b.byResource[result.ResourceID].presentsOtherSensor(result.Family) {
		return errMergedResources
	}
	if result.Family == familyTerminalUnitTemperature {
		if err := b.presentTerminalUnit(result.ResourceID); err != nil {
			return err
		}
	}
	update := slices.Clone(result.Facts)
	for _, element := range result.MissingElements {
		update = append(update, LensFact{Element: element})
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

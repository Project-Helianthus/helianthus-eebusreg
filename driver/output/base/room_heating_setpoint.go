package base

import (
	"reflect"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const (
	roomHeatingDimension  = "thermal.dimension.heating_setpoint"
	roomHeatingValue      = "thermal.room.setpoint_heating_value"
	roomHeatingMinimum    = "thermal.room.setpoint_heating_minimum"
	roomHeatingMaximum    = "thermal.room.setpoint_heating_maximum"
	roomHeatingStep       = "thermal.room.setpoint_heating_step"
	roomHeatingModes      = "thermal.room.setpoint_heating_modes"
	roomHeatingComplete   = "thermal.room.setpoint_heating_relation_complete"
	roomHeatingSelector   = "thermal.room.key_heating_setpoint"
	roomHeatingOperation  = "thermal.room.operation_set_heating_setpoint"
	roomHeatingCapability = "thermal.room.capability_set_heating_setpoint"
)

type roomHeatingRecord struct {
	key   semreg.FactKey
	id    semreg.Value
	facts map[semreg.DefinitionID]*semreg.FactCandidate
}

type roomHeatingObservations struct {
	complete *semreg.FactCandidate
	records  map[semreg.Decimal]*roomHeatingRecord
}

type admittedRoomHeating struct {
	records   []eebusfacade.RoomHeatingSetpoint
	supported []string
}

func (cut *preparedCut) retainRoomHeating(item draft) {
	if item.kind != "resource.room" {
		return
	}
	if cut.roomHeating == nil {
		cut.roomHeating = make(map[string]roomHeatingObservations)
	}
	cut.roomHeating[item.id] = readRoomHeatingObservations(item.facts)
}

func readRoomHeatingObservations(facts []graph.LensFact) roomHeatingObservations {
	result := roomHeatingObservations{records: map[semreg.Decimal]*roomHeatingRecord{}}
	for _, fact := range facts {
		key := fact.Key
		if key.PackID != "helianthus.pack.thermal" || key.PackVersion != "1.0.0" {
			continue
		}
		candidate := freshRoomHeatingCandidate(fact)
		if key.FactID == roomHeatingComplete {
			result.complete = candidate
			continue
		}
		switch key.FactID {
		case roomHeatingValue, roomHeatingMinimum, roomHeatingMaximum, roomHeatingStep, roomHeatingModes:
		default:
			continue
		}
		if len(key.Dimensions) != 2 || key.Dimensions[0].ID != roomHeatingDimension {
			continue
		}
		id := key.Dimensions[0].Value
		if id.Kind != semreg.ValueQuantity || id.Quantity == nil {
			continue
		}
		record := result.records[id.Quantity.Number]
		if record == nil {
			setting := key
			setting.FactID = roomHeatingValue
			record = &roomHeatingRecord{key: setting, id: id, facts: map[semreg.DefinitionID]*semreg.FactCandidate{}}
			result.records[id.Quantity.Number] = record
		}
		record.facts[key.FactID] = candidate
	}
	return result
}

func freshRoomHeatingCandidate(fact graph.LensFact) *semreg.FactCandidate {
	candidate := promotedCandidate(fact)
	if candidate == nil || candidate.Quality.Validity != semreg.ValidityGood ||
		candidate.Quality.Assertion != semreg.AssertionObserved {
		return nil
	}
	if len(fact.Evaluation) == 0 {
		if candidate.Quality.Freshness == semreg.FreshnessFresh && candidate.Quality.Availability == semreg.AvailabilityAvailable {
			return candidate
		}
		return nil
	}
	state, ok := evaluationFor(fact.Evaluation, candidate.CandidateID)
	if !ok || state.CandidateRevision != candidate.Revision || state.Freshness != semreg.FreshnessFresh ||
		state.EffectiveAvailability != semreg.AvailabilityAvailable {
		return nil
	}
	return candidate
}

func heatingSetpointOwnedBy(fact *semreg.FactCandidate, route operation.Route) bool {
	return fact != nil && fact.BindingID != nil && *fact.BindingID == route.BindingID &&
		fact.SourceEpochID != nil && *fact.SourceEpochID == route.SourceEpochID &&
		fact.DriverGeneration != nil && *fact.DriverGeneration == route.DriverGeneration &&
		fact.Origin.SourceID != nil && *fact.Origin.SourceID == route.SourceID
}

func heatingSetpointRoute(capture operations.Capture, resource string, key semreg.FactKey, routes []semdriver.SettingRoute) (semdriver.SettingRoute, bool) {
	pack := semreg.PackRef{ID: key.PackID, Version: key.PackVersion}
	operationRef := semreg.DefinitionRef{Pack: pack, Version: key.PackVersion, ID: roomHeatingOperation}
	capability := semreg.DefinitionRef{Pack: pack, Version: key.PackVersion, ID: roomHeatingCapability}
	var picked semdriver.SettingRoute
	count := 0
	for _, route := range routes {
		if route.Operation != operationRef || string(route.For.Subject.ID) != resource ||
			!reflect.DeepEqual(route.For.Key, key) || route.Validate() != nil ||
			!capture.MatchesSettingRoute(capability, resource, route.Route) {
			continue
		}
		picked = route
		count++
	}
	return picked, count == 1
}

func roomRecordForOwner(record *roomHeatingRecord, route semdriver.SettingRoute) (eebusfacade.RoomHeatingSetpoint, bool) {
	for _, id := range []semreg.DefinitionID{roomHeatingValue, roomHeatingMinimum, roomHeatingMaximum, roomHeatingModes} {
		if !heatingSetpointOwnedBy(record.facts[id], route.Route) {
			return eebusfacade.RoomHeatingSetpoint{}, false
		}
	}
	result := eebusfacade.RoomHeatingSetpoint{
		Selector: record.id, Value: *record.facts[roomHeatingValue].Value,
		Minimum: *record.facts[roomHeatingMinimum].Value, Maximum: *record.facts[roomHeatingMaximum].Value,
	}
	if candidate, exists := record.facts[roomHeatingStep]; exists {
		if !heatingSetpointOwnedBy(candidate, route.Route) {
			return eebusfacade.RoomHeatingSetpoint{}, false
		}
		result.Step = *candidate.Value
	}
	limits := route.Limits
	if limits == nil || limits.Origin != semdriver.LimitDeviceQuery ||
		!reflect.DeepEqual(limits.Min, result.Minimum.Quantity) ||
		!reflect.DeepEqual(limits.Max, result.Maximum.Quantity) ||
		!reflect.DeepEqual(limits.Step, result.Step.Quantity) {
		return eebusfacade.RoomHeatingSetpoint{}, false
	}
	for _, mode := range record.facts[roomHeatingModes].Value.Symbols {
		if !mode.Known || mode.Namespace != roomHeatingModes {
			return eebusfacade.RoomHeatingSetpoint{}, false
		}
		result.Modes = append(result.Modes, mode.Token)
	}
	return result, true
}

func admittedRoomHeatingSetpoints(routes []semdriver.SettingRoute, captures map[string]operations.Capture,
	results []eebusruntime.LensResult, observations map[string]roomHeatingObservations,
) map[string]admittedRoomHeating {
	admitted := map[string]admittedRoomHeating{}
	for _, result := range results {
		if result.Family != "room" || !result.RuntimeEnabled || !result.LensAdmitted || result.Overlapping {
			continue
		}
		observed, found := observations[result.ResourceID]
		capture, retained := captures[result.ResourceID]
		if !found || (len(observed.records) == 0 && observed.complete == nil) {
			continue
		}
		// A room with partial evidence is retained for loss reporting without a writer.
		admitted[result.ResourceID] = admittedRoomHeating{}
		if !retained || observed.complete == nil || observed.complete.Value.Boolean == nil || !*observed.complete.Value.Boolean {
			continue
		}
		room := admittedRoomHeating{supported: currentRoomModes(result.Facts, "thermal.room.mode_zone")}
		for _, record := range observed.records {
			route, exists := heatingSetpointRoute(capture, result.ResourceID, record.key, routes)
			if !exists || !heatingSetpointOwnedBy(observed.complete, route.Route) {
				break
			}
			value, available := roomRecordForOwner(record, route)
			if !available {
				break
			}
			room.records = append(room.records, value)
		}
		if len(room.records) > 0 && len(room.records) == len(observed.records) && len(room.supported) >= 2 {
			admitted[result.ResourceID] = room
		}
	}
	return admitted
}

func (s retainedOutputSession) RoomHeatingSetpointsFor(resource string) (any, []string,
	func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error), bool,
) {
	current := s.current.Load()
	if current == nil {
		return nil, nil, nil, false
	}
	room, found := current.roomHeating[resource]
	if len(room.records) == 0 {
		return nil, nil, nil, found
	}
	_, _, write := s.settingFrom(current, resource)
	if write == nil {
		return nil, nil, nil, found
	}
	return room.records, room.supported, func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		return write(s.ctx, ref, args, budget, actor, scenario)
	}, found
}

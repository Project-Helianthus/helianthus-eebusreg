package base

import (
	"reflect"
	"slices"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const (
	roomHeatingDimension = "thermal.dimension.heating_setpoint"
	roomCoolingDimension = "thermal.dimension.cooling_setpoint"
	roomScalarElement    = "thermal.room.setpoint_temperature_setpoint"
)

var roomScalarFields = roomSetpointFields{
	operation:  "thermal.room.operation_set_temperature",
	capability: "thermal.room.capability_set_temperature",
}

type roomSetpointFields struct {
	family, kind, function, mode                                                     string
	dimension, value, minimum, maximum, step, modes, complete, operation, capability semreg.DefinitionID
}

func setpointFields(family, kind, function, mode, dimension, namespace string) roomSetpointFields {
	prefix := namespace + ".setpoint_" + function + "_"
	return roomSetpointFields{
		family: family, kind: kind, function: function, mode: mode, dimension: semreg.DefinitionID(dimension),
		value: semreg.DefinitionID(prefix + "value"), minimum: semreg.DefinitionID(prefix + "minimum"),
		maximum: semreg.DefinitionID(prefix + "maximum"), step: semreg.DefinitionID(prefix + "step"),
		modes: semreg.DefinitionID(prefix + "modes"), complete: semreg.DefinitionID(prefix + "relation_complete"),
		operation:  semreg.DefinitionID(namespace + ".operation_set_" + function + "_setpoint"),
		capability: semreg.DefinitionID(namespace + ".capability_set_" + function + "_setpoint"),
	}
}

var roomSetpointFunctions = [...]roomSetpointFields{
	setpointFields("room", "resource.room", "heating", "thermal.room.mode_zone", roomHeatingDimension, "thermal.room"),
	setpointFields("room", "resource.room", "cooling", "thermal.room.mode_zone_cooling", roomCoolingDimension, "thermal.room"),
	setpointFields("dhw", "resource.domestic_hot_water", "temperature", "thermal.mode.dhw", "thermal.dimension.dhw_setpoint", "thermal.dhw"),
}

type roomSetpointRecord struct {
	key   semreg.FactKey
	id    semreg.Value
	facts map[semreg.DefinitionID]*semreg.FactCandidate
}

type roomSetpointObservations struct {
	fields      *roomSetpointFields
	complete    *semreg.FactCandidate
	completeKey *semreg.FactKey
	records     map[semreg.Decimal]*roomSetpointRecord
	conflict    bool
}

func (cut *preparedCut) retainRoomSetpoints(item draft) {
	if item.kind == "resource.room" {
		for _, fact := range item.facts {
			if fact.Key.FactID != roomScalarElement {
				continue
			}
			if cut.roomScalars == nil {
				cut.roomScalars = make(map[string][]graph.LensFact)
			}
			cut.roomScalars[item.id] = append(cut.roomScalars[item.id], fact)
		}
	}
	for i := range roomSetpointFunctions {
		fields := &roomSetpointFunctions[i]
		if fields.kind != item.kind {
			continue
		}
		if cut.roomSetpoints == nil {
			cut.roomSetpoints = make(map[string][]roomSetpointObservations)
		}
		observed := fields.observations(item.facts)
		observed.fields = fields
		cut.roomSetpoints[item.id] = append(cut.roomSetpoints[item.id], observed)
	}
}

func admittedRoomScalars(routes []semdriver.SettingRoute, captures map[string]operations.Capture,
	results []eebusruntime.LensResult, observations map[string][]graph.LensFact,
) map[string]*eebusfacade.RoomScalarSetpoint {
	admitted := make(map[string]*eebusfacade.RoomScalarSetpoint)
	for _, result := range results {
		if result.Family != "room" || !result.RuntimeEnabled || !result.LensAdmitted || result.Overlapping {
			continue
		}
		facts := observations[result.ResourceID]
		if len(facts) == 0 {
			continue
		}
		admitted[result.ResourceID] = nil
		capture, retained := captures[result.ResourceID]
		if !retained || len(facts) != 1 {
			continue
		}
		fact := facts[0]
		key := fact.Key
		if key.PackID != "helianthus.pack.thermal" || key.PackVersion != "1.0.0" ||
			string(fact.Subject) != result.ResourceID || len(key.Dimensions) != 1 ||
			!resourceDimension(key, "thermal.dimension.room", result.ResourceID) ||
			fact.Definition != (semreg.DefinitionRef{Pack: semreg.PackRef{ID: key.PackID, Version: key.PackVersion}, ID: roomScalarElement, Version: key.PackVersion}) {
			continue
		}
		route, exists := roomScalarFields.route(capture, result.ResourceID, key, routes)
		candidate := freshRoomSetpointCandidate(fact)
		if !exists || !roomSetpointOwnedBy(candidate, route.Route) || !reflect.DeepEqual(candidate.Key, key) ||
			candidate.Value.Kind != semreg.ValueQuantity || candidate.Value.Quantity == nil ||
			candidate.Value.Quantity.Unit != "unit.kelvin" {
			continue
		}
		admitted[result.ResourceID] = &eebusfacade.RoomScalarSetpoint{Value: *candidate.Value, Owner: route.Owner, Route: route.Route}
	}
	return admitted
}

func (fields roomSetpointFields) observations(facts []graph.LensFact) roomSetpointObservations {
	result := roomSetpointObservations{records: map[semreg.Decimal]*roomSetpointRecord{}}
	for _, fact := range facts {
		key := fact.Key
		if key.PackID != "helianthus.pack.thermal" || key.PackVersion != "1.0.0" {
			continue
		}
		candidate := freshRoomSetpointCandidate(fact)
		if key.FactID == fields.complete {
			result.conflict = result.conflict || result.completeKey != nil
			result.completeKey, result.complete = &key, candidate
			continue
		}
		switch key.FactID {
		case fields.value, fields.minimum, fields.maximum, fields.step, fields.modes:
		default:
			continue
		}
		selector := slices.IndexFunc(key.Dimensions, func(d semreg.Dimension) bool { return d.ID == fields.dimension })
		if len(key.Dimensions) != 2 || selector < 0 {
			continue
		}
		id := key.Dimensions[selector].Value
		if id.Kind != semreg.ValueQuantity || id.Quantity == nil {
			continue
		}
		record := result.records[id.Quantity.Number]
		if record == nil {
			setting := key
			setting.FactID = fields.value
			record = &roomSetpointRecord{key: setting, id: id, facts: map[semreg.DefinitionID]*semreg.FactCandidate{}}
			result.records[id.Quantity.Number] = record
		}
		_, duplicate := record.facts[key.FactID]
		result.conflict = result.conflict || duplicate || !reflect.DeepEqual(record.key.Dimensions, key.Dimensions)
		record.facts[key.FactID] = candidate
	}
	return result
}

func freshRoomSetpointCandidate(fact graph.LensFact) *semreg.FactCandidate {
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

func roomSetpointOwnedBy(fact *semreg.FactCandidate, route operation.Route) bool {
	return fact != nil && fact.BindingID != nil && *fact.BindingID == route.BindingID &&
		fact.SourceEpochID != nil && *fact.SourceEpochID == route.SourceEpochID &&
		fact.DriverGeneration != nil && *fact.DriverGeneration == route.DriverGeneration &&
		fact.Origin.SourceID != nil && *fact.Origin.SourceID == route.SourceID
}

func (fields roomSetpointFields) route(capture operations.Capture, resource string, key semreg.FactKey, routes []semdriver.SettingRoute) (semdriver.SettingRoute, bool) {
	pack := semreg.PackRef{ID: key.PackID, Version: key.PackVersion}
	operationRef := semreg.DefinitionRef{Pack: pack, Version: key.PackVersion, ID: fields.operation}
	capability := semreg.DefinitionRef{Pack: pack, Version: key.PackVersion, ID: fields.capability}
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

func (fields roomSetpointFields) recordForOwner(record *roomSetpointRecord, route semdriver.SettingRoute) (eebusfacade.RoomSetpoint, bool) {
	for _, id := range []semreg.DefinitionID{fields.value, fields.minimum, fields.maximum, fields.modes} {
		if !roomSetpointOwnedBy(record.facts[id], route.Route) {
			return eebusfacade.RoomSetpoint{}, false
		}
	}
	result := eebusfacade.RoomSetpoint{
		Selector: record.id, Owner: route.Owner, Route: route.Route, Value: *record.facts[fields.value].Value,
		Minimum: *record.facts[fields.minimum].Value, Maximum: *record.facts[fields.maximum].Value,
	}
	if candidate, exists := record.facts[fields.step]; exists {
		if !roomSetpointOwnedBy(candidate, route.Route) {
			return eebusfacade.RoomSetpoint{}, false
		}
		result.Step = *candidate.Value
	}
	limits := route.Limits
	if limits == nil || limits.Origin != semdriver.LimitDeviceQuery ||
		!reflect.DeepEqual(limits.Min, result.Minimum.Quantity) ||
		!reflect.DeepEqual(limits.Max, result.Maximum.Quantity) ||
		!reflect.DeepEqual(limits.Step, result.Step.Quantity) {
		return eebusfacade.RoomSetpoint{}, false
	}
	for _, mode := range record.facts[fields.modes].Value.Symbols {
		if !mode.Known || mode.Namespace != fields.modes {
			return eebusfacade.RoomSetpoint{}, false
		}
		result.Modes = append(result.Modes, mode.Token)
	}
	return result, true
}

func admittedRoomSetpoints(routes []semdriver.SettingRoute, captures map[string]operations.Capture,
	results []eebusruntime.LensResult, observations map[string][]roomSetpointObservations,
) map[string][]eebusfacade.RoomSetpointCohort {
	admitted := map[string][]eebusfacade.RoomSetpointCohort{}
	for _, result := range results {
		if (result.Family != "room" && result.Family != "dhw") || !result.RuntimeEnabled || !result.LensAdmitted || result.Overlapping {
			continue
		}
		capture, retained := captures[result.ResourceID]
		for _, observed := range observations[result.ResourceID] {
			fields := observed.fields
			if fields == nil || fields.family != result.Family {
				continue
			}
			cohort := fields.admit(result, observed, routes, capture, retained)
			if cohort.Attempted {
				admitted[result.ResourceID] = append(admitted[result.ResourceID], cohort)
			}
		}
	}
	return admitted
}

func (fields roomSetpointFields) admit(result eebusruntime.LensResult, observed roomSetpointObservations,
	routes []semdriver.SettingRoute, capture operations.Capture, retained bool,
) eebusfacade.RoomSetpointCohort {
	cohort := eebusfacade.RoomSetpointCohort{
		Function: fields.function, Attempted: len(observed.records) != 0 || observed.completeKey != nil,
	}
	if !retained || observed.conflict || observed.complete == nil || observed.complete.Value.Boolean == nil || !*observed.complete.Value.Boolean {
		return cohort
	}
	cohort.Supported = currentRoomModes(result.Facts, fields.mode)
	var records []eebusfacade.RoomSetpoint
	for _, record := range observed.records {
		route, exists := fields.route(capture, result.ResourceID, record.key, routes)
		if !exists || !fields.matchesCompleteDimensions(observed.completeKey, record.key) ||
			!roomSetpointOwnedBy(observed.complete, route.Route) {
			return cohort
		}
		value, available := fields.recordForOwner(record, route)
		if !available {
			return cohort
		}
		records = append(records, value)
	}
	cohort.Records = records
	return cohort
}

func (fields roomSetpointFields) matchesCompleteDimensions(complete *semreg.FactKey, record semreg.FactKey) bool {
	if len(complete.Dimensions) != 1 || len(record.Dimensions) != 2 {
		return false
	}
	for _, dimension := range record.Dimensions {
		if dimension.ID != fields.dimension {
			return reflect.DeepEqual(complete.Dimensions[0], dimension)
		}
	}
	return false
}

func (s retainedOutputSession) RoomSetpointsFor(resource string) any {
	current := s.current.Load()
	if current == nil {
		return nil
	}
	scalar, attempted := current.roomScalars[resource]
	cut := eebusfacade.RoomSetpointCut{Cohorts: current.roomSetpoints[resource], Scalar: scalar, ScalarAttempted: attempted}
	_, _, write := s.settingFrom(current, resource)
	if write != nil {
		cut.Write = func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
			return write(s.ctx, ref, args, budget, actor, scenario)
		}
	}
	return cut
}

package base

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/battery"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type settingCut struct {
	byResource     map[string]operations.Capture
	batteryOwners  map[string]batteryOwnerCut
	settingRoutes  []semdriver.SettingRoute
	heatPumpLimits map[string]int
	overruns       map[string]*eebusfacade.DHWOverrunObservation
	overrunRoutes  map[dhwOverrunRoute]int
	roomModes      map[roomModeKey][]string
	roomSetpoints  map[string][]eebusfacade.RoomSetpointCohort
	roomScalars    map[string]*eebusfacade.RoomScalarSetpoint
	vehicles       map[*eebusruntime.LensResult]vehicleCut
}

type batteryOwnerCut struct {
	resource string
	facts    []batteryFact
}

type vehicleCut struct {
	facts           []vehicleFact
	phases          map[string]string
	connector       string
	preserveOmitted bool
}

type vehicleFact = struct {
	Element       string
	Phase         string
	Value         semreg.Value
	Assertion     semreg.AssertionKind
	Key           *semreg.FactKey
	PhaseResource string
}

type settingWrite = func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type settingFeed = func(string) (semdriver.ScopedOperations, operations.Capture, settingWrite)

type outputSession struct {
	ctx     context.Context
	port    semdriver.ScopedOperations
	relay   *operations.Relay
	current atomic.Pointer[settingCut]
}

const settingTargetReason = "setting target"

type settingDispatch struct {
	semdriver.ScopedOperations
	session *outputSession
	cut     *settingCut
}

// Invoke checks the cut after the relay has acquired the owner flight.
func (d settingDispatch) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return d.invoke(ctx, request, d.ScopedOperations.Invoke)
}

func (d settingDispatch) InvokeCallBound(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return d.invoke(ctx, request, d.ScopedOperations.InvokeCallBound)
}

func (d settingDispatch) invoke(ctx context.Context, request semdriver.OperationRequest, send func(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error)) (semdriver.OperationResult, error) {
	if d.session.current.Load() != d.cut {
		return semdriver.OperationResult{
			Status:   semdriver.OperationStatus(operations.RouteResultUnknown),
			Delivery: operation.DeliveryNotSent, Reason: settingTargetReason,
		}, nil
	}
	return send(ctx, request)
}

func newOutputSession(port semdriver.ScopedOperations) *outputSession {
	return &outputSession{port: port, relay: operations.NewRelay()}
}

func (s *outputSession) retain(cut semdriver.SemanticCut, prepared preparedCut) {
	current := &settingCut{
		byResource: captureSettings(cut, prepared.assets), overruns: prepared.overruns,
		batteryOwners: prepared.batteryOwners, settingRoutes: cut.SettingRoutes,
		vehicles: make(map[*eebusruntime.LensResult]vehicleCut, len(prepared.vehicles)),
	}
	for index := range prepared.results {
		result := &prepared.results[index]
		if vehicle, ok := prepared.vehicles[result.ResourceID]; ok {
			current.vehicles[result] = vehicle
		}
	}
	if s.port != nil {
		current.heatPumpLimits = heatPumpLimitRoutes(cut.SettingRoutes, current.byResource)
		current.roomModes = admittedRoomModes(cut.SettingRoutes, current.byResource, prepared.results)
		current.overrunRoutes = dhwOverrunRoutes(cut.SettingRoutes, current.byResource, prepared.overruns)
		current.roomSetpoints = admittedRoomSetpoints(cut.SettingRoutes, current.byResource, prepared.results, prepared.roomSetpoints)
		current.roomScalars = admittedRoomScalars(cut.SettingRoutes, current.byResource, prepared.results, prepared.roomScalars)
	}
	s.current.Store(current)
}

type batteryFact = struct {
	Element   string
	Phase     string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

type batteryWrite = func(semreg.Snapshot, string, semreg.DefinitionRef, []semreg.TypedField, string, string, time.Time) (bool, string)

func (s retainedSettingSession) ServeBatteryControl(surface any, address, inverter, parentKind string) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || (parentKind != "PVESHybrid" && parentKind != "ElectricalStorage") {
		return nil, nil
	}
	current := s.current.Load()
	if current == nil {
		return nil, nil
	}
	owner := current.batteryOwners[inverter]
	_, capture, write := s.settingFrom(current, owner.resource)
	var peerWrite batteryWrite
	if write != nil {
		peerWrite = func(_ semreg.Snapshot, _ string, operation semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string, deadline time.Time) (bool, string) {
			outcome, err := write(s.ctx, operation, args, operations.Budget{Absolute: deadline, Timeout: time.Until(deadline)}, actor, scenario)
			return err == nil && outcome.Reply == operations.ReplyACK, outcome.Reason
		}
	}
	return battery.ServeControl(node, address, owner.facts, write != nil && batteryModeChangeable(current, owner.resource, capture), struct {
		Snapshot  semreg.Snapshot
		Resource  string
		PeerWrite batteryWrite
	}{capture.Snapshot, owner.resource, peerWrite})
}

func batteryModeChangeable(current *settingCut, resource string, capture operations.Capture) bool {
	pack := semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}
	mode := semreg.DefinitionRef{Pack: pack, ID: "storage.operation.set_control_mode", Version: pack.Version}
	capability := semreg.DefinitionRef{Pack: pack, ID: "storage.capability.set_control_mode", Version: pack.Version}
	return slices.ContainsFunc(current.settingRoutes, func(route semdriver.SettingRoute) bool {
		return route.Operation == mode && string(route.For.Subject.ID) == resource &&
			capture.MatchesSettingRoute(capability, resource, route.Route)
	})
}

func captureSettings(cut semdriver.SemanticCut, assets map[string]string) map[string]operations.Capture {
	snapshots := make(map[string]*semreg.Snapshot, len(cut.Snapshots))
	for index := range cut.Snapshots {
		snapshot := &cut.Snapshots[index]
		asset := string(snapshot.AssetID)
		if _, duplicate := snapshots[asset]; duplicate {
			snapshots[asset] = nil
		} else {
			snapshots[asset] = snapshot
		}
	}
	for _, omission := range cut.Ref.NotIncluded {
		delete(snapshots, string(omission.AssetID))
	}
	captures := map[string]operations.Capture{}
	for asset, snapshot := range snapshots {
		if asset == "" || snapshot == nil {
			continue
		}
		for _, resource := range snapshot.Resources {
			id := string(resource.ResourceID)
			if assets[id] != asset || resource.State != semreg.ResourceCurrent {
				continue
			}
			captures[id] = operations.Capture{
				Snapshot: *snapshot,
				Context: semreg.EvaluationContext{
					EvaluatedAt: snapshot.EvaluatedAt, EvaluateMonotonic: snapshot.EvaluateMonotonic,
				},
			}
		}
	}
	return captures
}

func (s *outputSession) DHWOverrunFor(resource string) any {
	if current := s.current.Load(); current != nil {
		return current.overruns[resource]
	}
	return nil
}

func (s *outputSession) SettingFor(resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
	return s.settingFor(resource)
}

func (s *outputSession) settingFor(resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
	return s.settingFrom(s.current.Load(), resource)
}

func (s *outputSession) vehicleFor(result *eebusruntime.LensResult) ([]vehicleFact, map[string]string, string, bool, settingFeed) {
	current := s.current.Load()
	if current == nil {
		return nil, nil, "", false, nil
	}
	vehicle, ok := current.vehicles[result]
	if !ok {
		return nil, nil, "", false, nil
	}
	return vehicle.facts, vehicle.phases, vehicle.connector, vehicle.preserveOmitted, func(resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
		return s.settingFrom(current, resource)
	}
}

func (s *outputSession) settingFrom(current *settingCut, resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
	if current == nil || s.current.Load() != current || resource == "" {
		return s.port, operations.Capture{}, nil
	}
	capture, ok := current.byResource[resource]
	if !ok {
		return s.port, operations.Capture{}, nil
	}
	if s.port == nil {
		return nil, capture, nil
	}
	dispatch := settingDispatch{ScopedOperations: s.port, session: s, cut: current}
	write := func(ctx context.Context, ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		if s.current.Load() != current {
			return operations.Outcome{
				Result: operations.RouteResultUnknown, Report: operations.ReportUnknown, Reply: operations.ReplyNACK,
				Delivery: operation.DeliveryNotSent, Reason: settingTargetReason,
			}, nil
		}
		return s.relay.PeerWrite(ctx, dispatch, capture, ref, args, resource, budget, actor, scenario)
	}
	return s.port, capture, write
}

func vehicleConnectorFacts(vehicle, evse string, relations []graph.LensRelation, energy graph.LensResult, omitted map[string]struct{}) ([]graph.LensFact, map[string]graph.LensResource, string) {
	connectors := namedParents(vehicle, relations, relationVehicle)
	if len(connectors) != 1 || !slices.Equal(namedParents(connectors[0], relations, relationConnector), []string{evse}) {
		return nil, nil, ""
	}
	resources := currentResources(energy.Resources, omitted)
	kinds := resourceKinds(resources)
	subjects := map[string]struct{}{}
	var session string
	var ambiguousSession bool
	for _, relation := range energy.Relations {
		connector, candidate, ok := relationEnds(relation)
		if _, skip := omitted[string(relation.AssetID)]; skip || !ok || !slices.Contains(connectors, connector) ||
			!slices.Contains(namedParents(connector, relations, relationConnector), evse) {
			continue
		}
		switch {
		case definitionID(relation.Definition) == relationPhase && kinds[candidate] == "resource.phase":
			subjects[candidate] = struct{}{}
		case definitionID(relation.Definition) == relationSession && kinds[candidate] == "resource.charging_session":
			ambiguousSession = ambiguousSession || (session != "" && session != candidate)
			session = candidate
		}
	}
	if !ambiguousSession && session != "" {
		subjects[session] = struct{}{}
	}
	facts := slices.DeleteFunc(factsForSubjects(energy.Facts, subjects, omitted), func(fact graph.LensFact) bool {
		if kinds[string(fact.Subject)] != "resource.phase" {
			return false
		}
		element := elementID(fact)
		if vehiclePhaseLimit(element) {
			return !resourceDimension(fact.Key, dimensionPhase, string(fact.Subject))
		}
		return element != elementActivePower && element != "evse.ac.current"
	})
	letters := phaseLetters(resources)
	targets := map[string]graph.LensResource{}
	ambiguous := map[string]bool{}
	for _, resource := range resources {
		id := string(resource.Resource.ResourceID)
		letter := letters[id]
		if _, selected := subjects[id]; !selected || letter == "" || kinds[id] != "resource.phase" {
			continue
		}
		if targets[letter].Resource.ResourceID != "" {
			ambiguous[letter] = true
		}
		targets[letter] = resource
	}
	for letter := range ambiguous {
		delete(targets, letter)
	}
	for index, fact := range facts {
		if !vehiclePhaseLimit(elementID(fact)) {
			rewritePhaseDimensions(facts[index:index+1], letters)
		}
	}
	return facts, targets, connectors[0]
}

func vehiclePhaseLimit(element string) bool {
	switch element {
	case "evse.limit.allocated_current_phase", "evse.limit.allocated_current_phase_active",
		"evse.limit.recommended_current_phase", "evse.limit.recommended_current_phase_active":
		return true
	}
	return false
}

func resourceDimension(key semreg.FactKey, id semreg.DefinitionID, resource string) bool {
	for _, dimension := range key.Dimensions {
		if dimension.ID == id {
			return dimension.Value.Kind == semreg.ValueText && dimension.Value.Text != nil && *dimension.Value.Text == resource
		}
	}
	return false
}

func vehicleFactDefinition(fact graph.LensFact, element string) bool {
	return fact.Definition == (semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"},
		ID:   semreg.DefinitionID(element), Version: "1.0.0",
	}) && fact.Key.PackID == fact.Definition.Pack.ID && fact.Key.PackVersion == fact.Definition.Pack.Version &&
		fact.Key.FactID == fact.Definition.ID
}

func vehicleScopedFact(fact graph.LensFact, element string, value semreg.Value, assertion semreg.AssertionKind, phaseLimit bool, phases map[string]string) vehicleFact {
	key := fact.Key
	row := vehicleFact{Element: element, Value: value, Assertion: assertion, Key: &key}
	if phaseLimit {
		row.PhaseResource = string(fact.Subject)
		for letter, resource := range phases {
			if resource == row.PhaseResource {
				row.Phase = letter
				break
			}
		}
	}
	return row
}

package base

import (
	"context"
	"sync/atomic"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type settingCut struct {
	byResource       map[string]operations.Capture
	heatPumpLimits   map[string]int
	overruns         map[string]*eebusfacade.DHWOverrunObservation
	roomHeatingModes map[string]int
}

type settingWrite = func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type outputSession struct {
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

func (s *outputSession) retain(cut semdriver.SemanticCut, assets map[string]string, overruns map[string]*eebusfacade.DHWOverrunObservation) {
	current := &settingCut{overruns: overruns}
	if s.port == nil {
		s.current.Store(current)
		return
	}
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
	current.byResource = map[string]operations.Capture{}
	for asset, snapshot := range snapshots {
		if asset == "" || snapshot == nil {
			continue
		}
		for _, resource := range snapshot.Resources {
			id := string(resource.ResourceID)
			if assets[id] != asset || resource.State != semreg.ResourceCurrent {
				continue
			}
			current.byResource[id] = operations.Capture{
				Snapshot: *snapshot,
				Context: semreg.EvaluationContext{
					EvaluatedAt: snapshot.EvaluatedAt, EvaluateMonotonic: snapshot.EvaluateMonotonic,
				},
			}
		}
	}
	current.heatPumpLimits = heatPumpLimitRoutes(cut.SettingRoutes, current.byResource)
	current.roomHeatingModes = roomHeatingModeRoutes(cut.SettingRoutes, current.byResource)
	s.current.Store(current)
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
	return s.settingAt(resource, s.current.Load())
}

func (s *outputSession) settingAt(resource string, current *settingCut) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
	if current == nil || resource == "" {
		return s.port, operations.Capture{}, nil
	}
	capture, ok := current.byResource[resource]
	if !ok {
		return s.port, operations.Capture{}, nil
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

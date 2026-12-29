package eebusruntime

import (
	"errors"
	"slices"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/inverter"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

// outputNode returns the node owned by this runtime instance.
func (runtime *runtimeImplementation) outputNode() (*eebusfacade.OutputNode, error) {
	if runtime == nil {
		return nil, errExistingNode
	}
	runtime.mu.Lock()
	backend := runtime.backend
	runtime.mu.Unlock()
	source, ok := backend.(outputNodeSource)
	if !ok {
		return nil, errExistingNode
	}
	return source.outputNode()
}

// outputNode returns the node stored with this runtime's service backend.
func (backend *facadeRuntimeBackend) outputNode() (*eebusfacade.OutputNode, error) {
	if backend == nil || backend.backend == nil {
		return nil, errExistingNode
	}
	node, err := eebusfacade.OpenOutputNode(backend.backend)
	if err != nil || node == nil {
		return nil, errExistingNode
	}
	return node, nil
}

func (b *OutputBinding) reconcileOutputSubscriptions() {
	node := readOutputNode(b, func(node shipNode) *eebusfacade.OutputNode {
		output, _ := node.(*eebusfacade.OutputNode)
		return output
	})
	if node != nil {
		node.ReconcileOutputSubscriptions()
	}
}

// serveHeating renders the observations and the write routes of this cut. If
// the cut says nothing about the setpoints, the last ones stay readable while
// their configuration leaves with its route.
func (b *OutputBinding) serveHeating(result LensResult) error {
	node, ok := b.node.(*eebusfacade.OutputNode)
	if !ok {
		return b.serveHeatingTemperature(result)
	}
	address := b.byResource[result.ResourceID].address
	if b.omitsSetpoints(result) {
		return errors.Join(node.HoldSetpoints(address), b.serveHeatingTemperature(result))
	}
	return errors.Join(b.serveHeatingTemperature(result), node.ReleaseSetpoints(address))
}

func (b *OutputBinding) omitsSetpoints(result LensResult) bool {
	feed, ok := b.retainedSession().operations.(interface{ RoomSetpointsFor(string) any })
	if !ok || result.Overlapping || slices.ContainsFunc(result.Facts, func(fact LensFact) bool {
		return fact.Value.Kind == "" && strings.Contains(fact.Element, ".setpoint_")
	}) {
		return false
	}
	cut, ok := feed.RoomSetpointsFor(result.ResourceID).(eebusfacade.RoomSetpointCut)
	return ok && len(cut.Cohorts) == 0 && !cut.ScalarAttempted
}

func (b *OutputBinding) setpointsForMove(resource string) func() error {
	node, ok := b.node.(*eebusfacade.OutputNode)
	entity := b.byResource[resource]
	if !ok || entity.kind != "HVACRoom" || !b.omitsSetpoints(LensResult{ResourceID: resource}) {
		return nil
	}
	return node.SetpointsForMove(entity.address)
}

// endInverterReadings clears the readings of an inverter that the cut does not
// give. Its limits, timers, settings and use cases stay as they are, because the
// cut says nothing about them. A later rebuild of the entity keeps the readings
// cleared.
func (b *OutputBinding) endInverterReadings(node *eebusfacade.OutputNode, result LensResult) []string {
	entity, ok := b.byResource[result.ResourceID]
	if !ok || entity.withdrawn {
		return nil
	}
	loss, err := inverter.Serve(node, entity.address, acMonitoringFacts(result.Facts))
	if err != nil {
		return applyLoss(err)
	}
	entity.endedFacts = retainScopedFacts(entity.endedFacts, result.Facts)
	b.byResource[result.ResourceID] = entity
	loss = append(loss, b.gaps[result.ResourceID]...)
	slices.Sort(loss)
	b.recordGaps(result.ResourceID, slices.Compact(loss))
	return nil
}

// withoutEndedReadings clears the readings that ended after result was applied.
func (b *OutputBinding) withoutEndedReadings(result LensResult) LensResult {
	result.Facts = retainScopedFacts(result.Facts, b.byResource[result.ResourceID].endedFacts)
	return result
}

package eebusruntime

import (
	"errors"
	"slices"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/inverter"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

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

func (b *OutputBinding) serveGridReadings(result LensResult) error {
	if err := b.applyGridMonitoring(result); err != nil {
		return err
	}
	entity := b.byResource[result.ResourceID]
	if result.ReadingsOnly {
		// Rebuild with the retained readings and the retirements. The live
		// entity already holds the readings that this cut omits.
		result.Facts = retainScopedFacts(entity.gridFacts, result.Facts)
		entity.render = func() error { return b.applyGridMonitoring(result) }
	} else {
		result.Facts = retainScopedFacts(nil, result.Facts)
	}
	entity.gridFacts = result.Facts
	b.byResource[result.ResourceID] = entity
	return nil
}

// SPINE addresses include the full parent path. Rebuild the subtree in place
// using the stored letters, including entities omitted from a partial cut.
func (b *OutputBinding) reparentEntity(resource, parent string) error {
	branch := []string{resource}
	for index := 0; index < len(branch); index++ {
		for _, id := range b.order {
			entity := b.byResource[id]
			if !entity.withdrawn && entity.parent == branch[index] {
				branch = append(branch, id)
			}
		}
	}
	if slices.Contains(branch, parent) {
		return errExistingNode
	}
	var failure error
	setpoints := map[string]func() error{}
	for index := len(branch) - 1; index >= 0; index-- {
		id := branch[index]
		if restore := b.setpointsForMove(id); restore != nil {
			setpoints[id] = restore
		}
		if failure = b.removeEntity(b.node, id); failure != nil {
			break
		}
	}
	for _, id := range branch {
		entity := b.byResource[id]
		if !entity.withdrawn {
			continue
		}
		if id == resource && failure == nil {
			entity.parent = parent
		}
		if err := b.addEntity(id, entity); err != nil {
			failure = err
			continue
		}
		if entity.render != nil {
			failure = errors.Join(failure, entity.render())
		}
		if restore := setpoints[id]; restore != nil {
			failure = errors.Join(failure, restore())
		}
	}
	return failure
}

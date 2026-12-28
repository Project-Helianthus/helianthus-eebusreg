package eebusruntime

import (
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/heating"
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

const roomTemperatureElement = "thermal.room.measurement_air_temperature"

// endsOnlyRoomTemperature reports a room whose cut omits its parent and holds
// nothing about it except that its temperature ended.
func endsOnlyRoomTemperature(result LensResult) bool {
	return result.Family == "room" && result.RetainParent && !result.Overlapping &&
		len(result.Facts) == 1 && result.Facts[0].Element == roomTemperatureElement && result.Facts[0].Value.Kind == "" &&
		!slices.ContainsFunc(result.MissingElements, func(element string) bool { return element != roomTemperatureElement })
}

// endRoomTemperature clears the temperature and leaves the modes and setpoints
// of the room as they are. A later rebuild of the entity renders all of it
// without the ended temperature.
func (b *OutputBinding) endRoomTemperature(result LensResult) error {
	entity := b.byResource[result.ResourceID]
	entity.heatingFacts = retainScopedFacts(entity.heatingFacts, result.Facts)
	entity.render = func() error { return b.serveHeatingTemperature(result) }
	b.byResource[result.ResourceID] = entity
	loss, err := heating.ServeTemperature(b.node, entity.address, []heatingTemperatureFact{{Element: roomTemperatureElement}})
	b.recordGaps(result.ResourceID, loss)
	return err
}

package eebusfacade

import (
	"slices"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type vehiclePeerTopology struct {
	node    *OutputNode
	watches map[string]vehiclePeerWatch
}

type vehiclePeerWatch struct {
	peers   []string
	refresh func(spineapi.EntityLocalInterface)
}

// WatchVehiclePeerTopology retries discovery for the configured vehicle when its
// authenticated peer becomes available on this output node.
func (n *OutputNode) WatchVehiclePeerTopology(address string, peers []string, refresh func(spineapi.EntityLocalInterface)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	vehicle := n.byLetter[address]
	if len(peers) == 0 || vehicle == nil {
		n.dropVehiclePeerWatchLocked(address)
		return
	}
	if n.vehiclePeers == nil {
		n.vehiclePeers = &vehiclePeerTopology{node: n, watches: map[string]vehiclePeerWatch{}}
		_ = spine.Events.Subscribe(n.vehiclePeers)
	}
	n.vehiclePeers.watches[address] = vehiclePeerWatch{peers: peers, refresh: refresh}
	refresh(vehicle)
}

func (n *OutputNode) dropVehiclePeerWatchLocked(address string) {
	if n.vehiclePeers == nil {
		return
	}
	delete(n.vehiclePeers.watches, address)
	if len(n.vehiclePeers.watches) == 0 {
		n.stopVehiclePeerWatchesLocked()
	}
}

func (n *OutputNode) stopVehiclePeerWatchesLocked() {
	if n.vehiclePeers != nil {
		_ = spine.Events.Unsubscribe(n.vehiclePeers)
		n.vehiclePeers = nil
	}
}

func (watch *vehiclePeerTopology) HandleEvent(payload spineapi.EventPayload) {
	if !vehiclePeerDiscoveryEvent(payload) || payload.Device == nil {
		return
	}
	n := watch.node
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.vehiclePeers != watch || n.device().RemoteDeviceForSki(payload.Ski) != payload.Device {
		return
	}
	for address, selection := range watch.watches {
		if slices.Contains(selection.peers, payload.Ski) {
			selection.refresh(n.byLetter[address])
		}
	}
}

func vehiclePeerDiscoveryEvent(payload spineapi.EventPayload) bool {
	switch payload.EventType {
	case spineapi.EventTypeDeviceChange, spineapi.EventTypeEntityChange:
		return payload.ChangeType != spineapi.ElementChangeRemove
	case spineapi.EventTypeDataChange:
		_, announced := payload.Data.(*model.NodeManagementUseCaseDataType)
		return announced
	default:
		return false
	}
}

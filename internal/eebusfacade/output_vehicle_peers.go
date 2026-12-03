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
	reads   *VehiclePeerReads
	refresh func(spineapi.EntityLocalInterface, *VehiclePeerReads)
	observe func(spineapi.EntityLocalInterface, spineapi.EventPayload)
}

// WatchVehiclePeerTopology retries discovery for the configured vehicle when its
// authenticated peer becomes available on this output node.
func (n *OutputNode) WatchVehiclePeerTopology(address string, peers []string, refresh func(spineapi.EntityLocalInterface, *VehiclePeerReads), observe func(spineapi.EntityLocalInterface, spineapi.EventPayload)) {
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
	reads := n.vehiclePeers.watches[address].reads
	if reads == nil {
		reads = &VehiclePeerReads{}
	}
	n.vehiclePeers.watches[address] = vehiclePeerWatch{peers: peers, reads: reads, refresh: refresh, observe: observe}
	refresh(vehicle, reads)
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
	discovery := vehiclePeerDiscoveryEvent(payload)
	observation := vehiclePeerObservationEvent(payload)
	disconnect := payload.EventType == spineapi.EventTypeDeviceChange && payload.ChangeType == spineapi.ElementChangeRemove
	if (!discovery && !observation && !disconnect) || payload.Device == nil {
		return
	}
	n := watch.node
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.vehiclePeers != watch || (!disconnect && n.device().RemoteDeviceForSki(payload.Ski) != payload.Device) {
		return
	}
	for address, selection := range watch.watches {
		if !slices.Contains(selection.peers, payload.Ski) {
			continue
		}
		vehicle := n.byLetter[address]
		if discovery {
			selection.refresh(vehicle, selection.reads)
		}
		if selection.observe != nil && (disconnect || observation && payload.LocalFeature.Entity() == vehicle) {
			selection.observe(vehicle, payload)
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

func vehiclePeerObservationEvent(payload spineapi.EventPayload) bool {
	if payload.EventType != spineapi.EventTypeDataChange || payload.CmdClassifier == nil ||
		payload.LocalFeature == nil || payload.Feature == nil || payload.FilterDelete != nil {
		return false
	}
	switch *payload.CmdClassifier {
	case model.CmdClassifierTypeReply, model.CmdClassifierTypeNotify:
		return payload.Function == model.FunctionTypeDeviceDiagnosisHeartbeatData ||
			payload.Function == model.FunctionTypeDeviceDiagnosisStateData
	default:
		return false
	}
}

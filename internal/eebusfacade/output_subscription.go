package eebusfacade

import (
	"log/slog"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func (transport remoteSubscriptionTransport) sendLocalServerDelete(peer string, del session.Delete) session.SendResult {
	local := transport.bridge.local
	remote := local.RemoteDeviceForSki(peer)
	if isNilRawRuntimeValue(remote) || remote.Address() == nil || *remote.Address() != *del.Client.Device ||
		isNilRawRuntimeValue(remote.Sender()) {
		return session.SendResult{}
	}
	counter, err := remote.Sender().Request(
		spinemodel.CmdClassifierTypeCall,
		spine.NodeManagementAddress(local.Address()), spine.NodeManagementAddress(remote.Address()),
		true, []spinemodel.CmdType{{
			NodeManagementSubscriptionDeleteCall: spine.NewNodeManagementSubscriptionDeleteCallType(&del.Client, &del.Server),
		}},
	)
	if err != nil {
		return session.SendResult{}
	}
	return transport.bridge.remoteSubscriptions.sendResult(
		peer+"\x00delete\x00"+del.Client.String()+"\x00"+del.Server.String(), counter, nil,
	)
}

// ReconcileOutputSubscriptions resumes the retained pairs whose local server
// features became available in the applied output cut.
func (n *OutputNode) ReconcileOutputSubscriptions() {
	n.mu.Lock()
	instance := n.outputSubscriptionSessionLocked()
	n.mu.Unlock()
	if instance == nil {
		return
	}
	peers := make(map[string]struct{})
	for _, record := range instance.Established() {
		if record.Role == session.RoleLocalServer {
			peers[record.Peer] = struct{}{}
		}
	}
	for peer := range peers {
		if err := instance.Reconcile(peer); err != nil {
			slog.Error("reconcile retained eeBUS output subscription", "error", err)
		}
	}
}

// releaseOutputSubscriptions is called before the entity leaves the existing
// device, so the attached session can release exactly its local server pairs.
func (n *OutputNode) releaseOutputSubscriptions(entity spineapi.EntityLocalInterface) {
	instance := n.outputSubscriptionSessionLocked()
	if instance == nil {
		return
	}
	address := entity.Address()
	for _, record := range instance.Established() {
		server := record.Pair.Server
		if record.Role == session.RoleLocalServer && server.Device != nil && *server.Device == *address.Device &&
			slices.Equal(server.Entity, address.Entity) {
			if err := instance.ReleaseServer(record.Peer, record.Pair); err != nil {
				slog.Error("release withdrawn eeBUS output subscription", "error", err)
			}
		}
	}
}

func dropLiveOutputSubscriptions(device spineapi.DeviceLocalInterface, entity spineapi.EntityLocalInterface) {
	manager := device.SubscriptionManager()
	for _, feature := range entity.Features() {
		for _, entry := range manager.SubscriptionsOnFeature(*feature.Address()) {
			client := entry.ClientFeature
			del := spine.NewNodeManagementSubscriptionDeleteCallType(client.Address(), feature.Address())
			if err := manager.RemoveSubscription(*del.SubscriptionDelete, client.Device()); err != nil {
				slog.Error("remove live eeBUS output subscription", "error", err)
			}
		}
	}
}

func (n *OutputNode) outputSubscriptionSessionLocked() *session.Instance {
	bridge := n.subscriptions
	if bridge == nil || bridge.local != n.device() {
		return nil
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	return bridge.remoteSubscriptions.session
}

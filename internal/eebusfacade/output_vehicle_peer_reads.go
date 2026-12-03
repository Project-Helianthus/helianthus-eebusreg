package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

// VehiclePeerReads remembers the initial requests for the current vehicle routes.
type VehiclePeerReads struct {
	initialized map[spineapi.FeatureRemoteInterface]map[model.FunctionType]bool
}

// VehiclePeerReadRoute is one current diagnosis server and its admitted reads.
type VehiclePeerReadRoute struct {
	Remote           spineapi.FeatureRemoteInterface
	Heartbeat, State bool
}

// Refresh requests functions newly readable on each admitted native route.
func (r *VehiclePeerReads) Refresh(local spineapi.FeatureLocalInterface, routes []VehiclePeerReadRoute) {
	client, ok := local.(spineapi.ConnectedSubscriptionClient)
	if !ok {
		return
	}
	current := make(map[spineapi.FeatureRemoteInterface]map[model.FunctionType]bool, len(routes))
	for _, route := range routes {
		remote := route.Remote
		created, err := client.EnsureRemoteSubscription(remote)
		if err != nil {
			continue
		}
		previous := r.initialized[remote]
		if created {
			previous = nil
		}
		sent := make(map[model.FunctionType]bool, 2)
		for _, function := range []struct {
			id       model.FunctionType
			admitted bool
		}{
			{model.FunctionTypeDeviceDiagnosisHeartbeatData, route.Heartbeat},
			{model.FunctionTypeDeviceDiagnosisStateData, route.State},
		} {
			ops := remote.Operations()[function.id]
			if !function.admitted || ops == nil || !ops.Read() {
				continue
			}
			if previous[function.id] {
				sent[function.id] = true
				continue
			}
			_, err := local.RequestRemoteData(function.id, nil, nil, remote)
			sent[function.id] = err == nil
		}
		current[remote] = sent
	}
	r.initialized = current
}

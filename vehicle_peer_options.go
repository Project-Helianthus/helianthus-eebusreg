package eebusruntime

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// OutputVehiclePeer is a configured peer association for a committed vehicle.
type OutputVehiclePeer struct {
	Vehicle      semreg.ResourceID
	Role         string
	RemoteSKI    string
	RemoteEntity []uint
}

func normalizeOutputVehiclePeers(source []OutputVehiclePeer) ([]OutputVehiclePeer, error) {
	out := slices.Clone(source)
	type scope struct {
		vehicle semreg.ResourceID
		role    string
	}
	seen := make(map[scope]struct{}, len(out))
	for index, peer := range out {
		ski, err := normalizeRemoteSKI(peer.RemoteSKI)
		if peer.Vehicle.Validate() != nil || err != nil || len(peer.RemoteEntity) == 0 {
			return nil, fmt.Errorf("output vehicle peer %d has an invalid vehicle or native peer address", index)
		}
		switch peer.Role {
		case "energy_guard", "energy_broker", "cem":
		default:
			return nil, fmt.Errorf("output vehicle peer %d has an invalid role", index)
		}
		key := scope{peer.Vehicle, peer.Role}
		if _, exists := seen[key]; exists {
			return nil, fmt.Errorf("output vehicle peer %d duplicates vehicle and role", index)
		}
		seen[key] = struct{}{}
		out[index].RemoteSKI = ski
		out[index].RemoteEntity = slices.Clone(peer.RemoteEntity)
	}
	return out, nil
}

func normalizeRemoteSKI(ski string) (string, error) {
	ski = strings.ToLower(strings.TrimSpace(ski))
	if len(ski) != 40 {
		return "", errors.New("remote SKI must contain 40 hexadecimal characters")
	}
	if _, err := hex.DecodeString(ski); err != nil {
		return "", errors.New("remote SKI must contain 40 hexadecimal characters")
	}
	return ski, nil
}

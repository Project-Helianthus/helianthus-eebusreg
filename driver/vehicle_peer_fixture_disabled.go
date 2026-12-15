//go:build !vehicle_peer_fixture || release

package driver

import (
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type vehiclePeerFixtures struct{}

func (*vehiclePeerFixtures) constructPeer(key semdriver.InstanceKey, config eebusruntime.Config) (semdriver.Instance, error) {
	return New(key, config)
}

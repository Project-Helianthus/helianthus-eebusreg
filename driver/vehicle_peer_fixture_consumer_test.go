//go:build vehicle_peer_fixture && !release

package driver_test

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver"
)

func TestVehiclePeerFixtureRegistration(t *testing.T) {
	factory := driver.NewFactory()
	if _, err := factory.AttachVehiclePeerFixture("synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, err := factory.AttachVehiclePeerFixture("synthetic"); err == nil {
		t.Fatal("duplicate fixture attachment accepted")
	}
}

//go:build vehicle_peer_fixture && !release

package driver

import (
	"context"
	"testing"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestVehiclePeerFixtureUsesOnlyItsFactoryAndInstanceKey(t *testing.T) {
	first, second := NewFactory(), NewFactory()
	selected, err := first.AttachVehiclePeerFixture("selected")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		factory *Factory
		key     semdriver.InstanceKey
		pending *VehiclePeerFixture
	}{
		{first, "other", selected},
		{second, "selected", selected},
		{first, "selected", nil},
		{first, "selected", nil},
	} {
		plans, err := tc.factory.Plan(semdriver.Config{Instance: string(tc.key), Options: []byte(`{"DiscoveryEnabled":false}`)})
		if err != nil || len(plans) != 1 {
			t.Fatalf("plan %s: %v, %v", tc.key, plans, err)
		}
		if _, err := tc.factory.Construct(context.Background(), plans[0]); err != nil {
			t.Fatal(err)
		}
		if first.pending["selected"] != tc.pending {
			t.Fatalf("construction for %s consumed the pending fixture on the wrong factory or key", tc.key)
		}
	}
}

package eebusfacade

import (
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestVehiclePeerTopologyIgnoresUnassignedAndReplacedConnections(t *testing.T) {
	node, _ := openOutputNode(t)
	defer node.stopHeartbeats()
	if err := node.AddEntity("EVSE", "a", ""); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"b", "c"} {
		if err := node.AddEntity("EV", address, "a"); err != nil {
			t.Fatal(err)
		}
	}
	device := node.device()
	first := spine.NewDeviceRemote(device, "first", nil)
	second := spine.NewDeviceRemote(device, "second", nil)
	device.AddRemoteDeviceForSki("first", first)
	device.AddRemoteDeviceForSki("second", second)
	calls := map[string]int{}
	for address, ski := range map[string]string{"b": "first", "c": "second"} {
		node.WatchVehiclePeerTopology(address, []string{ski},
			func(spineapi.EntityLocalInterface, *VehiclePeerReads) { calls[address]++ }, nil)
	}
	handler := node.vehiclePeers
	firstReads, secondReads := handler.watches["b"].reads, handler.watches["c"].reads
	if firstReads == secondReads {
		t.Fatal("two vehicle watches shared initialization state")
	}
	node.WatchVehiclePeerTopology("b", []string{"first"}, func(_ spineapi.EntityLocalInterface, reads *VehiclePeerReads) {
		if reads != firstReads {
			t.Fatal("reapplying a vehicle watch lost its initial reads")
		}
		calls["b"]++
	}, nil)
	announce := func(ski string, remote spineapi.DeviceRemoteInterface) {
		handler.HandleEvent(spineapi.EventPayload{Ski: ski, Device: remote,
			EventType: spineapi.EventTypeDataChange, Data: &model.NodeManagementUseCaseDataType{}})
	}
	announce("first", second)
	announce("second", second)
	if calls["b"] != 2 || calls["c"] != 2 {
		t.Fatalf("discovery crossed scoped connections: %v", calls)
	}
	if err := node.RemoveEntity("c"); err != nil {
		t.Fatal(err)
	}
	announce("second", second)
	if calls["c"] != 2 {
		t.Fatal("withdrawn vehicle retained its discovery callback")
	}
}

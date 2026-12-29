package eebusfacade

import (
	"reflect"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

// packDiscoveryPeer records the discovery notifications of one subscribed peer.
type packDiscoveryPeer struct {
	spineapi.SenderInterface
	received []*spinemodel.NodeManagementDetailedDiscoveryDataType
}

func (peer *packDiscoveryPeer) Notify(_, _ *spinemodel.FeatureAddressType, command spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	if command.NodeManagementDetailedDiscoveryData != nil {
		peer.received = append(peer.received, command.NodeManagementDetailedDiscoveryData)
	}
	return nil, nil
}

func subscribePackDiscovery(t *testing.T, device spineapi.DeviceLocalInterface) *packDiscoveryPeer {
	t.Helper()
	peer := &packDiscoveryPeer{}
	remote := spine.NewDeviceRemote(device, "synthetic-pack-discovery", peer)
	entity := spine.NewEntityRemote(remote, spinemodel.EntityTypeTypeDeviceInformation, []spinemodel.AddressEntityType{0})
	remote.AddEntity(entity)
	kind := spinemodel.FeatureTypeTypeNodeManagement
	client := spine.NewFeatureRemote(0, entity, kind, spinemodel.RoleTypeSpecial)
	entity.AddFeature(client)
	manager := device.SubscriptionManager()
	if err := manager.AddSubscription(remote, spinemodel.SubscriptionManagementRequestCallType{
		ClientAddress: client.Address(), ServerAddress: device.NodeManagement().Address(), ServerFeatureType: &kind,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(remote) })
	return peer
}

// addPreparedPack adds a pack without readings.
func addPreparedPack(node *OutputNode, address string) error {
	pack, err := node.PrepareBatteryPack(address)
	if err != nil {
		return err
	}
	return node.AddBatteryPack(address, pack)
}

func TestOutputNodeBatteryPackIsUnknownUntilAdded(t *testing.T) {
	node, _ := openOutputNode(t)
	device := node.device()
	peer := subscribePackDiscovery(t, device)
	before := len(device.Entities())
	pack, err := node.PrepareBatteryPack("d")
	if err != nil {
		t.Fatal(err)
	}
	other, err := node.PrepareBatteryPack("d")
	if err != nil {
		t.Fatal(err)
	}
	if len(peer.received) != 0 || len(device.Entities()) != before || node.EntityOnDevice("d") || len(node.EntityTypes()) != 1 {
		t.Fatalf("a prepared pack is visible: %d notifications, entities %v", len(peer.received), node.EntityTypes())
	}
	if node.AddBatteryPack("d", nil) == nil || node.AddBatteryPack("e", pack) == nil {
		t.Fatal("a pack was added without its own entity")
	}
	if err := node.AddBatteryPack("d", pack); err != nil {
		t.Fatal(err)
	}
	if node.AddBatteryPack("d", other) == nil {
		t.Fatal("a second entity replaced the pack")
	}
	if again, err := node.PrepareBatteryPack("d"); err != nil || again != pack {
		t.Fatalf("the added pack was prepared again: %v", err)
	}
	if len(peer.received) != 1 || len(device.Entities()) != before+1 {
		t.Fatalf("%d notifications and %d entities, want one added pack", len(peer.received), len(device.Entities())-before)
	}
}

func TestOutputNodeBatteryPackSetupFailureIsNotAnnounced(t *testing.T) {
	node, _ := openOutputNode(t)
	device := node.device()
	peer := subscribePackDiscovery(t, device)
	before := len(device.Entities())
	accepting := attachOutputServerFeature
	for _, rejected := range []string{"measurement", "electrical connection"} {
		attachOutputServerFeature = accepting
		RejectOutputServerFeatureForTest(t, rejected)
		if err := addPreparedPack(node, "d"); err == nil {
			t.Fatalf("a pack without its %s server was added", rejected)
		}
		if len(peer.received) != 0 || len(device.Entities()) != before || node.EntityOnDevice("d") || len(node.EntityTypes()) != 1 {
			t.Fatalf("rejected %s server left %d notifications and entities %v", rejected, len(peer.received), node.EntityTypes())
		}
	}

	attachOutputServerFeature = accepting
	for range 2 {
		if err := addPreparedPack(node, "d"); err != nil {
			t.Fatal(err)
		}
	}
	if len(peer.received) != 1 {
		t.Fatalf("the pack was announced %d times", len(peer.received))
	}
	announced := peer.received[0]
	if state := *announced.EntityInformation[0].Description.LastStateChange; state != spinemodel.NetworkManagementStateChangeTypeAdded {
		t.Fatalf("the pack was announced as %s", state)
	}
	got := map[spinemodel.FeatureTypeType]int{}
	for _, feature := range announced.FeatureInformation {
		got[*feature.Description.FeatureType] = len(feature.Description.SupportedFunction)
	}
	want := map[spinemodel.FeatureTypeType]int{spinemodel.FeatureTypeTypeMeasurement: 2, spinemodel.FeatureTypeTypeElectricalConnection: 3}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the pack was announced with servers %v, want %v", got, want)
	}
}

func TestOutputNodeBatteryPackKeepsOtherEntities(t *testing.T) {
	node, _ := openOutputNode(t)
	for _, entity := range [][3]string{{"Inverter", "a", ""}, {"Battery", "b", "a"}, {"Battery", "c", ""}} {
		if err := node.AddEntity(entity[0], entity[1], entity[2]); err != nil {
			t.Fatal(err)
		}
		if entity[1] == "b" {
			if _, err := node.AddServerFeatures("b", []string{"measurement", "electrical connection"}); err != nil {
				t.Fatal(err)
			}
		}
		features := node.ObservedServerFeatures(entity[1])
		if err := addPreparedPack(node, entity[1]); err == nil {
			t.Fatalf("%s at %s under %q became a pack", entity[0], entity[1], entity[2])
		}
		if got := node.ObservedServerFeatures(entity[1]); !reflect.DeepEqual(got, features) {
			t.Fatalf("%s at %s has servers %v, had %v", entity[0], entity[1], got, features)
		}
	}
}

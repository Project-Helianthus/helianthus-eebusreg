package offlinepeer

import (
	"encoding/json"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

// SubscribeDHWOverrun registers a native HVAC client for one addressed circuit.
func SubscribeDHWOverrun(t *testing.T, local spineapi.DeviceLocalInterface, entity []uint, feature uint) func() []string {
	t.Helper()
	server := addressedHVAC(t, local, entity, feature)
	wire := newHVACPeer(t, local)
	manager := local.SubscriptionManager()
	if err := manager.AddSubscription(wire.remote, model.SubscriptionManagementRequestCallType{
		ClientAddress: wire.client, ServerAddress: server.Address(), ServerFeatureType: util.Ptr(server.Type()),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(wire.remote) })
	return func() []string { return dhwOverrunNotifications(t, wire.replies) }
}

func addressedHVAC(t *testing.T, local spineapi.DeviceLocalInterface, entity []uint, feature uint) spineapi.FeatureLocalInterface {
	t.Helper()
	address := make([]model.AddressEntityType, len(entity))
	for i, part := range entity {
		address[i] = model.AddressEntityType(part)
	}
	server := local.FeatureByAddress(&model.FeatureAddressType{Entity: address, Feature: util.Ptr(model.AddressFeatureType(feature))})
	if server == nil || server.Type() != model.FeatureTypeTypeHvac {
		t.Fatal("addressed HVAC feature not found")
	}
	return server
}

type hvacPeer struct {
	remote  spineapi.DeviceRemoteInterface
	client  *model.FeatureAddressType
	replies wireSink
}

func newHVACPeer(t *testing.T, local spineapi.DeviceLocalInterface) hvacPeer {
	t.Helper()
	return newThermalPeer(t, local, model.FeatureTypeTypeHvac)
}

func newThermalPeer(t *testing.T, local spineapi.DeviceLocalInterface, kind model.FeatureTypeType) hvacPeer {
	t.Helper()
	replies := make(wireSink, 64)
	remote := spine.NewDeviceRemote(local, "0203040506070809010111213141516171819202", spine.NewSender(replies))
	device := model.AddressDeviceType("offline-hvac-monitor")
	clientEntity := []model.AddressEntityType{1}
	client := &model.FeatureAddressType{Device: &device, Entity: clientEntity, Feature: util.Ptr(model.AddressFeatureType(1))}
	discovery := &model.NodeManagementDetailedDiscoveryDataType{
		DeviceInformation: &model.NodeManagementDetailedDiscoveryDeviceInformationType{
			Description: &model.NetworkManagementDeviceDescriptionDataType{DeviceAddress: &model.DeviceAddressType{Device: &device}},
		},
		EntityInformation: []model.NodeManagementDetailedDiscoveryEntityInformationType{{
			Description: &model.NetworkManagementEntityDescriptionDataType{
				EntityAddress: &model.EntityAddressType{Device: &device, Entity: clientEntity},
				EntityType:    util.Ptr(model.EntityTypeTypeGeneric),
			},
		}},
		FeatureInformation: []model.NodeManagementDetailedDiscoveryFeatureInformationType{{
			Description: &model.NetworkManagementFeatureDescriptionDataType{
				FeatureAddress: client, FeatureType: &kind, Role: util.Ptr(model.RoleTypeClient),
			},
		}},
	}
	entities, err := remote.AddEntityAndFeatures(true, discovery)
	if err != nil || len(entities) != 1 {
		t.Fatalf("discover offline HVAC client: %v", err)
	}
	remote.UpdateDevice(discovery.DeviceInformation.Description)
	entities[0].UpdateDeviceAddress(*remote.Address())
	return hvacPeer{remote: remote, client: client, replies: replies}
}

func dhwOverrunNotifications(t *testing.T, replies wireSink) []string {
	t.Helper()
	var states []string
	for {
		select {
		case raw := <-replies:
			var datagram model.Datagram
			if err := json.Unmarshal(raw, &datagram); err != nil {
				t.Fatal(err)
			}
			for _, cmd := range datagram.Datagram.Payload.Cmd {
				if cmd.HvacOverrunListData != nil {
					for _, row := range cmd.HvacOverrunListData.HvacOverrunData {
						if row.OverrunStatus != nil {
							states = append(states, string(*row.OverrunStatus))
						}
					}
				}
			}
		default:
			return states
		}
	}
}

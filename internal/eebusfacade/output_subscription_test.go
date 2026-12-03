package eebusfacade

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

func TestWithdrawnServerPairSendsAnAddressedDelete(t *testing.T) {
	spec := remoteSubscriptionMeasurementSpec()
	spec[0].role = spinemodel.RoleTypeClient
	fixture := newRemoteSubscriptionFixture(t, strings.Repeat("a", 40), spec)
	entity := fixture.local.Entity([]spinemodel.AddressEntityType{1})
	server := spine.NewFeatureLocal(entity.NextFeatureId(), entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	entity.AddFeature(server)
	sink := &powerLimitSink{}
	fixture.remote.setSender(spine.NewSender(sink))
	transport := remoteSubscriptionTransport{bridge: fixture.bridge}
	del := session.Delete{Client: *fixture.feature(11).Address(), Server: *server.Address()}
	if result := transport.SendDelete(fixture.remoteSKI, del); !result.Sent || result.Replay {
		t.Fatalf("local-server delete was not sent: %+v", result)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.messages) != 1 {
		t.Fatalf("native datagrams = %d, want one", len(sink.messages))
	}
	var datagram spinemodel.Datagram
	if err := json.Unmarshal(sink.messages[0], &datagram); err != nil {
		t.Fatal(err)
	}
	header, commands := datagram.Datagram.Header, datagram.Datagram.Payload.Cmd
	if header.CmdClassifier == nil || *header.CmdClassifier != spinemodel.CmdClassifierTypeCall ||
		header.AddressSource.String() != spine.NodeManagementAddress(fixture.local.Address()).String() ||
		header.AddressDestination.String() != spine.NodeManagementAddress(fixture.remote.Address()).String() || len(commands) != 1 {
		t.Fatalf("wrong delete header or command: %s", sink.messages[0])
	}
	call := commands[0].NodeManagementSubscriptionDeleteCall
	if call == nil || call.SubscriptionDelete == nil ||
		call.SubscriptionDelete.ClientAddress.String() != del.Client.String() ||
		call.SubscriptionDelete.ServerAddress.String() != del.Server.String() {
		t.Fatalf("wrong feature pair on the wire: %s", sink.messages[0])
	}
}

func TestOutputTopologyRestoresAndWithdrawsItsExactServerPairs(t *testing.T) {
	service, concrete, backend := newOutputNodeRuntime(t)
	checkOutputSubscription(t, service.Setup())
	local := concrete.LocalDevice().(*spine.DeviceLocal)
	sink := &powerLimitSink{}
	ski := strings.Repeat("b", 40)
	remote := spine.NewDeviceRemote(local, ski, spine.NewSender(sink))
	remote.UpdateDevice(&spinemodel.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &spinemodel.DeviceAddressType{Device: util.Ptr(spinemodel.AddressDeviceType("paired-measurement-client"))},
	})
	clientEntity := spine.NewEntityRemote(remote, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1})
	client := spine.NewFeatureRemote(3, clientEntity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeClient)
	clientEntity.AddFeature(client)
	remote.AddEntity(clientEntity)
	local.AddRemoteDeviceForSki(ski, remote)
	bridge := newRawFeatureRuntimeBridge(local, func() uint64 { return 1 }, time.Now, nil)
	checkOutputSubscription(t, bridge.attachRemoteSubscriptions(t.TempDir()))
	backend.(*serviceBackend).rawFeatures = bridge
	instance := bridge.remoteSubscriptions.session
	checkOutputSubscription(t, instance.Trust(ski, true))
	checkOutputSubscription(t, instance.Connect(ski, true))
	node, err := OpenOutputNode(backend)
	checkOutputSubscription(t, err)

	pairs := make([]session.Pair, 0, 2)
	for _, address := range []string{"na", "nb"} {
		checkOutputSubscription(t, node.AddEntity("Inverter", address, ""))
		entity := node.byLetter[address]
		server := spine.NewFeatureLocal(entity.NextFeatureId(), entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
		server.AddFunctionType(spinemodel.FunctionTypeMeasurementListData, true, false)
		pair := session.Pair{
			Client: *client.Address(), Server: *server.Address(), ServerFeatureType: spinemodel.FeatureTypeTypeMeasurement,
		}
		checkOutputSubscription(t, instance.AcceptRemoteSubscribe(ski, pair))
		node.ReconcileOutputSubscriptions()
		if got := len(local.SubscriptionManager().SubscriptionsOnFeature(pair.Server)); got != 0 {
			t.Fatalf("unpublished feature already has %d subscriptions", got)
		}
		entity.AddFeature(server)
		node.ReconcileOutputSubscriptions()
		node.ReconcileOutputSubscriptions()
		if got := len(local.SubscriptionManager().SubscriptionsOnFeature(pair.Server)); got != 1 {
			t.Fatalf("published feature has %d subscriptions, want one", got)
		}
		pairs = append(pairs, pair)
	}

	checkOutputSubscription(t, node.RemoveEntity("na"))
	records := instance.Established()
	if len(records) != 1 || records[0].Pair.Server.String() != pairs[1].Server.String() {
		t.Fatalf("withdrawal changed the wrong retained subscriptions: %+v", records)
	}
	for i, want := range []int{0, 1} {
		if got := len(local.SubscriptionManager().SubscriptionsOnFeature(pairs[i].Server)); got != want {
			t.Fatalf("server %s has %d subscriptions after withdrawal, want %d", pairs[i].Server.String(), got, want)
		}
	}
}

func checkOutputSubscription(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

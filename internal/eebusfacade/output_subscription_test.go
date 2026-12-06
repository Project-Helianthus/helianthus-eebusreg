package eebusfacade

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipcert "github.com/Project-Helianthus/helianthus-ship-go/cert"
	shipmodel "github.com/Project-Helianthus/helianthus-ship-go/model"
	"github.com/Project-Helianthus/helianthus-ship-go/ship"
	shipws "github.com/Project-Helianthus/helianthus-ship-go/ws"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
	"github.com/gorilla/websocket"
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

func TestOutputStopNotifiesPeerAndRetainsServerPairs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	service, backend, wirePeer, ski := newOutputStopPeer(t, ctx)
	local := service.LocalDevice()
	root := t.TempDir()
	bridge := newRawFeatureRuntimeBridge(local, func() uint64 { return 1 }, time.Now, nil)
	checkOutputSubscription(t, bridge.attachRemoteSubscriptions(root))
	backend.(*serviceBackend).rawFeatures = bridge
	instance := bridge.remoteSubscriptions.session
	node, err := OpenOutputNode(backend)
	checkOutputSubscription(t, err)
	checkOutputSubscription(t, node.AddEntity("Inverter", "na", ""))
	entity := node.byLetter["na"]
	checkOutputSubscription(t, node.AddEntity("PV String", "nb", "na"))
	child := node.byLetter["nb"]
	support := OutputUseCase{
		Actor: spinemodel.UseCaseActorTypeMonitoredUnit, Name: spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption,
		Version: "1.0.0", Available: true, Features: []string{"measurement"},
	}
	_, err = node.RegisterUseCase("na", support)
	checkOutputSubscription(t, err)
	if !node.HasUseCaseSupport("na", support.Actor, support.Name) {
		t.Fatal("output use case was not advertised before stop")
	}
	cem := local.EntityForType(spinemodel.EntityTypeTypeCEM)
	cem.AddUseCaseSupport(support.Actor, support.Name, support.Version, "", true, nil)

	peer := local.RemoteDeviceForSki(ski).(*spine.DeviceRemote)
	peer.UpdateDevice(&spinemodel.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &spinemodel.DeviceAddressType{Device: util.Ptr(spinemodel.AddressDeviceType("stop-peer"))},
	})
	peerManagement := peer.Entity([]spinemodel.AddressEntityType{0})
	peerManagement.UpdateDeviceAddress(*peer.Address())
	peerManagement.RemoveAllFeatures()
	peerManagement.AddFeature(spine.NewFeatureRemote(0, peerManagement, spinemodel.FeatureTypeTypeNodeManagement, spinemodel.RoleTypeSpecial))
	clientEntity := spine.NewEntityRemote(peer, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1})
	client := spine.NewFeatureRemote(3, clientEntity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeClient)
	clientEntity.AddFeature(client)
	peer.AddEntity(clientEntity)
	checkOutputSubscription(t, local.SubscriptionManager().AddSubscription(peer, spinemodel.SubscriptionManagementRequestCallType{
		ClientAddress: spine.NodeManagementAddress(peer.Address()), ServerAddress: local.NodeManagement().Address(),
		ServerFeatureType: util.Ptr(spinemodel.FeatureTypeTypeNodeManagement),
	}))
	checkOutputSubscription(t, instance.Trust(ski, true))
	checkOutputSubscription(t, instance.Connect(ski, true))
	server := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	pair := session.Pair{Client: *client.Address(), Server: *server.Address(), ServerFeatureType: server.Type()}
	checkOutputSubscription(t, instance.AcceptRemoteSubscribe(ski, pair))
	node.ReconcileOutputSubscriptions()
	retained := instance.Established()
	if len(retained) != 1 || retained[0].Role != session.RoleLocalServer || retained[0].Peer != ski ||
		!reflect.DeepEqual(retained[0].Pair, pair) || len(local.SubscriptionManager().SubscriptionsOnFeature(pair.Server)) != 1 {
		t.Fatal("synthetic peer had no retained live output subscription before stop")
	}

	checkOutputSubscription(t, backend.Close())
	select {
	case <-wirePeer.closed:
	case <-ctx.Done():
		t.Fatal("SHIP peer did not observe the connection close")
	}
	if local.Entity(entity.Address().Entity) != nil || local.Entity(child.Address().Entity) != nil ||
		node.HasUseCaseSupport("na", support.Actor, support.Name) {
		t.Error("stopped node still exposes the output entity or its use case")
	}
	if len(local.SubscriptionManager().SubscriptionsOnFeature(pair.Server)) != 0 {
		t.Error("stopped node kept a live subscription on the removed server")
	}
	removed := []spinemodel.EntityAddressType{*child.Address(), *entity.Address()}
	requireOutputStopNotifies(t, wirePeer.drain(), removed, *cem.Address(), *spine.NodeManagementAddress(peer.Address()))

	reopenedService, concrete, reopened := newOutputNodeRuntime(t)
	checkOutputSubscription(t, reopenedService.Setup())
	reopenedBridge := newRawFeatureRuntimeBridge(concrete.LocalDevice(), func() uint64 { return 1 }, time.Now, nil)
	checkOutputSubscription(t, reopenedBridge.attachRemoteSubscriptions(root))
	reopened.(*serviceBackend).rawFeatures = reopenedBridge
	if got := reopenedBridge.remoteSubscriptions.session.Established(); !reflect.DeepEqual(got, retained) {
		t.Fatalf("reopened feature pairs = %+v, want %+v", got, retained)
	}
}

func requireOutputStopNotifies(t *testing.T, messages [][]byte, removed []spinemodel.EntityAddressType, cem spinemodel.EntityAddressType, peer spinemodel.FeatureAddressType) {
	t.Helper()
	var discovery []spinemodel.EntityAddressType
	var useCases bool
	for _, message := range messages {
		var wire spinemodel.Datagram
		if err := json.Unmarshal(message, &wire); err != nil {
			t.Fatal(err)
		}
		header := wire.Datagram.Header
		for _, cmd := range wire.Datagram.Payload.Cmd {
			if cmd.NodeManagementSubscriptionDeleteCall != nil {
				t.Error("stopping sent an explicit subscription delete")
			}
			if header.CmdClassifier == nil || *header.CmdClassifier != spinemodel.CmdClassifierTypeNotify ||
				header.AddressSource.String() != spine.NodeManagementAddress(cem.Device).String() ||
				header.AddressDestination.String() != peer.String() {
				continue
			}
			if data := cmd.NodeManagementDetailedDiscoveryData; data != nil {
				for _, info := range data.EntityInformation {
					description := info.Description
					if description != nil && description.EntityAddress != nil && description.LastStateChange != nil &&
						*description.LastStateChange == spinemodel.NetworkManagementStateChangeTypeRemoved {
						discovery = append(discovery, *description.EntityAddress)
					}
				}
			}
			if data := cmd.NodeManagementUseCaseData; data != nil && len(data.UseCaseInformation) == 1 {
				address := data.UseCaseInformation[0].Address
				if address != nil && address.Device != nil && *address.Device == *cem.Device && slices.Equal(address.Entity, cem.Entity) {
					useCases = true
				}
			}
		}
	}
	if !reflect.DeepEqual(discovery, removed) || !useCases {
		t.Errorf("peer received detailed-discovery removals=%v and use-case update=%t: %q", discovery, useCases, messages)
	}
}

func newOutputStopPeer(t *testing.T, ctx context.Context) (*eebusservicebridge.Service, Backend, *outputStopPeer, string) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	checkOutputSubscription(t, err)
	endpoint := listener.Addr().(*net.TCPAddr).AddrPort()
	checkOutputSubscription(t, listener.Close())
	serverCert, err := shipcert.CreateCertificate("", "Helianthus", "RO", "stop-server")
	checkOutputSubscription(t, err)
	clientCert, err := shipcert.CreateCertificate("", "Helianthus", "RO", "stop-client")
	checkOutputSubscription(t, err)
	serverSKI, ski := certificateSKI(t, serverCert), certificateSKI(t, clientCert)
	service, err := newEEBusService(RuntimeConfig{
		Interface: "fixture-interface", ListenPort: int(endpoint.Port()), ListenAddress: endpoint,
	}, runtimeMaterial{certificate: serverCert, localSKI: serverSKI, nodeToken: runtimeTestNodeToken}, newRuntimeServiceReader(nil))
	checkOutputSubscription(t, err)
	concrete := service.(*eebusservicebridge.Service)
	t.Cleanup(concrete.Shutdown)
	checkOutputSubscription(t, concrete.Setup())
	concrete.RegisterRemoteSKI(ski)
	acquisition := &runtimeAcquisition{service: service}
	acquisition.adoptOutput(service)
	backend, err := acquisition.startBackend()
	checkOutputSubscription(t, err)
	t.Cleanup(func() { _ = backend.Close() })

	dialer := websocket.Dialer{
		Subprotocols: []string{shipapi.ShipWebsocketSubProtocol},
		TLSClientConfig: &tls.Config{
			Certificates: []tls.Certificate{clientCert}, MinVersion: tls.VersionTLS12,
			InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection pins the synthetic certificate.
			VerifyConnection: func(state tls.ConnectionState) error {
				if len(state.PeerCertificates) != 1 || !bytes.Equal(state.PeerCertificates[0].Raw, serverCert.Certificate[0]) {
					return errors.New("unexpected synthetic SHIP certificate")
				}
				return nil
			},
		},
	}
	connection, response, err := dialer.DialContext(ctx, "wss://"+endpoint.String()+"/ship/", nil)
	if response != nil && response.Body != nil {
		defer func() { checkOutputSubscription(t, response.Body.Close()) }()
	}
	checkOutputSubscription(t, err)
	peer := &outputStopPeer{
		WebsocketConnection: shipws.NewWebsocketConnection(connection, serverSKI),
		messages:            make(chan []byte, 32), closed: make(chan struct{}),
	}
	client := ship.NewConnectionHandler(peer, peer, ship.ShipRoleClient, "stop-client", serverSKI, canonicalRuntimeSHIPID(runtimeTestNodeToken))
	t.Cleanup(func() { client.CloseConnection(false, 0, "") })
	client.Run()
	select {
	case <-peer.messages:
	case <-peer.closed:
		t.Fatal("synthetic SHIP peer closed before receiving SPINE discovery")
	case <-ctx.Done():
		t.Fatal("synthetic SHIP peer received no initial SPINE discovery")
	}
	return concrete, backend, peer, ski
}

type outputStopPeer struct {
	*shipws.WebsocketConnection
	messages chan []byte
	closed   chan struct{}
}

func (*outputStopPeer) IsRemoteServiceForSKIPaired(string) bool { return true }
func (*outputStopPeer) IsAutoAcceptEnabled() bool               { return false }
func (*outputStopPeer) AllowWaitingForTrust(string) bool        { return false }
func (*outputStopPeer) ReportServiceShipID(string, string)      {}

func (peer *outputStopPeer) SetupRemoteDevice(string, shipapi.ShipConnectionDataWriterInterface) shipapi.ShipConnectionDataReaderInterface {
	return peer
}

func (peer *outputStopPeer) HandleConnectionClosed(shipapi.ShipConnectionInterface, bool) {
	close(peer.closed)
}

func (peer *outputStopPeer) HandleShipPayloadMessage(message []byte) {
	peer.messages <- message
}

func (peer *outputStopPeer) WriteMessageToWebsocketConnection(message []byte) error {
	if bytes.Equal(message, shipmodel.ShipInit) {
		return nil
	}
	return peer.WebsocketConnection.WriteMessageToWebsocketConnection(message)
}

func (peer *outputStopPeer) HandleShipHandshakeStateUpdate(_ string, state shipmodel.ShipState) {
	// The client must be waiting for the init reply before the loopback server can send it.
	if state.State == shipmodel.CmiStateClientWait {
		_ = peer.WebsocketConnection.WriteMessageToWebsocketConnection(shipmodel.ShipInit)
	}
}

func (peer *outputStopPeer) drain() [][]byte {
	var messages [][]byte
	for {
		select {
		case message := <-peer.messages:
			messages = append(messages, message)
		default:
			return messages
		}
	}
}

func checkOutputSubscription(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

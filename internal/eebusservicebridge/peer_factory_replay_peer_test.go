package eebusservicebridge_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipcert "github.com/Project-Helianthus/helianthus-ship-go/cert"
	"github.com/Project-Helianthus/helianthus-ship-go/hub"
	shiplog "github.com/Project-Helianthus/helianthus-ship-go/logging"
	"github.com/Project-Helianthus/helianthus-ship-go/mdns"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type replayPeer struct {
	local           *spine.DeviceLocal
	server          spineapi.FeatureLocalInterface
	measure         spineapi.FeatureLocalInterface
	limit           spineapi.FeatureLocalInterface
	subs            *session.Instance
	hub             *hub.Hub
	ski             string
	shipLog         *replaySHIPLog
	connections     chan replayConnection
	mu              sync.Mutex
	active          map[string]chan struct{}
	connectionCount atomic.Uint64
	closedCount     atomic.Uint64
}

type replayConnection struct {
	ski      string
	peer     *replayPeer
	frames   chan model.DatagramType
	errors   chan error
	receiver func() *spine.DeviceRemote
	host     *replayHostEndpoint
	journal  *replayJournal
	done     chan struct{}
}

type replayHostEndpoint struct {
	mu      sync.Mutex
	address model.AddressDeviceType
	sender  spineapi.SenderInterface
}

type replayWireWriter func([]byte)

func (write replayWireWriter) WriteShipMessageWithPayload(payload []byte) { write(payload) }

func TestReplayPeerWaitsForApprovedTraffic(t *testing.T) {
	local := spine.NewDeviceLocal("", "", "", "peer", "d:_n:peer", model.DeviceTypeTypeEnergyManagementSystem, model.NetworkManagementFeatureSetTypeSmart)
	subs, err := session.Attach(session.AttachConfig{Device: local, StateRoot: t.TempDir()})
	requireReplay(t, err)
	t.Cleanup(func() { requireReplay(t, subs.Close()) })
	peer := &replayPeer{local: local, subs: subs, connections: make(chan replayConnection, 1)}
	ski := strings.Repeat("a", 40)
	var writes atomic.Uint64
	reader := peer.SetupRemoteDevice(ski, replayWireWriter(func([]byte) { writes.Add(1) }))
	if writes.Load() != 0 || local.RemoteDeviceForSki(ski) != nil {
		t.Fatal("peer started discovery before the host opened its application session")
	}
	remote := model.AddressDeviceType("d:_n:host")
	sender := spine.NewSender(replayWireWriter(reader.HandleShipPayloadMessage))
	command := model.CmdType{NodeManagementDetailedDiscoveryData: &model.NodeManagementDetailedDiscoveryDataType{}}
	_, err = sender.Request(model.CmdClassifierTypeRead, spine.NodeManagementAddress(&remote), local.NodeManagement().Address(), false, []model.CmdType{command})
	requireReplay(t, err)
	device := local.RemoteDeviceForSki(ski)
	if device == nil || writes.Load() == 0 {
		t.Fatal("peer did not attach and start discovery on the host's first frame")
	}
	_, err = sender.Request(model.CmdClassifierTypeRead, spine.NodeManagementAddress(&remote), local.NodeManagement().Address(), false, []model.CmdType{command})
	requireReplay(t, err)
	if local.RemoteDeviceForSki(ski) != device {
		t.Fatal("second frame replaced the attached remote device")
	}
}

func TestReplayPeerReplacementClosesEarlierLink(t *testing.T) {
	local := spine.NewDeviceLocal("", "", "", "peer", "d:_n:peer", model.DeviceTypeTypeEnergyManagementSystem, model.NetworkManagementFeatureSetTypeSmart)
	subs, err := session.Attach(session.AttachConfig{Device: local, StateRoot: t.TempDir()})
	requireReplay(t, err)
	t.Cleanup(func() { requireReplay(t, subs.Close()) })
	peer := &replayPeer{local: local, subs: subs, connections: make(chan replayConnection, 2)}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ski, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	writer := replayWireWriter(func([]byte) {})
	peer.SetupRemoteDevice(ski, writer)
	first := nextReplayConnection(t, ctx, peer)
	peer.SetupRemoteDevice(other, writer)
	distinct := nextReplayConnection(t, ctx, peer)
	select {
	case <-first.done:
		t.Fatal("a different partner replaced the earlier link")
	default:
	}
	peer.SetupRemoteDevice(ski, writer)
	first.waitClosed(t, ctx)
	newer := nextReplayConnection(t, ctx, peer)
	if newer.ski != ski || newer.done == first.done {
		t.Fatal("waiting for closure did not leave the replacement queued")
	}
	peer.RemoteSKIDisconnected(ski)
	newer.waitClosed(t, ctx)
	select {
	case <-distinct.done:
		t.Fatal("closing one partner affected the other")
	default:
	}
}

var errReplayLinkClosed = errors.New("SHIP link closed")

func TestReplayFrameWaitReportsClosedLink(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	connection := replayConnection{frames: make(chan model.DatagramType, 1), done: make(chan struct{})}
	match := func(model.DatagramType) bool { return true }
	connection.frames <- model.DatagramType{}
	if _, err := connection.frame(ctx, match); err != nil {
		t.Fatalf("frame wait on an open link: %v", err)
	}
	close(connection.done)
	_, err := connection.frame(ctx, match)
	if !errors.Is(err, errReplayLinkClosed) {
		t.Fatalf("frame wait after link closure = %v, want %v", err, errReplayLinkClosed)
	}
}

func (connection replayConnection) HandleShipPayloadMessage(payload []byte) {
	var frame model.Datagram
	if err := json.Unmarshal(payload, &frame); err != nil {
		select {
		case connection.errors <- err:
		default:
		}
		return
	}
	connection.journal.record(frame.Datagram)
	remote := connection.receiver()
	remote.HandleShipPayloadMessage(payload)
	connection.host.mu.Lock()
	if connection.host.address == "" {
		if address := remote.Address(); address != nil && *address != "" {
			connection.host.address = *address
			connection.host.sender = remote.Sender()
		}
	}
	connection.host.mu.Unlock()
	select {
	case connection.frames <- frame.Datagram:
	default:
		select {
		case connection.errors <- errors.New("synthetic replay frame queue overflow"):
		default:
		}
	}
}

func (peer *replayPeer) SetupRemoteDevice(ski string, writer shipapi.ShipConnectionDataWriterInterface) shipapi.ShipConnectionDataReaderInterface {
	connection := replayConnection{
		ski: ski, peer: peer, frames: make(chan model.DatagramType, 512), errors: make(chan error, 1), journal: &replayJournal{}, done: make(chan struct{}),
		host: &replayHostEndpoint{},
		receiver: sync.OnceValue(func() *spine.DeviceRemote {
			// Setup immediately sends discovery. Let the host open its application session first.
			return peer.local.SetupRemoteDevice(ski, writer).(*spine.DeviceRemote)
		}),
	}
	if err := peer.subs.Trust(ski, true); err != nil {
		connection.errors <- err
	}
	peer.mu.Lock()
	if peer.active == nil {
		peer.active = make(map[string]chan struct{})
	}
	if previous := peer.active[ski]; previous != nil {
		close(previous)
	}
	peer.active[ski] = connection.done
	peer.mu.Unlock()
	peer.connectionCount.Add(1)
	peer.connections <- connection
	return connection
}

func (peer *replayPeer) RemoteSKIConnected(ski string) {
	if peer.shipLog != nil {
		peer.shipLog.observePeer(peer.ski, ski)
	}
	peer.subs.RemoteSKIConnected(nil, ski)
}

func (peer *replayPeer) RemoteSKIDisconnected(ski string) {
	if peer.shipLog != nil {
		peer.shipLog.peerDisconnected(peer.ski, ski)
	}
	peer.mu.Lock()
	done := peer.active[ski]
	delete(peer.active, ski)
	peer.mu.Unlock()
	peer.subs.RemoteSKIDisconnected(nil, ski)
	peer.local.RemoveRemoteDevice(ski)
	peer.closedCount.Add(1)
	if done != nil {
		close(done)
	}
}

func (*replayPeer) AllowWaitingForTrust(string) bool                                  { return true }
func (*replayPeer) VisibleRemoteServicesUpdated([]shipapi.RemoteService)              {}
func (*replayPeer) ServiceShipIDUpdate(string, string)                                {}
func (*replayPeer) ServicePairingDetailUpdate(string, *shipapi.ConnectionStateDetail) {}

func startReplayPeer(t *testing.T, recorded twoHostRecording, network replayNetwork, name string, publishes, consumes bool) *replayPeer {
	t.Helper()
	certificate, err := shipcert.CreateCertificate("", "Synthetic", "ZZ", name)
	requireReplay(t, err)
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	requireReplay(t, err)
	ski, err := shipcert.SkiFromCertificate(leaf)
	requireReplay(t, err)
	local := spine.NewDeviceLocal("", "", "", name, "d:_n:"+name,
		model.DeviceTypeTypeEnergyManagementSystem, model.NetworkManagementFeatureSetTypeSmart)
	peer := &replayPeer{local: local, ski: ski, connections: make(chan replayConnection, 4)}
	if trace, ok := shiplog.Log().(*replaySHIPLog); ok {
		peer.shipLog = trace
		trace.registerPeer(ski, name)
	}
	if publishes {
		grid := spine.NewEntityLocal(local, model.EntityTypeTypeGridConnectionPointOfPremises, []model.AddressEntityType{3}, 0)
		peer.server = grid.GetOrAddFeature(model.FeatureTypeTypeDeviceConfiguration, model.RoleTypeServer)
		for _, command := range []model.CmdType{recorded.InboundDescription, recorded.InboundValue} {
			data, err := command.Data()
			requireReplay(t, err)
			peer.server.AddFunctionType(*data.Function, true, false)
			if failure := peer.server.UpdateData(*data.Function, data.Value, nil, nil); failure != nil {
				t.Fatal(failure.String())
			}
		}
		local.AddEntity(grid)
		grid.AddUseCaseSupport(model.UseCaseActorTypeGridConnectionPoint, model.UseCaseNameTypeMonitoringOfGridConnectionPoint,
			"1.0.0", model.UseCaseDocumentSubRevisionRelease, true, []model.UseCaseScenarioSupportType{1})
	}
	if consumes {
		guard := spine.NewEntityLocal(local, model.EntityTypeTypeCEM, []model.AddressEntityType{7}, time.Second)
		peer.measure = guard.GetOrAddFeature(model.FeatureTypeTypeMeasurement, model.RoleTypeClient)
		peer.limit = guard.GetOrAddFeature(model.FeatureTypeTypeLoadControl, model.RoleTypeClient)
		local.AddEntity(guard)
		feature := guard.GetOrAddFeature(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeServer)
		feature.AddFunctionType(model.FunctionTypeDeviceDiagnosisHeartbeatData, true, false)
		guard.HeartbeatManager().SetLocalFeature(guard, feature)
		requireReplay(t, guard.HeartbeatManager().StartHeartbeat())
		t.Cleanup(guard.HeartbeatManager().StopHeartbeat)
		guard.AddUseCaseSupport(model.UseCaseActorTypeEnergyGuard, model.UseCaseNameTypeLimitationOfPowerProduction,
			"1.0.0", model.UseCaseDocumentSubRevisionRelease, true, []model.UseCaseScenarioSupportType{1, 2, 3, 4})
	}
	peer.subs, err = session.Attach(session.AttachConfig{Device: local, StateRoot: t.TempDir()})
	requireReplay(t, err)
	t.Cleanup(func() { requireReplay(t, peer.subs.Close()) })
	service := shipapi.NewServiceDetails(ski)
	service.SetShipID(name)
	service.SetDeviceType(string(model.DeviceTypeTypeEnergyManagementSystem))
	port := reserveReplayPortOn(t, network.address)
	// Browsers keep one service for each instance name, and another test run on this computer starts partners of the same names.
	discovery := mdns.NewMDNS(ski, "Synthetic", name, service.DeviceType(), name, name+"-"+ski[:16], int(port), []string{network.interfaceName}, mdns.MdnsProviderSelectionGoZeroConfOnly)
	peer.hub, err = hub.NewHubWithListenerPolicy(peer, discovery, int(port), certificate, service,
		shipapi.ListenerPolicy{ListenAddress: replayEndpoint(network.address, port), DiscoveryEnabled: true})
	requireReplay(t, err)
	t.Cleanup(peer.hub.Shutdown)
	peer.hub.SetAutoAccept(true)
	requireReplay(t, peer.hub.SetPairingRegistration(true))
	requireReplay(t, peer.hub.StartWithPolicy())
	return peer
}

func (connection replayConnection) frame(ctx context.Context, match func(model.DatagramType) bool) (model.DatagramType, error) {
	for {
		select {
		case frame := <-connection.frames:
			if match(frame) {
				return frame, nil
			}
		case err := <-connection.errors:
			return model.DatagramType{}, err
		case <-connection.done:
			return model.DatagramType{}, errReplayLinkClosed
		case <-ctx.Done():
			return model.DatagramType{}, ctx.Err()
		}
	}
}

func (connection replayConnection) sender(t *testing.T, ctx context.Context) (spineapi.SenderInterface, *model.FeatureAddressType) {
	t.Helper()
	var address model.AddressDeviceType
	var sender spineapi.SenderInterface
	waitReplay(t, ctx, "peer discovery", func() bool {
		connection.host.mu.Lock()
		address, sender = connection.host.address, connection.host.sender
		connection.host.mu.Unlock()
		return address != ""
	})
	return sender, spine.NodeManagementAddress(&address)
}

func (connection replayConnection) ask(t *testing.T, ctx context.Context, classifier model.CmdClassifierType,
	source, target *model.FeatureAddressType, command model.CmdType,
) model.CmdType {
	t.Helper()
	sender, _ := connection.sender(t, ctx)
	counter, err := sender.Request(classifier, source, target, classifier != model.CmdClassifierTypeRead, []model.CmdType{command})
	requireReplay(t, err)
	frame, err := connection.frame(ctx, func(frame model.DatagramType) bool {
		header := frame.Header
		return header.MsgCounterReference != nil && *header.MsgCounterReference == *counter &&
			header.AddressSource != nil && header.AddressSource.String() == target.String() &&
			header.AddressDestination != nil && header.AddressDestination.String() == source.String()
	})
	if err != nil {
		t.Fatalf("waiting for a matching SPINE frame for %s request %d: %v", classifier, *counter, err)
	}
	if len(frame.Payload.Cmd) != 1 {
		t.Fatalf("response to SPINE counter %d has %d commands", *counter, len(frame.Payload.Cmd))
	}
	response := frame.Payload.Cmd[0]
	if command.NodeManagementSubscriptionData != nil || command.NodeManagementBindingData != nil {
		classifier := frame.Header.CmdClassifier
		if classifier == nil {
			t.Fatalf("list read %d: response has no classifier", *counter)
		}
		if *classifier != model.CmdClassifierTypeReply || response.ResultData != nil {
			t.Fatalf("list read %d: want reply data, got classifier %s and result %+v", *counter, *classifier, response.ResultData)
		}
	}
	return response
}

func (connection replayConnection) discovery(t *testing.T, ctx context.Context) *model.NodeManagementDetailedDiscoveryDataType {
	t.Helper()
	_, remote := connection.sender(t, ctx)
	return connection.ask(t, ctx, model.CmdClassifierTypeRead, connection.peer.local.NodeManagement().Address(), remote,
		model.CmdType{NodeManagementDetailedDiscoveryData: &model.NodeManagementDetailedDiscoveryDataType{}}).NodeManagementDetailedDiscoveryData
}

func replayInverterFeature(discovery *model.NodeManagementDetailedDiscoveryDataType, feature model.FeatureTypeType) *model.FeatureAddressType {
	if discovery == nil {
		return nil
	}
	for _, entity := range discovery.EntityInformation {
		description := entity.Description
		if description == nil || description.EntityType == nil || *description.EntityType != model.EntityTypeTypeInverter || description.EntityAddress == nil {
			continue
		}
		for _, item := range discovery.FeatureInformation {
			desc := item.Description
			if desc != nil && desc.FeatureAddress != nil && desc.FeatureType != nil && desc.Role != nil &&
				slices.Equal(desc.FeatureAddress.Entity, description.EntityAddress.Entity) &&
				*desc.FeatureType == feature && *desc.Role == model.RoleTypeServer {
				return desc.FeatureAddress
			}
		}
	}
	return nil
}

func requireReplayACK(t *testing.T, command model.CmdType) {
	t.Helper()
	if command.ResultData == nil || command.ResultData.ErrorNumber == nil || *command.ResultData.ErrorNumber != model.ErrorNumberTypeNoError {
		t.Fatalf("expected a correlated SPINE acknowledgement, got %+v", command.ResultData)
	}
}

func (connection replayConnection) inverter(t *testing.T, ctx context.Context, feature model.FeatureTypeType) *model.FeatureAddressType {
	t.Helper()
	var address *model.FeatureAddressType
	waitReplay(t, ctx, "inverter feature "+string(feature), func() bool {
		address = replayInverterFeature(connection.discovery(t, ctx), feature)
		return address != nil
	})
	return address
}

func replayHasMeasurement(command model.CmdType, wanted int64) bool {
	return command.MeasurementListData != nil && slices.ContainsFunc(command.MeasurementListData.MeasurementData, func(row model.MeasurementDataType) bool {
		return row.Value != nil && row.Value.GetValue() == float64(wanted)
	})
}

func (connection replayConnection) requireRead(t *testing.T, ctx context.Context, target *model.FeatureAddressType, value int64) {
	t.Helper()
	waitReplay(t, ctx, "SemReg measurement on the peer", func() bool {
		reply := connection.ask(t, ctx, model.CmdClassifierTypeRead, connection.peer.measure.Address(), target,
			model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
		return replayHasMeasurement(reply, value)
	})
}

func (connection replayConnection) subscription(t *testing.T, ctx context.Context, target *model.FeatureAddressType, release bool) {
	t.Helper()
	_, remote := connection.sender(t, ctx)
	client := connection.peer.measure.Address()
	command := model.CmdType{NodeManagementSubscriptionRequestCall: spine.NewNodeManagementSubscriptionRequestCallType(client, target, model.FeatureTypeTypeMeasurement)}
	if release {
		command = model.CmdType{NodeManagementSubscriptionDeleteCall: spine.NewNodeManagementSubscriptionDeleteCallType(client, target)}
	}
	requireReplayACK(t, connection.ask(t, ctx, model.CmdClassifierTypeCall, connection.peer.local.NodeManagement().Address(), remote, command))
}

func (connection replayConnection) requireSubscriptionList(t *testing.T, ctx context.Context, target *model.FeatureAddressType, want int) {
	t.Helper()
	_, remote := connection.sender(t, ctx)
	reply := connection.ask(t, ctx, model.CmdClassifierTypeRead, connection.peer.local.NodeManagement().Address(), remote,
		model.CmdType{NodeManagementSubscriptionData: &model.NodeManagementSubscriptionDataType{}})
	if reply.NodeManagementSubscriptionData == nil {
		t.Fatal("subscription list reply has no subscription data")
	}
	client := connection.peer.measure.Address()
	matches := 0
	for _, entry := range reply.NodeManagementSubscriptionData.SubscriptionEntry {
		if reflect.DeepEqual(entry.ClientAddress, client) && reflect.DeepEqual(entry.ServerAddress, target) {
			matches++
		}
	}
	if matches != want {
		t.Fatalf("subscription list has %d entries for %s to %s, want %d", matches, client, target, want)
	}
}

func (connection replayConnection) requireBindingList(t *testing.T, ctx context.Context, client, target *model.FeatureAddressType) {
	t.Helper()
	_, remote := connection.sender(t, ctx)
	reply := connection.ask(t, ctx, model.CmdClassifierTypeRead, connection.peer.local.NodeManagement().Address(), remote,
		model.CmdType{NodeManagementBindingData: &model.NodeManagementBindingDataType{}})
	if reply.NodeManagementBindingData == nil {
		t.Fatal("binding list reply has no binding data")
	}
	matches := 0
	for _, entry := range reply.NodeManagementBindingData.BindingEntry {
		if reflect.DeepEqual(entry.ClientAddress, client) && reflect.DeepEqual(entry.ServerAddress, target) {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("binding list has %d entries for %s to %s, want 1", matches, client, target)
	}
}

func (connection replayConnection) requireOwnerWrite(t *testing.T, ctx context.Context, factory *replayOwnerFactory, recorded twoHostRecording) {
	t.Helper()
	target := connection.inverter(t, ctx, model.FeatureTypeTypeLoadControl)
	source := connection.peer.limit.Address()
	_, remote := connection.sender(t, ctx)
	bind := model.CmdType{NodeManagementBindingRequestCall: spine.NewNodeManagementBindingRequestCallType(source, target, model.FeatureTypeTypeLoadControl)}
	requireReplayACK(t, connection.ask(t, ctx, model.CmdClassifierTypeCall, connection.peer.local.NodeManagement().Address(), remote, bind))
	connection.requireBindingList(t, ctx, source, target)
	read := connection.ask(t, ctx, model.CmdClassifierTypeRead, source, target,
		model.CmdType{LoadControlLimitDescriptionListData: &model.LoadControlLimitDescriptionListDataType{}})
	if read.LoadControlLimitDescriptionListData == nil || len(read.LoadControlLimitDescriptionListData.LoadControlLimitDescriptionData) != 1 {
		t.Fatal("load control did not advertise exactly one limit")
	}
	id := read.LoadControlLimitDescriptionListData.LoadControlLimitDescriptionData[0].LimitId
	if id == nil {
		t.Fatal("load control advertisement lacks a limit address")
	}
	write := recorded.LimitWrite
	row := write.LoadControlLimitListData.LoadControlLimitData[0]
	row.LimitId = id
	write.LoadControlLimitListData = &model.LoadControlLimitListDataType{LoadControlLimitData: []model.LoadControlLimitDataType{row}}
	waitReplay(t, ctx, "limit acknowledgement after the first heartbeat", func() bool {
		reply := connection.ask(t, ctx, model.CmdClassifierTypeWrite, source, target, write)
		if reply.ResultData != nil && reply.ResultData.ErrorNumber != nil &&
			*reply.ResultData.ErrorNumber == model.ErrorNumberTypeCommandRejected {
			return false
		}
		requireReplayACK(t, reply)
		return true
	})
	select {
	case call := <-factory.calls:
		args := call.Request.Arguments
		if call.Request.Operation.ID != recorded.Expected.Operation || !strings.HasPrefix(string(call.Route.BindingID), string(replayBinding)+"@") ||
			len(args) != 1 || args[0].ID != recorded.Expected.Argument || args[0].Value.Quantity == nil ||
			args[0].Value.Quantity.Unit != "unit.watt" || args[0].Value.Quantity.Number.Coefficient != recorded.Expected.OwnerCoefficient ||
			args[0].Value.Quantity.Number.Exponent10 != recorded.Expected.OwnerExponent {
			t.Fatalf("unexpected SemReg owner dispatch: %+v", call.Request)
		}
	case <-ctx.Done():
		t.Fatal("acknowledged wire write did not reach a SemReg setting owner")
	}
}

type replayJournal struct {
	mu      sync.Mutex
	notices []model.DatagramType
}

func (journal *replayJournal) removed(target *model.FeatureAddressType) bool {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	for _, frame := range journal.notices {
		for _, command := range frame.Payload.Cmd {
			if data := command.NodeManagementDetailedDiscoveryData; data != nil {
				for _, item := range data.EntityInformation {
					desc := item.Description
					if desc != nil && desc.EntityAddress != nil && desc.EntityAddress.Device != nil &&
						*desc.EntityAddress.Device == *target.Device && slices.Equal(desc.EntityAddress.Entity, target.Entity) &&
						desc.LastStateChange != nil && *desc.LastStateChange == model.NetworkManagementStateChangeTypeRemoved {
						return true
					}
				}
			}
		}
	}
	return false
}

func (journal *replayJournal) record(frame model.DatagramType) {
	if frame.Header.CmdClassifier != nil && *frame.Header.CmdClassifier == model.CmdClassifierTypeNotify {
		journal.mu.Lock()
		journal.notices = append(journal.notices, frame)
		journal.mu.Unlock()
	}
}

func (connection replayConnection) notifications(source *model.FeatureAddressType, value int64) int {
	connection.journal.mu.Lock()
	defer connection.journal.mu.Unlock()
	count := 0
	client := connection.peer.measure.Address()
	for _, frame := range connection.journal.notices {
		header := frame.Header
		if header.AddressSource != nil && header.AddressSource.String() == source.String() &&
			header.AddressDestination != nil && header.AddressDestination.String() == client.String() &&
			slices.ContainsFunc(frame.Payload.Cmd, func(command model.CmdType) bool { return replayHasMeasurement(command, value) }) {
			count++
		}
	}
	return count
}

func (connection replayConnection) requireUpdate(t *testing.T, ctx context.Context, owner *replayOwner, target *model.FeatureAddressType, value int64, revision semreg.Uint64, wantNotify bool) {
	t.Helper()
	requireReplay(t, owner.update(ctx, value, revision))
	connection.requireNotifications(t, ctx, target, value, wantNotify)
}

func (connection replayConnection) requireNotifications(t *testing.T, ctx context.Context, target *model.FeatureAddressType, value int64, wantNotify bool) {
	t.Helper()
	connection.requireRead(t, ctx, target, value)
	if wantNotify {
		waitReplay(t, ctx, "restored output subscription notification", func() bool {
			return connection.notifications(target, value) > 0
		})
	}
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	want := 0
	if wantNotify {
		want = 1
	}
	if got := connection.notifications(target, value); got != want {
		t.Fatalf("observed %d notifications for one owner publication, want %d", got, want)
	}
}

func (connection replayConnection) requireClientPair(t *testing.T, ctx context.Context) session.Pair {
	t.Helper()
	var pair session.Pair
	waitReplay(t, ctx, "one accepted subscription for the remote configuration server", func() bool {
		count := 0
		for _, record := range connection.peer.subs.Established() {
			if record.Peer == connection.ski && record.Role == session.RoleLocalServer &&
				record.Pair.Server.String() == connection.peer.server.Address().String() {
				pair = record.Pair
				count++
			}
		}
		return count == 1
	})
	return pair
}

func (connection replayConnection) waitClosed(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-connection.done:
	case <-ctx.Done():
		t.Fatalf("waiting for SHIP close: %v", ctx.Err())
	}
}

func (connection replayConnection) requireRemoval(t *testing.T, ctx context.Context, target *model.FeatureAddressType) {
	t.Helper()
	waitReplay(t, ctx, "addressed entity removal notification", func() bool {
		return connection.journal.removed(target)
	})
}

func (connection replayConnection) hasInverterUseCase(t *testing.T, ctx context.Context, target *model.FeatureAddressType) bool {
	t.Helper()
	_, remote := connection.sender(t, ctx)
	reply := connection.ask(t, ctx, model.CmdClassifierTypeRead, connection.peer.local.NodeManagement().Address(), remote,
		model.CmdType{NodeManagementUseCaseData: &model.NodeManagementUseCaseDataType{}})
	if reply.NodeManagementUseCaseData == nil {
		t.Fatal("peer received no use-case discovery reply")
	}
	for _, entry := range reply.NodeManagementUseCaseData.UseCaseInformation {
		if entry.Address == nil || !slices.Equal(entry.Address.Entity, target.Entity) {
			continue
		}
		for _, support := range entry.UseCaseSupport {
			if support.UseCaseName != nil && *support.UseCaseName == model.UseCaseNameTypeMonitoringOfInverter &&
				support.UseCaseAvailable != nil && *support.UseCaseAvailable {
				return true
			}
		}
	}
	return false
}

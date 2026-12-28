package eebusfacade

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rows "github.com/Project-Helianthus/helianthus-eebusreg/driver/rows/inbound"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type ChargerLimitPeerForTest struct {
	t       *testing.T
	pump    func() []model.FeatureAddressType
	servers []spineapi.FeatureLocalInterface
}

func NewChargerLimitPeerForTest(t *testing.T, ski string, deliver func(RemoteSourceNotice)) *ChargerLimitPeerForTest {
	t.Helper()
	cem := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", model.DeviceTypeTypeEnergyManagementSystem, "")
	client := spine.NewEntityLocal(cem, model.EntityTypeTypeCEM, []model.AddressEntityType{1}, 0)
	cem.AddEntity(client)
	peer := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-chargers", model.DeviceTypeTypeChargingStation, "")
	testPeer := &ChargerLimitPeerForTest{t: t}
	for _, charger := range []model.AddressEntityType{1, 2} {
		station := spine.NewEntityLocal(peer, model.EntityTypeTypeEVSE, []model.AddressEntityType{charger}, 0)
		vehicle := spine.NewEntityLocal(peer, model.EntityTypeTypeEV, []model.AddressEntityType{charger, 1}, 0)
		seedChargingCommandFeatures(vehicle, false)
		peer.AddEntity(station)
		peer.AddEntity(vehicle)
		testPeer.servers = append(testPeer.servers, vehicle.FeatureOfTypeAndRole(model.FeatureTypeTypeLoadControl, model.RoleTypeServer))
	}
	toPeer, toClient := &powerLimitSink{}, &powerLimitSink{}
	clientReceiver := cem.SetupRemoteDevice(ski, toPeer)
	peerReceiver := peer.SetupRemoteDevice("synthetic-cem", toClient)
	t.Cleanup(func() { cem.RemoveRemoteDevice(ski); peer.RemoveRemoteDevice("synthetic-cem") })
	drain := func(sink *powerLimitSink) [][]byte {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		messages := sink.messages
		sink.messages = nil
		return messages
	}
	testPeer.pump = func() (writes []model.FeatureAddressType) {
		for {
			outbound, inbound := drain(toPeer), drain(toClient)
			if len(outbound)+len(inbound) == 0 {
				return writes
			}
			for _, message := range outbound {
				var frame model.Datagram
				if err := json.Unmarshal(message, &frame); err != nil {
					t.Fatal(err)
				}
				if remoteDeref(frame.Datagram.Header.CmdClassifier) == model.CmdClassifierTypeWrite {
					writes = append(writes, *frame.Datagram.Header.AddressDestination)
				}
				peerReceiver.HandleShipPayloadMessage(message)
			}
			for _, message := range inbound {
				clientReceiver.HandleShipPayloadMessage(message)
			}
		}
	}
	testPeer.pump()
	remote := cem.RemoteDeviceForSki(ski)
	sessions := &useCaseSessions{index: 1, up: true}
	useCases := &remoteUseCases{local: cem, cem: client, now: time.Now, session: sessions.get, remotes: make(map[string]*remoteRetainedRemote)}
	t.Cleanup(useCases.stop)
	announcement := &model.NodeManagementUseCaseDataType{}
	for _, charger := range []model.AddressEntityType{1, 2} {
		vehicle := remote.Entity([]model.AddressEntityType{charger, 1})
		address := model.FeatureAddressType{Device: vehicle.Address().Device, Entity: vehicle.Address().Entity}
		announcement.AddUseCaseSupport(address, model.UseCaseActorTypeEV,
			model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment, "1.0.1", "release", true, scenarioRange(1))
	}
	useCases.HandleEvent(spineapi.EventPayload{
		Ski: ski, Device: remote, EventType: spineapi.EventTypeDataChange, Data: announcement,
		CmdClassifier: util.Ptr(model.CmdClassifierTypeReply),
	})
	useCases.requestInboundCommands(ski, 1)
	testPeer.pump()
	for _, charger := range []model.AddressEntityType{1, 2} {
		vehicle := remote.Entity([]model.AddressEntityType{charger, 1})
		for _, feature := range vehicle.Features() {
			for function := range feature.Operations() {
				if data := feature.DataCopy(function); data != nil {
					useCases.HandleEvent(spineapi.EventPayload{Ski: ski, Device: remote, Entity: vehicle,
						Feature: feature, Function: function, EventType: spineapi.EventTypeDataChange,
						CmdClassifier: util.Ptr(model.CmdClassifierTypeReply), Data: data})
				}
			}
		}
	}
	deliver(waitChargerLimitNotice(t, useCases, ski))
	return testPeer
}

func waitChargerLimitNotice(t *testing.T, useCases *remoteUseCases, ski string) RemoteSourceNotice {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
	defer cancel()
	for {
		notice := useCases.qualifiedReadings(runtimeGraphObservation{
			RemoteSKI: ski, Paired: true, SessionState: "connected", SessionIndex: 1,
		})
		if len(notice.Commands) == 4 {
			return notice
		}
		select {
		case <-ctx.Done():
			t.Fatalf("want two qualified phases per charger, got %+v", notice.Commands)
		case <-time.After(time.Millisecond):
		}
	}
}

func (peer *ChargerLimitPeerForTest) RequireOnlyActive(charger int) {
	peer.t.Helper()
	writes := peer.pump()
	want := peer.servers[charger-1].Address().String()
	if len(writes) != 1 || writes[0].String() != want {
		peer.t.Fatalf("native write destinations = %v, want only %s", writes, want)
	}
	for index, server := range peer.servers {
		data := server.DataCopy(model.FunctionTypeLoadControlLimitListData).(*model.LoadControlLimitListDataType)
		limit, ok := rows.ReadPhaseLimit(*data, 7)
		otherPhase, otherOK := rows.ReadPhaseLimit(*data, 8)
		if !ok || limit.IsLimitActive == nil || *limit.IsLimitActive != (index+1 == charger) || limit.Value.GetValue() != 12 ||
			!otherOK || otherPhase.IsLimitActive == nil || *otherPhase.IsLimitActive || otherPhase.Value.GetValue() != 13 {
			peer.t.Fatalf("charger %d native limits: phase A %+v, phase B %+v", index+1, limit, otherPhase)
		}
	}
}

// NewMonitoringPairingForTest drives the runtime's trust projection and SHIP
// lifecycle callbacks with a synthetic SPINE peer.
func NewMonitoringPairingForTest(t *testing.T, ski string, deliver RemoteSourceFunc) (*MonitoredPeerForTest, func(), func()) {
	t.Helper()
	handler, err := newRuntimeServiceHandler(RuntimeConfig{}, strings.Repeat("b", 40), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var paired atomic.Bool
	handler.projectionRemotes = []string{ski}
	handler.projectionCapture = func() trustAdminProjection {
		remote := trustAdminRemoteProjection{state: "unpaired"}
		if paired.Load() {
			remote.state, remote.paired, remote.lineage = "paired", true, [32]byte{1}
		}
		return trustAdminProjection{contract: trustAdminProjectionContract, revision: 1,
			remotes: []trustAdminRemoteProjection{remote}}
	}
	handler.remoteSource = deliver
	peer := &MonitoredPeerForTest{t: t, stamp: time.Now().Add(-time.Minute), feature: 20}
	peer.rig = newUseCaseRig(t, "mixed", ski, 99, nil, handler.publishQualifiedReadings)
	handler.remoteUseCases = peer.rig.useCases
	handler.rawFeatures = newRawFeatureRuntimeBridge(peer.rig.local, func() uint64 { return 1 }, time.Now, nil)
	handler.RemoteSKIConnected(nil, ski)
	if generation, connected := handler.remoteMonitoringSession(ski); generation != 1 || !connected {
		t.Fatalf("synthetic transport has generation %d, connected %t", generation, connected)
	}
	pair := func() {
		paired.Store(true)
		handler.reconcileQualifiedReadingsTrust()
	}
	disconnect := func() {
		peer.rig.sessions.set(1, false)
		handler.RemoteSKIDisconnected(nil, ski)
	}
	return peer, pair, disconnect
}

func SendMonitoringTemperatureForTest(peer *MonitoredPeerForTest, address uint, kind model.EntityTypeType,
	commodity model.CommodityTypeType, scope model.ScopeTypeType, tenths int64,
) {
	rig := heatingRig{peer.rig}
	rig.serve(peer.t, address, kind, map[model.FeatureTypeType]map[model.FunctionType]any{
		model.FeatureTypeTypeMeasurement: heatingTestMeasurement(commodity, scope, tenths),
	}, nil)
}

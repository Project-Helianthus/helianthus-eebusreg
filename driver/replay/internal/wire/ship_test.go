package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipmodel "github.com/Project-Helianthus/helianthus-ship-go/model"
	"github.com/Project-Helianthus/helianthus-ship-go/ship"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type shipTapeSide struct {
	reader  shipapi.WebsocketDataReaderInterface
	frames  chan []byte
	payload chan []byte
	ready   chan shipapi.ShipConnectionDataWriterInterface
	closed  atomic.Bool
}

func (side *shipTapeSide) InitDataProcessing(reader shipapi.WebsocketDataReaderInterface) {
	side.reader = reader
}

func (side *shipTapeSide) WriteMessageToWebsocketConnection(data []byte) error {
	select {
	case side.frames <- bytes.Clone(data):
		return nil
	default:
		return errors.New("synthetic SHIP tape overflow")
	}
}

func (side *shipTapeSide) CloseDataConnection(int, string) { side.closed.Store(true) }
func (side *shipTapeSide) IsDataConnectionClosed() (bool, error) {
	return side.closed.Load(), nil
}

func (*shipTapeSide) IsRemoteServiceForSKIPaired(string) bool                      { return true }
func (*shipTapeSide) IsAutoAcceptEnabled() bool                                    { return false }
func (*shipTapeSide) AllowWaitingForTrust(string) bool                             { return false }
func (*shipTapeSide) ReportServiceShipID(string, string)                           {}
func (*shipTapeSide) HandleConnectionClosed(shipapi.ShipConnectionInterface, bool) {}
func (*shipTapeSide) HandleShipHandshakeStateUpdate(string, shipmodel.ShipState)   {}

func (side *shipTapeSide) SetupRemoteDevice(_ string, writer shipapi.ShipConnectionDataWriterInterface) shipapi.ShipConnectionDataReaderInterface {
	side.ready <- writer
	return side
}

func (side *shipTapeSide) HandleShipPayloadMessage(raw []byte) {
	side.payload <- bytes.Clone(raw)
}

func TestRecordedSHIPTransportsAddressedSPINEReply(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/two_host.json")
	checkReplay(t, err)
	var recorded struct {
		ShipInit     []byte        `json:"ship_init"`
		InboundValue model.CmdType `json:"inbound_value"`
	}
	checkReplay(t, json.Unmarshal(raw, &recorded))
	makeSide := func() *shipTapeSide {
		return &shipTapeSide{frames: make(chan []byte, 16), payload: make(chan []byte, 1),
			ready: make(chan shipapi.ShipConnectionDataWriterInterface, 1)}
	}
	left, right := makeSide(), makeSide()
	client := ship.NewConnectionHandler(left, left, ship.ShipRoleClient, "fixture.client", "ski.server", "fixture.server")
	server := ship.NewConnectionHandler(right, right, ship.ShipRoleServer, "fixture.server", "ski.client", "fixture.client")
	t.Cleanup(func() {
		client.CloseConnection(false, 0, "")
		server.CloseConnection(false, 0, "")
	})
	server.Run()
	client.Run()

	deadline := time.After(5 * time.Second)
	var clientWriter, serverWriter shipapi.ShipConnectionDataWriterInterface
	var clientInit, serverInit bool
	for clientWriter == nil || serverWriter == nil {
		select {
		case raw := <-left.frames:
			if !clientInit {
				if !bytes.Equal(raw, recorded.ShipInit) {
					t.Fatalf("client SHIP init = %x, want %x", raw, recorded.ShipInit)
				}
				clientInit = true
			}
			right.reader.HandleIncomingWebsocketMessage(raw)
		case raw := <-right.frames:
			if !serverInit {
				if !bytes.Equal(raw, recorded.ShipInit) {
					t.Fatalf("server SHIP init = %x, want %x", raw, recorded.ShipInit)
				}
				serverInit = true
			}
			left.reader.HandleIncomingWebsocketMessage(raw)
		case clientWriter = <-left.ready:
		case serverWriter = <-right.ready:
		case <-deadline:
			t.Fatal("paired SHIP endpoints did not complete their handshake")
		}
	}
	reply := model.Datagram{Datagram: model.DatagramType{
		Header: model.HeaderType{
			SpecificationVersion: util.Ptr(model.SpecificationVersionType("1.3.0")),
			AddressSource:        &model.FeatureAddressType{Device: util.Ptr(model.AddressDeviceType("fixture.server")), Entity: []model.AddressEntityType{3}, Feature: util.Ptr(model.AddressFeatureType(1))},
			AddressDestination:   &model.FeatureAddressType{Device: util.Ptr(model.AddressDeviceType("fixture.client")), Entity: []model.AddressEntityType{1}, Feature: util.Ptr(model.AddressFeatureType(3))},
			CmdClassifier:        util.Ptr(model.CmdClassifierTypeReply),
			MsgCounter:           util.Ptr(model.MsgCounterType(2)), MsgCounterReference: util.Ptr(model.MsgCounterType(1)),
		},
		Payload: model.PayloadType{Cmd: []model.CmdType{recorded.InboundValue}},
	}}
	want, err := json.Marshal(reply)
	checkReplay(t, err)
	serverWriter.WriteShipMessageWithPayload(want)
	for {
		select {
		case raw := <-right.frames:
			left.reader.HandleIncomingWebsocketMessage(raw)
		case payload := <-left.payload:
			var frame model.Datagram
			checkReplay(t, json.Unmarshal(payload, &frame))
			got, err := json.Marshal(frame)
			checkReplay(t, err)
			if !bytes.Equal(got, want) {
				t.Fatalf("SHIP delivered another SPINE reply: %s", got)
			}
			return
		case <-deadline:
			t.Fatal("SHIP did not deliver the recorded SPINE reply")
		}
	}
}

func checkReplay(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

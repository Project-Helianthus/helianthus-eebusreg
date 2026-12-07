package replay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

type recording struct {
	Clock              time.Time     `json:"clock"`
	InboundDescription model.CmdType `json:"inbound_description"`
	InboundValue       model.CmdType `json:"inbound_value"`
}

func readRecording(t *testing.T) recording {
	t.Helper()
	data, err := os.ReadFile("testdata/two_host.json")
	checkReplay(t, err)
	var result recording
	checkReplay(t, json.Unmarshal(data, &result))
	return result
}

type replayTransport struct {
	counter uint64
	held    []session.Pair
	sent    []session.Pair
	deleted []session.Delete
	notify  []model.FeatureAddressType
}

func (wire *replayTransport) SendSubscribe(_ string, pair session.Pair) session.SendResult {
	wire.sent = append(wire.sent, pair)
	wire.counter++
	return session.SendResult{Counter: wire.counter, Sent: true}
}

func (wire *replayTransport) SendDelete(_ string, deleteCall session.Delete) session.SendResult {
	wire.deleted = append(wire.deleted, deleteCall)
	wire.counter++
	return session.SendResult{Counter: wire.counter, Sent: true}
}

func (wire *replayTransport) SendNotify(_ string, server model.FeatureAddressType, _ model.FunctionType, _ any) error {
	wire.notify = append(wire.notify, server)
	return nil
}

func (wire *replayTransport) PeerHeld(string) ([]session.Pair, bool) { return wire.held, true }

type replayNode struct {
	session *session.Instance
	wire    *replayTransport
	peer    string
	in, out session.Pair
}

func openReplayNode(t *testing.T, root, local, remote string, peer string, held []session.Pair) replayNode {
	t.Helper()
	device := spine.NewDeviceLocal("", "", "", "", local, model.DeviceTypeTypeEnergyManagementSystem, model.NetworkManagementFeatureSetTypeSmart)
	wire := &replayTransport{held: held}
	node, err := session.Attach(session.AttachConfig{Device: device, StateRoot: root, Transport: wire})
	checkReplay(t, err)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Errorf("close replay session: %v", err)
		}
	})
	address := func(device string, entity, feature uint) model.FeatureAddressType {
		return model.FeatureAddressType{Device: util.Ptr(model.AddressDeviceType(device)), Entity: []model.AddressEntityType{model.AddressEntityType(entity)}, Feature: util.Ptr(model.AddressFeatureType(feature))}
	}
	return replayNode{session: node, wire: wire, peer: peer,
		in:  session.Pair{Client: address(local, 1, 7), Server: address(remote, 4, 3), ServerFeatureType: model.FeatureTypeTypeDeviceConfiguration},
		out: session.Pair{Client: address(remote, 2, 9), Server: address(local, 5, 6), ServerFeatureType: model.FeatureTypeTypeMeasurement},
	}
}

func (node replayNode) establish(t *testing.T) {
	t.Helper()
	checkReplay(t, node.session.Trust(node.peer, true))
	checkReplay(t, node.session.Connect(node.peer, true))
	checkReplay(t, node.session.Select(node.peer, []session.Pair{node.in}))
	if !reflect.DeepEqual(node.wire.sent, []session.Pair{node.in}) {
		t.Fatalf("client subscription requests = %+v", node.wire.sent)
	}
	checkReplay(t, node.session.NoteResult(node.peer, node.wire.counter, true))
	checkReplay(t, node.session.AcceptRemoteSubscribe(node.peer, node.out))
	node.requirePairs(t, true, true)
}

func (node replayNode) requirePairs(t *testing.T, wantClient, wantServer bool) {
	t.Helper()
	var client, server int
	for _, record := range node.session.Established() {
		if record.Peer != node.peer {
			t.Fatalf("restored a pair belonging to another peer: %+v", record)
		}
		switch {
		case record.Role == session.RoleLocalClient && reflect.DeepEqual(record.Pair, node.in):
			client++
		case record.Role == session.RoleLocalServer && reflect.DeepEqual(record.Pair, node.out):
			server++
		default:
			t.Fatalf("unexpected retained pair: %+v", record)
		}
	}
	if client > 1 || server > 1 || (client == 1) != wantClient || (server == 1) != wantServer {
		t.Fatalf("retained local-client pairs=%d, local-server pairs=%d, want client=%t server=%t", client, server, wantClient, wantServer)
	}
}

func (node replayNode) connect(t *testing.T) {
	t.Helper()
	checkReplay(t, node.session.Trust(node.peer, true))
	checkReplay(t, node.session.Connect(node.peer, true))
	checkReplay(t, node.session.Reconcile(node.peer))
}

func (node replayNode) notify(t *testing.T, recorded recording, accepted bool) {
	t.Helper()
	for _, command := range []model.CmdType{recorded.InboundDescription, recorded.InboundValue} {
		data, err := command.Data()
		checkReplay(t, err)
		if got := node.session.ReceiveNotify(node.peer, node.in, *data.Function, data.Value, recorded.Clock); got != accepted {
			t.Fatalf("%s notify accepted=%t want %t", *data.Function, got, accepted)
		}
	}
}

func TestRecordedNotifyRequiresItsEstablishedFeaturePair(t *testing.T) {
	recorded := readRecording(t)
	peer, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	node := openReplayNode(t, t.TempDir(), "fixture.local", "fixture.remote", peer, nil)
	node.establish(t)
	checkReplay(t, node.session.Trust(other, true))
	checkReplay(t, node.session.Connect(other, true))

	type pairCase struct {
		name string
		peer string
		pair session.Pair
	}
	tests := []pairCase{
		{name: "peer", peer: other, pair: node.in},
		{name: "role", peer: peer, pair: node.out},
	}
	for i, endpoint := range []model.FeatureAddressType{node.in.Client, node.in.Server} {
		explicit := []struct {
			name string
			addr model.FeatureAddressType
		}{
			{"device", model.FeatureAddressType{Device: util.Ptr(model.AddressDeviceType("other")), Entity: endpoint.Entity, Feature: endpoint.Feature}},
			{"entity", model.FeatureAddressType{Device: endpoint.Device, Entity: []model.AddressEntityType{9}, Feature: endpoint.Feature}},
			{"feature", model.FeatureAddressType{Device: endpoint.Device, Entity: endpoint.Entity, Feature: util.Ptr(model.AddressFeatureType(12))}},
		}
		for _, change := range explicit {
			pair := node.in
			side := "client"
			if i == 0 {
				pair.Client = change.addr
			} else {
				side = "server"
				pair.Server = change.addr
			}
			tests = append(tests, pairCase{side + "_" + change.name, peer, pair})
		}
	}
	function := model.FunctionTypeDeviceConfigurationKeyValueListData
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if node.session.ReceiveNotify(test.peer, test.pair, function, recorded.InboundValue.DeviceConfigurationKeyValueListData, recorded.Clock) {
				t.Fatal("notification accepted for an unestablished feature pair")
			}
		})
	}
	node.notify(t, recorded, true)
	value, at, ok := node.session.LastNotified(peer, node.in, function)
	if !ok || !at.Equal(recorded.Clock) || !reflect.DeepEqual(value, recorded.InboundValue.DeviceConfigurationKeyValueListData) {
		t.Fatalf("retained notify does not match the recorded value and clock: present=%t", ok)
	}
}

func TestRecordedFeaturePairsAcrossLifecycles(t *testing.T) {
	recorded := readRecording(t)
	root := t.TempDir()
	peer := strings.Repeat("a", 40)
	open := func(held []session.Pair) replayNode {
		return openReplayNode(t, root, "fixture.local", "fixture.remote", peer, held)
	}

	first := open(nil)
	first.establish(t)
	first.notify(t, recorded, true)
	checkReplay(t, first.session.Connect(peer, false))
	first.notify(t, recorded, false)
	first.requirePairs(t, true, true)
	checkReplay(t, first.session.Close())

	second := open([]session.Pair{first.in})
	second.connect(t)
	second.requirePairs(t, true, true)
	if len(second.wire.sent) != 0 {
		t.Fatalf("already held pair was requested again: %+v", second.wire.sent)
	}
	second.notify(t, recorded, true)
	if published := second.session.Publish(second.out.Server, model.FunctionTypeMeasurementListData, &model.MeasurementListDataType{}); published != 1 ||
		!reflect.DeepEqual(second.wire.notify, []model.FeatureAddressType{second.out.Client}) {
		t.Fatalf("resumed server sent %d notifications: %+v", published, second.wire.notify)
	}
	checkReplay(t, second.session.Release(peer, second.in))
	if len(second.wire.deleted) != 1 || second.wire.deleted[0].Client.String() != second.in.Client.String() ||
		second.wire.deleted[0].Server.String() != second.in.Server.String() {
		t.Fatalf("client release did not address the established pair: %+v", second.wire.deleted)
	}
	checkReplay(t, second.session.ApplyRemoteDelete(peer, session.Delete{Client: second.out.Client, Server: second.out.Server}))
	second.requirePairs(t, false, false)
	checkReplay(t, second.session.Close())

	third := open(nil)
	third.connect(t)
	third.requirePairs(t, false, false)
	third.notify(t, recorded, false)
	if published := third.session.Publish(third.out.Server, model.FunctionTypeMeasurementListData, &model.MeasurementListDataType{}); published != 0 {
		t.Fatalf("released server sent %d notifications", published)
	}
}

func TestRecordedFeaturePairsAcrossInstances(t *testing.T) {
	root := t.TempDir()
	open := func(key, peer string, held []session.Pair) replayNode {
		state := filepath.Join(root, key)
		checkReplay(t, os.MkdirAll(state, 0o700))
		return openReplayNode(t, state, "fixture.local."+key, "fixture.remote."+key, peer, held)
	}
	eastPeer, westPeer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	east, west := open("east", eastPeer, nil), open("west", westPeer, nil)
	east.establish(t)
	west.establish(t)
	checkReplay(t, east.session.Close())
	checkReplay(t, west.session.Close())

	resumedEast, resumedWest := open("east", eastPeer, []session.Pair{east.in}), open("west", westPeer, []session.Pair{west.in})
	resumedEast.connect(t)
	resumedWest.connect(t)
	resumedEast.requirePairs(t, true, true)
	resumedWest.requirePairs(t, true, true)
	checkReplay(t, resumedEast.session.Trust(eastPeer, false))
	resumedEast.requirePairs(t, false, false)
	resumedWest.requirePairs(t, true, true)
	checkReplay(t, resumedEast.session.Close())
	checkReplay(t, resumedWest.session.Close())

	reopenedEast, reopenedWest := open("east", eastPeer, nil), open("west", westPeer, []session.Pair{west.in})
	reopenedEast.requirePairs(t, false, false)
	reopenedWest.connect(t)
	reopenedWest.requirePairs(t, true, true)
}

func checkReplay(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

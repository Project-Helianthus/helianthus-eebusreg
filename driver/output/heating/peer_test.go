package heating

import (
	"net/netip"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func preparedNode(t *testing.T) *eebusfacade.OutputNode {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-interface", ListenPort: 4711,
		ListenAddress: netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 4711),
	}, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.NewOutputNode(service)
	if err != nil {
		t.Fatal(err)
	}
	entities := []struct{ kind, address, parent string }{
		{"HeatingCircuit", "a", ""}, {"HeatingZone", "b", "a"},
		{"HVACRoom", "c", "a"}, {"HVACRoom", "d", "b"},
		{"DHWCircuit", "e", ""}, {"TemperatureSensor", "f", ""},
		{"HeatPumpAppliance", "g", ""},
	}
	for _, entity := range entities {
		if err := node.AddEntity(entity.kind, entity.address, entity.parent); err != nil {
			t.Fatal(err)
		}
		address := entity.address
		t.Cleanup(func() {
			if err := node.RemoveEntity(address); err != nil {
				t.Error(err)
			}
		})
	}
	return node
}

type peerSender struct {
	spineapi.SenderInterface
	reply         model.CmdType
	result        chan model.ErrorType
	notifications []model.CmdType
}

func (p *peerSender) Notify(_ *model.FeatureAddressType, _ *model.FeatureAddressType, data model.CmdType) (*model.MsgCounterType, error) {
	p.notifications = append(p.notifications, data)
	return nil, nil
}

func (p *peerSender) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	p.reply = data
	return nil
}

func (p *peerSender) ResultSuccess(_ *model.HeaderType, _ *model.FeatureAddressType) error {
	p.result <- model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
	return nil
}

func (p *peerSender) ResultError(_ *model.HeaderType, _ *model.FeatureAddressType, err *model.ErrorType) error {
	p.result <- *err
	return nil
}

type offlinePeer struct {
	*peerSender
	device  spineapi.DeviceRemoteInterface
	client  spineapi.FeatureRemoteInterface
	server  spineapi.FeatureLocalInterface
	counter model.MsgCounterType
}

func remotePeer(server spineapi.FeatureLocalInterface, kind model.EntityTypeType) *offlinePeer {
	sender := &peerSender{result: make(chan model.ErrorType, 1)}
	device := spine.NewDeviceRemote(server.Device(), "synthetic-peer", sender)
	device.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType("synthetic-peer"))},
	})
	entity := spine.NewEntityRemote(device, kind, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, entity, server.Type(), model.RoleTypeClient)
	entity.AddFeature(client)
	device.AddEntity(entity)
	return &offlinePeer{peerSender: sender, device: device, client: client, server: server}
}

func (p *offlinePeer) command(classifier model.CmdClassifierType, cmd model.CmdType) error {
	p.counter++
	counter := p.counter
	return p.server.Device().ProcessCmd(model.DatagramType{
		Header: model.HeaderType{
			AddressDestination: p.server.Address(), AddressSource: p.client.Address(), CmdClassifier: &classifier,
			MsgCounter: &counter, AckRequest: ptr(classifier == model.CmdClassifierTypeWrite),
		},
		Payload: model.PayloadType{Cmd: []model.CmdType{cmd}},
	}, p.device)
}

func (p *offlinePeer) read(t *testing.T, cmd model.CmdType) {
	t.Helper()
	if err := p.command(model.CmdClassifierTypeRead, cmd); err != nil {
		t.Fatal(err)
	}
}

func (p *offlinePeer) bind(t *testing.T) {
	t.Helper()
	manager := p.server.Device().BindingManager()
	err := manager.AddBinding(p.device, model.BindingManagementRequestCallType{
		ClientAddress: p.client.Address(), ServerAddress: p.server.Address(), ServerFeatureType: ptr(p.server.Type()),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.RemoveBindingsForDevice(p.device) })
}

func (p *offlinePeer) write(t *testing.T, cmd model.CmdType) model.ErrorType {
	t.Helper()
	if err := p.command(model.CmdClassifierTypeWrite, cmd); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-p.result:
		return result
	case <-time.After(time.Second):
		t.Fatal("peer received no write result")
		return model.ErrorType{}
	}
}

//go:build vehicle_peer_fixture && !release

package driver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type vehiclePeerFixtures struct {
	pending map[semdriver.InstanceKey]*VehiclePeerFixture
}

func (f *Factory) AttachVehiclePeerFixture(key semdriver.InstanceKey) (*VehiclePeerFixture, error) {
	if err := key.Validate(); err != nil {
		return nil, err
	}
	f.lock()
	defer f.unlock()
	if f.pending == nil {
		f.pending = make(map[semdriver.InstanceKey]*VehiclePeerFixture)
	}
	if f.pending[key] != nil {
		return nil, errors.New("instance already has a pending vehicle peer fixture")
	}
	fixture := new(VehiclePeerFixture)
	f.pending[key] = fixture
	return fixture, nil
}

func (f *Factory) constructPeer(key semdriver.InstanceKey, config eebusruntime.Config) (semdriver.Instance, error) {
	instance, err := New(key, config)
	if err != nil {
		return nil, err
	}
	f.lock()
	defer f.unlock()
	fixture := f.pending[key]
	if fixture == nil {
		return instance, nil
	}
	peer := instance.(*peerInstance)
	runtime, ok := peer.runtime.(interface {
		UseVehiclePeerFixture(func(eebusruntime.Config) (io.Closer, string, func(), error)) error
	})
	if !ok {
		return nil, errors.New("instance runtime does not support a vehicle peer fixture")
	}
	if err := runtime.UseVehiclePeerFixture(fixture.prepare); err != nil {
		return nil, err
	}
	delete(f.pending, key)
	return instance, nil
}

func (f *VehiclePeerFixture) prepare(config eebusruntime.Config) (io.Closer, string, func(), error) {
	var token [20]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, "", nil, err
	}
	ski := hex.EncodeToString(token[:])
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface:     config.Interface,
		ListenPort:    int(config.ListenAddress.Port()),
		ListenAddress: config.ListenAddress,
	}, hex.EncodeToString(token[:16]))
	if err != nil {
		return nil, "", nil, err
	}
	owner := eebusfacade.NewOutputServiceBackend(service)
	return owner, ski, f.adopt(service.LocalDevice()), nil
}

type VehiclePeerFixture struct {
	mu     sync.Mutex
	device spineapi.DeviceLocalInterface
}

func (f *VehiclePeerFixture) adopt(device spineapi.DeviceLocalInterface) func() {
	f.mu.Lock()
	f.device = device
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.device = nil
		f.mu.Unlock()
	}
}

type VehiclePeerFixturePeer struct {
	fixture *VehiclePeerFixture
	device  spineapi.DeviceLocalInterface
	server  spineapi.FeatureRemoteInterface
	sender  *vehiclePeerFixtureSender
}

func (f *VehiclePeerFixture) Attach(ski string, path []uint, featureID uint, actor, useCase string, scenarios []uint) (*VehiclePeerFixturePeer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	device := f.device
	if device == nil {
		return nil, errors.New("vehicle peer fixture is stopped")
	}
	if device.RemoteDeviceForSki(ski) != nil {
		return nil, errors.New("synthetic peer already attached")
	}

	sender := new(vehiclePeerFixtureSender)
	remote := spine.NewDeviceRemote(device, ski, sender)
	remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: fixturePtr(model.AddressDeviceType(ski))},
	})
	entityPath := make([]model.AddressEntityType, len(path))
	for i, id := range path {
		entityPath[i] = model.AddressEntityType(id)
	}
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, entityPath)
	remote.AddEntity(entity)
	server := spine.NewFeatureRemote(featureID, entity, model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeServer)
	server.SetOperations([]model.FunctionPropertyType{
		fixtureReadOperation(model.FunctionTypeDeviceDiagnosisHeartbeatData),
		fixtureReadOperation(model.FunctionTypeDeviceDiagnosisStateData),
	})
	entity.AddFeature(server)
	manager := remote.Entity([]model.AddressEntityType{0}).FeatureOfTypeAndRole(model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
	support := model.UseCaseSupportType{
		UseCaseName: fixturePtr(model.UseCaseNameType(useCase)), UseCaseVersion: fixturePtr(model.SpecificationVersionType("1.0.1")),
		UseCaseAvailable: fixturePtr(true),
	}
	for _, scenario := range scenarios {
		support.ScenarioSupport = append(support.ScenarioSupport, model.UseCaseScenarioSupportType(scenario))
	}
	announcement := &model.NodeManagementUseCaseDataType{UseCaseInformation: []model.UseCaseInformationDataType{{
		Address: server.Address(), Actor: fixturePtr(model.UseCaseActorType(actor)), UseCaseSupport: []model.UseCaseSupportType{support},
	}}}
	if _, err := manager.UpdateData(true, model.FunctionTypeNodeManagementUseCaseData, announcement, nil, nil); err != nil {
		return nil, fmt.Errorf("announce synthetic diagnosis peer: %v", err)
	}
	device.AddRemoteDeviceForSki(ski, remote)
	spine.Events.Publish(spineapi.EventPayload{Ski: ski, Device: remote, EventType: spineapi.EventTypeDataChange, Data: announcement})
	return &VehiclePeerFixturePeer{fixture: f, device: device, server: server, sender: sender}, nil
}

func fixturePtr[T any](value T) *T { return &value }

func fixtureReadOperation(function model.FunctionType) model.FunctionPropertyType {
	return model.FunctionPropertyType{
		Function: &function, PossibleOperations: &model.PossibleOperationsType{Read: &model.PossibleOperationsReadType{}},
	}
}

type VehiclePeerFixtureRead struct {
	Counter                           uint64
	Function                          string
	SourceEntity, DestinationEntity   []uint
	SourceFeature, DestinationFeature uint
}

func (p *VehiclePeerFixturePeer) Traffic() (subscriptions int, reads []VehiclePeerFixtureRead, writeBound bool) {
	p.sender.mu.Lock()
	subscriptions = p.sender.subscriptions
	native := slices.Clone(p.sender.reads)
	p.sender.mu.Unlock()
	for _, read := range native {
		view := VehiclePeerFixtureRead{
			Counter: uint64(read.counter), Function: string(read.function),
			SourceFeature: uint(*read.source.Feature), DestinationFeature: uint(*read.destination.Feature),
		}
		for _, id := range read.source.Entity {
			view.SourceEntity = append(view.SourceEntity, uint(id))
		}
		for _, id := range read.destination.Entity {
			view.DestinationEntity = append(view.DestinationEntity, uint(id))
		}
		writeBound = writeBound || p.device.BindingManager().HasLocalFeatureRemoteBinding(&read.source, &read.destination)
		reads = append(reads, view)
	}
	return subscriptions, reads, writeBound
}

func (p *VehiclePeerFixturePeer) Reply(counter uint64, data json.RawMessage) error {
	return p.send(p, counter, model.CmdClassifierTypeReply, data)
}

func (p *VehiclePeerFixturePeer) Notify(target *VehiclePeerFixturePeer, counter uint64, data json.RawMessage) error {
	return p.send(target, counter, model.CmdClassifierTypeNotify, data)
}

func (p *VehiclePeerFixturePeer) send(target *VehiclePeerFixturePeer, counter uint64, classifier model.CmdClassifierType, data json.RawMessage) error {
	p.fixture.mu.Lock()
	defer p.fixture.mu.Unlock()
	if target == nil || p.device != p.fixture.device || p.device != target.device {
		return errors.New("diagnosis requires peers from the same running fixture")
	}
	target.sender.mu.Lock()
	index := slices.IndexFunc(target.sender.reads, func(read vehiclePeerFixtureRequest) bool { return uint64(read.counter) == counter })
	if index < 0 {
		target.sender.mu.Unlock()
		return errors.New("diagnosis read counter was not captured")
	}
	read := target.sender.reads[index]
	target.sender.mu.Unlock()
	var cmd model.CmdType
	switch read.function {
	case model.FunctionTypeDeviceDiagnosisHeartbeatData:
		cmd.DeviceDiagnosisHeartbeatData = new(model.DeviceDiagnosisHeartbeatDataType)
		if err := json.Unmarshal(data, cmd.DeviceDiagnosisHeartbeatData); err != nil {
			return err
		}
	case model.FunctionTypeDeviceDiagnosisStateData:
		cmd.DeviceDiagnosisStateData = new(model.DeviceDiagnosisStateDataType)
		if err := json.Unmarshal(data, cmd.DeviceDiagnosisStateData); err != nil {
			return err
		}
	default:
		return errors.New("captured read is not a diagnosis function")
	}

	header := model.HeaderType{AddressSource: p.server.Address(), AddressDestination: &read.source, CmdClassifier: &classifier}
	if classifier == model.CmdClassifierTypeReply {
		header.MsgCounterReference = &read.counter
	}
	return p.device.ProcessCmd(model.DatagramType{
		Header: header, Payload: model.PayloadType{Cmd: []model.CmdType{cmd}},
	}, p.server.Device())
}

func (p *VehiclePeerFixturePeer) Disconnect() error {
	p.fixture.mu.Lock()
	defer p.fixture.mu.Unlock()
	if p.device != p.fixture.device {
		return errors.New("vehicle peer fixture is stopped")
	}
	remote := p.server.Device()
	if p.device.RemoteDeviceForSki(remote.Ski()) == remote {
		p.device.RemoveRemoteDevice(remote.Ski())
	}
	spine.Events.Publish(spineapi.EventPayload{
		Ski: remote.Ski(), Device: remote, EventType: spineapi.EventTypeDeviceChange, ChangeType: spineapi.ElementChangeRemove,
	})
	return nil
}

type vehiclePeerFixtureRequest struct {
	source, destination model.FeatureAddressType
	function            model.FunctionType
	counter             model.MsgCounterType
}

type vehiclePeerFixtureSender struct {
	spineapi.SenderInterface
	mu            sync.Mutex
	counter       model.MsgCounterType
	subscriptions int
	reads         []vehiclePeerFixtureRequest
}

func (s *vehiclePeerFixtureSender) Subscribe(_, _ *model.FeatureAddressType, _ model.FeatureTypeType) (*model.MsgCounterType, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter++
	s.subscriptions++
	return fixturePtr(s.counter), nil
}

func (s *vehiclePeerFixtureSender) Request(class model.CmdClassifierType, source, destination *model.FeatureAddressType, _ bool, cmds []model.CmdType) (*model.MsgCounterType, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if class != model.CmdClassifierTypeRead {
		return nil, errors.New("synthetic diagnosis peer accepts read requests only")
	}
	cmd, err := cmds[0].Data()
	if err != nil {
		return nil, err
	}
	s.counter++
	s.reads = append(s.reads, vehiclePeerFixtureRequest{*source, *destination, *cmd.Function, s.counter})
	return fixturePtr(s.counter), nil
}

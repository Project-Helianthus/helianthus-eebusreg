package outputpeer

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/ev"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestVehiclePeerDiagnosisInitialReadPublishesOnTheAddressedHomeVehicle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const first semreg.ResourceID = "resource:vehicle:first"
	const second semreg.ResourceID = "resource:vehicle:second"
	session := openFixtureObserver(t, ctx, first, second)
	publisher := NewPublisher(session.(semdriver.ObservationSession))
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "offline-vehicle-peer", ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"), ListenPort: 4711,
	}, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.NewOutputNode(service)
	if err != nil {
		t.Fatal(err)
	}
	for _, entity := range []struct{ kind, address, parent string }{{"EVSE", "a", ""}, {"EV", "b", "a"}, {"EV", "c", "a"}} {
		if err := node.AddEntity(entity.kind, entity.address, entity.parent); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = node.RemoveEntity("b")
		_ = node.RemoveEntity("c")
	})
	device := service.LocalDevice()
	firstServer, firstSender := attachWireDiagnosisPeer(t, device, "fixture-first")
	observed := make(chan semreg.ResourceID, 4)
	for _, binding := range []struct {
		letter, ski string
		resource    semreg.ResourceID
	}{{"b", "fixture-first", first}, {"c", "fixture-second", second}} {
		options := wirePeerOptions{
			Owner: string(binding.resource),
			Peers: []wirePeerSelector{{Role: "cem", RemoteSKI: binding.ski, RemoteEntity: []uint{1}}},
			Observe: func(event Observation) {
				publisher.Observe(binding.resource, event)
				observed <- binding.resource
			},
		}
		if _, err := ev.Serve(node, binding.letter, "a", nil, options); err != nil {
			t.Fatal(err)
		}
	}
	secondServer, secondSender := attachWireDiagnosisPeer(t, device, "fixture-second")
	for _, scenario := range []struct {
		resource      semreg.ResourceID
		nativeAddress model.AddressEntityType
		server        spineapi.FeatureRemoteInterface
		sender        *wireDiagnosisSender
		counter       uint64
	}{{first, 3, firstServer, firstSender, 31}, {second, 4, secondServer, secondSender, 47}} {
		select {
		case subscribed := <-scenario.sender.subscriptions:
			if len(subscribed.Entity) != 1 || subscribed.Entity[0] != 1 {
				t.Fatalf("diagnosis subscribed to the wrong entity: %+v", subscribed)
			}
		case <-ctx.Done():
			t.Fatal("no scoped subscription:", ctx.Err())
		}
		var read wireDiagnosisRead
		select {
		case read = <-scenario.sender.reads:
		case <-ctx.Done():
			t.Fatal("no initial read:", ctx.Err())
		}
		if len(read.destination.Entity) != 1 || read.destination.Entity[0] != 1 ||
			len(read.source.Entity) != 2 || read.source.Entity[1] != scenario.nativeAddress {
			t.Fatalf("wrong initial diagnosis route: %+v", read)
		}
		client := device.Entity(read.source.Entity).FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
		if protocolErr := client.HandleMessage(&spineapi.Message{
			CmdClassifier: model.CmdClassifierTypeReply,
			RequestHeader: &model.HeaderType{MsgCounterReference: &read.counter},
			Cmd:           model.CmdType{DeviceDiagnosisHeartbeatData: &model.DeviceDiagnosisHeartbeatDataType{HeartbeatCounter: &scenario.counter}},
			FeatureRemote: scenario.server, EntityRemote: scenario.server.Entity(), DeviceRemote: scenario.server.Device(),
		}); protocolErr != nil {
			t.Fatal(protocolErr)
		}
		select {
		case resource := <-observed:
			if resource != scenario.resource {
				t.Fatalf("read for %s published through %s", scenario.resource, resource)
			}
		case <-ctx.Done():
			t.Fatal("read reply was not observed:", ctx.Err())
		}
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{first: 1, second: 1})
	assertWireCounters(t, ctx, session, map[semreg.ResourceID]string{first: "31", second: "47"})
	client := device.Entity([]model.AddressEntityType{2, 4}).FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	if protocolErr := client.HandleMessage(&spineapi.Message{
		CmdClassifier: model.CmdClassifierTypeNotify,
		Cmd:           model.CmdType{DeviceDiagnosisHeartbeatData: &model.DeviceDiagnosisHeartbeatDataType{HeartbeatCounter: wirePeerPtr(uint64(48))}},
		FeatureRemote: secondServer, EntityRemote: secondServer.Entity(), DeviceRemote: secondServer.Device(),
	}); protocolErr != nil {
		t.Fatal(protocolErr)
	}
	select {
	case resource := <-observed:
		if resource != second {
			t.Fatalf("subscribed event reached %s, want %s", resource, second)
		}
	case <-ctx.Done():
		t.Fatal("subscription notification was not observed:", ctx.Err())
	}
	assertWireCounters(t, ctx, session, map[semreg.ResourceID]string{first: "31", second: "48"})
}

func assertWireCounters(t *testing.T, ctx context.Context, session semdriver.Session, want map[semreg.ResourceID]string) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			resource := semreg.ResourceID(*envelope.Key.Dimensions[1].Value.Text)
			if got := envelope.Candidates[0].Value.Quantity.Number.Coefficient; got != want[resource] {
				t.Fatalf("vehicle %s got counter %s, want %s", resource, got, want[resource])
			}
		}
	}
}

type wirePeerSelector = struct {
	Role         string
	RemoteSKI    string
	RemoteEntity []uint
}
type wirePeerOptions = struct {
	Owner    string
	Phases   map[string]string
	Settings map[string]struct {
		Capture operations.Capture
		Write   func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)
	}
	Partial     bool
	Peers       []wirePeerSelector
	Observe     func(Observation)
	PeerCurrent func(string, any, string, ...string) bool
}
type wireDiagnosisRead struct {
	source, destination model.FeatureAddressType
	function            model.FunctionType
	counter             model.MsgCounterType
}
type wireDiagnosisSender struct {
	spineapi.SenderInterface
	reads         chan wireDiagnosisRead
	subscriptions chan model.FeatureAddressType
	counter       model.MsgCounterType
}

func (s *wireDiagnosisSender) Subscribe(_, destination *model.FeatureAddressType, _ model.FeatureTypeType) (*model.MsgCounterType, error) {
	s.subscriptions <- *destination
	return wirePeerPtr(model.MsgCounterType(1)), nil
}
func (s *wireDiagnosisSender) Request(class model.CmdClassifierType, source, destination *model.FeatureAddressType, _ bool, cmds []model.CmdType) (*model.MsgCounterType, error) {
	s.counter++
	counter := s.counter
	if class == model.CmdClassifierTypeRead {
		cmd, err := cmds[0].Data()
		if err != nil {
			return nil, err
		}
		s.reads <- wireDiagnosisRead{source: *source, destination: *destination, function: *cmd.Function, counter: counter}
	}
	return &counter, nil
}

func attachWireDiagnosisPeer(t *testing.T, local spineapi.DeviceLocalInterface, ski string) (spineapi.FeatureRemoteInterface, *wireDiagnosisSender) {
	t.Helper()
	feature, sender := newWireDiagnosisPeer(t, local, ski, 1, 1, model.FunctionTypeDeviceDiagnosisHeartbeatData)
	announceWireDiagnosis(t, feature, model.UseCaseActorTypeCEM, wireDiagnosisSupport(model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging, 2))
	return feature, sender
}

func newWireDiagnosisPeer(t *testing.T, local spineapi.DeviceLocalInterface, ski string, entityID model.AddressEntityType, featureID uint, functions ...model.FunctionType) (spineapi.FeatureRemoteInterface, *wireDiagnosisSender) {
	t.Helper()
	sender := &wireDiagnosisSender{reads: make(chan wireDiagnosisRead, 16), subscriptions: make(chan model.FeatureAddressType, 16), counter: 1}
	remote := spine.NewDeviceRemote(local, ski, sender)
	remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{DeviceAddress: &model.DeviceAddressType{Device: wirePeerPtr(model.AddressDeviceType(ski))}})
	local.AddRemoteDeviceForSki(ski, remote)
	t.Cleanup(func() { local.RemoveRemoteDevice(ski) })
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{entityID})
	remote.AddEntity(entity)
	feature := spine.NewFeatureRemote(featureID, entity, model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeServer)
	var operations []model.FunctionPropertyType
	for _, function := range functions {
		operations = append(operations, model.FunctionPropertyType{
			Function: wirePeerPtr(function), PossibleOperations: &model.PossibleOperationsType{Read: &model.PossibleOperationsReadType{}},
		})
	}
	feature.SetOperations(operations)
	entity.AddFeature(feature)
	return feature, sender
}

func announceWireDiagnosis(t *testing.T, feature spineapi.FeatureRemoteInterface, actor model.UseCaseActorType, support ...model.UseCaseSupportType) {
	t.Helper()
	remote := feature.Device()
	manager := remote.Entity([]model.AddressEntityType{0}).FeatureOfTypeAndRole(model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
	announcement := &model.NodeManagementUseCaseDataType{UseCaseInformation: []model.UseCaseInformationDataType{{
		Address: feature.Address(), Actor: &actor, UseCaseSupport: support,
	}}}
	if _, err := manager.UpdateData(true, model.FunctionTypeNodeManagementUseCaseData, announcement, nil, nil); err != nil {
		t.Fatal(err)
	}
	spine.Events.Publish(spineapi.EventPayload{Ski: remote.Ski(), Device: remote, EventType: spineapi.EventTypeDataChange, Data: announcement})
}

func wireDiagnosisSupport(useCase model.UseCaseNameType, scenarios ...model.UseCaseScenarioSupportType) model.UseCaseSupportType {
	return model.UseCaseSupportType{
		UseCaseName: &useCase, UseCaseVersion: wirePeerPtr(model.SpecificationVersionType("1.0.1")),
		UseCaseAvailable: wirePeerPtr(true), ScenarioSupport: scenarios,
	}
}

func wirePeerPtr[T any](value T) *T { return &value }

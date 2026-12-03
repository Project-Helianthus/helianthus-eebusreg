package ev

import (
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type diagnosisSender struct {
	spineapi.SenderInterface
	subscriptions []model.FeatureAddressType
	reads         []model.FeatureAddressType
	functions     []model.FunctionType
}

func (s *diagnosisSender) Subscribe(_ *model.FeatureAddressType, dest *model.FeatureAddressType, _ model.FeatureTypeType) (*model.MsgCounterType, error) {
	s.subscriptions = append(s.subscriptions, *dest)
	return ptr(model.MsgCounterType(1)), nil
}

func (s *diagnosisSender) Request(_ model.CmdClassifierType, _, dest *model.FeatureAddressType, _ bool, commands []model.CmdType) (*model.MsgCounterType, error) {
	s.reads = append(s.reads, *dest)
	for _, command := range commands {
		switch {
		case command.DeviceDiagnosisHeartbeatData != nil:
			s.functions = append(s.functions, model.FunctionTypeDeviceDiagnosisHeartbeatData)
		case command.DeviceDiagnosisStateData != nil:
			s.functions = append(s.functions, model.FunctionTypeDeviceDiagnosisStateData)
		}
	}
	return ptr(model.MsgCounterType(1)), nil
}

func TestVehiclePeerDiagnosisUsesDistinctRoles(t *testing.T) {
	var reads eebusfacade.VehiclePeerReads
	_, vehicle := preparedVehicle(t)
	guard, guardSender := syntheticDiagnosticPeer(t, vehicle.Device(), "synthetic-guard", model.UseCaseActorTypeEnergyGuard, []model.UseCaseSupportType{
		diagnosisSupport(opev, 2, 3), diagnosisSupport(cevc, 5, 7),
	})
	broker, brokerSender := syntheticDiagnosticPeer(t, vehicle.Device(), "synthetic-broker", model.UseCaseActorTypeEnergyBroker, []model.UseCaseSupportType{
		diagnosisSupport(cevc, 6, 8),
	})
	cem, cemSender := syntheticDiagnosticPeer(t, vehicle.Device(), "synthetic-cem", model.UseCaseActorTypeCEM, []model.UseCaseSupportType{
		diagnosisSupport(oscev, 2, 3),
	})
	facts := append(diagnosisFixture("energy_guard", "4"), diagnosisFixture("energy_broker", "6")...)
	ready := map[scenarioKey]bool{{opev, 1}: true, {oscev, 1}: true, {cevc, 2}: true}
	servePeerDiagnosis(vehicle, facts, ready, syntheticDiagnosisAssociations())
	refreshPeerDiagnosis(vehicle, syntheticDiagnosisAssociations(), &reads)
	for _, row := range []struct {
		address *model.FeatureAddressType
		sender  *diagnosisSender
	}{{guard, guardSender}, {broker, brokerSender}, {cem, cemSender}} {
		if !reflect.DeepEqual(row.sender.subscriptions, []model.FeatureAddressType{*row.address}) ||
			!reflect.DeepEqual(row.sender.reads, []model.FeatureAddressType{*row.address, *row.address}) {
			t.Fatalf("diagnosis peer %v subscriptions %v reads %v", row.address, row.sender.subscriptions, row.sender.reads)
		}
	}
	if !ready[scenarioKey{opev, 2}] || !ready[scenarioKey{opev, 3}] || !ready[scenarioKey{cevc, 5}] ||
		!ready[scenarioKey{cevc, 6}] || ready[scenarioKey{oscev, 2}] || ready[scenarioKey{oscev, 3}] ||
		ready[scenarioKey{cevc, 7}] || ready[scenarioKey{cevc, 8}] {
		t.Fatalf("diagnosis scenario support %v", ready)
	}

	facts = append(diagnosisFixture("energy_guard", "5"), diagnosisFixture("energy_broker", "6")...)
	ready = map[scenarioKey]bool{{opev, 1}: true, {oscev, 1}: true, {cevc, 2}: true}
	servePeerDiagnosis(vehicle, facts, ready, syntheticDiagnosisAssociations())
	refreshPeerDiagnosis(vehicle, syntheticDiagnosisAssociations(), &reads)
	if ready[scenarioKey{opev, 2}] || !ready[scenarioKey{cevc, 5}] || !ready[scenarioKey{cevc, 6}] {
		t.Fatalf("use-case heartbeat timeouts were conflated: %v", ready)
	}
	facts[0].Key.Dimensions[0].Value.Symbol.Namespace = "evse.dimension.vehicle"
	ready = map[scenarioKey]bool{{opev, 1}: true, {oscev, 1}: true, {cevc, 2}: true}
	servePeerDiagnosis(vehicle, facts, ready, syntheticDiagnosisAssociations())
	refreshPeerDiagnosis(vehicle, syntheticDiagnosisAssociations(), &reads)
	if ready[scenarioKey{opev, 2}] || ready[scenarioKey{cevc, 5}] || !ready[scenarioKey{cevc, 6}] {
		t.Fatalf("wrong role namespace or timeout crossed scopes: %v", ready)
	}
	if len(guardSender.subscriptions) != 1 || len(brokerSender.subscriptions) != 1 || len(cemSender.subscriptions) != 1 {
		t.Fatal("repeating a committed update recreated a subscription")
	}
}

func TestVehiclePeerDiagnosisRequiresCodeOnlyForCoordinatedCharging(t *testing.T) {
	var reads eebusfacade.VehiclePeerReads
	_, vehicle := preparedVehicle(t)
	syntheticDiagnosticPeer(t, vehicle.Device(), "synthetic-guard", model.UseCaseActorTypeEnergyGuard, []model.UseCaseSupportType{
		diagnosisSupport(cevc, 5, 7),
	})
	syntheticDiagnosticPeer(t, vehicle.Device(), "synthetic-broker", model.UseCaseActorTypeEnergyBroker, []model.UseCaseSupportType{
		diagnosisSupport(cevc, 6, 8),
	})
	syntheticDiagnosticPeer(t, vehicle.Device(), "synthetic-cem", model.UseCaseActorTypeCEM, []model.UseCaseSupportType{
		diagnosisSupport(oscev, 2, 3),
	})
	guard := diagnosisFixture("energy_guard", "4")
	code := guard[3]
	key := *code.Key
	code.Element = coordination + "peer.last_error_code"
	key.FactID = semreg.DefinitionID(code.Element)
	code.Key = &key
	code.Value = semreg.Value{Kind: semreg.ValueText, Text: ptr("")}
	facts := append(guard, code)
	facts = append(facts, diagnosisFixture("energy_broker", "6")...)
	facts = append(facts, diagnosisFixture("cem", "4")...)
	ready := map[scenarioKey]bool{{oscev, 1}: true, {cevc, 2}: true}
	servePeerDiagnosis(vehicle, facts, ready, syntheticDiagnosisAssociations())
	refreshPeerDiagnosis(vehicle, syntheticDiagnosisAssociations(), &reads)
	if !ready[scenarioKey{oscev, 2}] || !ready[scenarioKey{oscev, 3}] ||
		!ready[scenarioKey{cevc, 7}] || ready[scenarioKey{cevc, 8}] {
		t.Fatalf("diagnosis presence crossed peer roles: %v", ready)
	}
}

func diagnosisSupport(name model.UseCaseNameType, scenarios ...model.UseCaseScenarioSupportType) model.UseCaseSupportType {
	return model.UseCaseSupportType{
		UseCaseName: &name, UseCaseVersion: ptr(model.SpecificationVersionType("1.0.1")),
		UseCaseAvailable: ptr(true), ScenarioSupport: scenarios,
	}
}

func syntheticDiagnosticPeer(t *testing.T, local spineapi.DeviceLocalInterface, name string, actor model.UseCaseActorType, supports []model.UseCaseSupportType) (*model.FeatureAddressType, *diagnosisSender) {
	t.Helper()
	sender := &diagnosisSender{}
	remote := spine.NewDeviceRemote(local, name, sender)
	remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType(name))}})
	local.AddRemoteDeviceForSki(name, remote)
	t.Cleanup(func() { local.RemoveRemoteDevice(name) })
	entity := spine.NewEntityRemote(remote, model.EntityTypeType(actor), []model.AddressEntityType{1})
	remote.AddEntity(entity)
	server := spine.NewFeatureRemote(1, entity, model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeServer)
	props := []model.FunctionPropertyType{
		{Function: ptr(model.FunctionTypeDeviceDiagnosisHeartbeatData), PossibleOperations: &model.PossibleOperationsType{Read: &model.PossibleOperationsReadType{}}},
		{Function: ptr(model.FunctionTypeDeviceDiagnosisStateData), PossibleOperations: &model.PossibleOperationsType{Read: &model.PossibleOperationsReadType{}}},
	}
	server.SetOperations(props)
	entity.AddFeature(server)
	node := remote.Entity([]model.AddressEntityType{0}).FeatureOfTypeAndRole(model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
	if _, err := node.UpdateData(true, model.FunctionTypeNodeManagementUseCaseData, &model.NodeManagementUseCaseDataType{
		UseCaseInformation: []model.UseCaseInformationDataType{{Address: server.Address(), Actor: &actor, UseCaseSupport: supports}},
	}, nil, nil); err != nil {
		t.Fatal(err.String())
	}
	return server.Address(), sender
}

func diagnosisFixture(role, timeout string) []fact {
	const dimension = "evse.dimension.coordination_peer_role"
	fields := []fact{
		{Element: coordination + "peer.timestamp", Value: semreg.Value{Kind: semreg.ValueTime, Time: &semreg.TimePoint{UnixNanoseconds: "1000000000", ClockID: "clock.utc", UncertaintyNS: "0"}}},
		quantity(coordination+"peer.timeout", "", timeout, 0, "unit.second"),
		quantity(coordination+"peer.counter", "", "1", 0, "unit.one"),
		symbolFact(coordination+"peer.operating_state", coordination+"peer.operating_state", "normal_operation", true),
	}
	for i := range fields {
		fields[i].Assertion = semreg.AssertionObserved
		fields[i].Key = &semreg.FactKey{PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: semreg.DefinitionID(fields[i].Element),
			Dimensions: []semreg.Dimension{{ID: dimension, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
				Namespace: dimension, Token: role, Known: true,
			}}}, {ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("fixture-vehicle")}}},
		}
	}
	return fields
}

func syntheticDiagnosisAssociations() []diagnosisPeerSelector {
	return []diagnosisPeerSelector{
		{Role: "energy_guard", RemoteSKI: "synthetic-guard", RemoteEntity: []uint{1}},
		{Role: "energy_broker", RemoteSKI: "synthetic-broker", RemoteEntity: []uint{1}},
		{Role: "cem", RemoteSKI: "synthetic-cem", RemoteEntity: []uint{1}},
	}
}

func TestVehicleDiagnosisUsesOnlyTheAssociatedPeer(t *testing.T) {
	var firstReads, secondReads eebusfacade.VehiclePeerReads
	node, first := preparedVehicle(t)
	if err := node.AddEntity("EV", "c", "a"); err != nil {
		t.Fatal(err)
	}
	second := first.Device().Entity([]model.AddressEntityType{2, 4})
	scenarios := func() map[scenarioKey]bool { return map[scenarioKey]bool{} }
	support := []model.UseCaseSupportType{diagnosisSupport(cevc, 5, 7)}
	_, guard := syntheticDiagnosticPeer(t, first.Device(), "synthetic-guard",
		model.UseCaseActorTypeEnergyGuard, support)
	firstRoute := []diagnosisPeerSelector{{Role: "energy_guard", RemoteSKI: "synthetic-guard", RemoteEntity: []uint{1}}}
	secondRoute := []diagnosisPeerSelector{{Role: "energy_guard", RemoteSKI: "second-guard", RemoteEntity: []uint{1}}}
	servePeerDiagnosis(first, nil, scenarios(), firstRoute)
	refreshPeerDiagnosis(first, firstRoute, &firstReads)
	servePeerDiagnosis(second, nil, scenarios(), secondRoute)
	refreshPeerDiagnosis(second, secondRoute, &secondReads)
	if len(guard.subscriptions) != 1 || len(guard.reads) != 2 {
		t.Fatalf("available but unassociated peer contacted by second vehicle: %d subscriptions, %d reads", len(guard.subscriptions), len(guard.reads))
	}
	_, late := syntheticDiagnosticPeer(t, first.Device(), "second-guard",
		model.UseCaseActorTypeEnergyGuard, support)
	servePeerDiagnosis(second, nil, scenarios(), secondRoute)
	refreshPeerDiagnosis(second, secondRoute, &secondReads)
	if len(late.subscriptions) != 1 || len(late.reads) != 2 {
		t.Fatalf("late associated peer: %d subscriptions, %d reads", len(late.subscriptions), len(late.reads))
	}
}

func TestVehicleDiagnosisSharedCEMUsesOneSubscription(t *testing.T) {
	var reads eebusfacade.VehiclePeerReads
	_, vehicle := preparedVehicle(t)
	_, sender := syntheticDiagnosticPeer(t, vehicle.Device(), "combined-cem", model.UseCaseActorTypeCEM,
		[]model.UseCaseSupportType{diagnosisSupport(cevc, 5, 6, 8)})
	peers := []diagnosisPeerSelector{
		{Role: "energy_guard", RemoteSKI: "combined-cem", RemoteEntity: []uint{1}},
		{Role: "energy_broker", RemoteSKI: "combined-cem", RemoteEntity: []uint{1}},
	}
	facts := append(diagnosisFixture("energy_guard", "5"), diagnosisFixture("energy_broker", "6")...)
	ready := map[scenarioKey]bool{}
	servePeerDiagnosis(vehicle, facts, ready, peers)
	refreshPeerDiagnosis(vehicle, peers, &reads)
	if len(sender.subscriptions) != 1 || len(sender.reads) != 2 {
		t.Fatalf("shared actor used %d subscriptions and %d reads", len(sender.subscriptions), len(sender.reads))
	}
	if !ready[scenarioKey{cevc, 5}] || !ready[scenarioKey{cevc, 6}] || ready[scenarioKey{cevc, 7}] {
		t.Fatalf("shared actor crossed scenario boundaries: %v", ready)
	}
}

func TestVehicleDiagnosisReadsFunctionAnnouncedAfterSubscription(t *testing.T) {
	var reads eebusfacade.VehiclePeerReads
	_, vehicle := preparedVehicle(t)
	const ski = "late-scenario-cem"
	address, sender := syntheticDiagnosticPeer(t, vehicle.Device(), ski, model.UseCaseActorTypeCEM,
		[]model.UseCaseSupportType{diagnosisSupport(oscev, 2)})
	peers := []diagnosisPeerSelector{{Role: "cem", RemoteSKI: ski, RemoteEntity: []uint{1}}}
	servePeerDiagnosis(vehicle, nil, map[scenarioKey]bool{}, peers)
	refreshPeerDiagnosis(vehicle, peers, &reads)
	if len(sender.subscriptions) != 1 || !reflect.DeepEqual(sender.functions, []model.FunctionType{model.FunctionTypeDeviceDiagnosisHeartbeatData}) {
		t.Fatalf("initial heartbeat reads %v, subscriptions %v", sender.functions, sender.subscriptions)
	}

	remote := vehicle.Device().RemoteDeviceForSki(ski)
	node := remote.Entity([]model.AddressEntityType{0}).FeatureOfTypeAndRole(model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
	actor := model.UseCaseActorTypeCEM
	if _, err := node.UpdateData(true, model.FunctionTypeNodeManagementUseCaseData, &model.NodeManagementUseCaseDataType{
		UseCaseInformation: []model.UseCaseInformationDataType{{
			Address: address, Actor: &actor, UseCaseSupport: []model.UseCaseSupportType{diagnosisSupport(oscev, 2, 3)},
		}},
	}, nil, nil); err != nil {
		t.Fatal(err.String())
	}
	refreshPeerDiagnosis(vehicle, peers, &reads)
	refreshPeerDiagnosis(vehicle, peers, &reads)
	want := []model.FunctionType{model.FunctionTypeDeviceDiagnosisHeartbeatData, model.FunctionTypeDeviceDiagnosisStateData}
	if len(sender.subscriptions) != 1 || !reflect.DeepEqual(sender.functions, want) {
		t.Fatalf("discovery update reads %v, want %v on one subscription", sender.functions, want)
	}

	vehicle.Device().RemoveRemoteDevice(ski)
	_, replacement := syntheticDiagnosticPeer(t, vehicle.Device(), ski, model.UseCaseActorTypeCEM,
		[]model.UseCaseSupportType{diagnosisSupport(oscev, 2, 3)})
	refreshPeerDiagnosis(vehicle, peers, &reads)
	if len(replacement.subscriptions) != 1 || !reflect.DeepEqual(replacement.functions, want) {
		t.Fatalf("replacement connection reads %v, want %v on one subscription", replacement.functions, want)
	}
}

func TestVehicleDiagnosisRejectsWrongEntityOnTheSelectedConnection(t *testing.T) {
	var reads eebusfacade.VehiclePeerReads
	_, vehicle := preparedVehicle(t)
	_, sender := syntheticDiagnosticPeer(t, vehicle.Device(), "configured-peer", model.UseCaseActorTypeEnergyGuard,
		[]model.UseCaseSupportType{diagnosisSupport(cevc, 5, 7)})
	peers := []diagnosisPeerSelector{{Role: "energy_guard", RemoteSKI: "configured-peer", RemoteEntity: []uint{2}}}
	servePeerDiagnosis(vehicle, diagnosisFixture("energy_guard", "5"), map[scenarioKey]bool{}, peers)
	refreshPeerDiagnosis(vehicle, peers, &reads)
	if len(sender.subscriptions) != 0 || len(sender.reads) != 0 {
		t.Fatalf("contacted another entity: %d subscriptions and %d reads", len(sender.subscriptions), len(sender.reads))
	}
}

func TestVehicleDiagnosisReplyRequiresCurrentAddressedPeer(t *testing.T) {
	node, first := preparedVehicle(t)
	if err := node.AddEntity("EV", "c", "a"); err != nil {
		t.Fatal(err)
	}
	second := first.Device().Entity([]model.AddressEntityType{2, 4})
	peer := []diagnosisPeerSelector{{Role: "energy_guard", RemoteSKI: "synthetic-guard", RemoteEntity: []uint{1}}}
	support := []model.UseCaseSupportType{diagnosisSupport(cevc, 5)}
	_, _ = syntheticDiagnosticPeer(t, first.Device(), "synthetic-guard", model.UseCaseActorTypeEnergyGuard, support)
	servePeerDiagnosis(first, nil, map[scenarioKey]bool{}, peer)
	servePeerDiagnosis(second, nil, map[scenarioKey]bool{}, peer)
	firstClient := first.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	secondClient := second.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	remote := diagnosisPeer(first.Device(), peerDiagnoses[2], peer)
	if _, err := remote.UpdateData(true, model.FunctionTypeDeviceDiagnosisHeartbeatData, &model.DeviceDiagnosisHeartbeatDataType{}, nil, &model.FilterType{}); err == nil {
		t.Fatal("the native transport accepted a delete filter on scalar diagnosis")
	}
	var roles []string
	observer := vehicleDiagnosisObserver(peer, func(observation peerDiagnosisObservation) {
		roles = append(roles, observation.Role)
		if len(observation.Payload) == 0 {
			t.Fatal("addressed diagnosis lost its native payload")
		}
	})
	reply := spineapi.EventPayload{
		Device: remote.Device(), Feature: remote, LocalFeature: firstClient,
		Function: model.FunctionTypeDeviceDiagnosisHeartbeatData, Data: &model.DeviceDiagnosisHeartbeatDataType{},
	}
	observer(first, reply)
	reply.LocalFeature = secondClient
	observer(first, reply)
	reply.LocalFeature = firstClient
	reply.Function = model.FunctionTypeDeviceDiagnosisStateData
	reply.Data = &model.DeviceDiagnosisStateDataType{}
	observer(first, reply)

	first.Device().RemoveRemoteDevice("synthetic-guard")
	_, _ = syntheticDiagnosticPeer(t, first.Device(), "synthetic-guard", model.UseCaseActorTypeEnergyGuard, support)
	reply.Function = model.FunctionTypeDeviceDiagnosisHeartbeatData
	reply.Data = &model.DeviceDiagnosisHeartbeatDataType{}
	observer(first, reply)
	if !reflect.DeepEqual(roles, []string{"energy_guard"}) {
		t.Fatalf("wrong vehicle, unavailable scenario or predecessor received: %v", roles)
	}
}

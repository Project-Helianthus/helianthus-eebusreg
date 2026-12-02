package ev

import (
	"reflect"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type diagnosisSender struct {
	spineapi.SenderInterface
	subscriptions []model.FeatureAddressType
	reads         []model.FeatureAddressType
}

func (s *diagnosisSender) Subscribe(_ *model.FeatureAddressType, dest *model.FeatureAddressType, _ model.FeatureTypeType) (*model.MsgCounterType, error) {
	s.subscriptions = append(s.subscriptions, *dest)
	return ptr(model.MsgCounterType(1)), nil
}

func (s *diagnosisSender) Request(_ model.CmdClassifierType, _, dest *model.FeatureAddressType, _ bool, _ []model.CmdType) (*model.MsgCounterType, error) {
	s.reads = append(s.reads, *dest)
	return ptr(model.MsgCounterType(1)), nil
}

func TestVehiclePeerDiagnosisUsesDistinctRoles(t *testing.T) {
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
	servePeerDiagnosis(vehicle, facts, ready)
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
	servePeerDiagnosis(vehicle, facts, ready)
	if ready[scenarioKey{opev, 2}] || !ready[scenarioKey{cevc, 5}] || !ready[scenarioKey{cevc, 6}] {
		t.Fatalf("use-case heartbeat timeouts were conflated: %v", ready)
	}
	facts[0].Key.Dimensions[0].Value.Symbol.Namespace = "evse.dimension.vehicle"
	ready = map[scenarioKey]bool{{opev, 1}: true, {oscev, 1}: true, {cevc, 2}: true}
	servePeerDiagnosis(vehicle, facts, ready)
	if ready[scenarioKey{opev, 2}] || ready[scenarioKey{cevc, 5}] || !ready[scenarioKey{cevc, 6}] {
		t.Fatalf("wrong role namespace or timeout crossed scopes: %v", ready)
	}
	if len(guardSender.subscriptions) != 1 || len(brokerSender.subscriptions) != 1 || len(cemSender.subscriptions) != 1 {
		t.Fatal("repeating a committed update recreated a subscription")
	}
}

func TestVehiclePeerDiagnosisRequiresCodeOnlyForCoordinatedCharging(t *testing.T) {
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
	servePeerDiagnosis(vehicle, facts, ready)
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

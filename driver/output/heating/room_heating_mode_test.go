package heating

import (
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestManagedRoomHeatingModeUsesExternalOwnerWithoutChangingObservations(t *testing.T) {
	node := preparedNode(t)
	const mode = "thermal.room.mode_zone"
	const modes = mode + "_supported"
	facts := []fact{
		{Element: mode, Value: symbol(mode, "off"), Assertion: semreg.AssertionObserved},
		{Element: modes, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
			{Namespace: modes, Token: "off", Known: true}, {Namespace: modes, Token: "on", Known: true},
		}}, Assertion: semreg.AssertionObserved},
	}
	type call struct {
		room            string
		ref             semreg.DefinitionRef
		args            []semreg.TypedField
		budget          operations.Budget
		actor, scenario string
	}
	calls := make(chan call, 3)
	serve := func(address string, write roomModeWrite) {
		t.Helper()
		if _, err := ServeRoomModes(node, address, facts, map[string]roomModeWrite{mode: write}); err != nil {
			t.Fatal(err)
		}
	}
	makeWrite := func(address string) roomModeWrite {
		return func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
			calls <- call{address, ref, args, budget, actor, scenario}
			return operations.Outcome{Reply: operations.ReplyACK}, nil
		}
	}

	serve("c", makeWrite("c"))
	serve("d", makeWrite("d"))
	a := featurePeer(t, node, "c", model.FeatureTypeTypeHvac)
	b := featurePeer(t, node, "d", model.FeatureTypeTypeHvac)
	a.bind(t)
	b.bind(t)
	deadlines := make(chan time.Time, 4)
	for _, peer := range []*offlinePeer{a, b} {
		server := peer.server
		if err := server.AddWriteApprovalCallback(func(msg *spineapi.Message) {
			deadlines <- msg.WriteApprovalDeadline
			server.ApproveOrDenyWrite(msg, model.ErrorType{})
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeMode := func(system model.HvacSystemFunctionIdType, value model.HvacOperationModeIdType) model.CmdType {
		return model.CmdType{
			Filter: []model.FilterType{*model.NewFilterTypePartial()},
			HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{HvacSystemFunctionData: []model.HvacSystemFunctionDataType{
				{SystemFunctionId: &system, CurrentOperationModeId: &value},
			}},
		}
	}
	for i, peer := range []*offlinePeer{a, b} {
		started := time.Now()
		if result := peer.write(t, writeMode(1, 2)); result.ErrorNumber != model.ErrorNumberTypeNoError {
			t.Fatalf("bound peer write: %v", result)
		}
		observed, nativeDeadline := <-calls, <-deadlines
		if observed.room != []string{"c", "d"}[i] || observed.ref.ID != "thermal.room.operation_set_zone_mode" ||
			len(observed.args) != 1 || observed.args[0].ID != mode || observed.args[0].Value.Symbol == nil ||
			observed.args[0].Value.Symbol.Token != "on" || !observed.budget.Absolute.After(started) ||
			!observed.budget.Absolute.Equal(nativeDeadline) || observed.budget.Timeout <= 0 || observed.actor != "ConfigurationAppliance" || observed.scenario != "CRHSF-sc1" {
			t.Fatalf("wrong addressed owner input: %+v", observed)
		}
		peer.read(t, model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}})
		list := peer.reply.HvacSystemFunctionListData.HvacSystemFunctionData
		if len(list) != 1 || *list[0].CurrentOperationModeId != 3 || !*list[0].IsOperationModeIdChangeable {
			t.Fatalf("external write altered observed mode: %+v", list)
		}
	}
	for _, request := range []model.CmdType{writeMode(1, 4), writeMode(2, 2)} {
		if result := a.write(t, request); result.ErrorNumber == model.ErrorNumberTypeNoError {
			t.Fatal("unsupported mode or cooling function reached the heating route")
		}
	}
	serve("c", nil)
	if node.HasUseCaseSupport("c", model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomHeatingSystemFunction) ||
		!node.HasUseCaseSupport("c", model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeMonitoringOfRoomHeatingSystemFunction) ||
		!node.HasUseCaseSupport("d", model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomHeatingSystemFunction) {
		t.Fatal("withdrawing one route changed unrelated announcements")
	}
	if err := a.command(model.CmdClassifierTypeWrite, writeMode(1, 2)); err == nil || len(calls) != 0 {
		t.Fatal("withdrawn route remained writable")
	}
}

func TestRoomModeWithdrawalRetainsObservationAndReplacementFeature(t *testing.T) {
	node := preparedNode(t)
	apply := func(element string) {
		t.Helper()
		var facts []fact
		if element != "" {
			supported := element + "_supported"
			facts = []fact{
				{Element: element, Value: symbol(element, "off"), Assertion: semreg.AssertionObserved},
				{Element: supported, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
					{Namespace: semreg.DefinitionID(supported), Token: "off", Known: true},
					{Namespace: semreg.DefinitionID(supported), Token: "on", Known: true},
				}}, Assertion: semreg.AssertionObserved},
			}
		}
		write := func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
			return operations.Outcome{Reply: operations.ReplyACK}, nil
		}
		_, err := ServeRoomModes(node, "c", facts, map[string]roomModeWrite{"thermal.room.mode_zone": write})
		if err != nil {
			t.Fatal(err)
		}
	}

	const heating = "thermal.room.mode_zone"
	const cooling = "thermal.room.mode_zone_cooling"
	const function = model.FunctionTypeHvacSystemFunctionListData
	readFeature := func() spineapi.FeatureLocalInterface {
		return serverFeature(outputEntity(node, "c"), model.FeatureTypeTypeHvac)
	}
	apply(heating)
	original := readFeature()
	previous := original.DataCopy(function).(*model.HvacSystemFunctionListDataType).HvacSystemFunctionData
	if len(previous) != 1 || previous[0].IsOperationModeIdChangeable == nil || !*previous[0].IsOperationModeIdChangeable {
		t.Fatalf("initial room mode was not writable: %+v", previous)
	}
	peer := featurePeer(t, node, "c", model.FeatureTypeTypeHvac)
	manager := original.Device().SubscriptionManager()
	if err := manager.AddSubscription(peer.device, model.SubscriptionManagementRequestCallType{
		ClientAddress: peer.client.Address(), ServerAddress: original.Address(), ServerFeatureType: ptr(original.Type()),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(peer.device) })

	apply("")
	retained := original.DataCopy(function).(*model.HvacSystemFunctionListDataType).HvacSystemFunctionData
	if len(retained) != 1 || *retained[0].CurrentOperationModeId != 3 || *retained[0].IsOperationModeIdChangeable {
		t.Fatalf("withdrawn mode was not retained read-only: %+v", retained)
	}
	if len(peer.notifications) != 1 || peer.notifications[0].HvacSystemFunctionListData == nil {
		t.Fatalf("want one HVAC system function notification after withdrawal, got %v", peer.notifications)
	}
	notified := peer.notifications[0].HvacSystemFunctionListData.HvacSystemFunctionData
	if len(notified) != 1 || notified[0].SystemFunctionId == nil || *notified[0].SystemFunctionId != 1 ||
		notified[0].CurrentOperationModeId == nil || *notified[0].CurrentOperationModeId != 3 ||
		notified[0].IsOperationModeIdChangeable == nil || *notified[0].IsOperationModeIdChangeable {
		t.Fatalf("notification did not retain the observed mode as read-only: %+v", notified)
	}
	if previous[0].IsOperationModeIdChangeable == nil || !*previous[0].IsOperationModeIdChangeable {
		t.Fatal("withdrawal modified the prior HVAC row slice")
	}
	peer.notifications = nil
	apply("")
	if len(peer.notifications) != 0 {
		t.Fatalf("repeated withdrawal sent notifications: %v", peer.notifications)
	}

	apply(heating)
	original = readFeature()
	apply(cooling)
	if feature := readFeature(); feature != original {
		t.Fatal("cooling monitoring replaced the room HVAC feature")
	}
	coolingRows := original.DataCopy(function).(*model.HvacSystemFunctionListDataType).HvacSystemFunctionData
	if len(coolingRows) != 1 || *coolingRows[0].SystemFunctionId != 2 || *coolingRows[0].IsOperationModeIdChangeable {
		t.Fatalf("cooling monitoring yielded wrong function: %+v", coolingRows)
	}
	apply(heating)
	if readFeature() != original || !node.HasUseCaseSupport("c", model.UseCaseActorTypeHVACRoom, model.UseCaseNameTypeConfigurationOfRoomHeatingSystemFunction) {
		t.Fatal("heating configuration did not recover on the same HVAC feature")
	}
}

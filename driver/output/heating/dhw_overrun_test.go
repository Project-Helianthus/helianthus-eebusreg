package heating

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestDHWOverrunPublishesCompletionOnlyAsANotification(t *testing.T) {
	node := preparedNode(t)
	observed := func(element, token string) fact {
		return fact{Element: element, Assertion: semreg.AssertionObserved,
			Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(element), Token: token, Known: true}}}
	}
	mode := observed("thermal.mode.dhw", "off")
	const supportedElement = semreg.DefinitionID("thermal.mode.dhw_supported")
	supported := fact{Element: string(supportedElement), Assertion: semreg.AssertionObserved,
		Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
			{Namespace: supportedElement, Token: "off", Known: true},
			{Namespace: supportedElement, Token: "on", Known: true},
		}}}
	apply := func(token string, completed bool) {
		t.Helper()
		facts := []fact{mode, supported}
		if token != "" {
			facts = append(facts, observed(dhwOverrunElement, token))
		}
		if losses, err := ServeSystemFunctionModes(node, "e", facts, completed); err != nil || len(losses) != 0 {
			t.Fatalf("serve DHW system function: %v, %v", losses, err)
		}
	}
	apply("running", false)
	entity := outputEntity(node, "e")
	server := serverFeature(entity, model.FeatureTypeTypeHvac)
	peer := remotePeer(server, model.EntityTypeTypeDHWCircuit)
	manager := server.Device().SubscriptionManager()
	if err := manager.AddSubscription(peer.device, model.SubscriptionManagementRequestCallType{
		ClientAddress: peer.client.Address(), ServerAddress: server.Address(), ServerFeatureType: ptr(server.Type()),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(peer.device) })
	peer.read(t, model.CmdType{HvacOverrunDescriptionListData: &model.HvacOverrunDescriptionListDataType{}})
	description := peer.reply.HvacOverrunDescriptionListData.HvacOverrunDescriptionData[0]
	peer.read(t, model.CmdType{HvacSystemFunctionDescriptionListData: &model.HvacSystemFunctionDescriptionListDataType{}})
	function := peer.reply.HvacSystemFunctionDescriptionListData.HvacSystemFunctionDescriptionData[0]
	if description.OverrunType == nil || *description.OverrunType != model.HvacOverrunTypeTypeOneTimeDhw ||
		function.SystemFunctionId == nil || !slices.Equal(description.AffectedSystemFunctionId, []model.HvacSystemFunctionIdType{*function.SystemFunctionId}) {
		t.Fatalf("DHW description %+v does not identify function %+v", description, function)
	}
	peer.read(t, model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}})
	current := peer.reply.HvacSystemFunctionListData.HvacSystemFunctionData[0]
	if current.IsOverrunActive == nil || !*current.IsOverrunActive {
		t.Fatalf("running overrun not active: %+v", current)
	}
	apply("finished", true)
	apply("finished", false)
	apply("inactive", false)
	peer.read(t, model.CmdType{HvacOverrunListData: &model.HvacOverrunListDataType{}})
	status := peer.reply.HvacOverrunListData.HvacOverrunData[0]
	if status.OverrunStatus == nil || *status.OverrunStatus != model.HvacOverrunStatusTypeInactive {
		t.Fatalf("reply after completion must be inactive: %+v", status)
	}
	var notifications []model.HvacOverrunStatusType
	for _, cmd := range peer.notifications {
		if cmd.HvacOverrunListData == nil {
			continue
		}
		rows := cmd.HvacOverrunListData.HvacOverrunData
		if len(rows) != 1 || rows[0].OverrunStatus == nil {
			t.Fatalf("invalid overrun notification: %+v", cmd)
		}
		notifications = append(notifications, *rows[0].OverrunStatus)
	}
	if !slices.Equal(notifications, []model.HvacOverrunStatusType{model.HvacOverrunStatusTypeFinished}) {
		t.Fatalf("overrun notifications: %v", notifications)
	}
	peer.bind(t)
	if err := peer.command(model.CmdClassifierTypeWrite, model.CmdType{HvacOverrunListData: dhwOverrunStatus(1, model.HvacOverrunStatusTypeActive)}); err == nil {
		t.Fatal("read-only DHW overrun accepted a peer write")
	}
	apply("", false)
	scenarios, available := node.UseCaseScenarios("e", model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeMonitoringOfDhwSystemFunction)
	if !available || !slices.Equal(scenarios, []model.UseCaseScenarioSupportType{1}) {
		t.Fatalf("overrun loss withdrew mandatory mode scenario: %v (%v)", scenarios, available)
	}
	peer.read(t, model.CmdType{HvacOverrunListData: &model.HvacOverrunListDataType{}})
	if len(peer.reply.HvacOverrunListData.HvacOverrunData) != 0 {
		t.Fatal("withdrawn overrun can still be read")
	}
}

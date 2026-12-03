package heating

import (
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestDHWOverrunPublishesCompletionOnlyAsANotification(t *testing.T) {
	t.Run("read-only monitoring", func(t *testing.T) { testDHWOverrunCompletion(t, false) })
	t.Run("qualified loading control", func(t *testing.T) { testDHWOverrunCompletion(t, true) })
}

func testDHWOverrunCompletion(t *testing.T, changeable bool) {
	t.Helper()
	node := preparedNode(t)
	var controls DHWControls
	if changeable {
		controls.StartLoading = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
			t.Fatal("an observation must not invoke a loading operation")
			return operations.Outcome{}, nil
		}
	}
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
		if losses, err := ServeDHWSystemFunction(node, "e", facts, controls, completed); err != nil || len(losses) != 0 {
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
	if status.OverrunStatus == nil || *status.OverrunStatus != model.HvacOverrunStatusTypeInactive ||
		status.IsOverrunStatusChangeable == nil || *status.IsOverrunStatusChangeable != changeable {
		t.Fatalf("reply after completion must be inactive with unchanged write qualification: %+v", status)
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
		if rows[0].IsOverrunStatusChangeable == nil || *rows[0].IsOverrunStatusChangeable != changeable {
			t.Fatalf("completion notification and readback disagree about changeability: %+v", rows[0])
		}
		notifications = append(notifications, *rows[0].OverrunStatus)
	}
	if !slices.Equal(notifications, []model.HvacOverrunStatusType{model.HvacOverrunStatusTypeFinished}) {
		t.Fatalf("overrun notifications: %v", notifications)
	}
	if !changeable {
		peer.bind(t)
		start := &model.HvacOverrunListDataType{HvacOverrunData: []model.HvacOverrunDataType{{
			OverrunId: ptr(dhwOverrunID), OverrunStatus: ptr(model.HvacOverrunStatusTypeActive),
		}}}
		if err := peer.command(model.CmdClassifierTypeWrite, model.CmdType{HvacOverrunListData: start}); err == nil {
			t.Fatal("read-only DHW overrun accepted a peer write")
		}
	}
	peer.notifications = nil
	apply("", false)
	var cleared int
	for _, cmd := range peer.notifications {
		if cmd.HvacOverrunDescriptionListData != nil || cmd.HvacOverrunListData != nil {
			cleared++
		}
	}
	if cleared != 2 {
		t.Fatalf("want two overrun withdrawal notifications, got %d", cleared)
	}
	peer.notifications = nil
	apply("", false)
	for _, cmd := range peer.notifications {
		if cmd.HvacOverrunDescriptionListData != nil || cmd.HvacOverrunListData != nil {
			t.Fatal("DHW mode refresh notified an already withdrawn overrun")
		}
	}
	scenarios, available := node.UseCaseScenarios("e", model.UseCaseActorTypeDHWCircuit, model.UseCaseNameTypeMonitoringOfDhwSystemFunction)
	if !available || !slices.Equal(scenarios, []model.UseCaseScenarioSupportType{1}) {
		t.Fatalf("overrun loss withdrew mandatory mode scenario: %v (%v)", scenarios, available)
	}
	peer.read(t, model.CmdType{HvacOverrunListData: &model.HvacOverrunListDataType{}})
	if len(peer.reply.HvacOverrunListData.HvacOverrunData) != 0 {
		t.Fatal("withdrawn overrun can still be read")
	}
}

func TestDHWLoadingAndMonitoringKeepOneFeatureAcrossWithdrawals(t *testing.T) {
	node := preparedNode(t)
	entity := outputEntity(node, "e")
	const actor = model.UseCaseActorTypeDHWCircuit
	const configure = model.UseCaseNameTypeConfigurationOfDhwSystemFunction
	const monitor = model.UseCaseNameTypeMonitoringOfDhwSystemFunction
	const modeID = semreg.DefinitionID("thermal.mode.dhw")
	const supported = modeID + "_supported"
	symbol := func(field semreg.DefinitionID, token string) semreg.Symbol {
		return semreg.Symbol{Namespace: field, Token: token, Known: true}
	}
	observed := func(field semreg.DefinitionID, token string) fact {
		value := symbol(field, token)
		return fact{Element: string(field), Assertion: semreg.AssertionObserved, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &value}}
	}
	overrun := observed(dhwOverrunElement, "inactive")
	mode := observed(modeID, "off")
	choices := fact{Element: string(supported), Assertion: semreg.AssertionObserved,
		Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{symbol(supported, "off"), symbol(supported, "on")}}}
	loading := DHWControls{StartLoading: func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
		t.Fatal("advertising a scenario must not call its route")
		return operations.Outcome{}, nil
	}}
	apply := func(facts []fact, controls DHWControls, config, monitoring []model.UseCaseScenarioSupportType) {
		t.Helper()
		if _, err := ServeDHWSystemFunction(node, "e", facts, controls, false); err != nil {
			t.Fatal(err)
		}
		for useCase, want := range map[model.UseCaseNameType][]model.UseCaseScenarioSupportType{configure: config, monitor: monitoring} {
			got, available := node.UseCaseScenarios("e", actor, useCase)
			if !slices.Equal(got, want) || available != (len(want) > 0) {
				t.Fatalf("%s scenarios = %v (%v), want %v", useCase, got, available, want)
			}
		}
	}
	apply([]fact{overrun}, loading, []model.UseCaseScenarioSupportType{2}, nil)
	feature := serverFeature(entity, model.FeatureTypeTypeHvac)
	if feature == nil {
		t.Fatal("loading scenario did not install its HVAC feature")
	}
	apply([]fact{mode, choices, overrun}, DHWControls{}, nil, []model.UseCaseScenarioSupportType{1, 2})
	if serverFeature(entity, model.FeatureTypeTypeHvac) != feature {
		t.Fatal("withdrawing loading replaced the monitoring feature")
	}
	apply([]fact{overrun}, loading, []model.UseCaseScenarioSupportType{2}, nil)
	if serverFeature(entity, model.FeatureTypeTypeHvac) != feature {
		t.Fatal("withdrawing monitoring replaced the loading feature")
	}
}

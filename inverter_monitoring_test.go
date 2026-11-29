package eebusruntime

import (
	"context"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestInverterMonitoring(t *testing.T) {
	// An inverter lens with AC power and no string does not announce Monitoring of PV String.
	inverter := outputBindingInverter("north")
	inverter.Elements = []string{"inverter ac measurement"}
	outcome := monitorInverterLens(inverter)
	if monitoringListed(outcome.Announced, "Monitoring of PV String") {
		t.Fatalf("announced %v", outcome.Announced)
	}

	// A missing mandatory Monitoring of Inverter scenario does not announce that use case.
	if monitoringListed(outcome.Announced, "Monitoring of Inverter") {
		t.Fatalf("announced %v", outcome.Announced)
	}
	if !monitoringListed(outcome.Loss, "energy") {
		t.Fatalf("loss %v", outcome.Loss)
	}
}

func TestInverterMonitoringStringResource(t *testing.T) {
	// String fields are family, input dimension, contains, parent and the three mandatory elements.
	// family: string measurements on an inverter are not a string. The gate does not announce the string use case.
	// input dimension: a pv string fact on the input dimension is not a string. The gate returns that loss.
	// contains: an uncited string is not a string resource. The gate returns that loss.
	// parent: an empty parent is not a string resource. The gate returns that loss.
	// power, current, voltage: each missing element is named and the use case stays unannounced.
	inverter := outputBindingInverter("north")
	inverter.Elements = []string{"string dc power", "string dc current", "string dc voltage", "inverter ac measurement"}
	outcome := monitorInverterLens(inverter)
	if monitoringListed(outcome.Announced, "Monitoring of PV String") {
		t.Fatalf("inverter announced %v", outcome.Announced)
	}

	input := monitoringString("flat")
	input.InputDimension = true
	input.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
	outcome = monitorInverterLens(input)
	if monitoringListed(outcome.Announced, "Monitoring of PV String") || !monitoringListed(outcome.Loss, "input dimension") {
		t.Fatalf("input announced %v loss %v", outcome.Announced, outcome.Loss)
	}

	uncited := monitoringString("loose")
	uncited.ContainsCited = false
	uncited.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
	outcome = monitorInverterLens(uncited)
	if monitoringListed(outcome.Announced, "Monitoring of PV String") || !monitoringListed(outcome.Loss, "string resource") {
		t.Fatalf("uncited announced %v loss %v", outcome.Announced, outcome.Loss)
	}

	orphan := monitoringString("orphan")
	orphan.ParentResourceID = ""
	orphan.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
	outcome = monitorInverterLens(orphan)
	if monitoringListed(outcome.Announced, "Monitoring of PV String") || !monitoringListed(outcome.Loss, "string resource") {
		t.Fatalf("orphan announced %v loss %v", outcome.Announced, outcome.Loss)
	}

	for _, missing := range []string{"string dc power", "string dc current", "string dc voltage"} {
		t.Run(missing, func(t *testing.T) {
			result := monitoringString("east")
			result.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
			result.Elements = monitoringDrop(result.Elements, missing)
			outcome := monitorInverterLens(result)
			if monitoringListed(outcome.Announced, "Monitoring of PV String") || !monitoringListed(outcome.Loss, missing) {
				t.Fatalf("announced %v loss %v", outcome.Announced, outcome.Loss)
			}
		})
	}
}

func TestInverterMonitoringStringServed(t *testing.T) {
	// Applying a cited string with power, current and voltage attaches the measurement and
	// electrical connection server features. String dc energy is not required. A string missing
	// one of those elements stays unannounced and gains neither feature.
	binding := newOutputBinding(t)
	if len(binding.Apply(outputBindingInverter("north"))) != 0 {
		t.Fatal("inverter")
	}
	result := monitoringString("east")
	result.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
	if len(binding.Apply(result)) != 0 {
		t.Fatal("string")
	}
	features := binding.ServerFeatures("east")
	if !outputBindingHasType(features, "measurement") || !outputBindingHasType(features, "electrical connection") {
		t.Fatalf("features %v", features)
	}
	if outputBindingHasType(features, "load control") {
		t.Fatalf("load control %v", features)
	}

	incomplete := monitoringString("south")
	incomplete.Elements = []string{"string dc power", "string dc current"}
	if len(binding.Apply(incomplete)) != 0 {
		t.Fatal("incomplete")
	}
	if got := binding.ServerFeatures("south"); len(got) != 0 {
		t.Fatalf("incomplete features %v", got)
	}
}

func TestInverterMonitoringStringFieldExclusion(t *testing.T) {
	// Exclusion fields are the cited measurements and the missing element.
	// cited measurements: power, current and voltage are all listed. The gate still applies the exclusion.
	// missing element: the excluded measurement is not admitted. The gate names it and attaches neither server feature.
	for _, excluded := range []string{"string dc power", "string dc current", "string dc voltage"} {
		t.Run(excluded, func(t *testing.T) {
			result := monitoringString("span")
			result.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
			result.MissingElements = []string{excluded}
			outcome := monitorInverterLens(result)
			if monitoringListed(outcome.Announced, "Monitoring of PV String") || !monitoringListed(outcome.Loss, excluded) {
				t.Fatalf("announced %v loss %v", outcome.Announced, outcome.Loss)
			}
			binding := newOutputBinding(t)
			if len(binding.Apply(outputBindingInverter("north"))) != 0 {
				t.Fatal("inverter")
			}
			if !monitoringListed(binding.Apply(result), excluded) {
				t.Fatal("apply loss")
			}
			features := binding.ServerFeatures("span")
			if outputBindingHasType(features, "measurement") || outputBindingHasType(features, "electrical connection") {
				t.Fatalf("features %v", features)
			}
		})
	}
}

func TestInverterMonitoringFeatureReject(t *testing.T) {
	// A cited string whose server feature cannot be attached is not applied.
	// The production gate returns the existing-node loss and leaves that feature off.
	node := &monitoringRejectNode{outputBindingFakeNode: newOutputBindingFakeNode()}
	useOutputBindingNode(t, func() (shipNode, error) { return node, nil })
	binding, err := NewOutputBinding(nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(binding.Apply(outputBindingInverter("north"))) != 0 {
		t.Fatal("inverter")
	}
	result := monitoringString("east")
	result.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
	loss := binding.Apply(result)
	if len(loss) != 1 || loss[0] != "existing_node" {
		t.Fatalf("loss %v", loss)
	}
	if got := binding.ServerFeatures("east"); len(got) != 0 {
		t.Fatalf("features %v", got)
	}
}

type monitoringRejectNode struct {
	*outputBindingFakeNode
}

func (n *monitoringRejectNode) AddServerFeature(string, string) error {
	return errExistingNode
}

func TestInverterMonitoringInverterGaps(t *testing.T) {
	// Every admitted identification and measurement element still leaves the use case unannounced.
	// Device classification and state information have no server helper, so the loss names them.
	result := outputBindingInverter("north")
	result.Elements = []string{
		"device name", "device code", "serial number", "software revision", "hardware revision",
		"vendor name", "brand name", "inverter grid code", "operating state", "energy",
		"power factor", "power production nominal max", "apparent power", "inverter ac measurement",
	}
	outcome := monitorInverterLens(result)
	if monitoringListed(outcome.Announced, "Monitoring of Inverter") {
		t.Fatalf("announced %v", outcome.Announced)
	}
	if !monitoringListed(outcome.Loss, "device classification") || !monitoringListed(outcome.Loss, "state information") {
		t.Fatalf("loss %v", outcome.Loss)
	}
}

func TestInverterMonitoringGapsThroughApply(t *testing.T) {
	// An admitted inverter that lacks device name, both failsafe elements and heartbeat is
	// applied with an empty returned loss, and MonitoringLoss gives the caller each gap the
	// monitor recorded: identification, device classification, failsafe and heartbeat.
	// Once the inverter names those identification and failsafe elements, they leave the loss.
	binding := newOutputBinding(t)
	result := outputBindingInverter("north")
	result.Elements = []string{
		"device code", "serial number", "software revision", "hardware revision",
		"vendor name", "brand name", "inverter grid code", "operating state", "energy",
		"power factor", "power production nominal max", "apparent power",
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	gaps := binding.MonitoringLoss("north")
	for _, want := range []string{
		"device name", "device classification", "failsafe production active power limit",
		"failsafe duration minimum", "heartbeat",
	} {
		if !monitoringListed(gaps, want) {
			t.Fatalf("monitoring loss omits %s: %v", want, gaps)
		}
	}
	if monitoringListed(gaps, "device code") {
		t.Fatalf("admitted element named %v", gaps)
	}

	result.Elements = append(result.Elements, "device name", "failsafe production active power limit", "failsafe duration minimum")
	binding.Apply(result)
	gaps = binding.MonitoringLoss("north")
	for _, gone := range []string{"device name", "failsafe production active power limit", "failsafe duration minimum"} {
		if monitoringListed(gaps, gone) {
			t.Fatalf("%s still named %v", gone, gaps)
		}
	}
	if !monitoringListed(gaps, "heartbeat") {
		t.Fatalf("heartbeat %v", gaps)
	}

	result.LensAdmitted = false
	binding.Apply(result)
	if gaps := binding.MonitoringLoss("north"); len(gaps) != 0 {
		t.Fatalf("unadmitted apply kept %v", gaps)
	}
}

func TestInverterMonitoringPowerDetails(t *testing.T) {
	// Scenario power details are filled by apparent power or reactive power.
	// neither: both names are the loss. The gate requires one of them.
	// apparent power: reactive power is not required. The gate accepts the one admitted element.
	// reactive power: apparent power is not required. The gate accepts the one admitted element.
	neither := outputBindingInverter("north")
	outcome := monitorInverterLens(neither)
	if !monitoringListed(outcome.Loss, "apparent power") || !monitoringListed(outcome.Loss, "reactive power") {
		t.Fatalf("loss %v", outcome.Loss)
	}
	apparent := neither
	apparent.Elements = []string{"apparent power"}
	outcome = monitorInverterLens(apparent)
	if monitoringListed(outcome.Loss, "apparent power") || monitoringListed(outcome.Loss, "reactive power") {
		t.Fatalf("apparent loss %v", outcome.Loss)
	}
	reactive := neither
	reactive.Elements = []string{"reactive power"}
	outcome = monitorInverterLens(reactive)
	if monitoringListed(outcome.Loss, "apparent power") || monitoringListed(outcome.Loss, "reactive power") {
		t.Fatalf("reactive loss %v", outcome.Loss)
	}
}

func TestInverterMonitoringProductionLimit(t *testing.T) {
	// Production-limit fields are name, unit, own capability and converted.
	// name: the system export operation is not the production limit. The gate does not select it.
	// unit: amperes are not the watt limit. The gate rejects that unit.
	// own capability: visibility without it is not admission. The gate rejects it.
	// converted: a converted value is not the admitted watt limit. The gate rejects it.
	// The write is selected only when the use case is announced and the operation is admitted.
	admitted := LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "W", OwnCapability: true}
	cases := []struct {
		name      string
		operation LensOperation
		want      bool
	}{
		{"admitted", admitted, true},
		{"name", LensOperation{Name: "pv.operation.set_export_limit", Unit: "W", OwnCapability: true}, false},
		{"unit", LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "A", OwnCapability: true}, false},
		{"own capability", LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "W"}, false},
		{"converted", LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "W", OwnCapability: true, Converted: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := outputBindingInverter("north")
			result.Operations = []LensOperation{tc.operation}
			if productionLimitAdmitted(result) != tc.want {
				t.Fatalf("admitted %v", productionLimitAdmitted(result))
			}
			selected := monitoringProductionWrite(true, result)
			if tc.want {
				if len(selected) != 1 || selected[0] != "pv.operation.set_active_power_limit" {
					t.Fatalf("selected %v", selected)
				}
			} else if len(selected) != 0 {
				t.Fatalf("selected %v", selected)
			}
			if monitoringListed(selected, "pv.operation.set_export_limit") {
				t.Fatalf("export selected %v", selected)
			}
			if len(monitoringProductionWrite(false, result)) != 0 {
				t.Fatal("unannounced write")
			}
		})
	}

	both := outputBindingInverter("north")
	both.Operations = []LensOperation{
		{Name: "pv.operation.set_export_limit", Unit: "W", OwnCapability: true},
		admitted,
	}
	selected := monitoringProductionWrite(true, both)
	if len(selected) != 1 || selected[0] != "pv.operation.set_active_power_limit" {
		t.Fatalf("selected %v", selected)
	}

	served := outputBindingInverter("north")
	served.Operations = []LensOperation{admitted}
	outcome := monitorInverterLens(served)
	if monitoringListed(outcome.Announced, "Limitation of Power Production") || len(outcome.Operations) != 0 {
		t.Fatalf("announced %v operations %v", outcome.Announced, outcome.Operations)
	}
	if !monitoringListed(outcome.Loss, "failsafe production active power limit") || !monitoringListed(outcome.Loss, "failsafe duration minimum") || !monitoringListed(outcome.Loss, "heartbeat") {
		t.Fatalf("loss %v", outcome.Loss)
	}

	named := served
	named.Elements = []string{"failsafe production active power limit", "failsafe duration minimum", "heartbeat"}
	outcome = monitorInverterLens(named)
	if monitoringListed(outcome.Announced, "Limitation of Power Production") || len(outcome.Operations) != 0 {
		t.Fatalf("named announced %v operations %v", outcome.Announced, outcome.Operations)
	}
	if monitoringListed(outcome.Loss, "failsafe production active power limit") || monitoringListed(outcome.Loss, "active power production limit") {
		t.Fatalf("named loss %v", outcome.Loss)
	}
	if !monitoringListed(outcome.Loss, "heartbeat") {
		t.Fatalf("heartbeat loss %v", outcome.Loss)
	}
}

func TestInverterMonitoringClearServedLoss(t *testing.T) {
	// Each served name drops only that loss. Device classification stays.
	// An empty served list drops nothing. Another loss in the same list stays.
	loss := []string{
		"heartbeat",
		"failsafe production active power limit",
		"failsafe duration minimum",
		"device classification",
	}
	for _, served := range []string{
		"heartbeat",
		"failsafe production active power limit",
		"failsafe duration minimum",
	} {
		t.Run(served, func(t *testing.T) {
			cleared := monitoringClearNamed(loss, []string{served})
			if monitoringListed(cleared, served) {
				t.Fatalf("cleared %v", cleared)
			}
			for _, stay := range loss {
				if stay != served && !monitoringListed(cleared, stay) {
					t.Fatalf("missing %s in %v", stay, cleared)
				}
			}
		})
	}
	if got := monitoringClearNamed(loss, nil); len(got) != len(loss) {
		t.Fatalf("empty served %v", got)
	}
}

func TestInverterMonitoringPowerLimitLossFake(t *testing.T) {
	// A fake node does not serve the use case, so heartbeat and both failsafe losses stay.
	binding := newOutputBinding(t)
	result := outputBindingInverter("north")
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	gaps := binding.MonitoringLoss("north")
	for _, want := range []string{
		"heartbeat", "failsafe production active power limit", "failsafe duration minimum", "device classification",
	} {
		if !monitoringListed(gaps, want) {
			t.Fatalf("fake loss omits %s: %v", want, gaps)
		}
	}
}

func TestInverterMonitoringPowerLimitLossServed(t *testing.T) {
	// A real output node serves the three features, so those losses leave.
	// Device classification, device name and state information stay.
	node := openMonitoringOutputNode(t)
	binding, err := NewOutputBinding(&monitoringNodeRuntime{node: node}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result := outputBindingInverter("north")
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	gaps := binding.MonitoringLoss("north")
	for _, gone := range []string{"heartbeat", "failsafe production active power limit", "failsafe duration minimum"} {
		if monitoringListed(gaps, gone) {
			t.Fatalf("%s still named %v", gone, gaps)
		}
	}
	for _, stay := range []string{"device classification", "device name", "state information"} {
		if !monitoringListed(gaps, stay) {
			t.Fatalf("omits %s: %v", stay, gaps)
		}
	}
	if err := node.RemoveEntity(binding.EntityAddress("north")); err != nil {
		t.Fatal(err)
	}
}

func TestInverterMonitoringPowerLimitHeld(t *testing.T) {
	node := &monitoringLimitNode{outputBindingFakeNode: newOutputBindingFakeNode()}
	useOutputBindingNode(t, func() (shipNode, error) { return node, nil })
	binding, err := NewOutputBinding(nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	relay := &monitoringLimitRelay{}
	if loss := binding.apply(outputBindingInverter("north"), relay); len(loss) != 0 {
		t.Fatalf("inverter apply loss %v", loss)
	}
	if node.handler == nil || node.address != binding.EntityAddress("north") || node.kind != eebusfacade.PowerLimitKindProduction {
		t.Fatalf("production handler registration for %q (%v)", node.address, node.kind)
	}
	answer := node.handler(eebusfacade.PowerLimitEvent{
		Signal: eebusfacade.PowerLimitSignalLimit, Active: true, Watts: -5000,
	})
	if answer.Answered || answer.Approve {
		t.Fatalf("limit answer %+v", answer)
	}
	heartbeat := node.handler(eebusfacade.PowerLimitEvent{
		Signal: eebusfacade.PowerLimitSignalHeartbeat, Watts: 100,
	})
	if heartbeat.Answered || heartbeat.Approve {
		t.Fatalf("heartbeat answer %+v", heartbeat)
	}
	charger := LensResult{Family: "charger", ResourceID: "charger-1", LensAdmitted: true, RuntimeEnabled: true}
	if loss := binding.apply(charger, relay); len(loss) != 0 {
		t.Fatalf("charger apply loss %v", loss)
	}
	want := []monitoringLimitCall{
		{production: true, watts: -5000, activeWire: true},
		{production: true, watts: 100, release: true},
		{resource: charger.ResourceID},
	}
	if !reflect.DeepEqual(relay.calls, want) {
		t.Fatalf("relay calls %+v, want %+v with empty budgets", relay.calls, want)
	}
	loss := holdChargerConsumption(relay, LensResult{ResourceID: "charger-1"}, []string{"kept"})
	if len(loss) != 1 || loss[0] != "kept" {
		t.Fatalf("loss %v", loss)
	}
}

// These aliases keep the facade types local to the test double's interface implementation.
type (
	monitoringLimitKind    = eebusfacade.PowerLimitKind
	monitoringLimitHandler = eebusfacade.PowerLimitHandler
)

type monitoringLimitNode struct {
	*outputBindingFakeNode
	address string
	kind    monitoringLimitKind
	handler monitoringLimitHandler
}

func (n *monitoringLimitNode) ServePowerLimit(address string, kind monitoringLimitKind, handler monitoringLimitHandler) error {
	n.address, n.kind, n.handler = address, kind, handler
	return nil
}

type monitoringLimitCall struct {
	production bool
	resource   string
	watts      int64
	activeWire bool
	release    bool
	budget     operations.Budget
}

type monitoringLimitRelay struct {
	calls []monitoringLimitCall
}

func (r *monitoringLimitRelay) Production(_ context.Context, _ semdriver.ScopedOperations, _ operations.Capture, resource string, watts int64, activeWire, release bool, budget operations.Budget) (operations.Outcome, error) {
	r.calls = append(r.calls, monitoringLimitCall{
		production: true, resource: resource, watts: watts, activeWire: activeWire, release: release, budget: budget,
	})
	return operations.Outcome{}, nil
}

func (r *monitoringLimitRelay) Consumption(_ context.Context, _ semdriver.ScopedOperations, _ operations.Capture, resource string, watts int64, release bool, budget operations.Budget) (operations.Outcome, error) {
	r.calls = append(r.calls, monitoringLimitCall{resource: resource, watts: watts, release: release, budget: budget})
	return operations.Outcome{}, nil
}

func TestInverterMonitoringPowerLimitUnanswered(t *testing.T) {
	// The inverter handler leaves the write unanswered, so nothing is approved.
	answer := inverterPowerLimitHandler(eebusfacade.PowerLimitEvent{
		Signal: eebusfacade.PowerLimitSignalLimit, Active: true, Watts: 100,
	})
	if answer.Answered || answer.Approve {
		t.Fatalf("answer %+v", answer)
	}
}

func TestInverterMonitoringPowerLimitLossUnserved(t *testing.T) {
	// A missing entity refuses the service and keeps each of the three losses.
	node := openMonitoringOutputNode(t)
	binding := &OutputBinding{
		node:       node,
		byResource: map[string]boundEntity{"north": {kind: "Inverter", address: "absent"}},
	}
	result := outputBindingInverter("north")
	got := binding.applyInverterPowerLimit(result, monitorInverterLens(result), heldPowerLimitRelay)
	for _, want := range []string{
		"heartbeat", "failsafe production active power limit", "failsafe duration minimum", "device classification",
	} {
		if !monitoringListed(got.Loss, want) {
			t.Fatalf("unserved omits %s: %v", want, got.Loss)
		}
	}
}

func openMonitoringOutputNode(t *testing.T) *eebusfacade.OutputNode {
	t.Helper()
	service := newConfiguredOutputService(t, 4711, "0123456789abcdef0123456789abcdef")
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	return node
}

type monitoringNodeRuntime struct {
	Runtime
	node *eebusfacade.OutputNode
}

func (runtime *monitoringNodeRuntime) outputNode() (*eebusfacade.OutputNode, error) {
	if runtime == nil || runtime.node == nil {
		return nil, errExistingNode
	}
	return runtime.node, nil
}

func TestInverterMonitoringUnadmitted(t *testing.T) {
	result := outputBindingInverter("north")
	result.LensAdmitted = false
	result.Elements = []string{"string dc power", "string dc current", "string dc voltage"}
	outcome := monitorInverterLens(result)
	if len(outcome.Announced) != 0 || len(outcome.Loss) != 0 || len(outcome.Operations) != 0 {
		t.Fatalf("outcome %+v", outcome)
	}
	charger := LensResult{Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true}
	outcome = monitorInverterLens(charger)
	if len(outcome.Announced) != 0 || len(outcome.Loss) != 0 {
		t.Fatalf("charger %+v", outcome)
	}
}

func monitoringString(resourceID string) LensResult {
	return LensResult{
		Family: "pv string", ResourceID: resourceID, ParentResourceID: "north",
		LensAdmitted: true, RuntimeEnabled: true, ContainsCited: true,
	}
}

func monitoringListed(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func monitoringDrop(values []string, drop string) []string {
	var kept []string
	for _, value := range values {
		if value != drop {
			kept = append(kept, value)
		}
	}
	return kept
}

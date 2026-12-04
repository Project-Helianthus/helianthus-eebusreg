package eebusruntime

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/inverter"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type powerLimitRelay interface {
	Production(context.Context, semdriver.ScopedOperations, operations.Capture, string, int64, bool, bool, operations.Budget) (operations.Outcome, error)
	Consumption(context.Context, semdriver.ScopedOperations, operations.Capture, string, int64, bool, operations.Budget) (operations.Outcome, error)
}

type powerLimitServer interface {
	ServePowerLimit(string, eebusfacade.PowerLimitKind, eebusfacade.PowerLimitHandler) error
}

func monitorInverterLens(result LensResult) monitoringOutcome {
	if !monitoringAdmitted(result) {
		return monitoringOutcome{}
	}
	if result.Family == "pv string" {
		return monitorStringLens(result)
	}
	return monitorInverterEntity(result)
}

type monitoringOutcome struct {
	Announced  []string
	Loss       []string
	Operations []string
}

func (b *OutputBinding) applyInverterMonitoring(result LensResult, relay powerLimitRelay) error {
	if node, ok := b.node.(*eebusfacade.OutputNode); ok && result.Family == "inverter" &&
		(len(result.Facts) != 0 || len(result.MissingElements) != 0) {
		address := b.byResource[result.ResourceID].address
		loss, err := inverter.Serve(node, address, acMonitoringFacts(result.Facts))
		if err != nil {
			b.recordGaps(result.ResourceID, loss)
			return err
		}
		limits := withExtensionElements(result)
		loss = append(loss, inverterPowerLimitGaps(limits)...)
		if !slices.ContainsFunc(result.Facts, func(fact LensFact) bool {
			return strings.HasPrefix(fact.Element, "equipment.identification.") && fact.Value.Kind == "text"
		}) {
			loss = append(loss, "device classification")
		}
		outcome := b.applyInverterPowerLimit(limits, monitoringOutcome{Loss: loss}, relay)
		b.recordGaps(result.ResourceID, outcome.Loss)
		return nil
	}
	if err := b.bindFeatures(result); err != nil {
		return err
	}
	outcome := b.serveInverterMonitoring(withExtensionElements(result), relay)
	outcome.Loss = append(outcome.Loss, extensionLoss(result)...)
	sort.Strings(outcome.Loss)
	b.recordGaps(result.ResourceID, outcome.Loss)
	if monitoringFeatureGap(outcome) {
		return errExistingNode
	}
	return nil
}

// serveInverterMonitoring admits the lens result and attaches the PV-string
// server features when that use case is announced. Apply calls it while holding
// outputBindingGate, on the node that just received the entity.
func (b *OutputBinding) serveInverterMonitoring(result LensResult, relay powerLimitRelay) monitoringOutcome {
	outcome := monitorInverterLens(result)
	if result.Family == "inverter" {
		outcome = b.applyInverterPowerLimit(result, outcome, relay)
	}
	if b == nil || !monitoringHas(outcome.Announced, "Monitoring of PV String") {
		return outcome
	}
	node := monitoringBoundNode(b.node)
	entity, ok := b.byResource[result.ResourceID]
	if node == nil || !ok || entity.kind != "PV String" || entity.address == "" {
		return monitoringWithdraw(outcome, "existing node")
	}
	for _, feature := range []string{featureMeasurement, featureElectrical} {
		if err := node.AddServerFeature(entity.address, feature); err != nil {
			return monitoringWithdraw(outcome, feature)
		}
	}
	return outcome
}

func monitoringFeatureGap(outcome monitoringOutcome) bool {
	return monitoringHas(outcome.Loss, "existing node") ||
		monitoringHas(outcome.Loss, featureMeasurement) ||
		monitoringHas(outcome.Loss, featureElectrical)
}

func productionLimitAdmitted(result LensResult) bool {
	for _, operation := range result.Operations {
		matched := operation.Name == operationProductionLimit &&
			operation.Unit == "W" &&
			operation.OwnCapability &&
			!operation.Converted
		if matched {
			return true
		}
	}
	return false
}

func monitoringProductionWrite(announced bool, result LensResult) []string {
	if announced && productionLimitAdmitted(result) {
		return []string{operationProductionLimit}
	}
	return nil
}

func monitoringAdmitted(result LensResult) bool {
	if !result.LensAdmitted || !result.RuntimeEnabled || result.Basis != "" {
		return false
	}
	if result.ResourceID == "" || strings.ContainsAny(result.ResourceID, " \t\r\n") {
		return false
	}
	return result.Family == "inverter" || result.Family == "pv string"
}

func monitorStringLens(result LensResult) monitoringOutcome {
	if result.InputDimension {
		return monitoringOutcome{Loss: []string{"input dimension"}}
	}
	if !result.ContainsCited || result.ParentResourceID == "" {
		return monitoringOutcome{Loss: []string{"string resource"}}
	}
	admitted := monitoringAdmittedElements(result)
	var loss []string
	for _, element := range []string{"string dc power", "string dc current", "string dc voltage"} {
		if !monitoringHas(admitted, element) {
			loss = append(loss, element)
		}
	}
	if len(loss) > 0 {
		return monitoringOutcome{Loss: loss}
	}
	return monitoringOutcome{Announced: []string{"Monitoring of PV String"}}
}

func monitorInverterEntity(result LensResult) monitoringOutcome {
	required := []string{
		"device name",
		"device code",
		"serial number",
		"software revision",
		"hardware revision",
		"vendor name",
		"brand name",
		"inverter grid code",
		"operating state",
		"energy",
		"power factor",
		"power production nominal max",
	}
	loss := make([]string, 0, len(required)+6)
	for _, element := range required {
		if !monitoringHas(result.Elements, element) {
			loss = append(loss, element)
		}
	}
	if !monitoringHas(result.Elements, "apparent power") && !monitoringHas(result.Elements, "reactive power") {
		loss = append(loss, "apparent power", "reactive power")
	}
	loss = append(loss, "device classification", "state information")
	loss = append(loss, inverterPowerLimitGaps(result)...)
	sort.Strings(loss)
	return monitoringOutcome{Loss: loss, Operations: monitoringProductionWrite(false, result)}
}

func inverterPowerLimitGaps(result LensResult) []string {
	loss := []string{"heartbeat"}
	if !productionLimitAdmitted(result) {
		loss = append(loss, "active power production limit")
	}
	for _, element := range []string{"failsafe production active power limit", "failsafe duration minimum"} {
		if !monitoringHas(result.Elements, element) {
			loss = append(loss, element)
		}
	}
	return loss
}

func monitoringWithdraw(outcome monitoringOutcome, gap string) monitoringOutcome {
	outcome.Announced = nil
	outcome.Loss = append(outcome.Loss, gap)
	return outcome
}

// applyInverterPowerLimit serves production limits on a real output node.
// A fake node, a missing entity or a refused service leaves the recorded losses.
func (b *OutputBinding) applyInverterPowerLimit(result LensResult, outcome monitoringOutcome, relay powerLimitRelay) monitoringOutcome {
	if b != nil {
		if served, gap, routed := b.serveBoundPowerLimit(result, eebusfacade.PowerLimitKindProduction); routed {
			if gap != "" {
				outcome.Loss = append(outcome.Loss, gap)
			}
			if served {
				outcome.Loss = monitoringClearNamed(outcome.Loss, inverterServedPowerLimitLosses())
			}
			return outcome
		}
	}
	node, address, ok := inverterPowerLimitTarget(b, result)
	if !ok {
		return outcome
	}
	if err := node.ServePowerLimit(address, eebusfacade.PowerLimitKindProduction, func(event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
		return answerInverterPowerLimit(relay, event)
	}); err != nil {
		return outcome
	}
	outcome.Loss = monitoringClearNamed(outcome.Loss, inverterServedPowerLimitLosses())
	return outcome
}

func inverterPowerLimitTarget(b *OutputBinding, result LensResult) (powerLimitServer, string, bool) {
	if b == nil || result.Family != "inverter" {
		return nil, "", false
	}
	node, ok := b.node.(powerLimitServer)
	if !ok || node == nil {
		return nil, "", false
	}
	entity, ok := b.byResource[result.ResourceID]
	if !ok || entity.address == "" {
		return nil, "", false
	}
	return node, entity.address, true
}

func inverterServedPowerLimitLosses() []string {
	return []string{
		"heartbeat",
		"failsafe production active power limit",
		"failsafe duration minimum",
	}
}

// monitoringClearNamed drops each served loss and keeps every other loss.
func monitoringClearNamed(loss []string, served []string) []string {
	if len(served) == 0 || len(loss) == 0 {
		return loss
	}
	cleared := make([]string, 0, len(loss))
	for _, item := range loss {
		if monitoringHas(served, item) {
			continue
		}
		cleared = append(cleared, item)
	}
	return cleared
}

// inverterPowerLimitHandler leaves the limit write unanswered, so the use case
// answers it with a negative acknowledgement and this driver sends no operation.
func inverterPowerLimitHandler(eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
	return eebusfacade.PowerLimitAnswer{}
}

// answerInverterPowerLimit enters the production route and stays unanswered.
// This path has no execution budget, so the route holds and sends nothing.
func answerInverterPowerLimit(relay powerLimitRelay, event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
	limit := event.Signal == eebusfacade.PowerLimitSignalLimit
	_, _ = relay.Production(context.Background(), nil, operations.Capture{}, "", int64(event.Watts), limit && event.Active, !limit || !event.Active, operations.Budget{})
	return eebusfacade.PowerLimitAnswer{}
}

// holdChargerConsumption enters the consumption route for an admitted charger.
// This path has no execution budget, so the route holds and the loss is unchanged.
func holdChargerConsumption(relay powerLimitRelay, served LensResult, loss []string) []string {
	_, _ = relay.Consumption(context.Background(), nil, operations.Capture{}, served.ResourceID, 0, false, operations.Budget{})
	return loss
}

func monitoringBoundNode(node shipNode) shipNode {
	if _, ok := node.(*eebusfacade.OutputNode); ok {
		return node
	}
	return node
}

// monitoringAdmittedElements keeps elements the lens lists and drops an element the same result also names as missing.
func monitoringAdmittedElements(result LensResult) []string {
	admitted := make([]string, 0, len(result.Elements))
	for _, element := range result.Elements {
		if !monitoringHas(result.MissingElements, element) {
			admitted = append(admitted, element)
		}
	}
	return admitted
}

func monitoringHas(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// withExtensionElements returns a copy of the result whose elements also list
// each scenario element an extension element of its family fills.
func withExtensionElements(result LensResult) LensResult {
	result.Elements = extensionElements(result.Family, result.Elements, result.MissingElements)
	return result
}

// extensionLoss names each scenario element of the entity that the result
// does not fill with its extension element.
func extensionLoss(result LensResult) []string {
	return extensionLosses(result.Family, result.Elements, result.MissingElements)
}

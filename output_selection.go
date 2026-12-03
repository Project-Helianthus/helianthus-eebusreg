package eebusruntime

import (
	"slices"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/ev"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// LensFact is one promoted SemReg element carried on a lens result.
// Phase and Connector are the dimension values of that element.
// The quantity stays in its SemReg unit.
type LensFact struct {
	Element    string
	Phase      string
	Connector  string
	Value      LensValue
	Unit       string
	Quality    LensQuality
	DHWOverrun *DHWOverrunObservation
}

// DHWOverrunObservation identifies a source observation independently of a cut.
type DHWOverrunObservation struct {
	Binding    string
	Epoch      string
	Generation string
	Candidate  string
	Revision   string
	ClockEpoch string
	ReceiptNS  uint64
	Live       bool
}

// The selected results are applied on the facade node of the running runtime
// service.
var _ shipNode = (*eebusfacade.OutputNode)(nil)

const (
	actorEnergyGuard        = "Energy Guard"
	useCaseProduction       = "Limitation of Power Production"
	trustStateTrusted       = "trusted"
	elementFailsafeLimit    = "failsafe production active power limit"
	elementFailsafeDuration = "failsafe duration minimum"
	selectionFamilyInverter = "inverter"
	selectionFamilyPVString = "pv string"
	selectionFamilyCharger  = "charger"
)

// outputSelection is what the node publishes for one set of lens results:
// the results handed to Apply and the limitation use cases for which the
// local CEM originates Energy Guard.
type outputSelection struct {
	Results     []LensResult
	EnergyGuard []string
}

// remoteAnnouncement is one use case a remote node announces, keyed by the
// SKI of that node. It counts only when the admin snapshot lists that SKI as a
// trusted partner; the selection never creates trust.
type remoteAnnouncement struct {
	SKI     string
	Actor   string
	UseCase string
}

// selectOutputs applies the single publication rule. With the runtime
// disabled by its existing configuration nothing is selected. Otherwise every
// lens-admitted inverter, PV string and charger is selected, and every other
// family, heating and battery included, is dropped. A PV string follows only
// an inverter selected in the same set and comes after every other selected
// result, so Apply binds its parent first. Two results that write the same
// admitted operation of one resource both carry the existing conflict loss.
// The local CEM originates Energy Guard for a limitation use case only when no
// trusted remote announces Energy Guard for it and a selected result fills
// every mandatory scenario of that use case. The input is never modified.
func selectOutputs(runtimeEnabled bool, results []LensResult, trusted []TrustedPartnerV1, remotes []remoteAnnouncement) outputSelection {
	if !runtimeEnabled {
		return outputSelection{}
	}
	var selection outputSelection
	inverters := map[string]struct{}{}
	for _, result := range results {
		if result.Family == selectionFamilyInverter && selectionAdmitted(result) {
			inverters[result.ResourceID] = struct{}{}
		}
	}
	for _, stringPass := range []bool{false, true} {
		for _, result := range results {
			if !selectionAdmitted(result) || (result.Family == selectionFamilyPVString) != stringPass {
				continue
			}
			if stringPass {
				if _, ok := inverters[result.ParentResourceID]; !ok || !result.ContainsCited || result.InputDimension {
					continue
				}
			}
			result.RuntimeEnabled = true
			result.Elements = append([]string(nil), result.Elements...)
			result.MissingElements = append([]string(nil), result.MissingElements...)
			result.Operations = append([]LensOperation(nil), result.Operations...)
			selection.Results = append(selection.Results, result)
		}
	}
	selectionMarkConflicts(selection.Results)
	for _, useCase := range []string{useCaseProduction, useCaseConsumption} {
		if selectionRemoteGuard(useCase, trusted, remotes) {
			continue
		}
		for _, result := range selection.Results {
			if selectionFillsGuard(useCase, result) {
				selection.EnergyGuard = append(selection.EnergyGuard, useCase)
				break
			}
		}
	}
	return selection
}

func selectionAdmitted(result LensResult) bool {
	if !result.LensAdmitted || result.Basis != "" || result.ResourceID == "" {
		return false
	}
	if strings.ContainsAny(result.ResourceID, " \t\r\n") {
		return false
	}
	switch result.Family {
	case selectionFamilyInverter, selectionFamilyPVString, selectionFamilyCharger:
		return true
	default:
		return false
	}
}

// selectionMarkConflicts marks every result whose resource and admitted
// operation another result of the set also writes.
func selectionMarkConflicts(results []LensResult) {
	writers := map[[2]string]int{}
	for _, result := range results {
		for _, name := range selectionOperations(result) {
			writers[[2]string{result.ResourceID, name}]++
		}
	}
	for index := range results {
		for _, name := range selectionOperations(results[index]) {
			if writers[[2]string{results[index].ResourceID, name}] > 1 {
				results[index].Overlapping = true
			}
		}
	}
}

// selectionOperations lists the operations of the result that pass the
// existing write admission for its family, so a rejected name or unit never
// counts as a write.
func selectionOperations(result LensResult) []string {
	var names []string
	for _, operation := range result.Operations {
		if featuresForOperation(result.Family, operation) != nil && !monitoringHas(names, operation.Name) {
			names = append(names, operation.Name)
		}
	}
	return names
}

// selectionRemoteGuard reports whether a partner the trust store lists as
// trusted announces Energy Guard for the use case.
func selectionRemoteGuard(useCase string, trusted []TrustedPartnerV1, remotes []remoteAnnouncement) bool {
	for _, remote := range remotes {
		if remote.Actor != actorEnergyGuard || remote.UseCase != useCase || remote.SKI == "" {
			continue
		}
		for _, partner := range trusted {
			if partner.SKI == remote.SKI && partner.TrustState == trustStateTrusted {
				return true
			}
		}
	}
	return false
}

// selectionFillsGuard applies the announce rule: the use case is announced
// only when the result fills its mandatory scenarios. Production needs the
// admitted active-power limit and both failsafe values; consumption needs an
// applied active-power limit, which a charger never has.
func selectionFillsGuard(useCase string, result LensResult) bool {
	if result.UseCase != useCase || announcementLoss(result) != nil {
		return false
	}
	switch useCase {
	case useCaseProduction:
		admitted := monitoringAdmittedElements(result)
		return result.Family == selectionFamilyInverter && productionLimitAdmitted(result) &&
			monitoringHas(admitted, elementFailsafeLimit) && monitoringHas(admitted, elementFailsafeDuration)
	case useCaseConsumption:
		return consumptionApplied(result)
	default:
		return false
	}
}

func (b *OutputBinding) admitted(result LensResult) bool {
	if !publishedFamily(result) || result.ResourceID == "" || result.Basis != "" {
		return false
	}
	if strings.ContainsAny(result.ResourceID, " \t\r\n") {
		return false
	}
	switch result.Family {
	case "pv string":
		return b.parentAdmitted(result, "Inverter")
	case "ev":
		return b.parentAdmitted(result, "EVSE")
	default:
		return true
	}
}

func publishedFamily(result LensResult) bool {
	return result.LensAdmitted && result.RuntimeEnabled && outputEntityKinds[result.Family] != "" &&
		(result.Family != "pv string" || !result.InputDimension)
}

// The feed marks a missing or competing vehicle parent in a complete cut as
// rejected. A partial cut with the same gap still carries an admitted resource.
func cutRejectsVehicle(result LensResult) bool {
	return result.Family == "ev" && result.RuntimeEnabled && !result.LensAdmitted &&
		!result.ContainsCited && result.ParentResourceID == ""
}

func (b *OutputBinding) parentAdmitted(result LensResult, kind string) bool {
	if !result.ContainsCited || result.ParentResourceID == "" {
		return false
	}
	parent, ok := b.byResource[result.ParentResourceID]
	return ok && !parent.withdrawn && parent.kind == kind
}

func (b *OutputBinding) applyVehicle(result LensResult) error {
	if err := b.serveVehicle(result); err != nil {
		return err
	}
	entity := b.byResource[result.ResourceID]
	result.Facts = retainScopedFacts(entity.vehicleFacts, result.Facts)
	result.MissingElements = slices.Clone(result.MissingElements)
	entity.vehicleFacts = result.Facts
	entity.render = func() error { return b.serveVehicle(result) }
	b.byResource[result.ResourceID] = entity
	return nil
}

func (b *OutputBinding) serveVehicle(result LensResult) error {
	entity := b.byResource[result.ResourceID]
	loss, err := ev.Serve(b.node, entity.address, b.byResource[entity.parent].address, publicationLeafFacts(result.Facts))
	loss = append(loss, result.MissingElements...)
	slices.Sort(loss)
	b.recordGaps(result.ResourceID, slices.Compact(loss))
	if err != nil {
		return errExistingNode
	}
	return nil
}

func retainScopedFacts(previous, update []LensFact) []LensFact {
	// Match the element and phase key. Keep duplicates from the same
	// update so the leaf still treats that scope as ambiguous on replay.
	type scope struct{ element, phase string }
	replaced := make(map[scope]struct{}, len(update))
	for _, fact := range update {
		replaced[scope{fact.Element, fact.Phase}] = struct{}{}
	}
	facts := slices.Clone(update)
	for index := range facts {
		facts[index].Value.Symbols = slices.Clone(facts[index].Value.Symbols)
	}
	for _, fact := range previous {
		if _, present := replaced[scope{fact.Element, fact.Phase}]; !present {
			facts = append(facts, fact)
		}
	}
	return facts
}

type publicationLeafFact = struct {
	Element   string
	Phase     string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

func publicationLeafFacts(input []LensFact) []publicationLeafFact {
	facts := make([]publicationLeafFact, 0, len(input))
	for _, fact := range input {
		facts = append(facts, publicationLeafFact{
			Element: fact.Element, Phase: fact.Phase, Value: lensFactValue(fact),
			Assertion: semreg.AssertionKind(fact.Quality.Assertion),
		})
	}
	return facts
}

func lensFactValue(fact LensFact) semreg.Value {
	value := semreg.Value{Kind: semreg.ValueKind(fact.Value.Kind)}
	switch value.Kind {
	case semreg.ValueQuantity:
		value.Quantity = &semreg.Quantity{Unit: semreg.DefinitionID(fact.Unit), Number: semreg.Decimal{
			Coefficient: fact.Value.Coefficient, Exponent10: fact.Value.Exponent,
		}}
	case semreg.ValueBoolean:
		value.Boolean = &fact.Value.Boolean
	case semreg.ValueText:
		value.Text = &fact.Value.Text
	case semreg.ValueSymbols:
		for _, raw := range fact.Value.Symbols {
			token := strings.TrimPrefix(raw, fact.Element+".")
			if token != "" {
				value.Symbols = append(value.Symbols, semreg.Symbol{Namespace: semreg.DefinitionID(fact.Element), Token: token, Known: true})
			}
		}
	case semreg.ValueSymbol:
		token := strings.TrimPrefix(fact.Value.Symbol, fact.Element+".")
		value.Symbol = &semreg.Symbol{
			Namespace: semreg.DefinitionID(fact.Element),
			Token:     token,
			Known:     token != "",
		}
	}
	return value
}

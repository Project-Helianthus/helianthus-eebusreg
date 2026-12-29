package eebusruntime

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/battery"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/ev"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/grid"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/outputpeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// LensFact is one promoted SemReg element carried on a lens result.
// Phase and Connector are the dimension values of that element. Pack is set when
// the resource is the battery pack at which the element was observed.
// The quantity stays in its SemReg unit.
type LensFact struct {
	Element   string
	Phase     string
	Connector string
	Pack      string
	Value     LensValue
	Unit      string
	Quality   LensQuality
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
	if !publishedFamily(result) || result.Basis != "" || strings.ContainsAny(result.ResourceID, " \t\r\n") {
		return false
	}
	b.settleThermalEntities()
	if result.ResourceID == "" {
		b.endReclassifiedHeatPump(result)
		return false
	}
	switch result.Family {
	case "pv string":
		return b.parentAdmitted(result, "Inverter")
	case "ev":
		return b.parentAdmitted(result, "EVSE")
	case familyHeatPump, familyTerminalUnitTemperature, familyHeatGeneratorTemperature, familyOutdoorTemperature:
		return b.admitThermalEntity(result)
	default:
		return true
	}
}

var outputEntityKinds = map[string]string{
	"pv": "PV", "pv storage hybrid": "PVESHybrid", "electrical storage": "ElectricalStorage", "inverter": "Inverter",
	"pv string": "PV String", "battery": "Battery", "grid": "GridConnectionPointOfPremises",
	"charger": "EVSE", "ev": "EV", "meter": "SubMeterElectricity",
	"heating circuit": "HeatingCircuit", "heating zone": "HeatingZone", "room": "HVACRoom",
	"dhw": "DHWCircuit", familyOutdoorTemperature: "TemperatureSensor", familyHeatPump: "HeatPumpAppliance",
	familyTerminalUnitTemperature: "TemperatureSensor", familyHeatGeneratorTemperature: "TemperatureSensor",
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

func (b *OutputBinding) applyBatteryMonitoring(result LensResult) error {
	if observedAtPack(result) {
		return b.applyPackObservations(result)
	}
	entity := b.byResource[result.ResourceID]
	entity.batteryFacts = retainScopedFacts(entity.batteryFacts, result.Facts)
	facts := publicationLeafFacts(entity.batteryFacts)
	entity.render = func() error {
		inverter := b.byResource[b.byResource[result.ResourceID].parent]
		parent := b.byResource[inverter.parent]
		if inverter.kind != "Inverter" || (parent.kind != "PVESHybrid" && parent.kind != "ElectricalStorage") {
			b.recordGaps(result.ResourceID, []string{"battery hierarchy parent"})
			return nil
		}
		loss, err := battery.Serve(b.node, entity.address, "resource.battery", facts)
		b.recordGaps(result.ResourceID, loss)
		return err
	}
	b.byResource[result.ResourceID] = entity
	return entity.render()
}

func observedAtPack(result LensResult) bool {
	return len(result.Facts) != 0 && !slices.ContainsFunc(result.Facts, func(fact LensFact) bool { return fact.Pack != result.ResourceID })
}

// addPack stores the observations of the pack before the node announces it, so a
// peer that reads on the announcement finds them. A pack that cannot be prepared
// is not added. A pack has no parent entity.
func (b *OutputBinding) addPack(address, parent string, observations []LensFact) error {
	node, native := b.node.(*eebusfacade.OutputNode)
	if !native || parent != "" {
		return errExistingNode
	}
	pack, err := node.PrepareBatteryPack(address)
	if err != nil {
		return err
	}
	if _, err := battery.Serve(pack, address, "resource.battery_pack", publicationLeafFacts(observations)); err != nil {
		return err
	}
	return node.AddBatteryPack(address, pack)
}

// applyPackObservations serves the measurements of a pack without a battery use
// case. A measurement the pack stops reporting in a complete cut becomes unknown.
func (b *OutputBinding) applyPackObservations(result LensResult) error {
	entity := b.byResource[result.ResourceID]
	update := slices.Clone(result.Facts)
	if !result.RetainParent {
		for _, previous := range entity.batteryFacts {
			if !slices.ContainsFunc(result.Facts, func(fact LensFact) bool { return fact.Element == previous.Element }) {
				update = append(update, LensFact{Element: previous.Element, Pack: previous.Pack})
			}
		}
	}
	entity.batteryFacts = retainScopedFacts(entity.batteryFacts, update)
	facts := publicationLeafFacts(entity.batteryFacts)
	entity.render = func() error {
		loss, err := battery.Serve(b.node, entity.address, "resource.battery_pack", facts)
		b.recordGaps(result.ResourceID, loss)
		return err
	}
	b.byResource[result.ResourceID] = entity
	return entity.render()
}

func (b *OutputBinding) applyGridMonitoring(result LensResult) error {
	entity := b.byResource[result.ResourceID]
	kind := "resource.grid_connection"
	if result.Family == "meter" {
		kind = "resource.meter"
	}
	facts := acMonitoringFacts(result.Facts)
	entity.render = func() error {
		loss, err := grid.Serve(b.node, entity.address, kind, facts)
		b.recordGaps(result.ResourceID, loss)
		return err
	}
	b.byResource[result.ResourceID] = entity
	return entity.render()
}

func (b *OutputBinding) applyVehicle(result LensResult, original *LensResult) error {
	entity := b.byResource[result.ResourceID]
	facts := vehicleLeafFacts(result.Facts)
	targets := vehicleTargets{Owner: result.ResourceID, Settings: map[string]vehicleSetting{}}
	var connector string
	if feed := b.vehicleFeed(); feed != nil && original != nil {
		typed, phases, scope, partial, settingFor := feed(original)
		connector, targets.Phases, targets.Partial = scope, phases, partial
		if settingFor != nil {
			for _, resource := range phases {
				bindVehicleSetting(targets.Settings, settingFor, resource)
			}
			bindVehicleSetting(targets.Settings, settingFor, result.ResourceID)
		}
		facts = append(facts, typed...)
	}
	sameConnector := connector == entity.vehicleConnector
	if targets.Partial && sameConnector {
		targets.Phases = maps.Clone(targets.Phases)
		if targets.Phases == nil {
			targets.Phases = map[string]string{}
		}
		for phase, id := range entity.vehiclePhases {
			if _, current := targets.Phases[phase]; !current {
				targets.Phases[phase] = id
			}
		}
	}
	facts = retainVehicleFacts(entity.vehicleFacts, facts, targets.Partial, sameConnector)
	facts = holdVehicleSlots(facts, targets.Phases)
	resource := result.ResourceID
	missing := slices.Clone(result.MissingElements)
	if err := b.serveVehicle(resource, facts, targets, missing); err != nil {
		return err
	}
	for id, setting := range targets.Settings {
		setting.Write = nil
		targets.Settings[id] = setting
	}
	entity.vehicleFacts, entity.vehiclePhases, entity.vehicleConnector = facts, targets.Phases, connector
	entity.render = func() error {
		return b.serveVehicle(resource, facts, targets, missing)
	}
	b.byResource[resource] = entity
	return nil
}

func (b *OutputBinding) serveVehicle(resource string, facts []vehicleLeafFact, targets vehicleTargets, missing []string) error {
	entity := b.byResource[resource]
	if publisher := b.retainedSession().diagnosis; publisher != nil {
		targets.Observe = func(observation outputpeer.Observation) {
			publisher.Observe(semreg.ResourceID(resource), observation)
		}
		targets.PeerCurrent = func(role string, connection any, route string, fields ...string) bool {
			return publisher.Current(semreg.ResourceID(resource), role, connection, route, fields...)
		}
	}
	if runtime, ok := b.runtime.(*runtimeImplementation); ok {
		for _, peer := range runtime.config.OutputVehiclePeers {
			if string(peer.Vehicle) == resource {
				targets.Peers = append(targets.Peers, vehiclePeerSelector{Role: peer.Role, RemoteSKI: peer.RemoteSKI, RemoteEntity: peer.RemoteEntity})
			}
		}
	}
	loss, err := ev.Serve(b.node, entity.address, b.byResource[entity.parent].address, facts, targets)
	loss = append(loss, missing...)
	slices.Sort(loss)
	b.recordGaps(resource, slices.Compact(loss))
	if err != nil {
		return errExistingNode
	}
	return nil
}

func bindVehicleSetting(settings map[string]vehicleSetting, feed outputSettingFeed, resource string) {
	if _, capture, write := feed(resource); capture.Snapshot.AssetID != "" {
		settings[resource] = vehicleSetting{capture, write}
	}
}

func retainVehicleFacts(previous, update []vehicleLeafFact, partial, sameConnector bool) []vehicleLeafFact {
	type scope struct {
		element, phase, resource, native string
		held                             bool
	}
	key := func(fact vehicleLeafFact) scope {
		if fact.Assertion == vehicleSlotHeld {
			return scope{element: fact.Element, phase: fact.Phase, held: true}
		}
		if fact.Key == nil {
			return scope{element: fact.Element, phase: fact.Phase, resource: fact.PhaseResource}
		}
		wire, _ := json.Marshal(fact.Key)
		return scope{native: string(wire)}
	}
	replaced := make(map[scope]struct{}, len(update))
	for _, fact := range update {
		replaced[key(fact)] = struct{}{}
	}
	for _, fact := range previous {
		if !partial && (fact.Key != nil || fact.PhaseResource != "") {
			continue
		}
		if _, present := replaced[key(fact)]; present {
			continue
		}
		if !sameConnector && fact.Assertion != vehicleSlotHeld && (fact.PhaseResource != "" || strings.HasPrefix(fact.Element, "evse.ac.") ||
			strings.HasPrefix(fact.Element, "evse.session.") || fact.Element == "evse.energy.session") {
			if fact.PhaseResource != "" {
				continue
			}
			fact.Value, fact.Assertion = semreg.Value{}, ""
		}
		update = append(update, fact)
	}
	return update
}

const vehicleSlotHeld semreg.AssertionKind = "held"

func holdVehicleSlots(facts []vehicleLeafFact, phases map[string]string) []vehicleLeafFact {
	type scope struct{ element, phase string }
	published := map[scope][]vehicleLeafFact{}
	for _, fact := range facts {
		if fact.Assertion == vehicleSlotHeld || fact.PhaseResource == "" && fact.Key != nil ||
			fact.PhaseResource != "" && phases[fact.Phase] != fact.PhaseResource {
			continue
		}
		id := scope{fact.Element, fact.Phase}
		published[id] = append(published[id], fact)
	}
	for id, values := range published {
		fact := values[0]
		if len(values) != 1 || fact.Value.Quantity == nil ||
			fact.Assertion != semreg.AssertionObserved && fact.Assertion != semreg.AssertionInferred {
			continue
		}
		held := vehicleLeafFact{Element: id.element, Phase: id.phase, Value: fact.Value, Assertion: vehicleSlotHeld}
		index := slices.IndexFunc(facts, func(prior vehicleLeafFact) bool {
			return prior.Assertion == vehicleSlotHeld && prior.Element == id.element && prior.Phase == id.phase
		})
		if index < 0 {
			facts = append(facts, held)
		} else {
			facts[index] = held
		}
	}
	return facts
}

type outputSessionFeed = struct {
	SettingFor outputSettingFeed
	VehicleFor vehicleFeed
}

type vehicleFeed = func(*LensResult) ([]vehicleLeafFact, map[string]string, string, bool, outputSettingFeed)

func (b *OutputBinding) vehicleFeed() vehicleFeed {
	switch feed := b.retainedSession().operations.(type) {
	case interface {
		VehicleFor(*LensResult) ([]vehicleLeafFact, map[string]string, string, bool, outputSettingFeed)
	}:
		return feed.VehicleFor
	case outputSessionFeed:
		return feed.VehicleFor
	default:
		return nil
	}
}

type vehicleSetting = struct {
	Capture operations.Capture
	Write   settingWrite
}

type vehiclePeerSelector = struct {
	Role         string
	RemoteSKI    string
	RemoteEntity []uint
}

type vehicleTargets = struct {
	Owner       string
	Phases      map[string]string
	Settings    map[string]vehicleSetting
	Partial     bool
	Peers       []vehiclePeerSelector
	Observe     func(outputpeer.Observation)
	PeerCurrent func(string, any, string, ...string) bool
}

type vehicleLeafFact = struct {
	Element       string
	Phase         string
	Value         semreg.Value
	Assertion     semreg.AssertionKind
	Key           *semreg.FactKey
	PhaseResource string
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

func vehicleLeafFacts(input []LensFact) []vehicleLeafFact {
	facts := make([]vehicleLeafFact, 0, len(input))
	for _, fact := range input {
		facts = append(facts, vehicleLeafFact{
			Element: fact.Element, Phase: fact.Phase, Value: lensFactValue(fact),
			Assertion: semreg.AssertionKind(fact.Quality.Assertion),
		})
	}
	return facts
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

type acMonitoringFact = struct {
	Element     string
	Phase       string
	Value       semreg.Value
	Assertion   semreg.AssertionKind
	PassiveSign bool
}

func acMonitoringFacts(input []LensFact) []acMonitoringFact {
	facts := make([]acMonitoringFact, 0, len(input))
	for _, fact := range input {
		facts = append(facts, acMonitoringFact{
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
		if fact.Value.Symbols != nil && len(fact.Value.Symbols) == 0 {
			value.Symbols = []semreg.Symbol{}
		}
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

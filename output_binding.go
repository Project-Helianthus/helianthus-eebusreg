package eebusruntime

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/outputpeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	cemAddress                = "cem"
	addressFileName           = "entity-addresses"
	useCaseConsumption        = "Limitation of Power Consumption"
	featureMeasurement        = "measurement"
	featureDiagnosis          = "device diagnosis"
	featureElectrical         = "electrical connection"
	featureLoad               = "load control"
	operationProductionLimit  = "pv.operation.set_active_power_limit"
	operationAllocatedCurrent = "evse.operation.set_allocated_current"
	operationActivePower      = "active power"
)

var (
	errAddressStore             = errors.New("entity address store is unavailable")
	errStoredAddressReplacement = errors.New("stored address replacement is rejected")
	errMergedResources          = errors.New("merged resources")
	errExistingNode             = errors.New("existing node is unavailable")
)

// outputBindingGate serialises every binding read and write, so a host may
// apply lens results and read entities from different goroutines.
var outputBindingGate sync.Mutex

// shipNode is the node of one runtime service.
type shipNode interface {
	AdvertisementCount() int
	ServiceCount() int
	DeviceType() string
	EntityTypes() []string
	AddEntity(kind, address, parent string) error
	ServerFeatures(address string) []string
	AddServerFeature(address, name string) error
	AddServerFeatures(address string, names []string) (string, error)
}

// outputEntityRemover removes one entity from the node, with the features and
// use-case support that entity carried.
type outputEntityRemover interface {
	RemoveEntity(address string) error
}

// outputNodeSource is a runtime in this package that owns one output node.
type outputNodeSource interface {
	outputNode() (*eebusfacade.OutputNode, error)
}

// outputNodeCarrier is a runtime from another package that presents the node it owns.
type outputNodeCarrier interface {
	OutputNode() (*eebusfacade.OutputNode, error)
}

func outputNodeOfRuntime(runtime Runtime) (*eebusfacade.OutputNode, error) {
	var node *eebusfacade.OutputNode
	var err error
	switch source := runtime.(type) {
	case outputNodeSource:
		node, err = source.outputNode()
	case outputNodeCarrier:
		node, err = source.OutputNode()
	}
	if err != nil || node == nil {
		return nil, errExistingNode
	}
	return node, nil
}

// openShipNode attaches to the node of this runtime. It never composes a second service.
var openShipNode = func(runtime Runtime) (shipNode, error) {
	node, err := outputNodeOfRuntime(runtime)
	if err != nil || node == nil {
		return nil, errExistingNode
	}
	return node, nil
}

var syncBindingFile = func(file *os.File) error {
	return file.Sync()
}

var knownUseCases = map[string]struct{}{
	"Monitoring of Inverter": {}, "Monitoring of PV String": {}, "Monitoring of Power Consumption": {},
	"Limitation of Power Production": {}, useCaseConsumption: {}, "EVSE Commissioning and Configuration": {},
}

// OutputBinding maps an admitted lens result onto this node's server features.
// It keeps one advertisement, one service, device type EnergyManagementSystem, and the CEM entity.
type OutputBinding struct {
	directory  string
	addresses  map[string]string
	byResource map[string]boundEntity
	order      []string
	node       shipNode
	gaps       map[string][]string
	runtime    Runtime
	operations interface{}
	fallbacks  []OutputPowerLimitFallback
}

type vehiclePeerObservations interface {
	Observe(semreg.ResourceID, outputpeer.Observation)
	Current(semreg.ResourceID, string, any, string, ...string) bool
}

type boundEntity struct {
	kind             string
	address          string
	parent           string
	withdrawn        bool
	setting          any
	powerLimit       any
	render           func() error
	vehicleFacts     []vehicleLeafFact
	vehiclePhases    map[string]string
	vehicleConnector string
	batteryFacts     []LensFact
	heatingFacts     []LensFact
	dhwOverrun       *dhwOverrunState
	pvStringFacts    []LensFact
	endedFacts       []LensFact
}

// LensResult is an admitted lens result. It carries no SPINE type.
// Facts are the promoted SemReg elements of that resource. MemberSum is the
// same-cut member sum of an EVSE, when the cut asked for one. RetainParent
// applies observations only to an existing entity when its hierarchy is unknown.
// ReadingsOnly marks a result whose Facts end readings of a resource that the
// cut does not give. It says nothing about the operations of the resource.
type LensResult struct {
	Family           string
	ResourceID       string
	ParentResourceID string
	RetainParent     bool
	ReadingsOnly     bool
	LensAdmitted     bool
	RuntimeEnabled   bool
	InputDimension   bool
	ContainsCited    bool
	Basis            string
	Elements         []string
	Operations       []LensOperation
	UseCase          string
	Actor            string
	UseCaseText      string
	DeviceActor      string
	MissingElements  []string
	Overlapping      bool
	Facts            []LensFact
	MemberSum        *LensMemberSum
}

// LensOperation is one operation on a lens result. It carries no SPINE type.
type LensOperation struct {
	Name          string
	Unit          string
	OwnCapability bool
	Converted     bool
}

// LensValue is the typed value of one SemReg element.
type LensValue struct {
	Kind        string
	Coefficient string
	Exponent    int32
	Boolean     bool
	Text        string
	Symbol      string
	Symbols     []string
}

// LensQuality keeps the SemReg quality axes as independent strings.
type LensQuality struct {
	Assertion     string
	Qualification string
	Promotion     string
	Validity      string
	Availability  string
	Freshness     string
}

// LensMemberSum is the same-cut member sum of one EVSE, or the reason it was withheld.
type LensMemberSum struct {
	Withheld         bool
	Coefficient      string
	Exponent         int32
	Unit             string
	Reason           string
	NotIncludedCount int
	NotIncluded      []LensNotIncluded
}

// LensNotIncluded is one asset a cut did not include, with the reason.
type LensNotIncluded struct {
	Asset  string
	Reason string
}

// NewOutputBinding binds output onto this runtime's node and loads addresses stored in directory.
func NewOutputBinding(runtime Runtime, directory string) (*OutputBinding, error) {
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return nil, errAddressStore
	}
	addresses, err := loadAddresses(filepath.Join(directory, addressFileName))
	if err != nil {
		return nil, err
	}
	node, err := openShipNode(runtime)
	if err != nil || node == nil {
		return nil, errExistingNode
	}
	return &OutputBinding{
		directory:  directory,
		addresses:  addresses,
		byResource: map[string]boundEntity{},
		node:       node,
		gaps:       map[string][]string{},
		runtime:    runtime,
	}, nil
}

// liveNodeLocked resolves this runtime's node on every call. A replaced service
// retires its power-limit calls, releases its charger publication cache and
// keeps stored addresses. A failed lookup leaves the held node.
func (b *OutputBinding) liveNodeLocked() shipNode {
	if b == nil {
		return nil
	}
	node, err := openShipNode(b.runtime)
	if err != nil || node == nil {
		return nil
	}
	if node != b.node {
		for _, entity := range b.byResource {
			limit, _ := entity.powerLimit.(*boundPowerLimit)
			limit.retire()
		}
		releaseReplacedChargerNode(b.node)
		b.byResource = map[string]boundEntity{}
		b.order = nil
		b.gaps = map[string][]string{}
		b.node = node
	}
	return node
}

// Apply adds an admitted entity and serves its use cases. A PV String requires
// an Inverter already applied by this binding. A use case that forbids
// EnergyManagementSystem prevents the addition and names the prohibition.
// MonitoringLoss reports features that could not be served.
func (b *OutputBinding) Apply(result LensResult) []string {
	return b.apply(result, heldPowerLimitRelay)
}

// Only zero-budget calls use this relay, so no call reaches its per-owner state.
var heldPowerLimitRelay = operations.NewRelay()

func (b *OutputBinding) apply(result LensResult, relay powerLimitRelay) []string {
	return b.applyResult(result, relay, nil)
}

func (b *OutputBinding) applyResult(result LensResult, relay powerLimitRelay, original *LensResult) []string {
	if b == nil {
		return applyLoss(errExistingNode)
	}
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	node := b.liveNodeLocked()
	if result.RetainParent && result.Family != "inverter" && result.Family != "battery" {
		existing, ok := b.byResource[result.ResourceID]
		if !ok || existing.withdrawn {
			return nil
		}
		if result.Family == "pv string" {
			result.ParentResourceID = existing.parent
			result.ContainsCited = existing.parent != ""
		}
	}
	admitted := b.admitted(result)
	if result.ReadingsOnly && !admitted {
		return announcementLoss(result)
	}
	if native, ok := node.(*eebusfacade.OutputNode); ok && result.ReadingsOnly && result.Family == "inverter" {
		return b.endInverterReadings(native, result)
	}
	delete(b.gaps, result.ResourceID)
	if entity := b.byResource[result.ResourceID]; entity.setting != nil {
		entity.setting = nil
		b.byResource[result.ResourceID] = entity
	}
	if !admitted {
		if native, ok := node.(*eebusfacade.OutputNode); ok && result.Family == "pv string" {
			if err := b.withdrawPVString(native, result.ResourceID); err != nil {
				return applyLoss(err)
			}
		}
		return announcementLoss(result)
	}
	if node == nil {
		return applyLoss(errExistingNode)
	}
	if loss := b.prohibitedDeviceType(result); loss != nil {
		return loss
	}
	if err := b.ensureEntity(result); err != nil {
		return applyLoss(err)
	}
	if feed := b.settingFeed(); feed != nil && !result.Overlapping {
		if _, capture, write := feed(result.ResourceID); write != nil {
			entity := b.byResource[result.ResourceID]
			entity.setting = &outputSetting{Capture: capture, Write: write}
			b.byResource[result.ResourceID] = entity
		}
	}
	_, native := node.(*eebusfacade.OutputNode)
	if err := b.serveEntity(result, relay, original, native); err != nil {
		return applyLoss(err)
	}
	if !result.Overlapping && (result.Family == "ev" || native &&
		(result.Family == "pv string" || result.Family == "battery" || result.Family == "grid" || result.Family == "meter")) {
		return slices.Clone(b.gaps[result.ResourceID])
	}
	if result.Family == "heat pump" || publishesHeatingTemperature(result.Family) {
		return append(announcementLoss(result), b.gaps[result.ResourceID]...)
	}
	return announcementLoss(result)
}

func (b *OutputBinding) serveEntity(result LensResult, relay powerLimitRelay, original *LensResult, native bool) error {
	switch {
	case result.Family == "heat pump":
		return b.serveHeatPump(result.ResourceID, result.Overlapping)
	case publishesHeatingTemperature(result.Family):
		return b.serveHeating(result)
	case result.Overlapping:
		return nil
	case result.Family == "ev":
		return b.applyVehicle(result, original)
	case native && result.Family == "pv string":
		return b.applyPVString(result)
	case native && result.Family == "battery":
		return b.applyBatteryMonitoring(result)
	case native && (result.Family == "grid" || result.Family == "meter"):
		return b.applyGridMonitoring(result)
	case result.Family != "charger" && result.Family != "inverter" && result.Family != "pv string":
		return nil
	}
	result.Elements = slices.Clone(result.Elements)
	result.MissingElements = slices.Clone(result.MissingElements)
	result.Operations = slices.Clone(result.Operations)
	result.Facts = slices.Clone(result.Facts)
	if result.MemberSum != nil {
		sum := *result.MemberSum
		sum.NotIncluded = slices.Clone(sum.NotIncluded)
		result.MemberSum = &sum
	}
	entity := b.byResource[result.ResourceID]
	entity.endedFacts = nil
	entity.render = func() error {
		if result.Family == "charger" {
			served := withExtensionElements(result)
			loss := b.serveChargerOutput(served).Loss
			switch _, gap, routed := b.serveBoundPowerLimit(served, eebusfacade.PowerLimitKindConsumption); {
			case !routed:
				loss = holdChargerConsumption(relay, served, loss)
			case gap != "":
				loss = append(loss, gap)
			}
			b.recordGaps(result.ResourceID, loss)
			return nil
		}
		err := b.applyInverterMonitoring(b.withoutEndedReadings(result), relay)
		feed, managed := b.retainedSession().operations.(interface {
			ServeBatteryControl(any, string, string, string) ([]string, error)
		})
		if err != nil || !managed || result.Family != "inverter" {
			return err
		}
		loss, err := feed.ServeBatteryControl(b.node, entity.address, result.ResourceID, b.byResource[b.byResource[result.ResourceID].parent].kind)
		b.recordGaps(result.ResourceID, append(b.gaps[result.ResourceID], loss...))
		return err
	}
	b.byResource[result.ResourceID] = entity
	return entity.render()
}

// ApplyCut marks overlapping operations across the admitted results and applies
// each result once, in the order given. The legacy family filter is not used.
func (b *OutputBinding) ApplyCut(results []LensResult) [][]string {
	copied := append([]LensResult(nil), results...)
	selectionMarkConflicts(copied)
	losses := make([][]string, len(copied))
	for index := range copied {
		result := copied[index]
		if cutRejectsVehicle(result) {
			if err := b.withdraw(result.ResourceID, "EV"); err != nil {
				losses[index] = applyLoss(err)
				continue
			}
		}
		losses[index] = b.applyResult(result, heldPowerLimitRelay, &results[index])
	}
	b.reconcileOutputSubscriptions()
	return losses
}

// RetainSession keeps the scoped operation port and the detached power-limit
// fallbacks of this instance. A later handler of this binding reads this port.
func (b *OutputBinding) RetainSession(operations interface{}, fallbacks []OutputPowerLimitFallback) {
	if b == nil {
		return
	}
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	retained := b.retainedSession()
	if session, ok := operations.(semdriver.Session); ok {
		operations = session.ScopedOperations()
		retained.diagnosis = nil
		if observing, ok := session.(semdriver.ObservationSession); ok {
			retained.diagnosis = outputpeer.NewPublisher(observing)
		}
	}
	retained.operations = operations
	if retained.limits == nil {
		retained.limits = &keptPowerLimits{}
	}
	b.operations = retained
	b.fallbacks = append([]OutputPowerLimitFallback(nil), fallbacks...)
}

// Withdraw removes the resource's entity from the node. The stored address
// remains, so a later cut adds that same entity again.
func (b *OutputBinding) Withdraw(resourceID string) error {
	return b.withdraw(resourceID, "")
}

func (b *OutputBinding) withdraw(resourceID, kind string) error {
	if b == nil {
		return errExistingNode
	}
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	node := b.liveNodeLocked()
	entity, ok := b.byResource[resourceID]
	if !ok || entity.withdrawn || entity.address == "" || (kind != "" && entity.kind != kind) {
		return nil
	}
	if err := b.removeEntity(node, resourceID); err != nil {
		return err
	}
	entity = b.byResource[resourceID]
	entity.render, entity.setting, entity.powerLimit = nil, nil, nil
	entity.vehicleFacts, entity.vehiclePhases, entity.vehicleConnector = nil, nil, ""
	entity.batteryFacts = nil
	entity.heatingFacts = nil
	entity.dhwOverrun = nil
	entity.pvStringFacts = nil
	entity.endedFacts = nil
	b.byResource[resourceID] = entity
	delete(b.gaps, resourceID)
	return nil
}

func (b *OutputBinding) removeEntity(node shipNode, resource string) error {
	remover, ok := node.(outputEntityRemover)
	if !ok {
		return errExistingNode
	}
	entity := b.byResource[resource]
	limit, _ := entity.powerLimit.(*boundPowerLimit)
	limit.retire()
	if err := remover.RemoveEntity(entity.address); err != nil {
		return err
	}
	entity.withdrawn = true
	b.byResource[resource] = entity
	return nil
}

// EntityPresent reports whether the resource's entity is on the node.
func (b *OutputBinding) EntityPresent(resourceID string) bool {
	return readOutputNode(b, func(shipNode) bool {
		entity := b.byResource[resourceID]
		return !entity.withdrawn && entity.address != ""
	})
}

// RetainedOperations returns the scoped operation port retained for this binding.
func (b *OutputBinding) RetainedOperations() interface{} {
	if b == nil {
		return nil
	}
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	if feed := b.settingFeed(); feed != nil {
		port, _, _ := feed("")
		return port
	}
	return b.retainedSession().operations
}

// PowerLimitFallbacks returns a copy of the power-limit fallbacks retained for this binding.
func (b *OutputBinding) PowerLimitFallbacks() []OutputPowerLimitFallback {
	if b == nil {
		return nil
	}
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	return append([]OutputPowerLimitFallback(nil), b.fallbacks...)
}

func readOutputNode[T any](b *OutputBinding, read func(shipNode) T) (zero T) {
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	node := b.liveNodeLocked()
	if node == nil {
		return zero
	}
	return read(node)
}

// AdvertisementCount is the advertisement count of the existing node.
func (b *OutputBinding) AdvertisementCount() int {
	return readOutputNode(b, shipNode.AdvertisementCount)
}

// ServiceCount is the service count of the existing node.
func (b *OutputBinding) ServiceCount() int {
	return readOutputNode(b, shipNode.ServiceCount)
}

// DeviceType is the device type of the existing node.
func (b *OutputBinding) DeviceType() string {
	return readOutputNode(b, shipNode.DeviceType)
}

// EntityTypes lists the CEM entity and each admitted entity on the existing node.
func (b *OutputBinding) EntityTypes() []string {
	return readOutputNode(b, shipNode.EntityTypes)
}

// EntityAddress returns the address stored for a resource identifier.
func (b *OutputBinding) EntityAddress(resourceID string) string {
	return readOutputNode(b, func(shipNode) string { return b.byResource[resourceID].address })
}

// ParentAddress returns the parent entity address of a resource identifier.
func (b *OutputBinding) ParentAddress(resourceID string) string {
	return readOutputNode(b, func(shipNode) string {
		return b.byResource[b.byResource[resourceID].parent].address
	})
}

// EntityAddresses lists the CEM address and every stored entity address.
func (b *OutputBinding) EntityAddresses() []string {
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	addresses := []string{cemAddress}
	if b.liveNodeLocked() == nil {
		return addresses
	}
	for _, resource := range b.order {
		addresses = append(addresses, b.byResource[resource].address)
	}
	sort.Strings(addresses[1:])
	return addresses
}

// ServerFeatures lists the server features mapped for a resource identifier.
func (b *OutputBinding) ServerFeatures(resourceID string) []string {
	return readOutputNode(b, func(node shipNode) []string {
		if address := b.byResource[resourceID].address; address != "" {
			return node.ServerFeatures(address)
		}
		return nil
	})
}

func (b *OutputBinding) prohibitedDeviceType(result LensResult) []string {
	if b == nil || b.node == nil || result.Actor == "" || result.UseCaseText == "" {
		return nil
	}
	deviceType := b.node.DeviceType()
	if deviceType == "" || !textForbidsDeviceType(result.UseCaseText, result.Actor, deviceType) {
		return nil
	}
	return []string{"device_type_prohibition", deviceType}
}

func textForbidsDeviceType(text, actor, deviceType string) bool {
	for text != "" {
		sentence, rest, _ := strings.Cut(text, ".")
		if sentenceForbidsDeviceType(sentence, actor, deviceType) {
			return true
		}
		text = rest
	}
	return false
}

func sentenceForbidsDeviceType(sentence, actor, deviceType string) bool {
	forbidAt := indexWord(sentence, "forbids")
	actorAt := indexWord(sentence, actor)
	if forbidAt < 0 || actorAt < 0 || actorAt > forbidAt {
		return false
	}
	clause := sentence[forbidAt:]
	if exceptAt := indexWord(clause, "except"); exceptAt >= 0 {
		clause = clause[:exceptAt]
	}
	return indexWord(clause, deviceType) >= 0
}

func indexWord(text, word string) int {
	if word == "" || len(word) > len(text) {
		return -1
	}
	for start := 0; start <= len(text)-len(word); {
		at := strings.Index(text[start:], word)
		if at < 0 {
			return -1
		}
		at += start
		end := at + len(word)
		before := at == 0 || !wordByte(text[at-1])
		after := end == len(text) || !wordByte(text[end])
		if before && after {
			return at
		}
		start = at + 1
	}
	return -1
}

func wordByte(value byte) bool {
	return (value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z')
}

func (b *OutputBinding) ensureEntity(result LensResult) error {
	kind := outputEntityKinds[result.Family]
	existing, exists := b.byResource[result.ResourceID]
	if exists && existing.kind != kind {
		return errMergedResources
	}
	parent := ""
	if cited, ok := b.byResource[result.ParentResourceID]; result.Family != "meter" && ok && !cited.withdrawn {
		parent = result.ParentResourceID
	}
	if exists && !existing.withdrawn {
		if existing.parent == parent || (result.RetainParent && (result.Family != "inverter" || b.byResource[existing.parent].kind == "PVESHybrid")) {
			return nil
		}
		return b.reparentEntity(result.ResourceID, parent)
	}
	address, err := b.allocate(result.ResourceID)
	if err != nil {
		return err
	}
	return b.addEntity(result.ResourceID, boundEntity{kind: kind, address: address, parent: parent})
}

func (b *OutputBinding) addEntity(resource string, entity boundEntity) error {
	parent := b.byResource[entity.parent]
	if parent.withdrawn || b.node.AddEntity(entity.kind, entity.address, parent.address) != nil {
		return errExistingNode
	}
	if _, known := b.byResource[resource]; !known {
		b.order = append(b.order, resource)
	}
	entity.withdrawn = false
	b.byResource[resource] = entity
	return nil
}

// SPINE addresses include the full parent path. Rebuild the subtree in place
// using the stored letters, including entities omitted from a partial cut.
func (b *OutputBinding) reparentEntity(resource, parent string) error {
	branch := []string{resource}
	for index := 0; index < len(branch); index++ {
		for _, id := range b.order {
			entity := b.byResource[id]
			if !entity.withdrawn && entity.parent == branch[index] {
				branch = append(branch, id)
			}
		}
	}
	if slices.Contains(branch, parent) {
		return errExistingNode
	}
	var failure error
	setpoints := map[string]func() error{}
	for index := len(branch) - 1; index >= 0; index-- {
		id := branch[index]
		if restore := b.setpointsForMove(id); restore != nil {
			setpoints[id] = restore
		}
		if failure = b.removeEntity(b.node, id); failure != nil {
			break
		}
	}
	for _, id := range branch {
		entity := b.byResource[id]
		if !entity.withdrawn {
			continue
		}
		if id == resource && failure == nil {
			entity.parent = parent
		}
		if err := b.addEntity(id, entity); err != nil {
			failure = err
			continue
		}
		if entity.render != nil {
			failure = errors.Join(failure, entity.render())
		}
		if restore := setpoints[id]; restore != nil {
			failure = errors.Join(failure, restore())
		}
	}
	return failure
}

func (b *OutputBinding) allocate(resourceID string) (string, error) {
	if address, ok := b.addresses[resourceID]; ok {
		return address, nil
	}
	address := b.freshAddress()
	if err := b.noteAddressLocked(resourceID, address); err != nil {
		return "", err
	}
	return address, nil
}

func (b *OutputBinding) freshAddress() string {
	used := map[string]struct{}{cemAddress: {}}
	for _, address := range b.addresses {
		used[address] = struct{}{}
	}
	ordinal := 0
	for {
		token := letterToken(ordinal)
		if _, taken := used[token]; !taken {
			return token
		}
		ordinal++
	}
}

func letterToken(ordinal int) string {
	value := ordinal
	var token []byte
	for {
		token = append(token, byte('a'+value%26))
		value /= 26
		if value == 0 {
			break
		}
		value--
	}
	for left, right := 0, len(token)-1; left < right; left, right = left+1, right-1 {
		token[left], token[right] = token[right], token[left]
	}
	return string(token)
}

func (b *OutputBinding) noteAddressLocked(resourceID, address string) error {
	if resourceID == "" || !letterAddress(address) {
		return errAddressStore
	}
	if current, ok := b.addresses[resourceID]; ok {
		if current != address {
			return errStoredAddressReplacement
		}
		return nil
	}
	b.addresses[resourceID] = address
	if err := b.persist(); err != nil {
		delete(b.addresses, resourceID)
		return err
	}
	return nil
}

func letterAddress(value string) bool {
	if value == "" || value == cemAddress {
		return false
	}
	for _, r := range value {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func (b *OutputBinding) persist() error {
	directory, err := os.Open(b.directory)
	if err != nil {
		return errAddressStore
	}
	info, err := directory.Stat()
	if err != nil || !info.IsDir() {
		_ = directory.Close()
		return errAddressStore
	}
	payload := renderAddresses(b.addresses)
	path := filepath.Join(b.directory, addressFileName)
	temporary := path + ".new"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		_ = directory.Close()
		return errAddressStore
	}
	_, writeErr := file.Write(payload)
	syncErr := syncBindingFile(file)
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(temporary)
		_ = directory.Close()
		return errAddressStore
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		_ = directory.Close()
		return errAddressStore
	}
	dirSyncErr := directory.Sync()
	dirCloseErr := directory.Close()
	if dirSyncErr != nil || dirCloseErr != nil {
		return errAddressStore
	}
	return nil
}

func renderAddresses(addresses map[string]string) []byte {
	ids := make([]string, 0, len(addresses))
	for id := range addresses {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var builder strings.Builder
	for _, id := range ids {
		builder.WriteString(id)
		builder.WriteByte(' ')
		builder.WriteString(addresses[id])
		builder.WriteByte('\n')
	}
	return []byte(builder.String())
}

func loadAddresses(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, errAddressStore
	}
	addresses := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		resourceID, address, ok := strings.Cut(line, " ")
		if !ok || resourceID == "" || strings.ContainsAny(resourceID, " \t") || !letterAddress(address) {
			return nil, errAddressStore
		}
		if current, exists := addresses[resourceID]; exists && current != address {
			return nil, errStoredAddressReplacement
		}
		addresses[resourceID] = address
	}
	return addresses, nil
}

func (b *OutputBinding) bindFeatures(result LensResult) error {
	if b.node == nil {
		return errExistingNode
	}
	address := b.byResource[result.ResourceID].address
	blocked := map[string]struct{}{}
	for _, name := range result.MissingElements {
		blocked[name] = struct{}{}
	}
	present := map[string]struct{}{}
	for _, name := range b.node.ServerFeatures(address) {
		present[name] = struct{}{}
	}
	for _, element := range result.Elements {
		if _, skip := blocked[element]; skip {
			continue
		}
		for _, feature := range featuresForElement(result.Family, element) {
			present[feature] = struct{}{}
		}
	}
	for _, operation := range result.Operations {
		for _, feature := range featuresForOperation(result.Family, operation) {
			present[feature] = struct{}{}
		}
	}
	names := make([]string, 0, len(present))
	for name := range present {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := b.node.AddServerFeature(address, name); err != nil {
			return errExistingNode
		}
	}
	return nil
}

func featuresForElement(family, element string) []string {
	if family != "inverter" {
		return nil
	}
	switch element {
	case "inverter ac measurement", "energy":
		return []string{featureElectrical, featureMeasurement}
	case "temperature":
		return []string{featureMeasurement}
	case "operating state":
		return []string{featureDiagnosis}
	default:
		return nil
	}
}

func featuresForOperation(family string, operation LensOperation) []string {
	if !operation.OwnCapability || operation.Converted {
		return nil
	}
	switch family {
	case "inverter":
		if operation.Name == operationProductionLimit && operation.Unit == "W" {
			return []string{featureElectrical, featureLoad}
		}
	case "charger":
		if operation.Name == operationAllocatedCurrent && operation.Unit == "A" {
			return []string{featureElectrical, featureLoad}
		}
	}
	return nil
}

func announcementLoss(result LensResult) []string {
	if result.Overlapping {
		return []string{"conflict"}
	}
	if result.DeviceActor == "EV" {
		return []string{"EV"}
	}
	if len(result.MissingElements) > 0 {
		return append([]string(nil), result.MissingElements...)
	}
	if result.UseCase == useCaseConsumption && result.Family != "charger" && !consumptionApplied(result) {
		return []string{"consumption_limit_not_applied"}
	}
	if result.UseCase != "" {
		if _, known := knownUseCases[result.UseCase]; !known {
			return []string{"not_announced"}
		}
	}
	return nil
}

// consumptionApplied reports an applied active-power limit in watts.
// An admitted charger current operation is not that limit, so a charger
// never fills Energy Guard for Limitation of Power Consumption.
func consumptionApplied(result LensResult) bool {
	if result.Family == "charger" {
		return false
	}
	for _, operation := range result.Operations {
		if !result.Overlapping && operation.OwnCapability && !operation.Converted && operation.Unit == "W" && operation.Name == operationActivePower {
			return true
		}
	}
	return false
}

func applyLoss(err error) []string {
	switch {
	case errors.Is(err, errMergedResources):
		return []string{"merged_resources"}
	case errors.Is(err, errStoredAddressReplacement):
		return []string{"stored_address_replacement"}
	case errors.Is(err, errExistingNode):
		return []string{"existing_node"}
	default:
		return []string{"address_store"}
	}
}

package eebusfacade

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	ucapi "github.com/Project-Helianthus/helianthus-eebus-go/usecases/api"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cs/lpc"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cs/lpp"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

// PowerLimitKind selects Limitation of Power Consumption or Limitation of Power Production.
type PowerLimitKind string

const (
	// PowerLimitKindConsumption serves the controllable system on an EVSE or a heat pump.
	PowerLimitKindConsumption PowerLimitKind = "consumption"
	// PowerLimitKindProduction serves the controllable system on an inverter.
	PowerLimitKindProduction PowerLimitKind = "production"
)

// PowerLimitSignal is the use-case event delivered to a power-limit handler.
type PowerLimitSignal string

const (
	// PowerLimitSignalLimit is a pending active-power limit write.
	PowerLimitSignalLimit PowerLimitSignal = "limit"
	// PowerLimitSignalFailsafeLimit is a failsafe active-power limit write.
	PowerLimitSignalFailsafeLimit PowerLimitSignal = "failsafe limit"
	// PowerLimitSignalFailsafeDuration is a failsafe duration minimum write.
	PowerLimitSignalFailsafeDuration PowerLimitSignal = "failsafe duration"
	// PowerLimitSignalHeartbeat is a heartbeat notification.
	PowerLimitSignalHeartbeat PowerLimitSignal = "heartbeat"
)

// PowerLimitEvent is one signal from the controllable-system use case at an entity address.
type PowerLimitEvent struct {
	Address    string
	Kind       PowerLimitKind
	Signal     PowerLimitSignal
	Active     bool
	Watts      float64
	Duration   time.Duration
	Changeable bool
}

// PowerLimitAnswer is the handler decision for a limit write.
// Answered false, or Approve false, denies the write and keeps the stored limit.
type PowerLimitAnswer struct {
	Answered bool
	Approve  bool
}

// PowerLimitHandler receives limit, failsafe and heartbeat signals.
// Only a limit signal uses the answer. The handler does not ask a person.
type PowerLimitHandler interface {
	HandlePowerLimit(PowerLimitEvent) PowerLimitAnswer
}

// powerLimitNodes holds limit services beside the node. The node struct itself
// belongs to the session and does not gain a field for this service.
var powerLimitNodes sync.Map

type powerLimitNodeState struct {
	mu      sync.Mutex
	records map[string]*powerLimitRecord
}

type powerLimitRecord struct {
	address     string
	kind        PowerLimitKind
	entity      spineapi.EntityLocalInterface
	handler     PowerLimitHandler
	consumption *lpc.LPC
	production  *lpp.LPP
	stopped     atomic.Bool
}

// ServePowerLimit serves the controllable system of the selected use case on the
// entity already held at address. A later call for the same entity and kind
// replaces the handler. The use case is withdrawn when that entity is removed.
func (n *OutputNode) ServePowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler) error {
	entity, ok := n.boundPowerLimit(address, kind, handler)
	if !ok {
		return errOutputNode
	}
	state := powerLimitState(n)
	state.mu.Lock()
	current := state.records[address]
	if current != nil && current.entity == entity && current.kind == kind && !current.stopped.Load() {
		current.handler = handler
		state.mu.Unlock()
		if !powerLimitReady(entity, kind) {
			return errOutputNode
		}
		return nil
	}
	if current != nil {
		current.stop()
		delete(state.records, address)
	}
	state.mu.Unlock()
	record, err := n.startPowerLimit(address, entity, kind, handler)
	if err != nil {
		return err
	}
	state.mu.Lock()
	if existing := state.records[address]; existing != nil && existing != record {
		existing.stop()
	}
	if state.records == nil {
		state.records = map[string]*powerLimitRecord{}
	}
	state.records[address] = record
	state.mu.Unlock()
	return nil
}

func (n *OutputNode) boundPowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler) (spineapi.EntityLocalInterface, bool) {
	if n == nil || handler == nil || address == "" {
		return nil, false
	}
	if kind != PowerLimitKindConsumption && kind != PowerLimitKindProduction {
		return nil, false
	}
	n.mu.Lock()
	entity := n.byLetter[address]
	service := n.service
	n.mu.Unlock()
	if service == nil || service.Service == nil || !powerLimitKindMatches(entity, kind) {
		return nil, false
	}
	return entity, true
}

func (n *OutputNode) startPowerLimit(address string, entity spineapi.EntityLocalInterface, kind PowerLimitKind, handler PowerLimitHandler) (*powerLimitRecord, error) {
	record := &powerLimitRecord{address: address, kind: kind, entity: entity, handler: handler}
	callback := func(_ string, _ spineapi.DeviceRemoteInterface, _ spineapi.EntityRemoteInterface, event eebusapi.EventType) {
		n.deliverPowerLimit(record, event)
	}
	n.mu.Lock()
	service := n.service
	n.mu.Unlock()
	if service == nil || service.Service == nil {
		return nil, errOutputNode
	}
	if kind == PowerLimitKindProduction {
		record.production = lpp.NewLPP(entity, callback)
		service.AddUseCase(record.production)
	} else {
		record.consumption = lpc.NewLPC(entity, callback)
		service.AddUseCase(record.consumption)
	}
	n.mu.Lock()
	n.ensureHeartbeatLocked(address)
	n.mu.Unlock()
	if !powerLimitReady(entity, kind) {
		record.stop()
		return nil, errOutputNode
	}
	return record, nil
}

func (record *powerLimitRecord) stop() {
	if record == nil || !record.stopped.CompareAndSwap(false, true) {
		return
	}
	if record.consumption != nil {
		record.consumption.Stop()
		record.consumption.RemoveUseCase()
		_ = spine.Events.Unsubscribe(record.consumption)
		_ = spine.Events.Unsubscribe(record.consumption.UseCaseBase)
	}
	if record.production != nil {
		record.production.Stop()
		record.production.RemoveUseCase()
		_ = spine.Events.Unsubscribe(record.production)
		_ = spine.Events.Unsubscribe(record.production.UseCaseBase)
	}
}

func (n *OutputNode) deliverPowerLimit(record *powerLimitRecord, event eebusapi.EventType) {
	if n == nil || record == nil || !n.samePowerLimitEntity(record) {
		n.dropPowerLimit(record)
		return
	}
	state := powerLimitState(n)
	state.mu.Lock()
	handler := record.handler
	state.mu.Unlock()
	if record.stopped.Load() || handler == nil {
		return
	}
	switch event {
	case lpc.WriteApprovalRequired, lpp.WriteApprovalRequired:
		answerPowerLimit(record, handler)
	case lpc.DataUpdateFailsafeConsumptionActivePowerLimit, lpp.DataUpdateFailsafeProductionActivePowerLimit:
		notifyPowerLimit(record, handler, PowerLimitSignalFailsafeLimit)
	case lpc.DataUpdateFailsafeDurationMinimum, lpp.DataUpdateFailsafeDurationMinimum:
		notifyPowerLimit(record, handler, PowerLimitSignalFailsafeDuration)
	case lpc.DataUpdateHeartbeat, lpp.DataUpdateHeartbeat:
		notifyPowerLimit(record, handler, PowerLimitSignalHeartbeat)
	default:
		// A stored-limit update is the write that was already answered, not a second approval.
	}
}

func answerPowerLimit(record *powerLimitRecord, handler PowerLimitHandler) {
	for counter, limit := range record.pending() {
		if record.kind == PowerLimitKindConsumption && limit.IsActive && limit.Value < 0 {
			record.decide(counter, false)
			continue
		}
		answer := handler.HandlePowerLimit(PowerLimitEvent{
			Address:    record.address,
			Kind:       record.kind,
			Signal:     PowerLimitSignalLimit,
			Active:     limit.IsActive,
			Watts:      limit.Value,
			Duration:   limit.Duration,
			Changeable: limit.IsChangeable,
		})
		record.decide(counter, answer.Answered && answer.Approve)
	}
}

func notifyPowerLimit(record *powerLimitRecord, handler PowerLimitHandler, signal PowerLimitSignal) {
	event := PowerLimitEvent{Address: record.address, Kind: record.kind, Signal: signal}
	var err error
	switch signal {
	case PowerLimitSignalFailsafeLimit:
		event.Watts, event.Changeable, err = record.failsafeLimit()
	case PowerLimitSignalFailsafeDuration:
		event.Duration, event.Changeable, err = record.failsafeDuration()
	}
	if err != nil {
		return
	}
	handler.HandlePowerLimit(event)
}

func (record *powerLimitRecord) pending() map[spinemodel.MsgCounterType]ucapi.LoadLimit {
	if record.consumption != nil {
		return record.consumption.PendingConsumptionLimits()
	}
	if record.production != nil {
		return record.production.PendingProductionLimits()
	}
	return nil
}

func (record *powerLimitRecord) decide(counter spinemodel.MsgCounterType, approve bool) {
	if record.consumption != nil {
		record.consumption.ApproveOrDenyConsumptionLimit(counter, approve, "")
	}
	if record.production != nil {
		record.production.ApproveOrDenyProductionLimit(counter, approve, "")
	}
}

func (record *powerLimitRecord) failsafeLimit() (float64, bool, error) {
	if record.consumption != nil {
		return record.consumption.FailsafeConsumptionActivePowerLimit()
	}
	if record.production != nil {
		return record.production.FailsafeProductionActivePowerLimit()
	}
	return 0, false, errOutputNode
}

func (record *powerLimitRecord) failsafeDuration() (time.Duration, bool, error) {
	if record.consumption != nil {
		return record.consumption.FailsafeDurationMinimum()
	}
	if record.production != nil {
		return record.production.FailsafeDurationMinimum()
	}
	return 0, false, errOutputNode
}

func powerLimitKindMatches(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	if entity == nil {
		return false
	}
	switch kind {
	case PowerLimitKindConsumption:
		return entity.EntityType() == spinemodel.EntityTypeTypeEVSE ||
			entity.EntityType() == spinemodel.EntityTypeTypeHeatPumpAppliance
	case PowerLimitKindProduction:
		return entity.EntityType() == spinemodel.EntityTypeTypeInverter
	default:
		return false
	}
}

func powerLimitReady(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	return powerLimitAnnounced(entity, kind) &&
		powerLimitHeartbeat(entity) &&
		powerLimitKey(entity, powerLimitFailsafeName(kind)) &&
		powerLimitKey(entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum) &&
		powerLimitDescribed(entity, kind) &&
		powerLimitConstraint(entity, kind)
}

func powerLimitAnnounced(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	device := entity.Device()
	if device == nil || device.NodeManagement() == nil || entity.Address() == nil {
		return false
	}
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.NodeManagementUseCaseDataType](
		device.NodeManagement(), spinemodel.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		return false
	}
	name := powerLimitUseCaseName(kind)
	for _, info := range data.UseCaseInformation {
		if info.Actor == nil || *info.Actor != spinemodel.UseCaseActorTypeControllableSystem || info.Address == nil {
			continue
		}
		if !slices.Equal(info.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range info.UseCaseSupport {
			if support.UseCaseName == nil || *support.UseCaseName != name {
				continue
			}
			return powerLimitSupportReady(support)
		}
	}
	return false
}

func powerLimitSupportReady(support spinemodel.UseCaseSupportType) bool {
	version := spinemodel.SpecificationVersionType("1.0.0")
	if support.UseCaseVersion == nil || *support.UseCaseVersion != version {
		return false
	}
	if support.UseCaseDocumentSubRevision == nil || *support.UseCaseDocumentSubRevision != spinemodel.UseCaseDocumentSubRevisionRelease {
		return false
	}
	if support.UseCaseAvailable == nil || !*support.UseCaseAvailable {
		return false
	}
	return powerLimitScenarios(support.ScenarioSupport)
}

func powerLimitScenarios(have []spinemodel.UseCaseScenarioSupportType) bool {
	for _, want := range []spinemodel.UseCaseScenarioSupportType{1, 2, 3, 4} {
		found := false
		for _, scenario := range have {
			if scenario == want {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func powerLimitHeartbeat(entity spineapi.EntityLocalInterface) bool {
	feature := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	if feature == nil || feature.Operations() == nil {
		return false
	}
	if _, ok := feature.Operations()[spinemodel.FunctionTypeDeviceDiagnosisHeartbeatData]; !ok {
		return false
	}
	manager := entity.HeartbeatManager()
	return manager != nil && manager.IsHeartbeatRunning()
}

func powerLimitKey(entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) bool {
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		return false
	}
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name),
	})
	return err == nil && len(descriptions) == 1
}

func powerLimitDescribed(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	load, err := server.NewLoadControl(entity)
	if err != nil {
		return false
	}
	descriptions, err := load.GetLimitDescriptionsForFilter(powerLimitDescriptionFilter(kind))
	return err == nil && len(descriptions) == 1 && descriptions[0].LimitId != nil
}

func powerLimitConstraint(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	connection, err := server.NewElectricalConnection(entity)
	if err != nil {
		return false
	}
	found, err := connection.GetCharacteristicsForFilter(spinemodel.ElectricalConnectionCharacteristicDataType{
		CharacteristicType: spineutil.Ptr(powerLimitCharacteristic(kind)),
	})
	return err == nil && len(found) > 0
}

func powerLimitDescriptionFilter(kind PowerLimitKind) spinemodel.LoadControlLimitDescriptionDataType {
	direction := spinemodel.EnergyDirectionTypeConsume
	if kind == PowerLimitKindProduction {
		direction = spinemodel.EnergyDirectionTypeProduce
	}
	return spinemodel.LoadControlLimitDescriptionDataType{
		LimitType:      spineutil.Ptr(spinemodel.LoadControlLimitTypeTypeSignDependentAbsValueLimit),
		LimitCategory:  spineutil.Ptr(spinemodel.LoadControlCategoryTypeObligation),
		LimitDirection: spineutil.Ptr(direction),
		ScopeType:      spineutil.Ptr(spinemodel.ScopeTypeTypeActivePowerLimit),
	}
}

func powerLimitUseCaseName(kind PowerLimitKind) spinemodel.UseCaseNameType {
	if kind == PowerLimitKindProduction {
		return spinemodel.UseCaseNameTypeLimitationOfPowerProduction
	}
	return spinemodel.UseCaseNameTypeLimitationOfPowerConsumption
}

func powerLimitFailsafeName(kind PowerLimitKind) spinemodel.DeviceConfigurationKeyNameType {
	if kind == PowerLimitKindProduction {
		return spinemodel.DeviceConfigurationKeyNameTypeFailsafeProductionActivePowerLimit
	}
	return spinemodel.DeviceConfigurationKeyNameTypeFailsafeConsumptionActivePowerLimit
}

func powerLimitCharacteristic(kind PowerLimitKind) spinemodel.ElectricalConnectionCharacteristicTypeType {
	if kind == PowerLimitKindProduction {
		return spinemodel.ElectricalConnectionCharacteristicTypeTypeContractualProductionNominalMax
	}
	return spinemodel.ElectricalConnectionCharacteristicTypeTypeContractualConsumptionNominalMax
}

func (n *OutputNode) samePowerLimitEntity(record *powerLimitRecord) bool {
	if n == nil || record == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.byLetter[record.address] == record.entity
}

func (n *OutputNode) dropPowerLimit(record *powerLimitRecord) {
	if n == nil || record == nil {
		return
	}
	state := powerLimitState(n)
	state.mu.Lock()
	defer state.mu.Unlock()
	record.stop()
	if state.records[record.address] == record {
		delete(state.records, record.address)
	}
}

func powerLimitState(n *OutputNode) *powerLimitNodeState {
	value, _ := powerLimitNodes.LoadOrStore(n, &powerLimitNodeState{})
	return value.(*powerLimitNodeState)
}

func releasePowerLimits(n *OutputNode) {
	if n == nil {
		return
	}
	value, ok := powerLimitNodes.Load(n)
	if !ok {
		return
	}
	state := value.(*powerLimitNodeState)
	state.mu.Lock()
	records := state.records
	state.records = nil
	state.mu.Unlock()
	for _, record := range records {
		record.stop()
	}
	powerLimitNodes.Delete(n)
}

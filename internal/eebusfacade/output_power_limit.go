package eebusfacade

import (
	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cs/lpc"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cs/lpp"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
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
	// PowerLimitSignalFailsafePair carries both failsafe values from one write.
	PowerLimitSignalFailsafePair PowerLimitSignal = "failsafe pair"
	// PowerLimitSignalHeartbeat is a heartbeat notification.
	PowerLimitSignalHeartbeat PowerLimitSignal = "heartbeat"
)

// PowerLimitEvent is one signal from the controllable-system use case at an entity address.
type PowerLimitEvent struct {
	Address               string
	Kind                  PowerLimitKind
	Signal                PowerLimitSignal
	Active                bool
	Watts                 float64
	Duration              time.Duration
	Changeable            bool
	ActivePresent         bool
	WattValue             *spinemodel.ScaledNumberType
	WrittenPeriod         *spinemodel.TimePeriodType
	WriteApprovalDeadline time.Time
}

// PowerLimitAnswer is the handler decision for a pending write.
type PowerLimitAnswer struct {
	Answered bool
	Approve  bool
}

// PowerLimitHandler receives limit, failsafe and heartbeat signals.
type PowerLimitHandler func(PowerLimitEvent) PowerLimitAnswer

var powerLimitNodes sync.Map
var powerLimitStartGate func()
var powerLimitWaitGate func()
var powerLimitPublishGate func()
var powerLimitNotifyGate func()
var powerLimitRegisterMu sync.Mutex

type powerLimitNodeState struct {
	mu      sync.Mutex
	wake    *sync.Cond
	records map[string]*powerLimitRecord
	busy    map[string]bool
}

func newPowerLimitNodeState() *powerLimitNodeState {
	state := &powerLimitNodeState{records: map[string]*powerLimitRecord{}, busy: map[string]bool{}}
	state.wake = sync.NewCond(&state.mu)
	return state
}

type powerLimitNote struct {
	signal     PowerLimitSignal
	watts      float64
	duration   time.Duration
	changeable bool
}
type powerLimitValue struct {
	active   bool
	watts    float64
	duration time.Duration
}
type powerLimitRecord struct {
	address            string
	kind               PowerLimitKind
	node               *OutputNode
	entity             spineapi.EntityLocalInterface
	handler            PowerLimitHandler
	consumption        *lpc.LPC
	production         *lpp.LPP
	stopped            atomic.Bool
	mu                 sync.Mutex
	writeMu            sync.Mutex
	failsafeMu         sync.Mutex
	notesMu            sync.Mutex
	notes              []powerLimitNote
	configurationNoted atomic.Bool
	configured         atomic.Bool
}

// ServePowerLimit serves the selected controllable-system use case on the addressed entity.
func (n *OutputNode) ServePowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler) error {
	return n.servePowerLimit(address, kind, handler, nil)
}

// PowerLimitConfiguration holds the initial failsafe power in watts and the
// minimum failsafe duration, which must be between two and twenty-four hours.
type PowerLimitConfiguration struct {
	Watts    float64
	Duration time.Duration
}

// ServeConfiguredPowerLimit serves a power limit and installs the supplied
// configuration when the service first becomes configured. Rebinding a
// configured service replaces its handler and preserves the current settings.
func (n *OutputNode) ServeConfiguredPowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler, config PowerLimitConfiguration) error {
	return n.servePowerLimit(address, kind, handler, &config)
}

func (n *OutputNode) servePowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler, config *PowerLimitConfiguration) error {
	entity, ok := n.boundPowerLimit(address, kind, handler)
	if !ok {
		return errOutputNode
	}
	state := powerLimitState(n)
	state.mu.Lock()
	for state.busy[address] {
		if powerLimitWaitGate != nil {
			powerLimitWaitGate()
		}
		state.wake.Wait()
	}
	if state.records == nil {
		state.mu.Unlock()
		return errOutputNode
	}
	current := state.records[address]
	if current != nil && current.entity == entity && current.kind == kind && !current.stopped.Load() {
		n.mu.Lock()
		ready := current.boundLocked() && powerLimitReady(entity, kind)
		if ready && config != nil && !current.configured.Load() {
			ready = current.applyFailsafe(*config) == nil
			current.configured.Store(ready)
		}
		if ready {
			current.mu.Lock()
			current.handler = handler
			current.mu.Unlock()
		}
		n.mu.Unlock()
		state.mu.Unlock()
		if !ready {
			return errOutputNode
		}
		return nil
	}
	state.busy[address] = true
	if current != nil {
		current.stop()
		delete(state.records, address)
	}
	state.mu.Unlock()

	record, err := n.startPowerLimit(address, entity, kind, handler, config)
	if err == nil && powerLimitPublishGate != nil {
		powerLimitPublishGate()
	}
	state.mu.Lock()
	n.mu.Lock()
	publish := err == nil && state.records != nil && record.boundLocked()
	if publish {
		state.records[address] = record
	}
	n.mu.Unlock()
	if err == nil && !publish {
		record.stop()
		err = errOutputNode
	}
	delete(state.busy, address)
	state.wake.Broadcast()
	state.mu.Unlock()
	return err
}
func (n *OutputNode) boundPowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler) (spineapi.EntityLocalInterface, bool) {
	if n == nil || handler == nil || address == "" || (kind != PowerLimitKindConsumption && kind != PowerLimitKindProduction) {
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
func (n *OutputNode) startPowerLimit(address string, entity spineapi.EntityLocalInterface, kind PowerLimitKind, handler PowerLimitHandler, config *PowerLimitConfiguration) (*powerLimitRecord, error) {
	if powerLimitStartGate != nil {
		powerLimitStartGate()
	}
	powerLimitRegisterMu.Lock()
	defer powerLimitRegisterMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.byLetter[address] != entity || n.service == nil || n.service.Service == nil {
		return nil, errOutputNode
	}
	record := &powerLimitRecord{address: address, kind: kind, node: n, entity: entity, handler: handler}
	watts, nominal := admittedNominalWatts(entity, kind)
	duration, hadDuration := readPowerLimitDuration(entity)
	var useCase eebusapi.UseCaseInterface
	if kind == PowerLimitKindProduction {
		// Install the shared guard before the stack adds writable functions.
		if _, err := n.addServerFeaturesLocked(address, []string{"device configuration"}); err != nil {
			return nil, err
		}
		record.production = lpp.NewLPP(entity, record.onUseCase)
		useCase = record.production
	} else {
		record.consumption = lpc.NewLPC(entity, record.onUseCase)
		useCase = record.consumption
	}
	useCase.AddFeatures()
	err := record.installGuards()
	if err == nil && hadDuration {
		err = restorePowerLimitDuration(entity, duration)
	}
	if err == nil && nominal {
		err = record.applyAdmittedNominal(watts)
	}
	if err == nil && config != nil {
		err = record.applyFailsafe(*config)
		record.configured.Store(err == nil)
	}
	if err != nil {
		record.stopped.Store(true)
		record.stopUseCase()
		return nil, errOutputNode
	}
	useCase.AddUseCase()
	n.ensureHeartbeatLocked(address)
	if !powerLimitReady(entity, kind) || n.noteUseCaseLocked(address, OutputUseCase{
		Actor: spinemodel.UseCaseActorTypeControllableSystem, Name: powerLimitUseCaseName(kind),
		Features: powerLimitServerFeatures(),
	}) != nil {
		record.stopped.Store(true)
		record.stopUseCase()
		n.releasePowerLimitFeaturesLocked(record)
		return nil, errOutputNode
	}
	return record, nil
}
func (record *powerLimitRecord) onUseCase(_ string, _ spineapi.DeviceRemoteInterface, _ spineapi.EntityRemoteInterface, event eebusapi.EventType) {
	if record.node != nil {
		record.node.deliverPowerLimit(record, event)
	}
}
func (record *powerLimitRecord) stop() {
	if record == nil {
		return
	}
	record.node.mu.Lock()
	defer record.node.mu.Unlock()
	if !record.stopped.CompareAndSwap(false, true) {
		return
	}
	record.stopUseCase()
	record.node.releasePowerLimitFeaturesLocked(record)
}
func (record *powerLimitRecord) stopUseCase() {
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
	if n == nil || record == nil || record.stopped.Load() {
		return
	}
	if !n.samePowerLimitEntity(record) {
		n.dropPowerLimit(record)
		return
	}
	record.mu.Lock()
	handler := record.handler
	record.mu.Unlock()
	if record.stopped.Load() || handler == nil {
		return
	}
	switch event {
	case lpc.DataUpdateFailsafeConsumptionActivePowerLimit, lpp.DataUpdateFailsafeProductionActivePowerLimit:
		if !record.configured.Load() {
			notifyPowerLimit(record, handler, PowerLimitSignalFailsafeLimit)
		}
	case lpc.DataUpdateFailsafeDurationMinimum, lpp.DataUpdateFailsafeDurationMinimum:
		if !record.configured.Load() {
			notifyPowerLimit(record, handler, PowerLimitSignalFailsafeDuration)
		}
	case lpc.DataUpdateHeartbeat, lpp.DataUpdateHeartbeat:
		notifyPowerLimit(record, handler, PowerLimitSignalHeartbeat)
	default:
	}
}
func (record *powerLimitRecord) installGuards() error {
	load := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	configuration := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	if load == nil || configuration == nil {
		return errOutputNode
	}
	if err := setApprovalCallback(load, record.onLimitWrite); err != nil {
		return err
	}
	if record.kind == PowerLimitKindProduction {
		return nil
	}
	return setApprovalCallback(configuration, record.onConfigurationWrite)
}

type batteryConfigurationApprover interface {
	ApproveBatteryConfiguration(*spineapi.Message) (spinemodel.ErrorType, bool)
}

// SPINE runs callbacks concurrently on one message. Install one callback for
// the shared inverter feature and keep it for the feature's lifetime.
func (n *OutputNode) installInverterConfigurationGuard(address string, entity spineapi.EntityLocalInterface, feature spineapi.FeatureLocalInterface) error {
	var writes sync.Mutex
	return feature.AddWriteApprovalCallback(func(msg *spineapi.Message) {
		writes.Lock()
		defer writes.Unlock()
		n.approveInverterConfiguration(address, entity, feature, msg)
	})
}

func (n *OutputNode) approveInverterConfiguration(address string, entity spineapi.EntityLocalInterface, feature spineapi.FeatureLocalInterface, msg *spineapi.Message) {
	const featureType = spinemodel.FeatureTypeTypeDeviceConfiguration
	rejected := spinemodel.ErrorType{ErrorNumber: spinemodel.ErrorNumberTypeCommandRejected}
	n.mu.Lock()
	if n.byLetter[address] != entity || entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer) != feature {
		n.mu.Unlock()
		feature.ApproveOrDenyWrite(msg, rejected)
		return
	}
	if !writeApprovalOpen(entity, featureType, msg) {
		n.mu.Unlock()
		return
	}
	setpoint := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeSetpoint, spinemodel.RoleTypeServer)
	n.mu.Unlock()

	var batteryApproved bool
	if battery, ok := setpoint.(batteryConfigurationApprover); ok {
		if result, handled := battery.ApproveBatteryConfiguration(msg); handled {
			if result.ErrorNumber != spinemodel.ErrorNumberTypeNoError {
				feature.ApproveOrDenyWrite(msg, result)
				return
			}
			batteryApproved = true
		}
	}

	var production *powerLimitRecord
	if value, ok := powerLimitNodes.Load(n); ok {
		state := value.(*powerLimitNodeState)
		state.mu.Lock()
		production = state.records[address]
		state.mu.Unlock()
	}
	if production != nil && production.entity == entity {
		production.failsafeMu.Lock()
		defer production.failsafeMu.Unlock()
		production.writeMu.Lock()
		defer production.writeMu.Unlock()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.byLetter[address] != entity || entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer) != feature ||
		(batteryApproved && entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeSetpoint, spinemodel.RoleTypeServer) != setpoint) {
		feature.ApproveOrDenyWrite(msg, rejected)
		return
	}
	key := outputUseCaseKey{actor: spinemodel.UseCaseActorTypeControllableSystem, name: spinemodel.UseCaseNameTypeLimitationOfPowerProduction}
	if _, active := n.useCases[address][key]; active && production != nil && production.entity == entity {
		if !batteryApproved {
			setpoint = nil
		}
		production.approveConfigurationLocked(msg, setpoint)
		return
	}
	if batteryApproved {
		feature.ApproveOrDenyWrite(msg, spinemodel.ErrorType{ErrorNumber: spinemodel.ErrorNumberTypeNoError})
		return
	}
	feature.ApproveOrDenyWrite(msg, rejected)
}

func setApprovalCallback(feature spineapi.FeatureLocalInterface, callback spineapi.WriteApprovalCallbackFunc) error {
	value := reflect.ValueOf(feature)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return errOutputNode
	}
	element := value.Elem()
	muxField := element.FieldByName("muxResponseCB")
	listField := element.FieldByName("writeApprovalCallbacks")
	if !muxField.IsValid() || !listField.IsValid() {
		return errOutputNode
	}
	mux := (*sync.Mutex)(unsafe.Pointer(muxField.UnsafeAddr()))
	mux.Lock()
	defer mux.Unlock()
	list := reflect.NewAt(listField.Type(), unsafe.Pointer(listField.UnsafeAddr())).Elem()
	list.Set(reflect.ValueOf([]spineapi.WriteApprovalCallbackFunc{callback}))
	return nil
}
func (record *powerLimitRecord) onLimitWrite(msg *spineapi.Message) {
	if record.configured.Load() {
		record.writeMu.Lock()
		defer record.writeMu.Unlock()
	}
	n := record.node
	n.mu.Lock()
	item, valid := record.limitWriteLocked(msg)
	n.mu.Unlock()
	if !valid {
		record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, false)
		return
	}

	writtenPeriod := writtenPowerLimitPeriod(msg, *item.LimitId)
	limit, err := limitFromItem(item, item.TimePeriod == writtenPeriod)
	if limit.active && (err != nil || item.Value == nil || item.Value.Number == nil ||
		(record.kind == PowerLimitKindConsumption && limit.watts < 0)) {
		record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, false)
		return
	}
	record.mu.Lock()
	handler := record.handler
	record.mu.Unlock()
	answer := handler(PowerLimitEvent{
		Address: record.address, Kind: record.kind, Signal: PowerLimitSignalLimit,
		Active: limit.active, Watts: limit.watts, Duration: limit.duration,
		ActivePresent: item.IsLimitActive != nil, WattValue: item.Value,
		WrittenPeriod:         writtenPeriod,
		WriteApprovalDeadline: msg.WriteApprovalDeadline,
	})

	n.mu.Lock()
	defer n.mu.Unlock()
	current, valid := record.limitWriteLocked(msg)
	approve := answer.Answered && answer.Approve && valid && reflect.DeepEqual(item, current)
	record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, approve)
}
func (record *powerLimitRecord) onConfigurationWrite(msg *spineapi.Message) {
	record.failsafeMu.Lock()
	defer record.failsafeMu.Unlock()
	record.writeMu.Lock()
	defer record.writeMu.Unlock()
	record.node.mu.Lock()
	defer record.node.mu.Unlock()
	record.approveConfigurationLocked(msg, nil)
}
func (record *powerLimitRecord) approveConfigurationLocked(msg *spineapi.Message, batterySetpoint spineapi.FeatureLocalInterface) {
	const featureType = spinemodel.FeatureTypeTypeDeviceConfiguration
	batteryApproved := batterySetpoint != nil
	if !writeApprovalOpen(record.entity, featureType, msg) {
		return
	}
	if !record.boundLocked() {
		record.voteFeature(featureType, msg, false)
		return
	}
	parsed, valid := record.configurationNotes(msg)
	if valid && record.kind == PowerLimitKindProduction && !batteryApproved {
		valid = record.productionConfigurationOnly(msg)
	}
	if !valid {
		record.voteFeature(featureType, msg, false)
		return
	}
	if record.configured.Load() {
		feature := record.entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer)
		approved := record.approveConfiguredFailsafeLocked(msg, parsed)
		if !record.boundLocked() || record.entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer) != feature ||
			(batteryApproved && record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeSetpoint, spinemodel.RoleTypeServer) != batterySetpoint) {
			feature.ApproveOrDenyWrite(msg, spinemodel.ErrorType{ErrorNumber: spinemodel.ErrorNumberTypeCommandRejected})
			return
		}
		if !writeApprovalOpen(record.entity, featureType, msg) {
			return
		}
		if approved {
			current, valid := record.configurationNotes(msg)
			approved = valid && slices.Equal(parsed, current) &&
				(len(parsed) == 0 || time.Now().Before(msg.WriteApprovalDeadline)) &&
				(record.kind != PowerLimitKindProduction || batteryApproved || record.productionConfigurationOnly(msg))
		}
		record.voteFeature(featureType, msg, approved)
		return
	}
	prior := record.configurationNoted.Swap(true)
	for _, note := range parsed {
		record.pushNote(note)
	}
	record.voteFeature(featureType, msg, true)
	matched := false
	for _, note := range parsed {
		if noteCommitted(record, note) {
			matched = true
			continue
		}
		record.removeNote(note)
	}
	// The stack can emit a failsafe event for an unrelated battery key.
	// For battery writes, deliver only the failsafe notes recorded here.
	if !matched && !prior && !batteryApproved {
		record.configurationNoted.Store(false)
	}
}

func (record *powerLimitRecord) approveConfiguredFailsafeLocked(msg *spineapi.Message, notes []powerLimitNote) bool {
	if len(notes) == 0 {
		return true
	}
	event := PowerLimitEvent{
		Address: record.address, Kind: record.kind, Signal: notes[0].signal,
		Changeable: true, WriteApprovalDeadline: msg.WriteApprovalDeadline,
	}
	if len(notes) == 2 {
		event.Signal = PowerLimitSignalFailsafePair
	}
	for _, note := range notes {
		event.Changeable = event.Changeable && note.changeable
		if note.signal == PowerLimitSignalFailsafeLimit {
			event.Watts = note.watts
		} else {
			event.Duration = note.duration
		}
	}
	record.mu.Lock()
	handler := record.handler
	record.mu.Unlock()
	if !time.Now().Before(event.WriteApprovalDeadline) {
		return false
	}
	record.node.mu.Unlock()
	defer record.node.mu.Lock()
	answer := handler(event)
	return answer.Answered && answer.Approve
}

// Compare the effective list so partial selectors and complete replacements
// cannot use production approval to change keys owned by another use case.
func (record *powerLimitRecord) productionConfigurationOnly(msg *spineapi.Message) bool {
	feature := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.DeviceConfigurationKeyValueListDataType](feature, spinemodel.FunctionTypeDeviceConfigurationKeyValueListData)
	if err != nil || stored == nil {
		return false
	}
	previous := stored.DeviceConfigurationKeyValueData
	result, ok := powerLimitWriteResult(msg, previous, msg.Cmd.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData)
	if !ok {
		return false
	}
	for _, row := range result {
		if row.KeyId == nil {
			return false
		}
		if _, power := record.signalForKey(*row.KeyId); power {
			continue
		}
		if !slices.ContainsFunc(previous, func(old spinemodel.DeviceConfigurationKeyValueDataType) bool { return reflect.DeepEqual(old, row) }) {
			return false
		}
	}
	return true
}
func noteCommitted(record *powerLimitRecord, note powerLimitNote) bool {
	switch note.signal {
	case PowerLimitSignalFailsafeLimit:
		watts, changeable, err := record.failsafeLimit()
		return err == nil && watts == note.watts && changeable == note.changeable
	case PowerLimitSignalFailsafeDuration:
		duration, changeable, err := record.failsafeDuration()
		return err == nil && duration == note.duration && changeable == note.changeable
	default:
		return false
	}
}
func (record *powerLimitRecord) signalForKey(id spinemodel.DeviceConfigurationKeyIdType) (PowerLimitSignal, bool) {
	if record.keyIs(powerLimitFailsafeName(record.kind), id) {
		return PowerLimitSignalFailsafeLimit, true
	}
	if record.keyIs(spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum, id) {
		return PowerLimitSignalFailsafeDuration, true
	}
	return "", false
}
func (record *powerLimitRecord) keyIs(name spinemodel.DeviceConfigurationKeyNameType, id spinemodel.DeviceConfigurationKeyIdType) bool {
	configuration, err := server.NewDeviceConfiguration(record.entity)
	if err != nil {
		return false
	}
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{KeyName: spineutil.Ptr(name)})
	return err == nil && len(descriptions) == 1 && descriptions[0].KeyId != nil && *descriptions[0].KeyId == id
}
func (record *powerLimitRecord) pushNote(note powerLimitNote) {
	record.notesMu.Lock()
	record.notes = append(record.notes, note)
	record.notesMu.Unlock()
}
func (record *powerLimitRecord) popNote(signal PowerLimitSignal) (powerLimitNote, bool) {
	record.notesMu.Lock()
	defer record.notesMu.Unlock()
	for index, note := range record.notes {
		if note.signal != signal {
			continue
		}
		record.notes = append(record.notes[:index], record.notes[index+1:]...)
		return note, true
	}
	return powerLimitNote{}, false
}
func (record *powerLimitRecord) removeNote(want powerLimitNote) {
	record.notesMu.Lock()
	defer record.notesMu.Unlock()
	for index, note := range record.notes {
		if note != want {
			continue
		}
		record.notes = append(record.notes[:index], record.notes[index+1:]...)
		return
	}
}
func (record *powerLimitRecord) limitID() (spinemodel.LoadControlLimitIdType, bool) {
	load, err := server.NewLoadControl(record.entity)
	if err != nil {
		return 0, false
	}
	descriptions, err := load.GetLimitDescriptionsForFilter(powerLimitDescriptionFilter(record.kind))
	if err != nil || len(descriptions) != 1 || descriptions[0].LimitId == nil {
		return 0, false
	}
	return *descriptions[0].LimitId, true
}
func limitFromItem(item spinemodel.LoadControlLimitDataType, periodWritten bool) (powerLimitValue, error) {
	limit := powerLimitValue{}
	if item.IsLimitActive != nil {
		limit.active = *item.IsLimitActive
	}
	if item.Value != nil {
		limit.watts = item.Value.GetValue()
	}
	if item.TimePeriod != nil {
		if duration, decodedAt, ok := item.TimePeriod.WrittenRelativeEnd(); ok {
			if !periodWritten {
				duration = time.Until(decodedAt.Add(duration))
			}
			limit.duration = duration
			return limit, nil
		}
		duration, err := item.TimePeriod.GetDuration()
		limit.duration = duration
		return limit, err
	}
	return limit, nil
}
func (record *powerLimitRecord) voteFeature(featureType spinemodel.FeatureTypeType, msg *spineapi.Message, approve bool) {
	if record == nil || record.entity == nil || msg == nil || msg.DeviceRemote == nil || msg.RequestHeader == nil || msg.RequestHeader.MsgCounter == nil {
		return
	}
	feature := record.entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer)
	if feature == nil {
		return
	}
	result := spinemodel.ErrorType{ErrorNumber: spinemodel.ErrorNumberTypeNoError}
	if !approve {
		result.ErrorNumber = spinemodel.ErrorNumberTypeCommandRejected
	}
	feature.ApproveOrDenyWrite(msg, result)
}
func (record *powerLimitRecord) applyFailsafe(config PowerLimitConfiguration) error {
	if record.production != nil {
		if err := record.production.SetFailsafeProductionActivePowerLimit(config.Watts, true); err != nil {
			return err
		}
		return record.production.SetFailsafeDurationMinimum(config.Duration, true)
	}
	if err := record.consumption.SetFailsafeConsumptionActivePowerLimit(config.Watts, true); err != nil {
		return err
	}
	return record.consumption.SetFailsafeDurationMinimum(config.Duration, true)
}

// WithdrawPowerLimit removes the selected use case and stops its event handler.
func (n *OutputNode) WithdrawPowerLimit(address string, kind PowerLimitKind) error {
	if value, ok := powerLimitNodes.Load(n); ok {
		state := value.(*powerLimitNodeState)
		state.mu.Lock()
		defer state.mu.Unlock()
		for state.busy[address] {
			state.wake.Wait()
		}
		if record := state.records[address]; record != nil && record.kind == kind {
			record.stop()
			delete(state.records, address)
		}
	}
	return n.WithdrawUseCase(address, spinemodel.UseCaseActorTypeControllableSystem, powerLimitUseCaseName(kind))
}

func (record *powerLimitRecord) applyAdmittedNominal(watts float64) error {
	var err error
	if record.production != nil {
		err = record.production.SetProductionNominalMax(watts)
	} else if record.consumption != nil {
		err = record.consumption.SetConsumptionNominalMax(watts)
	} else {
		err = errOutputNode
	}
	if err != nil {
		return errOutputNode
	}
	return nil
}
func admittedNominalWatts(entity spineapi.EntityLocalInterface, kind PowerLimitKind) (float64, bool) {
	connection, err := server.NewElectricalConnection(entity)
	if err != nil {
		return 0, false
	}
	found, err := connection.GetCharacteristicsForFilter(spinemodel.ElectricalConnectionCharacteristicDataType{})
	if err != nil {
		return 0, false
	}
	sibling := spinemodel.ElectricalConnectionCharacteristicTypeTypePowerConsumptionNominalMax
	if kind == PowerLimitKindProduction {
		sibling = spinemodel.ElectricalConnectionCharacteristicTypeTypePowerProductionNominalMax
	}
	for _, characteristic := range []spinemodel.ElectricalConnectionCharacteristicTypeType{powerLimitCharacteristic(kind), sibling} {
		for _, item := range found {
			if item.CharacteristicType != nil && *item.CharacteristicType == characteristic && item.Value != nil {
				return item.Value.GetValue(), true
			}
		}
	}
	return 0, false
}
func notifyPowerLimit(record *powerLimitRecord, handler PowerLimitHandler, signal PowerLimitSignal) {
	if powerLimitNotifyGate != nil {
		powerLimitNotifyGate()
	}
	event := PowerLimitEvent{Address: record.address, Kind: record.kind, Signal: signal}
	if note, ok := record.popNote(signal); ok {
		event.Watts, event.Duration, event.Changeable = note.watts, note.duration, note.changeable
		handler(event)
		return
	}
	if record.configurationNoted.Load() && (signal == PowerLimitSignalFailsafeLimit || signal == PowerLimitSignalFailsafeDuration) {
		return
	}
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
	handler(event)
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

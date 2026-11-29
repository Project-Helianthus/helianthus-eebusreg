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
type PowerLimitAnswer struct {
	Answered bool
	Approve  bool
}

// PowerLimitHandler receives limit, failsafe and heartbeat signals.
type PowerLimitHandler interface {
	HandlePowerLimit(PowerLimitEvent) PowerLimitAnswer
}

var powerLimitNodes sync.Map
var powerLimitStartGate func()
var powerLimitWaitGate func()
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
type powerLimitSlot struct {
	mu       sync.Mutex
	refs     int
	started  bool
	done     chan struct{}
	approve  bool
	approved powerLimitValue
	seen     bool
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
	commitMu           sync.Mutex
	failsafeMu         sync.Mutex
	notesMu            sync.Mutex
	notes              []powerLimitNote
	decisions          map[*spineapi.Message]*powerLimitSlot
	configurationNoted atomic.Bool
}

// ServePowerLimit serves the controllable system of the selected use case on the
func (n *OutputNode) ServePowerLimit(address string, kind PowerLimitKind, handler PowerLimitHandler) error {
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
	current := state.records[address]
	if current != nil && current.entity == entity && current.kind == kind && !current.stopped.Load() {
		current.mu.Lock()
		current.handler = handler
		current.mu.Unlock()
		state.mu.Unlock()
		if !powerLimitReady(entity, kind) {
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
	record, err := n.startPowerLimit(address, entity, kind, handler)
	state.mu.Lock()
	delete(state.busy, address)
	if err != nil {
		state.wake.Broadcast()
		state.mu.Unlock()
		return err
	}
	if existing := state.records[address]; existing != nil && existing != record {
		existing.stop()
	}
	state.records[address] = record
	state.wake.Broadcast()
	state.mu.Unlock()
	return nil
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
func (n *OutputNode) startPowerLimit(address string, entity spineapi.EntityLocalInterface, kind PowerLimitKind, handler PowerLimitHandler) (*powerLimitRecord, error) {
	if powerLimitStartGate != nil {
		powerLimitStartGate()
	}
	record, err := n.addPowerLimitUseCase(address, entity, kind, handler)
	if err != nil {
		return nil, err
	}
	if err := record.installGuards(); err != nil || record.applyAdmittedNominal() != nil || !powerLimitReady(entity, kind) {
		record.stop()
		return nil, errOutputNode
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
func (n *OutputNode) addPowerLimitUseCase(address string, entity spineapi.EntityLocalInterface, kind PowerLimitKind, handler PowerLimitHandler) (*powerLimitRecord, error) {
	powerLimitRegisterMu.Lock()
	defer powerLimitRegisterMu.Unlock()
	n.mu.Lock()
	current := n.byLetter[address]
	service := n.service
	n.mu.Unlock()
	if current != entity || service == nil || service.Service == nil {
		return nil, errOutputNode
	}
	record := &powerLimitRecord{address: address, kind: kind, node: n, entity: entity, handler: handler}
	if kind == PowerLimitKindProduction {
		record.production = lpp.NewLPP(entity, record.onUseCase)
		service.AddUseCase(record.production)
	} else {
		record.consumption = lpc.NewLPC(entity, record.onUseCase)
		service.AddUseCase(record.consumption)
	}
	return record, nil
}
func (record *powerLimitRecord) onUseCase(_ string, _ spineapi.DeviceRemoteInterface, _ spineapi.EntityRemoteInterface, event eebusapi.EventType) {
	if record.node != nil {
		record.node.deliverPowerLimit(record, event)
	}
}
func (record *powerLimitRecord) stop() {
	if record == nil || !record.stopped.CompareAndSwap(false, true) {
		return
	}
	record.mu.Lock()
	record.decisions = nil
	record.mu.Unlock()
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
	record.mu.Lock()
	handler := record.handler
	record.mu.Unlock()
	if record.stopped.Load() || handler == nil {
		return
	}
	switch event {
	case lpc.WriteApprovalRequired, lpp.WriteApprovalRequired:
		answerPowerLimit(record)
	case lpc.DataUpdateFailsafeConsumptionActivePowerLimit, lpp.DataUpdateFailsafeProductionActivePowerLimit:
		notifyPowerLimit(record, handler, PowerLimitSignalFailsafeLimit)
	case lpc.DataUpdateFailsafeDurationMinimum, lpp.DataUpdateFailsafeDurationMinimum:
		notifyPowerLimit(record, handler, PowerLimitSignalFailsafeDuration)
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
	return configuration.AddWriteApprovalCallback(record.onConfigurationWrite)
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
	n := record.node
	if msg == nil || record.stopped.Load() || n == nil || !n.samePowerLimitEntity(record) {
		record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, false)
		return
	}
	if !record.targetsServedLimit(msg) {
		record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, record.leavesServedRow(msg))
		return
	}
	approve, approved, seen := record.resolution(msg)
	record.commitMu.Lock()
	defer record.commitMu.Unlock()
	if approve && !record.admissible(msg, approved, seen) {
		approve = false
	}
	record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, approve)
}
func (record *powerLimitRecord) leavesServedRow(msg *spineapi.Message) bool {
	list := (*spinemodel.LoadControlLimitListDataType)(nil)
	if msg != nil {
		list = msg.Cmd.LoadControlLimitListData
	}
	if msg == nil || list == nil {
		return true
	}
	if len(list.LoadControlLimitData) == 0 || (msg.FilterPartial == nil && msg.FilterDelete == nil) {
		return false
	}
	id, ok := record.limitID()
	if !ok {
		return false
	}
	if selected, has := selectedLimitID(msg.FilterPartial); msg.FilterPartial != nil && (!has || selected == id) {
		return false
	}
	if selected, has := selectedLimitID(msg.FilterDelete); msg.FilterDelete != nil && (!has || selected == id) {
		return false
	}
	return true
}
func (record *powerLimitRecord) admissible(msg *spineapi.Message, approved powerLimitValue, seen bool) bool {
	if !seen {
		return false
	}
	limit, ok := record.effectiveLimit(msg)
	if !ok || limit != approved {
		return false
	}
	return record.kind != PowerLimitKindConsumption || !limit.active || limit.watts >= 0
}
func (record *powerLimitRecord) onConfigurationWrite(msg *spineapi.Message) {
	record.failsafeMu.Lock()
	defer record.failsafeMu.Unlock()
	if !writeApprovalOpen(record.entity, spinemodel.FeatureTypeTypeDeviceConfiguration, msg) {
		return
	}
	parsed := record.pendingNotes(msg)
	prior := record.configurationNoted.Swap(true)
	for _, note := range parsed {
		record.pushNote(note)
	}
	record.voteFeature(spinemodel.FeatureTypeTypeDeviceConfiguration, msg, true)
	matched := false
	for _, note := range parsed {
		if noteCommitted(record, note) {
			matched = true
			continue
		}
		record.removeNote(note)
	}
	if matched || prior {
		return
	}
	record.configurationNoted.Store(false)
}
func (record *powerLimitRecord) pendingNotes(msg *spineapi.Message) []powerLimitNote {
	if msg == nil || msg.Cmd.DeviceConfigurationKeyValueListData == nil {
		return nil
	}
	var notes []powerLimitNote
	for _, item := range msg.Cmd.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData {
		if item.KeyId == nil || item.Value == nil {
			continue
		}
		signal, ok := record.signalForKey(*item.KeyId)
		if !ok {
			continue
		}
		note := powerLimitNote{signal: signal}
		if item.Value.ScaledNumber != nil {
			note.watts = item.Value.ScaledNumber.GetValue()
		}
		if item.Value.Duration != nil {
			if duration, err := item.Value.Duration.GetTimeDuration(); err == nil {
				note.duration = duration
			}
		}
		if item.IsValueChangeable != nil {
			note.changeable = *item.IsValueChangeable
		}
		notes = append(notes, note)
	}
	return notes
}
func noteCommitted(record *powerLimitRecord, note powerLimitNote) bool {
	switch note.signal {
	case PowerLimitSignalFailsafeLimit:
		watts, _, err := record.failsafeLimit()
		return err == nil && watts == note.watts
	case PowerLimitSignalFailsafeDuration:
		duration, _, err := record.failsafeDuration()
		return err == nil && duration == note.duration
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
func (record *powerLimitRecord) resolution(msg *spineapi.Message) (bool, powerLimitValue, bool) {
	slot := record.slot(msg)
	defer record.releaseSlot(msg)
	slot.mu.Lock()
	if !slot.started {
		slot.started = true
		slot.done = make(chan struct{})
		slot.mu.Unlock()
		approve, approved, seen := record.evaluate(msg)
		slot.mu.Lock()
		slot.approve, slot.approved, slot.seen = approve, approved, seen
		close(slot.done)
		slot.mu.Unlock()
		return approve, approved, seen
	}
	done := slot.done
	slot.mu.Unlock()
	if done != nil {
		<-done
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	return slot.approve, slot.approved, slot.seen
}
func (record *powerLimitRecord) slot(msg *spineapi.Message) *powerLimitSlot {
	record.mu.Lock()
	defer record.mu.Unlock()
	if record.decisions == nil {
		record.decisions = map[*spineapi.Message]*powerLimitSlot{}
	}
	item := record.decisions[msg]
	if item == nil {
		item = &powerLimitSlot{}
		record.decisions[msg] = item
	}
	item.refs++
	return item
}
func (record *powerLimitRecord) releaseSlot(msg *spineapi.Message) {
	record.mu.Lock()
	defer record.mu.Unlock()
	item := record.decisions[msg]
	if item == nil {
		return
	}
	if item.refs > 0 {
		item.refs--
	}
	if item.refs == 0 {
		delete(record.decisions, msg)
	}
}
func (record *powerLimitRecord) evaluate(msg *spineapi.Message) (bool, powerLimitValue, bool) {
	if record.stopped.Load() {
		return false, powerLimitValue{}, false
	}
	limit, ok := record.effectiveLimit(msg)
	if !ok {
		return false, powerLimitValue{}, false
	}
	if record.kind == PowerLimitKindConsumption && limit.active && limit.watts < 0 {
		return false, limit, true
	}
	record.mu.Lock()
	handler := record.handler
	record.mu.Unlock()
	if handler == nil {
		return false, limit, true
	}
	answer := handler.HandlePowerLimit(PowerLimitEvent{
		Address: record.address, Kind: record.kind, Signal: PowerLimitSignalLimit,
		Active: limit.active, Watts: limit.watts, Duration: limit.duration,
	})
	return answer.Answered && answer.Approve, limit, true
}
func (record *powerLimitRecord) effectiveLimit(msg *spineapi.Message) (powerLimitValue, bool) {
	if !record.targetsServedLimit(msg) {
		return powerLimitValue{}, false
	}
	if msg.FilterPartial == nil && msg.FilterDelete == nil {
		item, ok := record.limitItem(msg)
		if !ok {
			return powerLimitValue{}, false
		}
		return limitFromItem(item), true
	}
	merged, ok := record.mergeLimit(msg)
	if !ok {
		return powerLimitValue{}, false
	}
	return limitFromItem(merged), true
}
func (record *powerLimitRecord) targetsServedLimit(msg *spineapi.Message) bool {
	if msg == nil || msg.Cmd.LoadControlLimitListData == nil || len(msg.Cmd.LoadControlLimitListData.LoadControlLimitData) == 0 {
		return false
	}
	identifier, ok := record.limitID()
	if !ok {
		return false
	}
	if id, selected := selectedLimitID(msg.FilterPartial); selected {
		return id == identifier
	}
	if id, selected := selectedLimitID(msg.FilterDelete); selected {
		return id == identifier
	}
	_, found := record.limitItem(msg)
	return found
}
func selectedLimitID(filter *spinemodel.FilterType) (spinemodel.LoadControlLimitIdType, bool) {
	if filter == nil || filter.LoadControlLimitListDataSelectors == nil || filter.LoadControlLimitListDataSelectors.LimitId == nil {
		return 0, false
	}
	return *filter.LoadControlLimitListDataSelectors.LimitId, true
}
func (record *powerLimitRecord) limitItem(msg *spineapi.Message) (spinemodel.LoadControlLimitDataType, bool) {
	if msg == nil || msg.Cmd.LoadControlLimitListData == nil {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	identifier, ok := record.limitID()
	if !ok {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	for _, item := range msg.Cmd.LoadControlLimitListData.LoadControlLimitData {
		if item.LimitId != nil && *item.LimitId == identifier {
			return item, true
		}
	}
	return spinemodel.LoadControlLimitDataType{}, false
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
func (record *powerLimitRecord) mergeLimit(msg *spineapi.Message) (spinemodel.LoadControlLimitDataType, bool) {
	feature := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	if feature == nil || msg == nil || msg.Cmd.LoadControlLimitListData == nil {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.LoadControlLimitListDataType](feature, spinemodel.FunctionTypeLoadControlLimitListData)
	if err != nil || stored == nil {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	items := make([]spinemodel.LoadControlLimitDataType, len(stored.LoadControlLimitData))
	copy(items, stored.LoadControlLimitData)
	updated, success := (&spinemodel.LoadControlLimitListDataType{LoadControlLimitData: items}).UpdateList(true, false, msg.Cmd.LoadControlLimitListData, msg.FilterPartial, msg.FilterDelete)
	if !success {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	merged, ok := updated.([]spinemodel.LoadControlLimitDataType)
	if !ok {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	identifier, ok := record.limitID()
	if !ok {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	for _, item := range merged {
		if item.LimitId != nil && *item.LimitId == identifier {
			return item, true
		}
	}
	return spinemodel.LoadControlLimitDataType{}, false
}
func limitFromItem(item spinemodel.LoadControlLimitDataType) powerLimitValue {
	limit := powerLimitValue{}
	if item.IsLimitActive != nil {
		limit.active = *item.IsLimitActive
	}
	if item.Value != nil {
		limit.watts = item.Value.GetValue()
	}
	if item.TimePeriod != nil {
		if duration, err := item.TimePeriod.GetDuration(); err == nil {
			limit.duration = duration
		}
	}
	return limit
}
func answerPowerLimit(record *powerLimitRecord) {
	if record == nil || record.stopped.Load() {
		return
	}
	pending := record.pendingSnapshot()
	counters := make([]spinemodel.MsgCounterType, 0, len(pending))
	for counter := range pending {
		counters = append(counters, counter)
	}
	slices.Sort(counters)
	for _, counter := range counters {
		msg := pending[counter]
		if msg == nil {
			continue
		}
		approve, _, _ := record.resolution(msg)
		record.decide(counter, approve)
	}
}
func (record *powerLimitRecord) pendingSnapshot() map[spinemodel.MsgCounterType]*spineapi.Message {
	if record.consumption != nil {
		return readPendingMessages(record.consumption)
	}
	if record.production != nil {
		return readPendingMessages(record.production)
	}
	return nil
}
func readPendingMessages(useCase any) map[spinemodel.MsgCounterType]*spineapi.Message {
	value := reflect.ValueOf(useCase)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return nil
	}
	element := value.Elem()
	muxField := element.FieldByName("pendingMux")
	limitsField := element.FieldByName("pendingLimits")
	if !muxField.IsValid() || !limitsField.IsValid() {
		return nil
	}
	mux := (*sync.Mutex)(unsafe.Pointer(muxField.UnsafeAddr()))
	mux.Lock()
	defer mux.Unlock()
	if limitsField.IsNil() {
		return map[spinemodel.MsgCounterType]*spineapi.Message{}
	}
	pending := reflect.NewAt(limitsField.Type(), unsafe.Pointer(limitsField.UnsafeAddr())).Elem()
	copied := make(map[spinemodel.MsgCounterType]*spineapi.Message, pending.Len())
	iterator := pending.MapRange()
	for iterator.Next() {
		message, _ := iterator.Value().Interface().(*spineapi.Message)
		copied[spinemodel.MsgCounterType(iterator.Key().Uint())] = message
	}
	return copied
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
func (record *powerLimitRecord) applyAdmittedNominal() error {
	watts, ok := admittedNominalWatts(record.entity, record.kind)
	if !ok {
		return nil
	}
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
	accepted := map[spinemodel.ElectricalConnectionCharacteristicTypeType]struct{}{powerLimitCharacteristic(kind): {}, sibling: {}}
	for _, item := range found {
		if item.CharacteristicType == nil || item.Value == nil {
			continue
		}
		if _, ok := accepted[*item.CharacteristicType]; ok {
			return item.Value.GetValue(), true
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
		handler.HandlePowerLimit(event)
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
	handler.HandlePowerLimit(event)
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
		return entity.EntityType() == spinemodel.EntityTypeTypeEVSE || entity.EntityType() == spinemodel.EntityTypeTypeHeatPumpAppliance
	case PowerLimitKindProduction:
		return entity.EntityType() == spinemodel.EntityTypeTypeInverter
	default:
		return false
	}
}
func powerLimitReady(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	if !powerLimitAnnounced(entity, kind) || entity.HeartbeatManager() == nil || !entity.HeartbeatManager().IsHeartbeatRunning() {
		return false
	}
	diagnosis := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceDiagnosis, spinemodel.RoleTypeServer)
	if diagnosis == nil || diagnosis.Operations() == nil {
		return false
	}
	if _, ok := diagnosis.Operations()[spinemodel.FunctionTypeDeviceDiagnosisHeartbeatData]; !ok {
		return false
	}
	if !powerLimitKey(entity, powerLimitFailsafeName(kind)) || !powerLimitKey(entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum) {
		return false
	}
	load, err := server.NewLoadControl(entity)
	if err != nil {
		return false
	}
	descriptions, err := load.GetLimitDescriptionsForFilter(powerLimitDescriptionFilter(kind))
	if err != nil || len(descriptions) != 1 || descriptions[0].LimitId == nil {
		return false
	}
	connection, err := server.NewElectricalConnection(entity)
	if err != nil {
		return false
	}
	found, err := connection.GetCharacteristicsForFilter(spinemodel.ElectricalConnectionCharacteristicDataType{CharacteristicType: spineutil.Ptr(powerLimitCharacteristic(kind))})
	return err == nil && len(found) > 0
}
func powerLimitAnnounced(entity spineapi.EntityLocalInterface, kind PowerLimitKind) bool {
	device := entity.Device()
	if device == nil || device.NodeManagement() == nil || entity.Address() == nil {
		return false
	}
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.NodeManagementUseCaseDataType](device.NodeManagement(), spinemodel.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		return false
	}
	name := powerLimitUseCaseName(kind)
	version := spinemodel.SpecificationVersionType("1.0.0")
	for _, info := range data.UseCaseInformation {
		if info.Actor == nil || *info.Actor != spinemodel.UseCaseActorTypeControllableSystem || info.Address == nil || !slices.Equal(info.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range info.UseCaseSupport {
			if support.UseCaseName == nil || *support.UseCaseName != name || support.UseCaseVersion == nil || *support.UseCaseVersion != version {
				continue
			}
			if support.UseCaseDocumentSubRevision == nil || *support.UseCaseDocumentSubRevision != spinemodel.UseCaseDocumentSubRevisionRelease || support.UseCaseAvailable == nil || !*support.UseCaseAvailable || !powerLimitScenarios(support.ScenarioSupport) {
				continue
			}
			return true
		}
	}
	return false
}
func powerLimitScenarios(have []spinemodel.UseCaseScenarioSupportType) bool {
	for _, want := range []spinemodel.UseCaseScenarioSupportType{1, 2, 3, 4} {
		if !slices.Contains(have, want) {
			return false
		}
	}
	return true
}
func powerLimitKey(entity spineapi.EntityLocalInterface, name spinemodel.DeviceConfigurationKeyNameType) bool {
	configuration, err := server.NewDeviceConfiguration(entity)
	if err != nil {
		return false
	}
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{KeyName: spineutil.Ptr(name)})
	return err == nil && len(descriptions) == 1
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
	if value, ok := powerLimitNodes.Load(n); ok {
		return value.(*powerLimitNodeState)
	}
	state := newPowerLimitNodeState()
	actual, loaded := powerLimitNodes.LoadOrStore(n, state)
	if loaded {
		return actual.(*powerLimitNodeState)
	}
	n.watchPowerLimits()
	return state
}
func (n *OutputNode) watchPowerLimits() {
	if n == nil || n.service == nil {
		return
	}
	value := reflect.ValueOf(n.service)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return
	}
	element := value.Elem()
	stopField := element.FieldByName("stop")
	waitField := element.FieldByName("monitorWG")
	if !stopField.IsValid() || !waitField.IsValid() || stopField.Kind() != reflect.Chan || waitField.Kind() != reflect.Struct {
		return
	}
	stop, ok := reflect.NewAt(stopField.Type(), unsafe.Pointer(stopField.UnsafeAddr())).Elem().Interface().(chan struct{})
	if !ok || stop == nil {
		return
	}
	wait := (*sync.WaitGroup)(unsafe.Pointer(waitField.UnsafeAddr()))
	wait.Add(1)
	go n.finishPowerLimits(stop, wait)
}
func (n *OutputNode) finishPowerLimits(stop chan struct{}, wait *sync.WaitGroup) {
	<-stop
	releasePowerLimits(n)
	wait.Done()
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
func writeApprovalOpen(entity spineapi.EntityLocalInterface, featureType spinemodel.FeatureTypeType, msg *spineapi.Message) bool {
	if entity == nil || msg == nil || msg.DeviceRemote == nil || msg.RequestHeader == nil || msg.RequestHeader.MsgCounter == nil {
		return false
	}
	feature := entity.FeatureOfTypeAndRole(featureType, spinemodel.RoleTypeServer)
	value := reflect.ValueOf(feature)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return false
	}
	element := value.Elem()
	muxField := element.FieldByName("muxResponseCB")
	pendingField := element.FieldByName("pendingWriteApprovals")
	if !muxField.IsValid() || !pendingField.IsValid() {
		return false
	}
	mux := (*sync.Mutex)(unsafe.Pointer(muxField.UnsafeAddr()))
	mux.Lock()
	defer mux.Unlock()
	pending := reflect.NewAt(pendingField.Type(), unsafe.Pointer(pendingField.UnsafeAddr())).Elem()
	bySki := pending.MapIndex(reflect.ValueOf(msg.DeviceRemote.Ski()))
	if !bySki.IsValid() {
		return false
	}
	timer := bySki.MapIndex(reflect.ValueOf(*msg.RequestHeader.MsgCounter))
	return timer.IsValid() && !timer.IsNil()
}

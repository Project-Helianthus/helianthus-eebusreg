package eebusfacade

import (
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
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

// powerLimitStartGate, when set, runs inside a new registration before the use
// case is added. A test holds the first call there so the next call has to wait.
var powerLimitStartGate func()

// powerLimitWaitGate, when set, runs while a registration is waiting for the
// address lock. It must not block: the node lock is held.
var powerLimitWaitGate func()

// powerLimitNotifyGate, when set, runs before a failsafe or heartbeat signal
// reads its value. A test holds the first signal so a second write lands first.
var powerLimitNotifyGate func()

// powerLimitRegisterMu serializes registration. The stack appends its use-case
// list and publishes node management by copying that list and writing it back,
// so two registrations otherwise drop one announcement.
var powerLimitRegisterMu sync.Mutex

type powerLimitNodeState struct {
	mu      sync.Mutex
	wake    *sync.Cond
	records map[string]*powerLimitRecord
	busy    map[string]bool
}

func newPowerLimitNodeState() *powerLimitNodeState {
	state := &powerLimitNodeState{
		records: map[string]*powerLimitRecord{},
		busy:    map[string]bool{},
	}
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
	once    sync.Once
	approve bool
}

type powerLimitValue struct {
	active   bool
	watts    float64
	duration time.Duration
}

type powerLimitRecord struct {
	address     string
	kind        PowerLimitKind
	entity      spineapi.EntityLocalInterface
	handler     PowerLimitHandler
	consumption *lpc.LPC
	production  *lpp.LPP
	stopped     atomic.Bool

	mu                 sync.Mutex
	commitMu           sync.Mutex
	failsafeMu         sync.Mutex
	notesMu            sync.Mutex
	notes              []powerLimitNote
	decisions          map[*spineapi.Message]*powerLimitSlot
	configurationNoted atomic.Bool
}

func (record *powerLimitRecord) setHandler(handler PowerLimitHandler) {
	record.mu.Lock()
	record.handler = handler
	record.mu.Unlock()
}

func (record *powerLimitRecord) getHandler() PowerLimitHandler {
	record.mu.Lock()
	defer record.mu.Unlock()
	return record.handler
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
	for state.busy[address] {
		if powerLimitWaitGate != nil {
			powerLimitWaitGate()
		}
		state.wake.Wait()
	}
	current := state.records[address]
	if current != nil && current.entity == entity && current.kind == kind && !current.stopped.Load() {
		current.setHandler(handler)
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
	if powerLimitStartGate != nil {
		powerLimitStartGate()
	}
	record, err := n.addPowerLimitUseCase(address, entity, kind, handler)
	if err != nil {
		return nil, err
	}
	if err := record.installGuards(n); err != nil {
		record.stop()
		return nil, err
	}
	if err := record.applyAdmittedNominal(); err != nil {
		record.stop()
		return nil, err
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
	// Removal wins once it has dropped the captured entity. Adding the use case
	// after that writes the announcement back onto the withdrawn address.
	if current != entity || service == nil || service.Service == nil {
		return nil, errOutputNode
	}
	record := &powerLimitRecord{address: address, kind: kind, entity: entity}
	record.setHandler(handler)
	callback := func(_ string, _ spineapi.DeviceRemoteInterface, _ spineapi.EntityRemoteInterface, event eebusapi.EventType) {
		n.deliverPowerLimit(record, event)
	}
	if kind == PowerLimitKindProduction {
		record.production = lpp.NewLPP(entity, callback)
		service.AddUseCase(record.production)
	} else {
		record.consumption = lpc.NewLPC(entity, callback)
		service.AddUseCase(record.consumption)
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
	handler := record.getHandler()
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
		// A stored-limit update is the write that was already answered, not a second approval.
	}
}

func (record *powerLimitRecord) installGuards(n *OutputNode) error {
	load := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer)
	configuration := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	if load == nil || configuration == nil {
		return errOutputNode
	}
	// The stack callback keys a pending write by message counter and approves a
	// second peer that reuses that counter without asking the handler. One
	// callback decides every limit write, including that second peer.
	if err := setApprovalCallback(load, func(msg *spineapi.Message) {
		record.onLimitWrite(n, msg)
	}); err != nil {
		return err
	}
	if err := configuration.AddWriteApprovalCallback(func(msg *spineapi.Message) {
		record.onConfigurationWrite(msg)
	}); err != nil {
		return err
	}
	return nil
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

func (record *powerLimitRecord) onLimitWrite(n *OutputNode, msg *spineapi.Message) {
	if msg == nil || record.stopped.Load() || n == nil || !n.samePowerLimitEntity(record) {
		record.vote(msg, false)
		return
	}
	if !record.targetsServedLimit(msg) {
		record.vote(msg, true)
		return
	}
	approve := record.resolution(msg)
	// The stack applies each approved patch to the state at commit time.
	// Two partial writes can both look legal against one snapshot, so the
	// commit checks the merged limit again and refuses an active negative value.
	record.commitMu.Lock()
	defer record.commitMu.Unlock()
	if approve && !record.admissible(msg) {
		approve = false
	}
	record.vote(msg, approve)
}

func (record *powerLimitRecord) admissible(msg *spineapi.Message) bool {
	limit, ok := record.effectiveLimit(msg)
	if !ok {
		return false
	}
	return record.kind != PowerLimitKindConsumption || !limit.active || limit.watts >= 0
}

func (record *powerLimitRecord) onConfigurationWrite(msg *spineapi.Message) {
	record.failsafeMu.Lock()
	defer record.failsafeMu.Unlock()
	record.noteConfiguration(msg)
	record.approveConfiguration(msg)
}

func (record *powerLimitRecord) noteConfiguration(msg *spineapi.Message) {
	if msg == nil || msg.Cmd.DeviceConfigurationKeyValueListData == nil {
		return
	}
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
		record.pushNote(note)
		record.configurationNoted.Store(true)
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
	descriptions, err := configuration.GetKeyValueDescriptionsForFilter(spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name),
	})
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

func (record *powerLimitRecord) approveConfiguration(msg *spineapi.Message) {
	record.voteFeature(spinemodel.FeatureTypeTypeDeviceConfiguration, msg, true)
}

func (record *powerLimitRecord) resolution(msg *spineapi.Message) bool {
	slot := record.slot(msg)
	slot.once.Do(func() {
		slot.approve = record.evaluate(msg)
	})
	return slot.approve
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
	return item
}

func (record *powerLimitRecord) evaluate(msg *spineapi.Message) bool {
	if record.stopped.Load() {
		return false
	}
	limit, ok := record.effectiveLimit(msg)
	if !ok {
		return false
	}
	if record.kind == PowerLimitKindConsumption && limit.active && limit.watts < 0 {
		return false
	}
	handler := record.getHandler()
	if handler == nil {
		return false
	}
	answer := handler.HandlePowerLimit(PowerLimitEvent{
		Address:    record.address,
		Kind:       record.kind,
		Signal:     PowerLimitSignalLimit,
		Active:     limit.active,
		Watts:      limit.watts,
		Duration:   limit.duration,
		Changeable: false,
	})
	return answer.Answered && answer.Approve
}

// A partial write leaves omitted fields empty. The stack overlays the present
// fields on the stored limit, so the decision uses that merged limit. A write
// with no filter replaces the stored entry with the fields carried in the write.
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

// A partial write can name the limit in the selector and leave the identifier
// out of the data row. That write still targets the served limit.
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
	stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.LoadControlLimitListDataType](
		feature, spinemodel.FunctionTypeLoadControlLimitListData)
	if err != nil || stored == nil {
		return spinemodel.LoadControlLimitDataType{}, false
	}
	items := make([]spinemodel.LoadControlLimitDataType, len(stored.LoadControlLimitData))
	copy(items, stored.LoadControlLimitData)
	list := &spinemodel.LoadControlLimitListDataType{LoadControlLimitData: items}
	updated, success := list.UpdateList(true, false, msg.Cmd.LoadControlLimitListData, msg.FilterPartial, msg.FilterDelete)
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
		record.decide(counter, record.resolution(msg))
	}
}

// The stack stores one pending write per message counter and exposes that write
// with omitted fields filled in. Approval copies the original messages so two
// peers that reuse a counter still receive separate decisions.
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

func (record *powerLimitRecord) vote(msg *spineapi.Message, approve bool) {
	record.voteFeature(spinemodel.FeatureTypeTypeLoadControl, msg, approve)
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
	accepted := map[spinemodel.ElectricalConnectionCharacteristicTypeType]struct{}{
		powerLimitCharacteristic(kind):        {},
		powerLimitSiblingCharacteristic(kind): {},
	}
	for _, item := range found {
		if item.CharacteristicType == nil || item.Value == nil {
			continue
		}
		if _, ok := accepted[*item.CharacteristicType]; !ok {
			continue
		}
		return item.Value.GetValue(), true
	}
	return 0, false
}

func notifyPowerLimit(record *powerLimitRecord, handler PowerLimitHandler, signal PowerLimitSignal) {
	if powerLimitNotifyGate != nil {
		powerLimitNotifyGate()
	}
	event := PowerLimitEvent{Address: record.address, Kind: record.kind, Signal: signal}
	if note, ok := record.popNote(signal); ok {
		event.Watts = note.watts
		event.Duration = note.duration
		event.Changeable = note.changeable
		handler.HandlePowerLimit(event)
		return
	}
	// The stack reports both failsafe keys when the payload carries a value.
	// Only a key that was in the write is a change.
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

func powerLimitSiblingCharacteristic(kind PowerLimitKind) spinemodel.ElectricalConnectionCharacteristicTypeType {
	if kind == PowerLimitKindProduction {
		return spinemodel.ElectricalConnectionCharacteristicTypeTypePowerProductionNominalMax
	}
	return spinemodel.ElectricalConnectionCharacteristicTypeTypePowerConsumptionNominalMax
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
	return state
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

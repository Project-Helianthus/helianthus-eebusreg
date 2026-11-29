package eebusfacade

import (
	"reflect"
	"slices"
	"sync"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebus-go/features/server"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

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

func powerLimitServerFeatures() []string {
	return []string{"device configuration", "device diagnosis", "electrical connection", "load control"}
}

// notePowerLimitFeatures records the server features this use case needs.
// Withdrawing another use case then keeps a shared diagnosis server and its heartbeat.
func (n *OutputNode) notePowerLimitFeatures(address string, kind PowerLimitKind) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	_ = n.noteUseCaseLocked(address, OutputUseCase{
		Actor:    spinemodel.UseCaseActorTypeControllableSystem,
		Name:     powerLimitUseCaseName(kind),
		Features: powerLimitServerFeatures(),
	})
}

func (n *OutputNode) releasePowerLimitFeatures(address string, kind PowerLimitKind) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.useCases == nil || n.useCases[address] == nil {
		return
	}
	key := outputUseCaseKey{actor: spinemodel.UseCaseActorTypeControllableSystem, name: powerLimitUseCaseName(kind)}
	features := append([]string(nil), n.useCases[address][key]...)
	delete(n.useCases[address], key)
	_ = n.dropFeaturesLocked(address, features, outputUseCaseKey{})
}

// configurationKept reports whether approving msg would keep every stored configuration key.
// A remote write with no partial filter replaces the whole list.
func (record *powerLimitRecord) configurationKept(msg *spineapi.Message) bool {
	if record == nil || msg == nil || msg.Cmd.DeviceConfigurationKeyValueListData == nil {
		return true
	}
	stored, ok := record.storedConfiguration()
	if !ok {
		return false
	}
	result, ok := record.configurationResult(msg, stored)
	if !ok {
		return false
	}
	targeted := targetedConfigurationKeys(msg)
	for _, item := range stored {
		if item.KeyId == nil {
			continue
		}
		found, exists := configurationByID(result, *item.KeyId)
		if !exists {
			return false
		}
		if _, hit := targeted[*item.KeyId]; hit {
			continue
		}
		if !reflect.DeepEqual(item.Value, found.Value) || !reflect.DeepEqual(item.IsValueChangeable, found.IsValueChangeable) {
			return false
		}
	}
	return true
}

func (record *powerLimitRecord) storedConfiguration() ([]spinemodel.DeviceConfigurationKeyValueDataType, bool) {
	if record == nil || record.entity == nil {
		return nil, false
	}
	feature := record.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	if feature == nil {
		return nil, false
	}
	stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.DeviceConfigurationKeyValueListDataType](feature, spinemodel.FunctionTypeDeviceConfigurationKeyValueListData)
	if err != nil || stored == nil {
		return nil, true
	}
	items := make([]spinemodel.DeviceConfigurationKeyValueDataType, len(stored.DeviceConfigurationKeyValueData))
	copy(items, stored.DeviceConfigurationKeyValueData)
	return items, true
}

func (record *powerLimitRecord) configurationResult(msg *spineapi.Message, stored []spinemodel.DeviceConfigurationKeyValueDataType) ([]spinemodel.DeviceConfigurationKeyValueDataType, bool) {
	written := msg.Cmd.DeviceConfigurationKeyValueListData
	if written == nil {
		return nil, false
	}
	if msg.FilterPartial == nil && msg.FilterDelete == nil {
		return written.DeviceConfigurationKeyValueData, true
	}
	if msg.FilterPartial != nil && len(written.DeviceConfigurationKeyValueData) == 0 {
		return nil, false
	}
	items := make([]spinemodel.DeviceConfigurationKeyValueDataType, len(stored))
	copy(items, stored)
	updated, success := (&spinemodel.DeviceConfigurationKeyValueListDataType{DeviceConfigurationKeyValueData: items}).UpdateList(true, true, written, msg.FilterPartial, msg.FilterDelete)
	if !success {
		return nil, false
	}
	merged, ok := updated.([]spinemodel.DeviceConfigurationKeyValueDataType)
	return merged, ok
}

func targetedConfigurationKeys(msg *spineapi.Message) map[spinemodel.DeviceConfigurationKeyIdType]struct{} {
	targets := map[spinemodel.DeviceConfigurationKeyIdType]struct{}{}
	if msg == nil || msg.Cmd.DeviceConfigurationKeyValueListData == nil {
		return targets
	}
	selector, selected := selectedConfigurationKeyID(msg.FilterPartial)
	for _, item := range msg.Cmd.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData {
		if item.KeyId != nil {
			targets[*item.KeyId] = struct{}{}
			continue
		}
		if selected {
			targets[selector] = struct{}{}
		}
	}
	return targets
}

func configurationByID(items []spinemodel.DeviceConfigurationKeyValueDataType, id spinemodel.DeviceConfigurationKeyIdType) (spinemodel.DeviceConfigurationKeyValueDataType, bool) {
	for _, item := range items {
		if item.KeyId != nil && *item.KeyId == id {
			return item, true
		}
	}
	return spinemodel.DeviceConfigurationKeyValueDataType{}, false
}

func selectedConfigurationKeyID(filter *spinemodel.FilterType) (spinemodel.DeviceConfigurationKeyIdType, bool) {
	if filter == nil || filter.DeviceConfigurationKeyValueListDataSelectors == nil || filter.DeviceConfigurationKeyValueListDataSelectors.KeyId == nil {
		return 0, false
	}
	return *filter.DeviceConfigurationKeyValueListDataSelectors.KeyId, true
}

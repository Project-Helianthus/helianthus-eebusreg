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
	return record.boundLocked()
}
func (n *OutputNode) dropPowerLimit(record *powerLimitRecord) {
	if n == nil || record == nil {
		return
	}
	value, ok := powerLimitNodes.Load(n)
	if !ok {
		return
	}
	state := value.(*powerLimitNodeState)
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

func (n *OutputNode) releasePowerLimitFeaturesLocked(record *powerLimitRecord) {
	address := record.address
	if n.byLetter[address] != record.entity || n.useCases[address] == nil {
		return
	}
	key := outputUseCaseKey{actor: spinemodel.UseCaseActorTypeControllableSystem, name: powerLimitUseCaseName(record.kind)}
	features := n.useCases[address][key]
	delete(n.useCases[address], key)
	_ = n.dropFeaturesLocked(address, features, outputUseCaseKey{})
}

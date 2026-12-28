package eebusfacade

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	"github.com/Project-Helianthus/helianthus-eebus-go/features/client"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cem/evcc"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cem/evcem"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cem/evsecc"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cem/evsoc"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cem/vabd"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/cem/vapd"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/ma/mgcp"
	"github.com/Project-Helianthus/helianthus-eebus-go/usecases/ma/mpc"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

// RemoteMonitoringSourceReply and RemoteMonitoringSourceNotify name the message that carried an observation.
const (
	RemoteMonitoringSourceReply  = "reply"
	RemoteMonitoringSourceNotify = "notify"
)

// RemoteMonitoringKindNumber, RemoteMonitoringKindText and RemoteMonitoringKindBoolean name the source type of an observation.
const (
	RemoteMonitoringKindNumber  = "number"
	RemoteMonitoringKindText    = "text"
	RemoteMonitoringKindBoolean = "boolean"
)

var errRemoteMonitoringUnavailable = errors.New("remote monitoring is unavailable")

// RemoteMonitoringBackend serves every known remote with its SHIP state and the monitoring observations of its entities.
type RemoteMonitoringBackend interface {
	RemoteMonitoringGet(context.Context) (RemoteMonitoringSnapshot, error)
}

// RemoteMonitoringSnapshot lists the remotes the runtime knows, sorted by SKI.
type RemoteMonitoringSnapshot struct {
	Remotes []RemoteMonitoringRemote
}

// RemoteMonitoringRemote is one remote with its discovery data, SHIP state and served entities.
type RemoteMonitoringRemote struct {
	SKI               string
	SHIPID            string
	SHIPState         string
	PairingState      string
	Visible           bool
	Paired            bool
	ServiceName       string
	ServiceIdentifier string
	ServiceBrand      string
	ServiceType       string
	ServiceModel      string
	Entities          []RemoteMonitoringEntity
}

// RemoteMonitoringEntity is one remote entity serving one registered monitoring use case.
type RemoteMonitoringEntity struct {
	DeviceAddress string
	DeviceType    string
	EntityAddress []uint64
	ParentAddress []uint64
	EntityType    string
	UseCase       string
	Actor         string
	Scenarios     []uint
	Observations  []RemoteMonitoringObservation
}

// RemoteMonitoringObservation is one value in its source type with its unit, update time, source message and stale flag.
type RemoteMonitoringObservation struct {
	Scenario uint
	Name     string
	Phase    string
	Kind     string
	Number   float64
	Text     string
	Boolean  bool
	Unit     string
	Updated  time.Time
	Source   string
	Stale    bool

	Direction *AggregateDirection
}

type runtimeUseCaseService interface {
	AddUseCase(eebusapi.UseCaseInterface)
}

type remoteUseCaseClient struct {
	client spineapi.EventHandlerInterface
	base   spineapi.EventHandlerInterface
	stop   func()
}

type remoteRetainedValue struct {
	kind    string
	number  float64
	text    string
	flag    bool
	at      time.Time
	source  string
	session uint64
	decimal string

	measurementFeature *spinemodel.AddressFeatureType
}

type remoteRetainedDescription struct {
	measurement spinemodel.MeasurementTypeType
	commodity   spinemodel.CommodityTypeType
	scope       spinemodel.ScopeTypeType
	unit        string
	session     uint64
}

type remoteRetainedAnnouncement struct {
	actor     spinemodel.UseCaseActorType
	scenarios []uint
	announced remoteRetainedValue
}

type remoteRetainedEntity struct {
	heating       map[spinemodel.AddressFeatureType]*remoteHeatingFeature
	batterySOC    map[spinemodel.AddressFeatureType]*remoteBatteryMeasurement
	roomSetpoints map[spinemodel.AddressFeatureType]*remoteRoomSetpoint
	address       []uint64
	entityType    string
	announcements map[spinemodel.UseCaseNameType]remoteRetainedAnnouncement
	descriptions  map[uint]remoteRetainedDescription
	phases        map[uint]string
	measurements  map[uint]remoteRetainedValue
	configuration map[spinemodel.AddressFeatureType]*remoteConfiguration
	named         map[string]remoteRetainedValue
	scopes        map[uint]spinemodel.ScopeTypeType
	limits        map[uint]map[string]remoteRetainedValue
	requested     uint64
	aggregate     aggregateEvidence

	identification remoteStatedIdentification

	descriptionRows map[uint]remoteListRow[spinemodel.MeasurementDescriptionDataType]
	measurementRows map[uint]remoteListRow[spinemodel.MeasurementDataType]
}

type remoteRetainedRemote struct {
	deviceAddress string
	deviceType    string
	entities      map[string]*remoteRetainedEntity
	vehiclesLeft  map[string]remoteRetainedValue
	chargers      map[string][]uint64
}

type remoteUseCases struct {
	mu              sync.Mutex
	stopped         bool
	local           spineapi.DeviceLocalInterface
	cem             spineapi.EntityLocalInterface
	now             func() time.Time
	revoked         func(string) bool
	session         func(string) (uint64, bool)
	deferredSession func(string) uint64
	publish         func(*remoteUseCases, string)
	clients         []remoteUseCaseClient
	remotes         map[string]*remoteRetainedRemote
	deferred        deferredRemoteObservations
	commandData     map[string]map[string]inboundCommandObservation
	commandRequests map[string]map[string]inboundCommandRequest
	commandResults  bool
	resultClients   map[spineapi.FeatureLocalInterface]bool
	writeResults    map[writeResultKey]chan uint
}

func registerRemoteUseCases(
	service runtimeService,
	now func() time.Time,
	revoked func(string) bool,
	session func(string) (uint64, bool),
	deferredSession func(string) uint64,
	publish func(*remoteUseCases, string),
) (*remoteUseCases, error) {
	adder, ok := service.(runtimeUseCaseService)
	if !ok || service == nil || isNilRawRuntimeValue(service.LocalDevice()) {
		return nil, nil
	}
	local := service.LocalDevice()
	cem := local.EntityForType(spinemodel.EntityTypeTypeCEM)
	if isNilRawRuntimeValue(cem) {
		return nil, errors.New("local CEM entity is unavailable for use case registration")
	}
	callback := func(string, spineapi.DeviceRemoteInterface, spineapi.EntityRemoteInterface, eebusapi.EventType) {}
	libraryService, _ := service.(eebusapi.ServiceInterface)
	grid := mgcp.NewMGCP(cem, callback)
	consumption := mpc.NewMPC(cem, callback)
	evseConfiguration := evsecc.NewEVSECC(cem, callback)
	evConfiguration := evcc.NewEVCC(libraryService, cem, callback)
	evMeasurement := evcem.NewEVCEM(libraryService, cem, callback)
	evCharge := evsoc.NewEVSOC(cem, callback)
	batteryData := vabd.NewVABD(cem, callback)
	photovoltaicData := vapd.NewVAPD(cem, callback)
	useCases := &remoteUseCases{
		local: local, cem: cem, now: now, revoked: revoked, session: session, deferredSession: deferredSession, publish: publish,
		remotes: make(map[string]*remoteRetainedRemote),
		clients: []remoteUseCaseClient{
			{client: grid, base: grid.UseCaseBase, stop: grid.Stop},
			{client: consumption, base: consumption.UseCaseBase, stop: consumption.Stop},
			{client: evseConfiguration, base: evseConfiguration.UseCaseBase, stop: evseConfiguration.Stop},
			{client: evConfiguration, base: evConfiguration.UseCaseBase, stop: evConfiguration.Stop},
			{client: evMeasurement, base: evMeasurement.UseCaseBase, stop: evMeasurement.Stop},
			{client: evCharge, base: evCharge.UseCaseBase, stop: evCharge.Stop},
			{client: batteryData, base: batteryData.UseCaseBase, stop: batteryData.Stop},
			{client: photovoltaicData, base: photovoltaicData.UseCaseBase, stop: photovoltaicData.Stop},
		},
	}
	for _, client := range useCases.clients {
		adder.AddUseCase(client.client.(eebusapi.UseCaseInterface))
	}
	if err := spine.Events.Subscribe(useCases); err != nil {
		useCases.stop()
		return nil, err
	}
	return useCases, nil
}

func (useCases *remoteUseCases) stop() {
	if useCases == nil {
		return
	}
	useCases.mu.Lock()
	if useCases.stopped {
		useCases.mu.Unlock()
		return
	}
	useCases.stopped = true
	useCases.deferred = deferredRemoteObservations{}
	clients := useCases.clients
	useCases.mu.Unlock()
	_ = spine.Events.Unsubscribe(useCases)
	for _, client := range clients {
		client.stop()
		_ = spine.Events.Unsubscribe(client.client)
		_ = spine.Events.Unsubscribe(client.base)
	}
}

func (useCases *remoteUseCases) owns(payload spineapi.EventPayload) bool {
	ski := strings.ToLower(strings.TrimSpace(payload.Ski))
	if ski == "" || isNilRawRuntimeValue(payload.Device) || isNilRawRuntimeValue(useCases.local) {
		return false
	}
	if !sameRuntimeRemoteDevice(useCases.local.RemoteDeviceForSki(ski), payload.Device) {
		return false
	}
	return isNilRawRuntimeValue(payload.Entity) || remoteEntityDeviceMatches(payload.Entity, ski)
}

func remoteEntityKey(address []spinemodel.AddressEntityType) ([]uint64, string) {
	out := make([]uint64, 0, len(address))
	parts := make([]string, 0, len(address))
	for _, part := range address {
		out = append(out, uint64(part))
		parts = append(parts, strconv.FormatUint(uint64(part), 10))
	}
	return out, strings.Join(parts, ".")
}

func (useCases *remoteUseCases) entityRemoved(payload spineapi.EventPayload) {
	ski := strings.ToLower(strings.TrimSpace(payload.Ski))
	if !useCases.owns(payload) || isNilRawRuntimeValue(payload.Entity) || payload.Entity.Address() == nil {
		return
	}
	_, key := remoteEntityKey(payload.Entity.Address().Entity)
	useCases.mu.Lock()
	if useCases.stopped {
		useCases.mu.Unlock()
		return
	}
	remote := useCases.remotes[ski]
	if remote != nil {
		if session, connected := useCases.session(ski); connected {
			remote.noteVehicleDeparture(key, remoteRetainedValue{
				at: useCases.now(), session: session, source: RemoteMonitoringSourceNotify,
			})
		}
		remote.removeEntity(key)
		remote.readChargers(payload.Device)
	}
	if useCases.deferred.ski == ski {
		useCases.deferred.remote.removeEntity(key)
	}
	useCases.mu.Unlock()
	if remote != nil && useCases.publish != nil {
		useCases.publish(useCases, ski)
	}
}

func (remote *remoteRetainedRemote) removeEntity(key string) {
	for existing := range remote.entities {
		if existing == key || strings.HasPrefix(existing, key+".") {
			delete(remote.entities, existing)
		}
	}
}

func (value remoteRetainedValue) asNumber(number float64) remoteRetainedValue {
	value.kind, value.number = RemoteMonitoringKindNumber, number
	return value
}

func (value remoteRetainedValue) asScaled(number *spinemodel.ScaledNumberType) remoteRetainedValue {
	value = value.asNumber(number.GetValue())
	value.decimal = fmt.Sprintf("%de%d", *number.Number, remoteDeref(number.Scale))
	return value
}

func (value remoteRetainedValue) asText(text string) remoteRetainedValue {
	value.kind, value.text = RemoteMonitoringKindText, text
	return value
}

func (entity *remoteRetainedEntity) record(payload spineapi.EventPayload, value remoteRetainedValue) {
	if isGridFeedInEntity(entity.entityType) {
		value.measurementFeature = entity.recordGridFeedInEvidence(payload, value.session)
	}
	if entity.entityType == string(spinemodel.EntityTypeTypeBattery) {
		entity.recordBatteryMeasurement(payload, value)
	}
	entity.recordHeating(payload, value)
	entity.recordConnectionEvidence(payload, value.session)
	switch data := payload.Data.(type) {
	case *spinemodel.SetpointDescriptionListDataType, *spinemodel.SetpointConstraintsListDataType,
		*spinemodel.SetpointListDataType, *spinemodel.HvacSystemFunctionSetpointRelationListDataType:
		entity.recordRoomSetpoint(payload, value)
	case *spinemodel.MeasurementDescriptionListDataType:
		entity.recordMeasurementDescriptions(payload, data, value.session)
	case *spinemodel.MeasurementListDataType:
		entity.recordMeasurements(payload, data, value)
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType, *spinemodel.DeviceConfigurationKeyValueListDataType:
		entity.recordConfiguration(payload, value)
	default:
		entity.recordElectricalAndText(data, value)
	}
}

func isGridFeedInEntity(entityType string) bool {
	return entityType == string(spinemodel.EntityTypeTypeGridConnectionPointOfPremises) ||
		entityType == string(spinemodel.EntityTypeTypeCEM)
}

func (entity *remoteRetainedEntity) recordGridFeedInEvidence(payload spineapi.EventPayload, session uint64) *spinemodel.AddressFeatureType {
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || feature.Address() == nil || feature.Address().Feature == nil ||
		feature.Role() != spinemodel.RoleTypeServer ||
		!sameRawRuntimeValue(payload.Device.FeatureByAddress(feature.Address()), feature) ||
		!sameRawRuntimeValue(feature.Entity(), payload.Entity) {
		return nil
	}
	id := *feature.Address().Feature
	switch feature.Type() {
	case spinemodel.FeatureTypeTypeMeasurement:
		entity.aggregate.recordMeasurementFeature(id, payload, session)
		return &id
	case spinemodel.FeatureTypeTypeElectricalConnection:
		entity.aggregate.recordConnectionFeature(id, payload, session)
	}
	return nil
}

func remoteSortedKeys[K cmp.Ordered, V any](items map[K]V) []K {
	keys := make([]K, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func remoteDeref[T any](item *T) (zero T) {
	if item == nil {
		return zero
	}
	return *item
}

func (entity *remoteRetainedEntity) recordElectricalAndText(data any, value remoteRetainedValue) {
	switch data := data.(type) {
	case *spinemodel.ElectricalConnectionParameterDescriptionListDataType:
		for _, item := range data.ElectricalConnectionParameterDescriptionData {
			if item.MeasurementId != nil && item.AcMeasuredPhases != nil {
				entity.phases[uint(*item.MeasurementId)] = string(*item.AcMeasuredPhases)
			}
			if item.ParameterId != nil && item.ScopeType != nil {
				entity.scopes[uint(*item.ParameterId)] = *item.ScopeType
			}
		}
	case *spinemodel.ElectricalConnectionPermittedValueSetListDataType:
		entity.recordPermittedValues(data, value)
	case *spinemodel.ElectricalConnectionDescriptionListDataType:
		for _, item := range data.ElectricalConnectionDescriptionData {
			if item.AcConnectedPhases != nil {
				connectedPhases := value.asNumber(float64(*item.AcConnectedPhases))
				connectedPhases.decimal = fmt.Sprintf("%de0", *item.AcConnectedPhases)
				entity.named["phasesConnected"] = connectedPhases
			}
		}
	case *spinemodel.ElectricalConnectionCharacteristicListDataType:
		for _, item := range data.ElectricalConnectionCharacteristicData {
			if item.CharacteristicContext == nil || *item.CharacteristicContext != spinemodel.ElectricalConnectionCharacteristicContextTypeEntity ||
				item.CharacteristicType == nil || *item.CharacteristicType != spinemodel.ElectricalConnectionCharacteristicTypeTypeEnergyCapacityNominalMax ||
				item.Value == nil || item.Value.Number == nil || (item.Unit != nil && *item.Unit != spinemodel.UnitOfMeasurementTypeWh) {
				continue
			}
			entity.named["nominalCapacity"] = value.asScaled(item.Value)
		}
	case *spinemodel.DeviceClassificationManufacturerDataType:
		entity.recordManufacturer(data, value)
	case *spinemodel.DeviceDiagnosisStateDataType:
		entity.recordState(data, value)
	case *spinemodel.IdentificationListDataType:
		for _, item := range data.IdentificationData {
			if item.IdentificationId == nil || item.IdentificationType == nil || item.IdentificationValue == nil {
				continue
			}
			key := fmt.Sprintf("identification/%s/%010d", *item.IdentificationType, uint64(*item.IdentificationId))
			entity.named[key] = value.asText(string(*item.IdentificationValue))
		}
	}
}

func (entity *remoteRetainedEntity) recordPermittedValues(
	data *spinemodel.ElectricalConnectionPermittedValueSetListDataType, value remoteRetainedValue,
) {
	for _, item := range data.ElectricalConnectionPermittedValueSetData {
		if item.ParameterId == nil || len(item.PermittedValueSet) == 0 {
			continue
		}
		set, limits := item.PermittedValueSet[0], map[string]*spinemodel.ScaledNumberType{}
		if len(set.Range) > 0 {
			limits["min"], limits["max"] = set.Range[0].Min, set.Range[0].Max
		}
		if len(set.Value) > 0 {
			limits["standby"] = &set.Value[0]
		}
		if entity.limits[uint(*item.ParameterId)] == nil {
			entity.limits[uint(*item.ParameterId)] = make(map[string]remoteRetainedValue)
		}
		for name, number := range limits {
			if number != nil && number.Number != nil {
				entity.limits[uint(*item.ParameterId)][name] = value.asScaled(number)
			}
		}
	}
}

func remoteText[T ~string](item *T) *string {
	if item == nil {
		return nil
	}
	text := string(*item)
	return &text
}

func deviceInformation(entity spineapi.EntityRemoteInterface) bool {
	return !isNilRawRuntimeValue(entity) && entity.EntityType() == spinemodel.EntityTypeTypeDeviceInformation
}

type remoteStatedIdentification struct {
	session      uint64
	manufacturer string
	serial       string
}

func (remote *remoteRetainedRemote) statedIdentification(session uint64) (manufacturer, serial string) {
	for _, entity := range remote.entities {
		if entity.entityType == string(spinemodel.EntityTypeTypeDeviceInformation) && entity.identification.session == session {
			return entity.identification.manufacturer, entity.identification.serial
		}
	}
	return "", ""
}

func (entity *remoteRetainedEntity) recordManufacturer(data *spinemodel.DeviceClassificationManufacturerDataType, value remoteRetainedValue) {
	entity.identification = remoteStatedIdentification{
		session: value.session, manufacturer: string(remoteDeref(data.BrandName)), serial: string(remoteDeref(data.SerialNumber)),
	}
	for name, text := range map[string]*string{
		"deviceName": remoteText(data.DeviceName), "deviceCode": remoteText(data.DeviceCode),
		"serialNumber": remoteText(data.SerialNumber), "softwareRevision": remoteText(data.SoftwareRevision),
		"hardwareRevision": remoteText(data.HardwareRevision), "vendorName": remoteText(data.VendorName),
		"vendorCode": remoteText(data.VendorCode), "brandName": remoteText(data.BrandName),
		"manufacturerLabel": remoteText(data.ManufacturerLabel), "manufacturerDescription": remoteText(data.ManufacturerDescription),
	} {
		if text != nil {
			entity.named[name] = value.asText(*text)
		}
	}
}

func (entity *remoteRetainedEntity) recordState(data *spinemodel.DeviceDiagnosisStateDataType, value remoteRetainedValue) {
	if value.source == RemoteMonitoringSourceReply {
		delete(entity.named, "operatingState")
		delete(entity.named, "lastErrorCode")
	}
	if data.OperatingState != nil {
		entity.named["operatingState"] = value.asText(string(*data.OperatingState))
	}
	if data.LastErrorCode != nil {
		entity.named["lastErrorCode"] = value.asText(string(*data.LastErrorCode))
	}
}

func (useCases *remoteUseCases) requestCharacteristics(entity spineapi.EntityRemoteInterface) {
	electrical, err := client.NewElectricalConnection(useCases.cem, entity)
	if err != nil || electrical == nil {
		return
	}
	_, _ = electrical.RequestCharacteristics(nil, nil)
}

func (useCases *remoteUseCases) remoteLocked(ski string, device spineapi.DeviceRemoteInterface) *remoteRetainedRemote {
	remote := useCases.remotes[ski]
	if remote == nil {
		remote = &remoteRetainedRemote{entities: make(map[string]*remoteRetainedEntity)}
		useCases.remotes[ski] = remote
	}
	remote.readDeviceIdentity(device)
	return remote
}

func (remote *remoteRetainedRemote) readChargers(device spineapi.DeviceRemoteInterface) {
	remote.chargers = make(map[string][]uint64)
	for _, entity := range device.Entities() {
		if isNilRawRuntimeValue(entity) || entity.EntityType() != spinemodel.EntityTypeTypeEVSE || entity.Address() == nil {
			continue
		}
		address, key := remoteEntityKey(entity.Address().Entity)
		if len(address) != 0 {
			remote.chargers[key] = address
		}
	}
}

func (remote *remoteRetainedRemote) readDeviceIdentity(device spineapi.DeviceRemoteInterface) {
	remote.readChargers(device)
	if address := device.Address(); address != nil {
		remote.deviceAddress = string(*address)
	}
	if deviceType := device.DeviceType(); deviceType != nil {
		remote.deviceType = string(*deviceType)
	}
}

func (remote *remoteRetainedRemote) entityLocked(address []spinemodel.AddressEntityType, entityType string) *remoteRetainedEntity {
	numbers, key := remoteEntityKey(address)
	entity := remote.entities[key]
	if entity == nil {
		entity = &remoteRetainedEntity{
			address:       numbers,
			announcements: make(map[spinemodel.UseCaseNameType]remoteRetainedAnnouncement),
			descriptions:  make(map[uint]remoteRetainedDescription),
			phases:        make(map[uint]string),
			measurements:  make(map[uint]remoteRetainedValue),
			configuration: make(map[spinemodel.AddressFeatureType]*remoteConfiguration),
			named:         make(map[string]remoteRetainedValue),
			scopes:        make(map[uint]spinemodel.ScopeTypeType),
			limits:        make(map[uint]map[string]remoteRetainedValue),
		}
		remote.entities[key] = entity
	}
	if entityType != "" {
		entity.entityType = entityType
	}
	return entity
}

func (useCases *remoteUseCases) recordAnnouncements(
	remote *remoteRetainedRemote,
	device spineapi.DeviceRemoteInterface,
	data *spinemodel.NodeManagementUseCaseDataType,
	value remoteRetainedValue,
) []spineapi.EntityRemoteInterface {
	previous := make(map[string]remoteRetainedValue)
	for key, entity := range remote.entities {
		for name, announcement := range entity.announcements {
			previous[key+"/"+string(name)] = announcement.announced
		}
		clear(entity.announcements)
	}
	var pending []spineapi.EntityRemoteInterface
	for _, information := range data.UseCaseInformation {
		if information.Address == nil || information.Actor == nil {
			continue
		}
		for _, support := range information.UseCaseSupport {
			if support.UseCaseName == nil || !remoteUseCaseKnown(*support.UseCaseName, *information.Actor) {
				continue
			}
			if support.UseCaseAvailable != nil && !*support.UseCaseAvailable {
				continue
			}
			known := device.Entity(information.Address.Entity)
			entityType := ""
			if !isNilRawRuntimeValue(known) {
				entityType = string(known.EntityType())
			}
			entity := remote.entityLocked(information.Address.Entity, entityType)
			scenarios := make([]uint, 0, len(support.ScenarioSupport))
			for _, scenario := range support.ScenarioSupport {
				scenarios = append(scenarios, uint(scenario))
			}
			sort.Slice(scenarios, func(i, j int) bool { return scenarios[i] < scenarios[j] })
			_, key := remoteEntityKey(information.Address.Entity)
			announced, seen := previous[key+"/"+string(*support.UseCaseName)]
			if !seen || announced.session != value.session {
				announced = value
			}
			entity.announcements[*support.UseCaseName] = remoteRetainedAnnouncement{
				actor: *information.Actor, scenarios: scenarios, announced: announced,
			}
			if *support.UseCaseName == spinemodel.UseCaseNameTypeEVStateOfCharge && !isNilRawRuntimeValue(known) &&
				slices.Contains(scenarios, 2) && entity.requested != value.session+1 {
				entity.requested = value.session + 1
				pending = append(pending, known)
			}
		}
	}
	return pending
}

func remoteUseCaseKnown(name spinemodel.UseCaseNameType, actor spinemodel.UseCaseActorType) bool {
	if actor == spinemodel.UseCaseActorTypeEV || actor == spinemodel.UseCaseActorTypeEVSE {
		switch name {
		case spinemodel.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment,
			spinemodel.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging, spinemodel.UseCaseNameTypeCoordinatedEVCharging:
			return true
		}
	}
	for _, rule := range remoteUseCaseRules {
		if rule.useCase == name && rule.actor == actor {
			return true
		}
	}
	return false
}

func (entity *remoteRetainedEntity) parentAddress() []uint64 {
	if len(entity.address) < 2 {
		return nil
	}
	return append([]uint64(nil), entity.address[:len(entity.address)-1]...)
}

func (useCases *remoteUseCases) entitiesFor(
	ski string,
	sessionIndex uint64,
	connected bool,
) []RemoteMonitoringEntity {
	remote := useCases.remotes[ski]
	if remote == nil {
		return nil
	}
	keys := make([]string, 0, len(remote.entities))
	for key := range remote.entities {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return slices.Compare(remote.entities[keys[i]].address, remote.entities[keys[j]].address) < 0
	})
	var out []RemoteMonitoringEntity
	for _, key := range keys {
		entity := remote.entities[key]
		for _, name := range remoteSortedKeys(entity.announcements) {
			announcement := entity.announcements[name]
			out = append(out, RemoteMonitoringEntity{
				DeviceAddress: remote.deviceAddress,
				DeviceType:    remote.deviceType,
				EntityAddress: append([]uint64(nil), entity.address...),
				ParentAddress: entity.parentAddress(),
				EntityType:    entity.entityType,
				UseCase:       string(name),
				Actor:         string(announcement.actor),
				Scenarios:     append([]uint(nil), announcement.scenarios...),
				Observations:  entity.observations(name, announcement, sessionIndex, connected),
			})
		}
	}
	return out
}

func (entity *remoteRetainedEntity) observations(
	useCase spinemodel.UseCaseNameType,
	announcement remoteRetainedAnnouncement,
	sessionIndex uint64,
	connected bool,
) []RemoteMonitoringObservation {
	if useCase == batterySOCRule.useCase {
		if announcement.actor != batterySOCRule.actor || !slices.Contains(announcement.scenarios, batterySOCRule.scenario) {
			return nil
		}
		var observations []RemoteMonitoringObservation
		for _, sample := range entity.batteryMeasurements(announcement.announced.session) {
			number := float64(sample.coefficient) * math.Pow10(int(sample.scale))
			observations = append(observations, batterySOCRule.observation("", sample.observed.asNumber(number), sessionIndex, connected))
		}
		return observations
	}
	announced := make(map[uint]bool, len(announcement.scenarios))
	for _, scenario := range announcement.scenarios {
		announced[scenario] = true
	}
	var out []RemoteMonitoringObservation
	for _, rule := range remoteUseCaseRules {
		if rule.useCase != useCase || rule.actor != announcement.actor || !announced[rule.scenario] {
			continue
		}
		for _, found := range entity.matches(rule, announcement) {
			observation := rule.observation(found.phase, found.value, sessionIndex, connected)
			if found.name != "" {
				observation.Name = rule.name + strings.ToUpper(found.name[:1]) + found.name[1:]
			}
			if !observation.Stale && announcement.announced.session == sessionIndex {
				observation.Direction = entity.aggregate.direction(rule, found, sessionIndex)
			}
			out = append(out, observation)
		}
	}
	return out
}

type remoteRuleMatch struct {
	measurementID uint
	phase         string
	value         remoteRetainedValue
	name          string
}

func (rule remoteUseCaseRule) observation(
	phase string, retained remoteRetainedValue, sessionIndex uint64, connected bool,
) RemoteMonitoringObservation {
	kind := retained.kind
	if kind == "" {
		kind = RemoteMonitoringKindNumber
	}
	return RemoteMonitoringObservation{
		Scenario: rule.scenario, Name: rule.name, Phase: phase, Kind: kind, Number: retained.number,
		Text: retained.text, Boolean: retained.flag, Unit: rule.unit, Updated: retained.at, Source: retained.source,
		Stale: !connected || retained.session != sessionIndex,
	}
}

func (entity *remoteRetainedEntity) matches(rule remoteUseCaseRule, announcement remoteRetainedAnnouncement) []remoteRuleMatch {
	switch {
	case rule.derive != "":
		return entity.derived(rule, announcement)
	case rule.limit != "":
		return entity.limitMatches(rule.limit)
	case rule.named == "identification":
		return entity.identifications()
	case rule.named != "":
		if retained, ok := entity.named[rule.named]; ok {
			return []remoteRuleMatch{{value: retained}}
		}
		return nil
	case rule.configKey != "":
		return entity.configMatches(rule)
	}
	return entity.measurementMatches(rule)
}

func (entity *remoteRetainedEntity) derived(rule remoteUseCaseRule, announcement remoteRetainedAnnouncement) []remoteRuleMatch {
	switch rule.derive {
	case "connected":
		connected := announcement.announced
		connected.kind, connected.flag = RemoteMonitoringKindBoolean, true
		return []remoteRuleMatch{{value: connected}}
	case "sleepMode":
		if state, ok := entity.named["operatingState"]; ok {
			state.kind, state.flag, state.text = RemoteMonitoringKindBoolean, state.text == string(spinemodel.DeviceDiagnosisOperatingStateTypeStandby), ""
			return []remoteRuleMatch{{value: state}}
		}
	}
	return nil
}

func (entity *remoteRetainedEntity) limitMatches(limit string) []remoteRuleMatch {
	for _, id := range remoteSortedKeys(entity.scopes) {
		if retained, ok := entity.limits[id][limit]; ok && entity.scopes[id] == spinemodel.ScopeTypeTypeACPowerTotal {
			return []remoteRuleMatch{{value: retained}}
		}
	}
	return nil
}

func (entity *remoteRetainedEntity) identifications() []remoteRuleMatch {
	var out []remoteRuleMatch
	for _, key := range remoteSortedKeys(entity.named) {
		if strings.HasPrefix(key, "identification/") {
			out = append(out, remoteRuleMatch{value: entity.named[key], name: strings.Split(key, "/")[1]})
		}
	}
	return out
}

func (entity *remoteRetainedEntity) measurementMatches(rule remoteUseCaseRule) []remoteRuleMatch {
	sourceUnit := rule.sourceUnit
	if sourceUnit == "" {
		sourceUnit = rule.unit
	}
	var out []remoteRuleMatch
	for _, id := range remoteSortedKeys(entity.descriptions) {
		description := entity.descriptions[id]
		if _, has := entity.measurements[id]; !has || description.measurement != rule.measurement || description.scope != rule.scope ||
			(!rule.anyCommod && description.commodity != spinemodel.CommodityTypeTypeElectricity) ||
			(description.unit != "" && description.unit != sourceUnit) {
			continue
		}
		phase := ""
		if rule.perPhase {
			var known bool
			if phase, known = entity.phases[id]; !known {
				continue
			}
		}
		out = append(out, remoteRuleMatch{measurementID: id, phase: phase, value: entity.measurements[id]})
		if !rule.perPhase {
			break
		}
	}
	return out
}

func (useCases *remoteUseCases) snapshot(observations []runtimeGraphObservation) RemoteMonitoringSnapshot {
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	seen := make(map[string]bool, len(observations))
	remotes := make([]RemoteMonitoringRemote, 0, len(observations))
	for _, observation := range observations {
		ski := strings.ToLower(strings.TrimSpace(observation.RemoteSKI))
		if ski == "" || seen[ski] {
			continue
		}
		seen[ski] = true
		remote := RemoteMonitoringRemote{
			SKI: ski, SHIPID: observation.ShipID, SHIPState: observation.SessionState,
			PairingState: observation.PairingState, Visible: observation.Visible, Paired: observation.Paired,
			ServiceName: observation.ServiceName, ServiceIdentifier: observation.ServiceIdentifier,
			ServiceBrand: observation.ServiceBrand, ServiceType: observation.ServiceType,
			ServiceModel: observation.ServiceModel,
		}
		if useCases.revoked != nil && useCases.revoked(ski) {
			delete(useCases.remotes, ski)
		} else {
			remote.Entities = useCases.entitiesFor(ski, observation.SessionIndex, observation.SessionState == "connected")
		}
		remotes = append(remotes, remote)
	}
	sort.Slice(remotes, func(i, j int) bool { return remotes[i].SKI < remotes[j].SKI })
	return RemoteMonitoringSnapshot{Remotes: remotes}
}

func (handler *runtimeServiceHandler) remoteMonitoringObservations() []runtimeGraphObservation {
	handler.mu.Lock()
	capture := handler.projectionCapture
	remotes := append([]string(nil), handler.projectionRemotes...)
	observations := make([]runtimeGraphObservation, 0, len(handler.observations))
	for _, observation := range handler.observations {
		observation.Paired = false
		observations = append(observations, observation)
	}
	handler.mu.Unlock()
	if capture != nil {
		applyTrustAdminProjection(observations, remotes, capture())
	}
	return observations
}

func (handler *runtimeServiceHandler) remoteMonitoringSession(ski string) (uint64, bool) {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	observation, ok := handler.observations[ski]
	return observation.SessionIndex, ok && observation.SessionState == "connected"
}

func (backend *serviceBackend) RemoteMonitoringGet(context.Context) (RemoteMonitoringSnapshot, error) {
	backend.mu.Lock()
	closed := backend.closed
	useCases := backend.useCases
	handler := backend.handler
	backend.mu.Unlock()
	if closed || useCases == nil || handler == nil {
		return RemoteMonitoringSnapshot{}, errRemoteMonitoringUnavailable
	}
	return useCases.snapshot(handler.remoteMonitoringObservations()), nil
}

var _ RemoteMonitoringBackend = (*serviceBackend)(nil)

func remoteEntityDeviceMatches(entity spineapi.EntityRemoteInterface, ski string) bool {
	device := entity.Device()
	return !isNilRawRuntimeValue(device) && strings.EqualFold(device.Ski(), ski)
}

func (acquisition *runtimeAcquisition) registerUseCases() error {
	bridge := acquisition.rawFeatures
	revoked := func(ski string) bool {
		bridge.mu.Lock()
		predicate := bridge.remoteSubscriptions.revoked
		bridge.mu.Unlock()
		return predicate != nil && predicate(ski)
	}
	useCases, err := registerRemoteUseCases(
		acquisition.service, acquisition.dependencies.now, revoked, acquisition.handler.remoteMonitoringSession,
		acquisition.handler.deferredMonitoringSession, acquisition.handler.publishQualifiedReadings,
	)
	if err != nil {
		return acquisition.closeRuntimeWithSPINE(fmt.Errorf("register eebus use cases: %w", err))
	}
	acquisition.useCases = useCases
	acquisition.handler.mu.Lock()
	acquisition.handler.remoteUseCases = useCases
	acquisition.handler.mu.Unlock()
	unsubscribe := acquisition.unsubscribeSPINE
	acquisition.unsubscribeSPINE = func() error {
		acquisition.handler.mu.Lock()
		acquisition.handler.remoteUseCases = nil
		acquisition.handler.mu.Unlock()
		useCases.stop()
		return unsubscribe()
	}
	return nil
}

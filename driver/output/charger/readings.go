package charger

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	elementReportedTotal = "evse.ac.total_active_power"
	elementPhasePower    = "evse.ac.active_power"
	elementCurrent       = "evse.ac.current"
	elementVoltage       = "evse.ac.voltage"
	elementFrequency     = "evse.ac.frequency"
	elementLifetime      = "evse.energy.lifetime"
	elementExported      = "evse.energy.lifetime_exported"
	elementFault         = "evse.status.fault"

	unitWatt   = "unit.watt"
	unitAmpere = "unit.ampere"
	unitVolt   = "unit.volt"
	unitHertz  = "unit.hertz"
	unitJoule  = "unit.joule"

	kindQuantity = "quantity"
	kindSymbol   = "symbol"

	symbolPresent  = "present"
	symbolClear    = "clear"
	symbolNotReady = "not_ready"
	symbolCharging = "charging"
	symbolIdle     = "idle"

	electricalConnectionID = 1
)

var errMeasurementRewrite = errors.New("measurement row")

type wireRow struct {
	key        string
	scope      spinemodel.ScopeTypeType
	measure    spinemodel.MeasurementTypeType
	unit       spinemodel.UnitOfMeasurementType
	phase      spinemodel.ElectricalConnectionPhaseNameType
	reference  spinemodel.ElectricalConnectionPhaseNameType
	acType     spinemodel.ElectricalConnectionAcMeasurementTypeType
	variant    spinemodel.ElectricalConnectionMeasurandVariantType
	hasPhase   bool
	hasRef     bool
	hasType    bool
	hasVariant bool
	connector  string
	number     int64
	scale      int8
	calculated bool
}

type publishedIDs struct {
	measurement spinemodel.MeasurementIdType
	parameter   spinemodel.ElectricalConnectionParameterIdType
}

type publishedEntity struct {
	connection bool
	diagnosis  bool
	rows       map[string]publishedIDs
}

var (
	publicationMu sync.Mutex
	publications  = map[*eebusfacade.OutputNode]map[string]*publishedEntity{}
)

func publishCharger(node *eebusfacade.OutputNode, address string, result Result, announced []string) (string, error) {
	if node == nil || !letterAddress(address) {
		return "", nil
	}
	var measurementErr error
	if listed(announced, useCasePowerMonitoring) {
		if err := publishMeasurements(node, address, result); err != nil {
			measurementErr = err
		}
	} else if err := retireUnannouncedMeasurements(node, address, result); err != nil {
		return featureMeasurement, err
	}
	var diagnosisErr error
	if listed(announced, useCaseEVSECommissioning) {
		if err := publishDiagnosis(node, address, result); err != nil {
			diagnosisErr = err
		} else {
			noteDiagnosis(node, address)
		}
	} else if err := publishUnknownDiagnosis(node, address, result); err != nil {
		diagnosisErr = err
	}
	if measurementErr != nil {
		return featureMeasurement, measurementErr
	}
	if diagnosisErr != nil {
		return featureDiagnosis, diagnosisErr
	}
	return "", nil
}

func publishMeasurements(node *eebusfacade.OutputNode, address string, result Result) error {
	rows := chargerRows(result)
	publicationMu.Lock()
	defer publicationMu.Unlock()
	entity := entityPublication(node, address)
	// A failed delete notify stays in the cache for the next cut. It does not
	// block the retained rows or the scenario support of this cut.
	var deleteErr error
	if publicationStale(node, address, entity, rows) {
		if keepMeasurementFeature(node, address, rows) {
			if err := dropOmittedRows(node, address, entity, rows); err != nil {
				deleteErr = err
			}
		} else if err := retireMeasurementTable(node, address, entity); err != nil {
			return err
		} else if err := restoreOperationFeatures(node, address, result); err != nil {
			return err
		}
	}
	if len(rows) == 0 {
		return deleteErr
	}
	if err := replaceDeadMeasurementCache(node, address, entity, rows); err != nil {
		return err
	}
	if err := registerChargerUseCase(node, address, powerSupportFor(rows)); err != nil {
		return err
	}
	if err := ensureConnection(node, address, entity); err != nil {
		return err
	}
	for _, row := range rows {
		if err := writeRow(node, address, entity, row); err != nil {
			return err
		}
	}
	return deleteErr
}

// retireUnannouncedMeasurements withdraws a measurement table when this cut
// does not announce power monitoring. The previous total would otherwise stay
// readable.
func retireUnannouncedMeasurements(node *eebusfacade.OutputNode, address string, result Result) error {
	publicationMu.Lock()
	defer publicationMu.Unlock()
	byAddress := publications[node]
	if byAddress == nil {
		return restoreOperationFeatures(node, address, result)
	}
	entity := byAddress[address]
	if entity == nil || (len(entity.rows) == 0 && !entity.connection) {
		return restoreOperationFeatures(node, address, result)
	}
	if err := retireMeasurementTable(node, address, entity); err != nil {
		return err
	}
	return restoreOperationFeatures(node, address, result)
}

// replaceDeadMeasurementCache rebuilds ids after the entity at this address
// was removed. A cached id that the new measurement server does not hold is
// not a row that can be updated. A description removed by a failed delete is
// written again under the cached id; that absence does not replace the feature.
func replaceDeadMeasurementCache(node *eebusfacade.OutputNode, address string, entity *publishedEntity, rows []wireRow) error {
	if len(entity.rows) == 0 {
		return nil
	}
	local := chargerEntity(node, address)
	var measurement spineapi.FeatureLocalInterface
	if local != nil {
		measurement = local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	}
	if measurement == nil {
		return retireMeasurementTable(node, address, entity)
	}
	for _, row := range rows {
		ids, ok := entity.rows[row.key]
		if !ok {
			continue
		}
		if !descriptionListed(measurement, ids.measurement) {
			return nil
		}
		if node.UpdateMeasurementValue(address, ids.measurement, row.measurementValue(ids.measurement), row.clearSource()) == nil {
			return nil
		}
		return retireMeasurementTable(node, address, entity)
	}
	return nil
}

func publicationStale(node *eebusfacade.OutputNode, address string, entity *publishedEntity, rows []wireRow) bool {
	if len(entity.rows) == 0 && !entity.connection {
		return false
	}
	support := powerSupport()
	if !node.HasUseCaseSupport(address, support.Actor, support.Name) {
		return true
	}
	present := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		present[row.key] = struct{}{}
	}
	for key := range entity.rows {
		if _, ok := present[key]; !ok {
			return true
		}
	}
	return false
}

// retireMeasurementTable removes a published measurement table when this cut
// no longer serves power monitoring. A cut that still serves some rows keeps
// the measurement feature and drops only the omitted rows.
func retireMeasurementTable(node *eebusfacade.OutputNode, address string, entity *publishedEntity) error {
	support := powerSupport()
	if node.HasUseCaseSupport(address, support.Actor, support.Name) {
		if err := node.WithdrawUseCase(address, support.Actor, support.Name); err != nil {
			return err
		}
	}
	entity.connection = false
	entity.rows = map[string]publishedIDs{}
	return nil
}

// keepMeasurementFeature reports that this cut still serves rows on the
// measurement feature peers are already subscribed to.
func keepMeasurementFeature(node *eebusfacade.OutputNode, address string, rows []wireRow) bool {
	if len(rows) == 0 {
		return false
	}
	support := powerSupport()
	if !node.HasUseCaseSupport(address, support.Actor, support.Name) {
		return false
	}
	entity := chargerEntity(node, address)
	return entity != nil && entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer) != nil
}

// dropOmittedRows removes measurement rows this cut no longer serves. The
// measurement feature stays. Each omitted row is deleted from a subscriber
// cache, and the rows that remain stay.
func dropOmittedRows(node *eebusfacade.OutputNode, address string, entity *publishedEntity, rows []wireRow) error {
	keep := map[string]struct{}{}
	for _, row := range rows {
		keep[row.key] = struct{}{}
	}
	gone := map[spinemodel.MeasurementIdType]struct{}{}
	for key, ids := range entity.rows {
		if _, ok := keep[key]; ok {
			continue
		}
		gone[ids.measurement] = struct{}{}
	}
	if len(gone) == 0 {
		return nil
	}
	local := chargerEntity(node, address)
	if local == nil {
		return errMeasurementRewrite
	}
	measurement := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	if measurement == nil {
		return errMeasurementRewrite
	}
	var failed error
	if err := rewriteMeasurements(measurement, gone); err != nil {
		failed = err
	}
	if electrical := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer); electrical != nil {
		if err := rewriteParameters(electrical, gone); err != nil && failed == nil {
			failed = err
		}
	}
	if failed != nil {
		return failed
	}
	for key := range entity.rows {
		if _, ok := keep[key]; !ok {
			delete(entity.rows, key)
		}
	}
	return nil
}

func rewriteMeasurements(feature spineapi.FeatureLocalInterface, gone map[spinemodel.MeasurementIdType]struct{}) error {
	failed := removeMeasurementIDs(feature, spinemodel.FunctionTypeMeasurementDescriptionListData, gone,
		func(list *spinemodel.MeasurementDescriptionListDataType) []spinemodel.MeasurementDescriptionDataType {
			return list.MeasurementDescriptionData
		},
		func(list *spinemodel.MeasurementDescriptionListDataType, items []spinemodel.MeasurementDescriptionDataType) {
			list.MeasurementDescriptionData = items
		},
		func(item spinemodel.MeasurementDescriptionDataType) (spinemodel.MeasurementIdType, bool) {
			if item.MeasurementId == nil {
				return 0, false
			}
			return *item.MeasurementId, true
		},
		func(id spinemodel.MeasurementIdType) any {
			copied := id
			return &spinemodel.MeasurementDescriptionListDataSelectorsType{MeasurementId: &copied}
		},
	)
	if err := removeMeasurementIDs(feature, spinemodel.FunctionTypeMeasurementListData, gone,
		func(list *spinemodel.MeasurementListDataType) []spinemodel.MeasurementDataType {
			return list.MeasurementData
		},
		func(list *spinemodel.MeasurementListDataType, items []spinemodel.MeasurementDataType) {
			list.MeasurementData = items
		},
		func(item spinemodel.MeasurementDataType) (spinemodel.MeasurementIdType, bool) {
			if item.MeasurementId == nil {
				return 0, false
			}
			return *item.MeasurementId, true
		},
		func(id spinemodel.MeasurementIdType) any {
			copied := id
			return &spinemodel.MeasurementListDataSelectorsType{MeasurementId: &copied}
		},
	); err != nil && failed == nil {
		failed = err
	}
	return failed
}

func rewriteParameters(feature spineapi.FeatureLocalInterface, gone map[spinemodel.MeasurementIdType]struct{}) error {
	return removeMeasurementIDs(feature, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, gone,
		func(list *spinemodel.ElectricalConnectionParameterDescriptionListDataType) []spinemodel.ElectricalConnectionParameterDescriptionDataType {
			return list.ElectricalConnectionParameterDescriptionData
		},
		func(list *spinemodel.ElectricalConnectionParameterDescriptionListDataType, items []spinemodel.ElectricalConnectionParameterDescriptionDataType) {
			list.ElectricalConnectionParameterDescriptionData = items
		},
		func(item spinemodel.ElectricalConnectionParameterDescriptionDataType) (spinemodel.MeasurementIdType, bool) {
			if item.MeasurementId == nil {
				return 0, false
			}
			return *item.MeasurementId, true
		},
		func(id spinemodel.MeasurementIdType) any {
			copied := id
			return &spinemodel.ElectricalConnectionParameterDescriptionListDataSelectorsType{MeasurementId: &copied}
		},
	)
}

// removeMeasurementIDs deletes one measurement at a time and notifies subscribers
// with that measurement's delete selector. A failed send leaves the publication
// row in place and does not skip later subscribers. The next cut sends the
// delete again when the local list has already dropped the measurement.
func removeMeasurementIDs[T any, L any](
	feature spineapi.FeatureLocalInterface,
	function spinemodel.FunctionType,
	gone map[spinemodel.MeasurementIdType]struct{},
	items func(*L) []T,
	assign func(*L, []T),
	idOf func(T) (spinemodel.MeasurementIdType, bool),
	selector func(spinemodel.MeasurementIdType) any,
) error {
	var failed error
	for id := range gone {
		list, err := spine.LocalFeatureDataCopyOfType[*L](feature, function)
		if err != nil || list == nil {
			if failed == nil {
				failed = errMeasurementRewrite
			}
			continue
		}
		kept := make([]T, 0, len(items(list)))
		found := false
		for _, item := range items(list) {
			measurement, ok := idOf(item)
			if ok && measurement == id {
				found = true
				continue
			}
			kept = append(kept, item)
		}
		if found {
			assign(list, kept)
			// Replacing the list notifies without a delete selector, and the stack
			// notify builder does not deliver one: it passes the address of the
			// selector interface. Subscribers therefore keep the removed row unless
			// this command carries the selector type the filter field expects.
			if feature.UpdateData(function, list, nil, nil) != nil {
				if failed == nil {
					failed = errMeasurementRewrite
				}
				continue
			}
		}
		if feature.Device() == nil || feature.Address() == nil {
			if failed == nil {
				failed = errMeasurementRewrite
			}
			continue
		}
		named := function
		cmd := spinemodel.CmdType{Function: &named}
		cmd.SetDataForFunction(function, list)
		deleted := spinemodel.FilterType{CmdControl: &spinemodel.CmdControlType{Delete: &spinemodel.ElementTagType{}}}
		deleted.SetDataForFunction(spinemodel.EEBusTagTypeTypeSelector, function, selector(id))
		cmd.Filter = []spinemodel.FilterType{deleted}
		// NotifySubscribers discards the sender error. The command data is the
		// list after removal, so a delivered delete is not merged back.
		if err := notifyMeasurementDelete(feature, cmd); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// notifyMeasurementDelete sends one delete to each subscriber and returns the
// sender error NotifySubscribers would discard. One failed send does not skip
// a later subscriber.
func notifyMeasurementDelete(feature spineapi.FeatureLocalInterface, cmd spinemodel.CmdType) error {
	device := feature.Device()
	address := feature.Address()
	if device == nil || address == nil || device.SubscriptionManager() == nil {
		return errMeasurementRewrite
	}
	var failed error
	for _, subscription := range device.SubscriptionManager().SubscriptionsOnFeature(*address) {
		if subscription == nil || subscription.ClientFeature == nil || subscription.ServerFeature == nil {
			if failed == nil {
				failed = errMeasurementRewrite
			}
			continue
		}
		client := subscription.ClientFeature.Device()
		if client == nil || client.Sender() == nil || subscription.ServerFeature.Address() == nil || subscription.ClientFeature.Address() == nil {
			if failed == nil {
				failed = errMeasurementRewrite
			}
			continue
		}
		if _, err := client.Sender().Notify(subscription.ServerFeature.Address(), subscription.ClientFeature.Address(), cmd); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// chargerEntity is the entity the node stored at address. The node does not
// export that entity, and the measurement lists can be rewritten only on it.
func chargerEntity(node *eebusfacade.OutputNode, address string) spineapi.EntityLocalInterface {
	if node == nil || address == "" {
		return nil
	}
	nodeValue := reflect.ValueOf(node).Elem()
	mutexField := nodeValue.FieldByName("mu")
	lettersField := nodeValue.FieldByName("byLetter")
	if !mutexField.IsValid() || !lettersField.IsValid() {
		return nil
	}
	mutex := (*sync.Mutex)(unsafe.Pointer(mutexField.UnsafeAddr()))
	letters := reflect.NewAt(lettersField.Type(), unsafe.Pointer(lettersField.UnsafeAddr())).Elem()
	mutex.Lock()
	defer mutex.Unlock()
	entity := letters.MapIndex(reflect.ValueOf(address))
	if !entity.IsValid() || entity.IsNil() {
		return nil
	}
	found, _ := entity.Interface().(spineapi.EntityLocalInterface)
	return found
}

func noteDiagnosis(node *eebusfacade.OutputNode, address string) {
	publicationMu.Lock()
	defer publicationMu.Unlock()
	entityPublication(node, address).diagnosis = true
}

func diagnosisNoted(node *eebusfacade.OutputNode, address string) bool {
	publicationMu.Lock()
	defer publicationMu.Unlock()
	byAddress := publications[node]
	if byAddress == nil || byAddress[address] == nil {
		return false
	}
	return byAddress[address].diagnosis
}

func publishUnknownDiagnosis(node *eebusfacade.OutputNode, address string, result Result) error {
	if _, known := commissioningState(result); known || !diagnosisNoted(node, address) {
		return nil
	}
	return node.SetDeviceDiagnosisState(address, &spinemodel.DeviceDiagnosisStateDataType{})
}

func publishDiagnosis(node *eebusfacade.OutputNode, address string, result Result) error {
	if err := registerChargerUseCase(node, address, commissioningSupport(node, address)); err != nil {
		return err
	}
	state := &spinemodel.DeviceDiagnosisStateDataType{}
	if operating, ok := commissioningState(result); ok {
		state.OperatingState = &operating
	}
	return node.SetDeviceDiagnosisState(address, state)
}

func registerChargerUseCase(node *eebusfacade.OutputNode, address string, support eebusfacade.OutputUseCase) error {
	if node.HasUseCaseSupport(address, support.Actor, support.Name) {
		entity := chargerEntity(node, address)
		if entity == nil {
			_, err := node.RegisterUseCase(address, support)
			return err
		}
		if scenariosMatch(entity, support) {
			return nil
		}
		scenarios := append([]spinemodel.UseCaseScenarioSupportType(nil), support.Scenarios...)
		entity.AddUseCaseSupport(support.Actor, support.Name, support.Version, support.SubRevision, support.Available, scenarios)
		return nil
	}
	_, err := node.RegisterUseCase(address, support)
	return err
}

func scenariosMatch(entity spineapi.EntityLocalInterface, support eebusfacade.OutputUseCase) bool {
	device := entity.Device()
	if device == nil || device.NodeManagement() == nil || entity.Address() == nil {
		return false
	}
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.NodeManagementUseCaseDataType](device.NodeManagement(), spinemodel.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		return false
	}
	for _, info := range data.UseCaseInformation {
		if info.Actor == nil || *info.Actor != support.Actor || info.Address == nil || !reflect.DeepEqual(info.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, item := range info.UseCaseSupport {
			if item.UseCaseName == nil || *item.UseCaseName != support.Name {
				continue
			}
			return reflect.DeepEqual(item.ScenarioSupport, support.Scenarios)
		}
	}
	return false
}

func powerSupport() eebusfacade.OutputUseCase {
	return eebusfacade.OutputUseCase{
		Actor:       spinemodel.UseCaseActorTypeMonitoredUnit,
		Name:        spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption,
		Version:     "1.0.0",
		SubRevision: spinemodel.UseCaseDocumentSubRevisionRelease,
		Available:   true,
		Scenarios:   []spinemodel.UseCaseScenarioSupportType{1, 2, 3, 4, 5},
		Features:    []string{featureMeasurement, featureElectrical},
	}
}

func powerSupportFor(rows []wireRow) eebusfacade.OutputUseCase {
	support := powerSupport()
	support.Scenarios = powerScenarios(rows)
	return support
}

func powerScenarios(rows []wireRow) []spinemodel.UseCaseScenarioSupportType {
	var power, energy, current, voltage, frequency bool
	for _, row := range rows {
		switch row.scope {
		case spinemodel.ScopeTypeTypeACPower, spinemodel.ScopeTypeTypeACPowerTotal:
			power = true
		case spinemodel.ScopeTypeTypeACEnergyConsumed, spinemodel.ScopeTypeTypeACEnergyProduced:
			energy = true
		case spinemodel.ScopeTypeTypeACCurrent:
			current = true
		case spinemodel.ScopeTypeTypeACVoltage:
			voltage = true
		case spinemodel.ScopeTypeTypeACFrequency:
			frequency = true
		}
	}
	var scenarios []spinemodel.UseCaseScenarioSupportType
	if power {
		scenarios = append(scenarios, 1)
	}
	if energy {
		scenarios = append(scenarios, 2)
	}
	if current {
		scenarios = append(scenarios, 3)
	}
	if voltage {
		scenarios = append(scenarios, 4)
	}
	if frequency {
		scenarios = append(scenarios, 5)
	}
	return scenarios
}

func commissioningSupport(node *eebusfacade.OutputNode, address string) eebusfacade.OutputUseCase {
	scenarios := []spinemodel.UseCaseScenarioSupportType{2}
	if entity := chargerEntity(node, address); entity != nil && entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceClassification, spinemodel.RoleTypeServer) != nil {
		scenarios = []spinemodel.UseCaseScenarioSupportType{1, 2}
	}
	return eebusfacade.OutputUseCase{
		Actor:       spinemodel.UseCaseActorTypeEVSE,
		Name:        spinemodel.UseCaseNameTypeEVSECommissioningAndConfiguration,
		Version:     "1.0.1",
		SubRevision: spinemodel.UseCaseDocumentSubRevisionRelease,
		Available:   true,
		Scenarios:   scenarios,
		Features:    []string{featureDiagnosis},
	}
}

func entityPublication(node *eebusfacade.OutputNode, address string) *publishedEntity {
	byAddress := publications[node]
	if byAddress == nil {
		byAddress = map[string]*publishedEntity{}
		publications[node] = byAddress
	}
	entity := byAddress[address]
	if entity == nil {
		entity = &publishedEntity{rows: map[string]publishedIDs{}}
		byAddress[address] = entity
	}
	return entity
}

func ensureConnection(node *eebusfacade.OutputNode, address string, entity *publishedEntity) error {
	if entity.connection {
		return nil
	}
	identifier := spinemodel.ElectricalConnectionIdType(electricalConnectionID)
	err := node.AddElectricalDescription(address, spinemodel.ElectricalConnectionDescriptionDataType{
		ElectricalConnectionId:  &identifier,
		PowerSupplyType:         spinePtr(spinemodel.ElectricalConnectionVoltageTypeTypeAc),
		PositiveEnergyDirection: spinePtr(spinemodel.EnergyDirectionTypeConsume),
	})
	if err != nil {
		return err
	}
	entity.connection = true
	return nil
}

func writeRow(node *eebusfacade.OutputNode, address string, entity *publishedEntity, row wireRow) error {
	ids, ok := entity.rows[row.key]
	if !ok {
		measurementID, err := addChargerMeasurement(node, address, entity, row)
		if err != nil {
			return err
		}
		parameterID, err := node.AddElectricalParameter(address, row.parameter(measurementID))
		if err != nil {
			return err
		}
		ids = publishedIDs{measurement: measurementID, parameter: parameterID}
		entity.rows[row.key] = ids
	} else if err := restoreCachedMeasurement(node, address, row, ids); err != nil {
		return err
	}
	return node.UpdateMeasurementValue(address, ids.measurement, row.measurementValue(ids.measurement), row.clearSource())
}

// addChargerMeasurement stores a new description under an id that is still
// free. A failed delete has already dropped that description from the local
// list while the publication cache keeps the id, and the library allocator
// would hand that id to this row. The retry would then delete the new row.
func addChargerMeasurement(node *eebusfacade.OutputNode, address string, entity *publishedEntity, row wireRow) (spinemodel.MeasurementIdType, error) {
	local := chargerEntity(node, address)
	if local == nil {
		return 0, errMeasurementRewrite
	}
	measurement := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	if measurement == nil {
		return 0, errMeasurementRewrite
	}
	identifier := nextMeasurementID(measurement, entity)
	description := row.description()
	description.MeasurementId = &identifier
	list := &spinemodel.MeasurementDescriptionListDataType{
		MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{description},
	}
	if measurement.UpdateData(spinemodel.FunctionTypeMeasurementDescriptionListData, list, spinemodel.NewFilterTypePartial(), nil) != nil {
		return 0, errMeasurementRewrite
	}
	return identifier, nil
}

// nextMeasurementID is the next id above every description still stored and
// every id the publication cache still holds. The cache holds an id whose
// delete notify has not succeeded.
func nextMeasurementID(feature spineapi.FeatureLocalInterface, entity *publishedEntity) spinemodel.MeasurementIdType {
	var highest spinemodel.MeasurementIdType
	seen := false
	consider := func(id spinemodel.MeasurementIdType) {
		if !seen || id > highest {
			highest = id
			seen = true
		}
	}
	if list, err := spine.LocalFeatureDataCopyOfType[*spinemodel.MeasurementDescriptionListDataType](feature, spinemodel.FunctionTypeMeasurementDescriptionListData); err == nil && list != nil {
		for _, item := range list.MeasurementDescriptionData {
			if item.MeasurementId != nil {
				consider(*item.MeasurementId)
			}
		}
	}
	if entity != nil {
		for _, ids := range entity.rows {
			consider(ids.measurement)
		}
	}
	if !seen {
		return 0
	}
	return highest + 1
}

// restoreCachedMeasurement writes a description or parameter again when a
// failed delete removed it and the publication cache still holds its id.
func restoreCachedMeasurement(node *eebusfacade.OutputNode, address string, row wireRow, ids publishedIDs) error {
	local := chargerEntity(node, address)
	if local == nil {
		return errMeasurementRewrite
	}
	measurement := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	if measurement == nil {
		return errMeasurementRewrite
	}
	if !descriptionListed(measurement, ids.measurement) {
		description := row.description()
		identifier := ids.measurement
		description.MeasurementId = &identifier
		list := &spinemodel.MeasurementDescriptionListDataType{
			MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{description},
		}
		if measurement.UpdateData(spinemodel.FunctionTypeMeasurementDescriptionListData, list, spinemodel.NewFilterTypePartial(), nil) != nil {
			return errMeasurementRewrite
		}
	}
	electrical := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if electrical == nil {
		return errMeasurementRewrite
	}
	if parameterListed(electrical, ids.measurement) {
		return nil
	}
	parameter := row.parameter(ids.measurement)
	parameterID := ids.parameter
	parameter.ParameterId = &parameterID
	parameters := &spinemodel.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []spinemodel.ElectricalConnectionParameterDescriptionDataType{parameter},
	}
	if electrical.UpdateData(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters, spinemodel.NewFilterTypePartial(), nil) != nil {
		return errMeasurementRewrite
	}
	return nil
}

func descriptionListed(feature spineapi.FeatureLocalInterface, id spinemodel.MeasurementIdType) bool {
	list, err := spine.LocalFeatureDataCopyOfType[*spinemodel.MeasurementDescriptionListDataType](feature, spinemodel.FunctionTypeMeasurementDescriptionListData)
	if err != nil || list == nil {
		return false
	}
	for _, item := range list.MeasurementDescriptionData {
		if item.MeasurementId != nil && *item.MeasurementId == id {
			return true
		}
	}
	return false
}

func parameterListed(feature spineapi.FeatureLocalInterface, measurementID spinemodel.MeasurementIdType) bool {
	list, err := spine.LocalFeatureDataCopyOfType[*spinemodel.ElectricalConnectionParameterDescriptionListDataType](feature, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	if err != nil || list == nil {
		return false
	}
	for _, item := range list.ElectricalConnectionParameterDescriptionData {
		if item.MeasurementId != nil && *item.MeasurementId == measurementID {
			return true
		}
	}
	return false
}

func (row wireRow) description() spinemodel.MeasurementDescriptionDataType {
	return spinemodel.MeasurementDescriptionDataType{
		MeasurementType: spinePtr(row.measure),
		CommodityType:   spinePtr(spinemodel.CommodityTypeTypeElectricity),
		Unit:            spinePtr(row.unit),
		ScopeType:       spinePtr(row.scope),
	}
}

func (row wireRow) parameter(measurementID spinemodel.MeasurementIdType) spinemodel.ElectricalConnectionParameterDescriptionDataType {
	identifier := spinemodel.ElectricalConnectionIdType(electricalConnectionID)
	parameter := spinemodel.ElectricalConnectionParameterDescriptionDataType{
		ElectricalConnectionId: &identifier,
		MeasurementId:          &measurementID,
		VoltageType:            spinePtr(spinemodel.ElectricalConnectionVoltageTypeTypeAc),
	}
	if row.hasType {
		parameter.AcMeasurementType = spinePtr(row.acType)
	}
	if row.hasVariant {
		parameter.AcMeasurementVariant = spinePtr(row.variant)
	}
	if row.hasPhase {
		parameter.AcMeasuredPhases = spinePtr(row.phase)
	}
	if row.hasRef {
		parameter.AcMeasuredInReferenceTo = spinePtr(row.reference)
	}
	return parameter
}

func (row wireRow) measurementValue(identifier spinemodel.MeasurementIdType) spinemodel.MeasurementDataType {
	value := spinemodel.MeasurementDataType{
		MeasurementId: &identifier,
		ValueType:     spinePtr(spinemodel.MeasurementValueTypeTypeValue),
		Value:         spineScaled(row.number, row.scale),
	}
	if row.calculated {
		value.ValueSource = spinePtr(spinemodel.MeasurementValueSourceTypeCalculatedValue)
	}
	return value
}

func (row wireRow) clearSource() *spinemodel.MeasurementDataElementsType {
	if row.calculated {
		return nil
	}
	return &spinemodel.MeasurementDataElementsType{ValueSource: &spinemodel.ElementTagType{}}
}

func chargerRows(result Result) []wireRow {
	measured := distinctMeasurements(measurementRows(result))
	varied := variedMeasurementKeys(measured)
	var rows []wireRow
	if row, ok := totalReading(result); ok {
		rows = append(rows, row)
	}
	seen := map[string]struct{}{}
	for _, row := range rows {
		seen[row.key] = struct{}{}
	}
	ordinal := map[string]int{}
	for _, row := range measured {
		row.key = measurementKey(row, varied, ordinal)
		if _, dup := seen[row.key]; dup {
			continue
		}
		seen[row.key] = struct{}{}
		rows = append(rows, row)
	}
	return rows
}

// distinctMeasurements keeps one copy of each equal sample inside an identity.
// A repeated value beside a different value does not become its own row.
func distinctMeasurements(rows []wireRow) []wireRow {
	type sample struct {
		number int64
		scale  int8
	}
	seen := map[string]map[sample]struct{}{}
	kept := make([]wireRow, 0, len(rows))
	for _, row := range rows {
		key := identityKey(row)
		samples := seen[key]
		if samples == nil {
			samples = map[sample]struct{}{}
			seen[key] = samples
		}
		item := sample{number: row.number, scale: row.scale}
		if _, dup := samples[item]; dup {
			continue
		}
		samples[item] = struct{}{}
		kept = append(kept, row)
	}
	return kept
}

// measurementKey is scope, phase and connector. Number and scale stay out of
// that identity. The first reading of an identity keeps the bare key, including
// when a later cut adds a different value, so subscribers are not told to
// delete a measurement the cut still contains. Each further distinct reading
// takes the next ordinal. The connector is escaped so that ordinal cannot
// spell another connector. A tagged reading is a different identity and does
// not change the key of an untagged reading.
func measurementKey(row wireRow, varied map[string]struct{}, ordinal map[string]int) string {
	key := identityKey(row)
	if _, clash := varied[key]; !clash {
		return key
	}
	index := ordinal[key]
	ordinal[key] = index + 1
	if index == 0 {
		return key
	}
	return key + "/" + strconv.Itoa(index-1)
}

func identityKey(row wireRow) string {
	if row.connector == "" {
		return row.key
	}
	return row.key + "/connector/" + escapeConnector(row.connector)
}

// escapeConnector keeps '/' out of the connector so a value suffix cannot
// match a connector whose name is another connector plus that value.
func escapeConnector(value string) string {
	if !strings.ContainsAny(value, "%/") {
		return value
	}
	var encoded strings.Builder
	encoded.Grow(len(value))
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '%':
			encoded.WriteString("%25")
		case '/':
			encoded.WriteString("%2F")
		default:
			encoded.WriteByte(value[index])
		}
	}
	return encoded.String()
}

func measurementRows(result Result) []wireRow {
	rows := make([]wireRow, 0, len(result.Facts))
	for _, fact := range result.Facts {
		row, ok := measurementRow(fact, result.MissingElements)
		if !ok {
			continue
		}
		row.connector = fact.Connector
		rows = append(rows, row)
	}
	return rows
}

func variedMeasurementKeys(rows []wireRow) map[string]struct{} {
	type sample struct {
		number int64
		scale  int8
	}
	first := map[string]sample{}
	varied := map[string]struct{}{}
	for _, row := range rows {
		key := identityKey(row)
		previous, seen := first[key]
		if !seen {
			first[key] = sample{number: row.number, scale: row.scale}
			continue
		}
		if previous.number != row.number || previous.scale != row.scale {
			varied[key] = struct{}{}
		}
	}
	return varied
}

func totalReading(result Result) (wireRow, bool) {
	if row, ok := reportedTotal(result); ok {
		return row, true
	}
	return derivedTotal(result)
}

func reportedTotal(result Result) (wireRow, bool) {
	for _, fact := range result.Facts {
		if fact.Element != elementReportedTotal || listed(result.MissingElements, fact.Element) {
			continue
		}
		number, scale, ok := quantityScaled(fact, unitWatt)
		if !ok {
			continue
		}
		return powerTotal(number, scale, false), true
	}
	return wireRow{}, false
}

func derivedTotal(result Result) (wireRow, bool) {
	sum := result.MemberSum
	if sum == nil || sum.Withheld || sum.Unit != unitWatt {
		return wireRow{}, false
	}
	number, scale, ok := copyScaled(sum.Coefficient, sum.Exponent)
	if !ok {
		return wireRow{}, false
	}
	return powerTotal(number, scale, true), true
}

func powerTotal(number int64, scale int8, calculated bool) wireRow {
	row := wireRow{
		key:        string(spinemodel.ScopeTypeTypeACPowerTotal),
		scope:      spinemodel.ScopeTypeTypeACPowerTotal,
		measure:    spinemodel.MeasurementTypeTypePower,
		unit:       spinemodel.UnitOfMeasurementTypeW,
		acType:     spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal,
		hasType:    true,
		number:     number,
		scale:      scale,
		calculated: calculated,
	}
	return row
}

func measurementRow(fact quantityFact, missing []string) (wireRow, bool) {
	if listed(missing, fact.Element) || fact.Element == elementReportedTotal {
		return wireRow{}, false
	}
	switch fact.Element {
	case elementPhasePower:
		return phasePower(fact)
	case elementCurrent:
		return phaseCurrent(fact)
	case elementVoltage:
		return phaseVoltage(fact)
	case elementFrequency:
		return frequencyRow(fact)
	case elementLifetime:
		return energyRow(fact, spinemodel.ScopeTypeTypeACEnergyConsumed, false)
	case elementExported:
		return energyRow(fact, spinemodel.ScopeTypeTypeACEnergyProduced, true)
	default:
		return wireRow{}, false
	}
}

func phasePower(fact quantityFact) (wireRow, bool) {
	phase, ok := phaseName(fact.Phase)
	if !ok {
		return wireRow{}, false
	}
	number, scale, ok := quantityScaled(fact, unitWatt)
	if !ok {
		return wireRow{}, false
	}
	return phased(spinemodel.ScopeTypeTypeACPower, spinemodel.MeasurementTypeTypePower, spinemodel.UnitOfMeasurementTypeW, phase, true, spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal, true, number, scale), true
}

func phaseCurrent(fact quantityFact) (wireRow, bool) {
	phase, ok := phaseName(fact.Phase)
	if !ok {
		return wireRow{}, false
	}
	number, scale, ok := quantityScaled(fact, unitAmpere)
	if !ok {
		return wireRow{}, false
	}
	return phased(spinemodel.ScopeTypeTypeACCurrent, spinemodel.MeasurementTypeTypeCurrent, spinemodel.UnitOfMeasurementTypeA, phase, false, spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal, true, number, scale), true
}

func phaseVoltage(fact quantityFact) (wireRow, bool) {
	phase, ok := phaseName(fact.Phase)
	if !ok {
		return wireRow{}, false
	}
	number, scale, ok := quantityScaled(fact, unitVolt)
	if !ok {
		return wireRow{}, false
	}
	return phased(spinemodel.ScopeTypeTypeACVoltage, spinemodel.MeasurementTypeTypeVoltage, spinemodel.UnitOfMeasurementTypeV, phase, true, spinemodel.ElectricalConnectionAcMeasurementTypeTypeApparent, true, number, scale), true
}

func frequencyRow(fact quantityFact) (wireRow, bool) {
	number, scale, ok := quantityScaled(fact, unitHertz)
	if !ok {
		return wireRow{}, false
	}
	return wireRow{
		key:     string(spinemodel.ScopeTypeTypeACFrequency),
		scope:   spinemodel.ScopeTypeTypeACFrequency,
		measure: spinemodel.MeasurementTypeTypeFrequency,
		unit:    spinemodel.UnitOfMeasurementTypeHz,
		number:  number,
		scale:   scale,
	}, true
}

func energyRow(fact quantityFact, scope spinemodel.ScopeTypeType, produced bool) (wireRow, bool) {
	if fact.Kind != kindQuantity || fact.Unit != unitJoule {
		return wireRow{}, false
	}
	number, scale, ok := jouleToWattHour(fact.Coefficient, fact.Exponent, produced)
	if !ok {
		return wireRow{}, false
	}
	row := wireRow{
		key:     string(scope),
		scope:   scope,
		measure: spinemodel.MeasurementTypeTypeEnergy,
		unit:    spinemodel.UnitOfMeasurementTypeWh,
		acType:  spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal,
		hasType: true,
		number:  number,
		scale:   scale,
	}
	return row, true
}

func phased(scope spinemodel.ScopeTypeType, measure spinemodel.MeasurementTypeType, unit spinemodel.UnitOfMeasurementType, phase spinemodel.ElectricalConnectionPhaseNameType, neutral bool, acType spinemodel.ElectricalConnectionAcMeasurementTypeType, rms bool, number int64, scale int8) wireRow {
	row := wireRow{
		key:        string(scope) + "/" + string(phase),
		scope:      scope,
		measure:    measure,
		unit:       unit,
		phase:      phase,
		hasPhase:   true,
		acType:     acType,
		hasType:    true,
		hasVariant: rms,
		number:     number,
		scale:      scale,
	}
	if rms {
		row.variant = spinemodel.ElectricalConnectionMeasurandVariantTypeRms
	}
	if neutral {
		row.reference = spinemodel.ElectricalConnectionPhaseNameTypeNeutral
		row.hasRef = true
		row.key += "/neutral"
	}
	return row
}

type quantityFact = struct {
	Element     string
	Phase       string
	Connector   string
	Kind        string
	Coefficient string
	Exponent    int32
	Boolean     bool
	Text        string
	Symbol      string
	Unit        string
}

func quantityScaled(fact quantityFact, unit string) (int64, int8, bool) {
	if fact.Kind != kindQuantity || fact.Unit != unit {
		return 0, 0, false
	}
	return copyScaled(fact.Coefficient, fact.Exponent)
}

func phaseName(phase string) (spinemodel.ElectricalConnectionPhaseNameType, bool) {
	switch phaseLetter(phase) {
	case "a":
		return spinemodel.ElectricalConnectionPhaseNameTypeA, true
	case "b":
		return spinemodel.ElectricalConnectionPhaseNameTypeB, true
	case "c":
		return spinemodel.ElectricalConnectionPhaseNameTypeC, true
	default:
		return "", false
	}
}

// phaseLetter reads a phase letter, a slot segment /phase/<letter>, or a
// phase- token. An opaque resource id has none of those and stays unknown.
// The lens conversion supplies the letter from the phase resource slot.
func phaseLetter(phase string) string {
	switch phase {
	case "a", "b", "c":
		return phase
	}
	if index := strings.LastIndex(phase, "/phase/"); index >= 0 {
		return phase[index+len("/phase/"):]
	}
	const marker = "phase-"
	if index := strings.LastIndex(phase, marker); index >= 0 {
		return phase[index+len(marker):]
	}
	return ""
}

func fillsOperatingState(result Result) bool {
	if listed(admittedElements(result), elementState) {
		return true
	}
	_, ok := faultSymbol(result)
	return ok
}

func fillsTotal(result Result) bool {
	if _, reported := reportedTotal(result); reported {
		return true
	}
	_, derived := derivedTotal(result)
	return derived
}

func hasMeasurement(result Result) bool {
	if _, ok := reportedTotal(result); ok {
		return true
	}
	for _, fact := range result.Facts {
		if _, ok := measurementRow(fact, result.MissingElements); ok {
			return true
		}
	}
	return false
}

func totalLoss(result Result) []string {
	loss := []string{elementTotalPower}
	sum := result.MemberSum
	if sum == nil || !sum.Withheld {
		return loss
	}
	if sum.Reason != "" {
		loss = append(loss, sum.Reason)
	}
	loss = append(loss, "not included "+strconv.Itoa(sum.NotIncludedCount))
	for _, gap := range sum.Gaps {
		loss = append(loss, gap.Asset+" "+gap.Reason)
	}
	return loss
}

func faultSymbol(result Result) (string, bool) {
	for _, fact := range result.Facts {
		if fact.Element != elementFault || listed(result.MissingElements, fact.Element) {
			continue
		}
		if fact.Kind == kindSymbol && fact.Symbol != "" {
			return fact.Symbol, true
		}
	}
	return "", false
}

func commissioningState(result Result) (spinemodel.DeviceDiagnosisOperatingStateType, bool) {
	symbol, ok := faultSymbol(result)
	if !ok {
		return "", false
	}
	switch symbol {
	case symbolPresent, elementFault + "." + symbolPresent:
		return spinemodel.DeviceDiagnosisOperatingStateTypeFailure, true
	case symbolClear, elementFault + "." + symbolClear:
		return spinemodel.DeviceDiagnosisOperatingStateTypeNormalOperation, true
	default:
		return "", false
	}
}

func genericOperatingState(fault, readiness, charging string) (spinemodel.DeviceDiagnosisOperatingStateType, bool) {
	switch {
	case fault == symbolPresent:
		return spinemodel.DeviceDiagnosisOperatingStateTypeFailure, true
	case readiness == symbolNotReady:
		return spinemodel.DeviceDiagnosisOperatingStateTypeTemporarilyNotReady, true
	case charging == symbolCharging:
		return spinemodel.DeviceDiagnosisOperatingStateTypeNormalOperation, true
	case charging == symbolIdle:
		return spinemodel.DeviceDiagnosisOperatingStateTypeStandby, true
	default:
		return "", false
	}
}

func spinePtr[T any](value T) *T { return &value }

func spineScaled(number int64, scale int8) *spinemodel.ScaledNumberType {
	value := spinemodel.NumberType(number)
	step := spinemodel.ScaleType(scale)
	return &spinemodel.ScaledNumberType{Number: &value, Scale: &step}
}

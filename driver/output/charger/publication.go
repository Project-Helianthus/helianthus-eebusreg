package charger

import (
	"errors"
	"reflect"
	"sync"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

var errMeasurementRewrite = errors.New("measurement row")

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
	if err := declareMeasurementFunctions(node, address); err != nil {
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

func declareMeasurementFunctions(node *eebusfacade.OutputNode, address string) error {
	local := chargerEntity(node, address)
	if local == nil {
		return errMeasurementRewrite
	}
	measurement := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		return errMeasurementRewrite
	}
	measurement.AddFunctionType(spinemodel.FunctionTypeMeasurementDescriptionListData, true, false)
	measurement.AddFunctionType(spinemodel.FunctionTypeMeasurementListData, true, false)
	electrical.AddFunctionType(spinemodel.FunctionTypeElectricalConnectionDescriptionListData, true, false)
	electrical.AddFunctionType(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, true, false)
	return nil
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
		if publishMeasurementValue(node, address, row, ids.measurement) == nil {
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
	return publishDiagnosisState(node, address, &spinemodel.DeviceDiagnosisStateDataType{})
}

func publishDiagnosis(node *eebusfacade.OutputNode, address string, result Result) error {
	if err := registerChargerUseCase(node, address, commissioningSupport(node, address)); err != nil {
		return err
	}
	state := &spinemodel.DeviceDiagnosisStateDataType{}
	if operating, ok := commissioningState(result); ok {
		state.OperatingState = &operating
	}
	return publishDiagnosisState(node, address, state)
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
		releaseWhenStopped(node)
	}
	entity := byAddress[address]
	if entity == nil {
		entity = &publishedEntity{rows: map[string]publishedIDs{}}
		byAddress[address] = entity
	}
	return entity
}

func releaseWhenStopped(node *eebusfacade.OutputNode) {
	service := reflect.ValueOf(node).Elem().FieldByName("service")
	if !service.IsValid() || service.Kind() != reflect.Pointer || service.IsNil() {
		return
	}
	field := service.Elem().FieldByName("stop")
	if !field.IsValid() || field.Type() != reflect.TypeFor[chan struct{}]() {
		return
	}
	stop := *(*chan struct{})(unsafe.Pointer(field.UnsafeAddr()))
	if stop == nil {
		return
	}
	go func() {
		<-stop
		releaseRetired(node)
	}()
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
		parameterID, err := addChargerParameter(node, address, entity, row, measurementID)
		if err != nil {
			return err
		}
		ids = publishedIDs{measurement: measurementID, parameter: parameterID}
		entity.rows[row.key] = ids
	} else if err := restoreCachedMeasurement(node, address, row, ids); err != nil {
		return err
	}
	return publishMeasurementValue(node, address, row, ids.measurement)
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
	if writePartial(measurement, spinemodel.FunctionTypeMeasurementDescriptionListData, list) != nil {
		return 0, errMeasurementRewrite
	}
	return identifier, nil
}

// addChargerParameter stores a new parameter under an id that is still free.
// A failed delete has already dropped that parameter from the local list
// while the publication cache keeps the id, and the library allocator would
// hand that id to this row. Restoring the omitted row would then overwrite it.
func addChargerParameter(node *eebusfacade.OutputNode, address string, entity *publishedEntity, row wireRow, measurementID spinemodel.MeasurementIdType) (spinemodel.ElectricalConnectionParameterIdType, error) {
	local := chargerEntity(node, address)
	if local == nil {
		return 0, errMeasurementRewrite
	}
	electrical := local.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if electrical == nil {
		return 0, errMeasurementRewrite
	}
	identifier := nextParameterID(electrical, entity)
	parameter := row.parameter(measurementID)
	parameter.ParameterId = &identifier
	list := &spinemodel.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []spinemodel.ElectricalConnectionParameterDescriptionDataType{parameter},
	}
	if writePartial(electrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, list) != nil {
		return 0, errMeasurementRewrite
	}
	return identifier, nil
}

// nextParameterID is the next id above every parameter still stored and every
// id the publication cache still holds. The cache holds an id whose delete
// notify has not succeeded.
func nextParameterID(feature spineapi.FeatureLocalInterface, entity *publishedEntity) spinemodel.ElectricalConnectionParameterIdType {
	var highest spinemodel.ElectricalConnectionParameterIdType
	seen := false
	consider := func(id spinemodel.ElectricalConnectionParameterIdType) {
		if !seen || id > highest {
			highest = id
			seen = true
		}
	}
	if list, err := spine.LocalFeatureDataCopyOfType[*spinemodel.ElectricalConnectionParameterDescriptionListDataType](feature, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData); err == nil && list != nil {
		for _, item := range list.ElectricalConnectionParameterDescriptionData {
			if item.ParameterId != nil {
				consider(*item.ParameterId)
			}
		}
	}
	if entity != nil {
		for _, ids := range entity.rows {
			consider(ids.parameter)
		}
	}
	if !seen {
		return 0
	}
	return highest + 1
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
		if writePartial(measurement, spinemodel.FunctionTypeMeasurementDescriptionListData, list) != nil {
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
	if writePartial(electrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, parameters) != nil {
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

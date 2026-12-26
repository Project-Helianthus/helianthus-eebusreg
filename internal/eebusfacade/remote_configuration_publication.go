package eebusfacade

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	rows "github.com/Project-Helianthus/helianthus-eebusreg/driver/rows/inbound"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

// QualifiedConfigurationValue carries native source evidence to the owning driver.
type QualifiedConfigurationValue struct {
	Device      string
	Entity      []uint64
	EntityType  string
	Actor       string
	Feature     uint64
	Key         uint64
	Field       string
	Unit        string
	Generation  uint64
	ObservedAt  time.Time
	Carrier     string
	Coefficient int64
	Scale       int8
}

func (useCases *remoteUseCases) qualifiedReadings(observation runtimeGraphObservation) RemoteSourceNotice {
	session := observation.SessionIndex
	notice := RemoteSourceNotice{Kind: RemoteSourceQualifiedReadings, SKI: observation.RemoteSKI, Generation: session}
	if !observation.Paired || observation.SessionState != "connected" || session == 0 {
		return notice
	}
	notice.PairingLineage = observation.pairingLineage
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	remote := useCases.remotes[observation.RemoteSKI]
	if useCases.stopped || remote == nil || remote.deviceAddress == "" {
		return notice
	}
	notice.Configuration = remote.qualifiedConfiguration(session)
	notice.AggregateEnergy = append(remote.qualifiedAggregateEnergy(session), remote.qualifiedGridFeedIn(session)...)
	notice.BatterySOC = remote.qualifiedBatterySOC(session)
	notice.RoomSetpoints = useCases.qualifiedRoomSetpoints(observation.RemoteSKI, remote, session)
	notice.Commands = useCases.qualifiedInboundCommands(observation.RemoteSKI, remote, session)
	notice.Heating = useCases.qualifiedHeating(observation.RemoteSKI, remote, session)
	notice.Settings = useCases.qualifiedSettings(observation.RemoteSKI, remote, session)
	notice.Monitored = remote.qualifiedMonitored(session)
	notice.Manufacturer, notice.Serial = remote.statedIdentification(session)
	return notice
}

func (remote *remoteRetainedRemote) qualifiedGridFeedIn(session uint64) []QualifiedAggregateEnergy {
	var out []QualifiedAggregateEnergy
	const useCase = spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		announcement, ok := entity.announcements[useCase]
		if !isGridFeedInEntity(entity.entityType) || !ok || announcement.announced.session != session ||
			announcement.actor != spinemodel.UseCaseActorTypeGridConnectionPoint || !slices.Contains(announcement.scenarios, 3) {
			continue
		}
		for _, rule := range remoteUseCaseRules {
			if rule.useCase != useCase || rule.name != "energyFeedIn" {
				continue
			}
			matches := entity.matches(rule, announcement)
			if len(matches) != 1 {
				continue
			}
			match := matches[0]
			value := match.value
			if value.session != session || value.at.IsZero() || value.measurementFeature == nil {
				continue
			}
			featureID := *value.measurementFeature
			measurementID := spinemodel.MeasurementIdType(match.measurementID)
			number := entity.aggregate.measurements[featureID].number(rule, measurementID, value.number, session)
			if number == nil {
				continue
			}
			direction := AggregateDirection{
				Session: session, MeasurementFeature: uint64(featureID), MeasurementID: uint64(measurementID),
				Coefficient: int64(*number.Number), Scale: int8(remoteDeref(number.Scale)),
			}
			if !entity.aggregate.attachConnection(&direction, measurementID, session) || direction.PositiveDirection != "consume" {
				continue
			}
			out = append(out, QualifiedAggregateEnergy{
				Device: remote.deviceAddress, Entity: slices.Clone(entity.address), EntityType: entity.entityType,
				Actor: string(announcement.actor), Field: rule.name, Unit: rule.unit,
				ObservedAt: value.at, Carrier: value.source, Direction: direction,
			})
		}
	}
	return out
}

func (remote *remoteRetainedRemote) qualifiedConfiguration(session uint64) []QualifiedConfigurationValue {
	var out []QualifiedConfigurationValue
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		for _, rule := range remoteUseCaseRules {
			if rule.configKey != spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor {
				continue
			}
			announcement, ok := entity.announcements[rule.useCase]
			if !ok || announcement.actor != rule.actor || announcement.announced.session != session ||
				!slices.Contains(announcement.scenarios, rule.scenario) {
				continue
			}
			switch entity.entityType {
			case "GridConnectionPointOfPremises", "CEM":
			default:
				continue
			}
			values := entity.qualifiedConfigurationValues(rule, session)
			for index := range values {
				values[index].Device = remote.deviceAddress
			}
			out = append(out, values...)
		}
	}
	return out
}

func (entity *remoteRetainedEntity) qualifiedConfigurationValues(rule remoteUseCaseRule, session uint64) []QualifiedConfigurationValue {
	var out []QualifiedConfigurationValue
	for _, feature := range remoteSortedKeys(entity.configuration) {
		configuration := entity.configuration[feature]
		for _, id := range remoteSortedKeys(configuration.keyNames) {
			description := configuration.keyNames[id]
			stored, ok := configuration.values[id]
			value := stored.retained
			if !ok || description.name != rule.configKey || description.generation != session ||
				description.valueType != spinemodel.DeviceConfigurationKeyValueTypeTypeScaledNumber ||
				description.unit != spinemodel.UnitOfMeasurementTypepct || value.session != session || value.kind != RemoteMonitoringKindNumber {
				continue
			}
			out = append(out, QualifiedConfigurationValue{
				Entity: slices.Clone(entity.address), EntityType: entity.entityType, Actor: string(rule.actor), Feature: uint64(feature), Key: uint64(id),
				Field: rule.name, Unit: rule.unit, Generation: session, ObservedAt: value.at, Carrier: value.source,
				Coefficient: stored.coefficient, Scale: stored.scale,
			})
		}
	}
	return out
}

type remoteBatteryMeasurement struct {
	aggregateMeasurementFeature
	observed map[spinemodel.MeasurementIdType]remoteRetainedValue
}

type remoteBatterySOCSample struct {
	feature     spinemodel.AddressFeatureType
	measurement spinemodel.MeasurementIdType
	observed    remoteRetainedValue
	coefficient int64
	scale       int8
}

func (entity *remoteRetainedEntity) recordBatteryMeasurement(payload spineapi.EventPayload, value remoteRetainedValue) {
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || feature.Address() == nil || feature.Address().Feature == nil ||
		feature.Role() != spinemodel.RoleTypeServer || feature.Type() != spinemodel.FeatureTypeTypeMeasurement {
		return
	}
	switch payload.Function {
	case spinemodel.FunctionTypeMeasurementDescriptionListData, spinemodel.FunctionTypeMeasurementListData:
	default:
		return
	}
	id := *feature.Address().Feature
	current := entity.batterySOC[id]
	if current == nil {
		if entity.batterySOC == nil {
			entity.batterySOC = make(map[spinemodel.AddressFeatureType]*remoteBatteryMeasurement)
		}
		current = &remoteBatteryMeasurement{}
		entity.batterySOC[id] = current
	}
	switch payload.Function {
	case spinemodel.FunctionTypeMeasurementDescriptionListData:
		current.descriptions.retain(payload, value.session)
	case spinemodel.FunctionTypeMeasurementListData:
		if current.values.session != value.session || (payload.FilterPartial == nil && payload.FilterDelete == nil) {
			current.observed = make(map[spinemodel.MeasurementIdType]remoteRetainedValue)
		}
		current.values.retain(payload, value.session)
		data, ok := payload.Data.(*spinemodel.MeasurementListDataType)
		if !ok || data == nil {
			return
		}
		for _, row := range data.MeasurementData {
			if row.MeasurementId != nil && row.Value != nil {
				current.observed[*row.MeasurementId] = value
			}
		}
	}
}

func (remote *remoteRetainedRemote) qualifiedBatterySOC(session uint64) []QualifiedBatterySOC {
	var out []QualifiedBatterySOC
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		announcement := entity.announcements[batterySOCRule.useCase]
		if announcement.actor != batterySOCRule.actor || announcement.announced.session != session ||
			!slices.Contains(announcement.scenarios, batterySOCRule.scenario) {
			continue
		}
		for _, sample := range entity.batteryMeasurements(session) {
			percent, ok := new(big.Rat).SetString(fmt.Sprintf("%de%d", sample.coefficient, sample.scale))
			if !ok || percent.Sign() < 0 || percent.Cmp(big.NewRat(100, 1)) > 0 {
				continue
			}
			out = append(out, QualifiedBatterySOC{
				Device: remote.deviceAddress, Entity: slices.Clone(entity.address), Feature: uint64(sample.feature), Measurement: uint64(sample.measurement),
				Generation: session, ObservedAt: sample.observed.at, Carrier: sample.observed.source,
				Coefficient: sample.coefficient, Scale: sample.scale,
			})
		}
	}
	return out
}

func (entity *remoteRetainedEntity) batteryMeasurements(session uint64) []remoteBatterySOCSample {
	if entity.entityType != string(spinemodel.EntityTypeTypeBattery) || len(entity.address) == 0 {
		return nil
	}
	var out []remoteBatterySOCSample
	for _, feature := range remoteSortedKeys(entity.batterySOC) {
		measurement := entity.batterySOC[feature]
		descriptions, values := measurement.descriptions.current(session), measurement.values.current(session)
		if descriptions == nil || values == nil {
			continue
		}
		for _, row := range values.MeasurementData {
			if row.MeasurementId == nil || row.Value == nil || row.Value.Number == nil ||
				(row.ValueType != nil && *row.ValueType != spinemodel.MeasurementValueTypeTypeValue) ||
				(row.ValueState != nil && *row.ValueState != spinemodel.MeasurementValueStateTypeNormal) {
				continue
			}
			id := *row.MeasurementId
			seen := measurement.observed[id]
			if seen.session != session || seen.at.IsZero() || !batterySOCDescription(descriptions, id) {
				continue
			}
			out = append(out, remoteBatterySOCSample{
				feature: feature, measurement: id, observed: seen,
				coefficient: int64(*row.Value.Number), scale: int8(remoteDeref(row.Value.Scale)),
			})
		}
	}
	return out
}

func batterySOCDescription(descriptions *spinemodel.MeasurementDescriptionListDataType, id spinemodel.MeasurementIdType) bool {
	matched := false
	for _, row := range descriptions.MeasurementDescriptionData {
		if row.MeasurementId == nil || *row.MeasurementId != id {
			continue
		}
		if matched || remoteDeref(row.MeasurementType) != batterySOCRule.measurement ||
			remoteDeref(row.ScopeType) != batterySOCRule.scope || string(remoteDeref(row.Unit)) != batterySOCRule.unit {
			return false
		}
		matched = true
	}
	return matched
}

func (useCases *remoteUseCases) publishReadings(ski string, payload spineapi.EventPayload) {
	if useCases.publish == nil {
		return
	}
	switch payload.Data.(type) {
	case *spinemodel.LoadControlLimitDescriptionListDataType, *spinemodel.LoadControlLimitListDataType,
		*spinemodel.TimeSeriesDescriptionListDataType, *spinemodel.TimeSeriesListDataType:
		useCases.publish(useCases, ski)
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType, *spinemodel.DeviceConfigurationKeyValueListDataType,
		*spinemodel.NodeManagementUseCaseDataType, *spinemodel.SetpointDescriptionListDataType,
		*spinemodel.SetpointConstraintsListDataType, *spinemodel.SetpointListDataType,
		*spinemodel.HvacSystemFunctionSetpointRelationListDataType,
		*spinemodel.HvacSystemFunctionDescriptionListDataType, *spinemodel.HvacOperationModeDescriptionListDataType,
		*spinemodel.HvacSystemFunctionOperationModeRelationListDataType, *spinemodel.HvacSystemFunctionListDataType,
		*spinemodel.HvacOverrunDescriptionListDataType, *spinemodel.HvacOverrunListDataType, *spinemodel.DeviceClassificationUserDataType:
		useCases.publish(useCases, ski)
	case *spinemodel.DeviceClassificationManufacturerDataType:
		if deviceInformation(payload.Entity) || heatingDevice(payload.Device) || useCases.monitors(ski, payload.Entity) {
			useCases.publish(useCases, ski)
		}
	case *spinemodel.ElectricalConnectionPermittedValueSetListDataType, *spinemodel.ElectricalConnectionCharacteristicListDataType,
		*spinemodel.DeviceDiagnosisStateDataType, *spinemodel.IdentificationListDataType:
		if phaseLimitEntity(payload) || useCases.monitors(ski, payload.Entity) {
			useCases.publish(useCases, ski)
		}
	case *spinemodel.MeasurementDescriptionListDataType, *spinemodel.MeasurementListDataType,
		*spinemodel.ElectricalConnectionDescriptionListDataType, *spinemodel.ElectricalConnectionParameterDescriptionListDataType:
		if !isNilRawRuntimeValue(payload.Entity) {
			switch payload.Entity.EntityType() {
			case spinemodel.EntityTypeTypeDHWCircuit, spinemodel.EntityTypeTypeHvacRoom, spinemodel.EntityTypeTypeTemperatureSensor,
				spinemodel.EntityTypeTypeBatterySystem, spinemodel.EntityTypeTypePVSystem, spinemodel.EntityTypeTypeBattery,
				spinemodel.EntityTypeTypeGridConnectionPointOfPremises, spinemodel.EntityTypeTypeCEM,
				spinemodel.EntityTypeTypeEV, spinemodel.EntityTypeTypeEVSE:
				useCases.publish(useCases, ski)
			default:
				if useCases.monitors(ski, payload.Entity) {
					useCases.publish(useCases, ski)
				}
			}
		}
	}
}

func phaseLimitEntity(payload spineapi.EventPayload) bool {
	if payload.Function != spinemodel.FunctionTypeElectricalConnectionPermittedValueSetListData || isNilRawRuntimeValue(payload.Entity) {
		return false
	}
	entityType := payload.Entity.EntityType()
	return entityType == spinemodel.EntityTypeTypeEV || entityType == spinemodel.EntityTypeTypeEVSE
}

func (handler *runtimeServiceHandler) publishQualifiedReadings(useCases *remoteUseCases, ski string) {
	handler.qualifiedReadingsMu.Lock()
	defer handler.qualifiedReadingsMu.Unlock()
	for _, observation := range handler.remoteMonitoringObservations() {
		if observation.RemoteSKI != ski || !observation.Paired || observation.SessionState != "connected" || observation.SessionIndex == 0 {
			continue
		}
		useCases.requestInboundCommands(ski, observation.SessionIndex)
		handler.notifySource(useCases.qualifiedReadings(observation))
		return
	}
}

func (handler *runtimeServiceHandler) reconcileQualifiedReadingsTrust() {
	handler.qualifiedReadingsMu.Lock()
	defer handler.qualifiedReadingsMu.Unlock()
	handler.mu.Lock()
	useCases := handler.remoteUseCases
	handler.mu.Unlock()
	if useCases == nil {
		return
	}
	for _, observation := range handler.remoteMonitoringObservations() {
		if observation.SessionState != "connected" || observation.SessionIndex == 0 {
			continue
		}
		if observation.Paired {
			useCases.requestInboundCommands(observation.RemoteSKI, observation.SessionIndex)
		}
		notice := useCases.qualifiedReadings(observation)
		if !observation.Paired || notice.PairingLineage != ([32]byte{}) || len(notice.Configuration) != 0 || len(notice.AggregateEnergy) != 0 || len(notice.BatterySOC) != 0 ||
			len(notice.RoomSetpoints) != 0 || len(notice.Commands) != 0 || len(notice.Heating) != 0 ||
			len(notice.Monitored.Entities) != 0 {
			handler.notifySource(notice)
		}
	}
}

// QualifiedInboundCommand ties one setting to its addressed native function and selector.
type QualifiedInboundCommand struct {
	Device     string
	Entity     []uint64
	EntityType string
	Connector  []uint64
	Operation  string
	Feature    string
	Phase      string
	Series     uint64
	Observed   int64
	Slot       *uint64
	Current    *semreg.Quantity
	Minimum    *semreg.Quantity
	Maximum    *semreg.Quantity
	Execute    func(context.Context, []semreg.TypedField) (bool, *uint)
}

// WithInboundCommands carries the qualified commands for a single managed publication.
func WithInboundCommands(ctx context.Context, ski string, generation uint64, commands []QualifiedInboundCommand, settings ...QualifiedSetting) context.Context {
	if len(commands) == 0 && len(settings) == 0 {
		return ctx
	}
	return inboundCommandContext{Context: ctx, ski: ski, generation: generation, commands: commands, settings: settings}
}

type inboundCommandContext struct {
	context.Context
	ski        string
	generation uint64
	commands   []QualifiedInboundCommand
	settings   []QualifiedSetting
}

func (c inboundCommandContext) VisitInboundSettings(ski, device string, generation uint64, visit func(
	operation, field string, entity []uint64, modes []string, minimum, maximum, step string,
	execute func(context.Context, string) (bool, *uint)),
) {
	if c.ski != ski || c.generation != generation {
		return
	}
	for _, setting := range c.settings {
		if setting.Device == device {
			visit(setting.Operation, setting.Field, setting.Entity, setting.Modes, setting.Minimum, setting.Maximum, setting.Step, setting.Execute)
		}
	}
}

func (c inboundCommandContext) VisitInboundCommands(ski, device string, generation uint64, visit func(
	operation, feature string, entity, connector []uint64, phase string, series uint64, slot *uint64, observed int64,
	current, minimum, maximum *semreg.Quantity, execute func(context.Context, []semreg.TypedField) (bool, *uint)),
) {
	if c.ski != ski || c.generation != generation {
		return
	}
	for _, command := range c.commands {
		if command.Device == device {
			visit(command.Operation, command.Feature, command.Entity, command.Connector, command.Phase, command.Series, command.Slot, command.Observed, command.Current, command.Minimum, command.Maximum, command.Execute)
		}
	}
}

const (
	inboundAllocation     = "evse.operation.set_allocated_current_phase"
	inboundRecommendation = "evse.operation.set_recommended_current_phase"
	inboundSeries         = "energy.operation.modify_series_slot"
	inboundCurve          = "evse.operation.change_vehicle_power_curve"
	inboundParameters     = spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData
	inboundPermitted      = spinemodel.FunctionTypeElectricalConnectionPermittedValueSetListData
)

var inboundCommandCases = []struct {
	operation, argument semreg.DefinitionID
	useCase             spinemodel.UseCaseNameType
}{
	{inboundAllocation, "evse.limit.allocated_current_phase", spinemodel.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment},
	{inboundRecommendation, "evse.limit.recommended_current_phase", spinemodel.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging},
	{inboundSeries, "energy.series.slot_power_maximum", spinemodel.UseCaseNameTypeCoordinatedEVCharging},
}

type inboundCommandObservation struct {
	generation uint64
	feature    spineapi.FeatureRemoteInterface
	data       any
	observed   int64
}

type inboundCommandRequest struct {
	generation uint64
	feature    spineapi.FeatureRemoteInterface
	counter    spinemodel.MsgCounterType
	bound      bool
}

func (useCases *remoteUseCases) recordInboundCommand(ski string, payload spineapi.EventPayload) {
	feature := payload.Feature
	if isNilRawRuntimeValue(feature) || feature.Address() == nil || feature.Role() != spinemodel.RoleTypeServer ||
		!sameRawRuntimeValue(payload.Device.FeatureByAddress(feature.Address()), feature) {
		return
	}
	switch payload.Function {
	case spinemodel.FunctionTypeLoadControlLimitDescriptionListData, spinemodel.FunctionTypeLoadControlLimitListData:
		if feature.Type() != spinemodel.FeatureTypeTypeLoadControl {
			return
		}
	case spinemodel.FunctionTypeTimeSeriesDescriptionListData, spinemodel.FunctionTypeTimeSeriesListData:
		if feature.Type() != spinemodel.FeatureTypeTypeTimeSeries {
			return
		}
	case inboundParameters, inboundPermitted:
		if feature.Type() != spinemodel.FeatureTypeTypeElectricalConnection {
			return
		}
	default:
		return
	}
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	generation, connected := useCases.session(ski)
	if useCases.stopped || !connected || generation == 0 {
		return
	}
	request := useCases.commandRequests[ski][feature.Address().String()]
	if request.generation != generation || !sameRawRuntimeValue(request.feature, feature) {
		return
	}
	if useCases.commandData == nil {
		useCases.commandData = make(map[string]map[string]inboundCommandObservation)
	}
	data := useCases.commandData[ski]
	if data == nil {
		data = make(map[string]inboundCommandObservation)
		useCases.commandData[ski] = data
	}
	key := inboundObservationKey(feature, payload.Function)
	prior := data[key]
	if payload.FilterPartial != nil || payload.FilterDelete != nil || remoteDeref(payload.CmdClassifier) != spinemodel.CmdClassifierTypeReply {
		if prior.generation != generation || !sameRawRuntimeValue(prior.feature, feature) {
			return
		}
		// The stack has merged the delta into the addressed feature before publishing the event.
		payload.Data = feature.DataCopy(payload.Function)
	}
	data[key] = inboundCommandObservation{generation, feature, payload.Data, useCases.now().UnixNano()}
}

func inboundObservationKey(feature spineapi.FeatureRemoteInterface, function spinemodel.FunctionType) string {
	return feature.Address().String() + "/" + string(function)
}

func (useCases *remoteUseCases) inboundData(ski string, generation uint64, feature spineapi.FeatureRemoteInterface, function spinemodel.FunctionType) any {
	if isNilRawRuntimeValue(feature) || feature.Address() == nil {
		return nil
	}
	observation := useCases.commandData[ski][inboundObservationKey(feature, function)]
	if observation.generation != generation || !sameRawRuntimeValue(observation.feature, feature) {
		return nil
	}
	return observation.data
}

type inboundCommandFeature struct {
	row       rows.CommandRow
	operation string
	entity    *remoteRetainedEntity
	server    spineapi.FeatureRemoteInterface
	circuit   spineapi.FeatureRemoteInterface
	connector []uint64
}

func (useCases *remoteUseCases) inboundFeatures(ski string, remote *remoteRetainedRemote, generation uint64) []inboundCommandFeature {
	if remote == nil || isNilRawRuntimeValue(useCases.local) {
		return nil
	}
	device := useCases.local.RemoteDeviceForSki(ski)
	if isNilRawRuntimeValue(device) || device.Address() == nil || string(*device.Address()) != remote.deviceAddress {
		return nil
	}
	var out []inboundCommandFeature
	for _, key := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[key]
		address := make([]spinemodel.AddressEntityType, len(entity.address))
		for i, part := range entity.address {
			address[i] = spinemodel.AddressEntityType(part)
		}
		current := device.Entity(address)
		if isNilRawRuntimeValue(current) || (current.EntityType() != spinemodel.EntityTypeTypeEV && current.EntityType() != spinemodel.EntityTypeTypeEVSE) {
			continue
		}
		connector := current
		if current.EntityType() == spinemodel.EntityTypeTypeEV {
			connector = inboundConnector(device, address)
		}
		if isNilRawRuntimeValue(connector) || connector.Address() == nil {
			continue
		}
		connectorAddress, _ := remoteEntityKey(connector.Address().Entity)
		for _, candidate := range inboundCommandCases {
			announcement := entity.announcements[candidate.useCase]
			if announcement.announced.session != generation || string(announcement.actor) != string(current.EntityType()) {
				continue
			}
			row, ok := rows.SelectCommand(candidate.operation, true, candidate.useCase, announcement.scenarios, candidate.argument)
			if !ok {
				continue
			}
			server := uniqueInboundServer(current, row.Feature)
			if isNilRawRuntimeValue(server) || server.Address() == nil || server.Address().Feature == nil || server.Address().Device == nil {
				continue
			}
			access := server.Operations()[row.Function]
			if access == nil || !access.Read() || !access.WritePartial() || !roomSetpointReadable(server, row.Description) {
				continue
			}
			circuit := uniqueInboundServer(current, spinemodel.FeatureTypeTypeElectricalConnection)
			if row.Feature == spinemodel.FeatureTypeTypeLoadControl &&
				(isNilRawRuntimeValue(circuit) || !roomSetpointReadable(circuit, inboundParameters)) {
				continue
			}
			out = append(out, inboundCommandFeature{row, string(candidate.operation), entity, server, circuit, connectorAddress})
		}
	}
	return out
}

func inboundConnector(device spineapi.DeviceRemoteInterface, address []spinemodel.AddressEntityType) spineapi.EntityRemoteInterface {
	for length := len(address) - 1; length > 0; length-- {
		parent := device.Entity(address[:length])
		if !isNilRawRuntimeValue(parent) && parent.EntityType() == spinemodel.EntityTypeTypeEVSE {
			return parent
		}
	}
	var found spineapi.EntityRemoteInterface
	for _, entity := range device.Entities() {
		if isNilRawRuntimeValue(entity) || entity.EntityType() != spinemodel.EntityTypeTypeEVSE {
			continue
		}
		if found != nil {
			return nil
		}
		found = entity
	}
	return found
}

func uniqueInboundServer(entity spineapi.EntityRemoteInterface, kind spinemodel.FeatureTypeType) (found spineapi.FeatureRemoteInterface) {
	for _, feature := range entity.Features() {
		if isNilRawRuntimeValue(feature) || feature.Role() != spinemodel.RoleTypeServer || feature.Type() != kind {
			continue
		}
		if found != nil {
			return nil
		}
		found = feature
	}
	return found
}

func (useCases *remoteUseCases) requestInboundCommands(ski string, generation uint64) {
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	if useCases.stopped {
		return
	}
	current, connected := useCases.session(ski)
	if !connected || current != generation {
		return
	}
	features := useCases.inboundFeatures(ski, useCases.remotes[ski], generation)
	servers := useCases.settingServers(ski, useCases.remotes[ski])
	if len(features) == 0 && len(servers) == 0 {
		return
	}
	if useCases.commandRequests == nil {
		useCases.commandRequests = make(map[string]map[string]inboundCommandRequest)
	}
	requests := useCases.commandRequests[ski]
	if requests == nil {
		requests = make(map[string]inboundCommandRequest)
		useCases.commandRequests[ski] = requests
	}
	request := func(feature spineapi.FeatureRemoteInterface, bind bool, functions ...spinemodel.FunctionType) {
		key := feature.Address().String()
		prior := requests[key]
		if prior.generation == generation && sameRawRuntimeValue(prior.feature, feature) {
			return
		}
		client, added := remoteSubscriptionClient(useCases.local, feature.Type(), true)
		if isNilRawRuntimeValue(client) {
			return
		}
		if added {
			announceRemoteSubscriptionClients(useCases.local)
		}
		request := inboundCommandRequest{generation: generation, feature: feature}
		if bind {
			management := useCases.local.NodeManagement()
			if isNilRawRuntimeValue(management) {
				return
			}
			if !useCases.commandResults {
				management.AddResultCallback(useCases.noteInboundBinding)
				useCases.commandResults = true
			}
			counter, err := client.BindToRemote(feature.Address())
			if err != nil || counter == nil {
				return
			}
			request.counter = *counter
		}
		requests[key] = request
		for _, function := range functions {
			_, _ = client.RequestRemoteData(function, nil, nil, feature)
		}
	}
	for _, selection := range features {
		request(selection.server, true, selection.row.Description, selection.row.Function)
		if selection.row.Feature == spinemodel.FeatureTypeTypeLoadControl {
			functions := []spinemodel.FunctionType{inboundParameters}
			if roomSetpointReadable(selection.circuit, inboundPermitted) {
				functions = append(functions, inboundPermitted)
			}
			request(selection.circuit, false, functions...)
		}
	}
	for _, server := range servers {
		request(server, true)
	}
}

func (useCases *remoteUseCases) noteInboundBinding(message spineapi.ResponseMessage) {
	result, ok := message.Data.(*spinemodel.ResultDataType)
	if !ok || result == nil || result.ErrorNumber == nil || *result.ErrorNumber != spinemodel.ErrorNumberTypeNoError ||
		isNilRawRuntimeValue(message.DeviceRemote) {
		return
	}
	ski := message.DeviceRemote.Ski()
	useCases.mu.Lock()
	generation, connected := useCases.session(ski)
	changed := false
	if !useCases.stopped && connected && sameRuntimeRemoteDevice(useCases.local.RemoteDeviceForSki(ski), message.DeviceRemote) {
		for key, request := range useCases.commandRequests[ski] {
			if request.generation == generation && request.counter != 0 && request.counter == message.MsgCounterReference &&
				!request.bound && sameRawRuntimeValue(request.feature.Device(), message.DeviceRemote) {
				request.bound = true
				useCases.commandRequests[ski][key] = request
				changed = true
				break
			}
		}
	}
	useCases.mu.Unlock()
	if changed && useCases.publish != nil {
		useCases.publish(useCases, ski)
	}
}

func (useCases *remoteUseCases) HandleEvent(payload spineapi.EventPayload) {
	if payload.EventType == spineapi.EventTypeEntityChange && payload.ChangeType == spineapi.ElementChangeRemove {
		useCases.entityRemoved(payload)
		return
	}
	if payload.EventType == spineapi.EventTypeEntityChange && !isNilRawRuntimeValue(payload.Entity) &&
		heatingEntityType(payload.Entity.EntityType()) && useCases.publish != nil && useCases.owns(payload) {
		useCases.publish(useCases, strings.ToLower(strings.TrimSpace(payload.Ski)))
	}
	if payload.EventType != spineapi.EventTypeDataChange || payload.CmdClassifier == nil {
		return
	}
	source := ""
	switch *payload.CmdClassifier {
	case spinemodel.CmdClassifierTypeReply:
		source = RemoteMonitoringSourceReply
	case spinemodel.CmdClassifierTypeNotify:
		source = RemoteMonitoringSourceNotify
	default:
		return
	}
	useCases.mu.Lock()
	stopped := useCases.stopped
	useCases.mu.Unlock()
	if stopped || !useCases.owns(payload) {
		return
	}
	ski := strings.ToLower(strings.TrimSpace(payload.Ski))
	if useCases.revoked != nil && useCases.revoked(ski) {
		useCases.mu.Lock()
		delete(useCases.remotes, ski)
		useCases.mu.Unlock()
		return
	}
	entities, connected := useCases.record(ski, payload, source)
	if !connected {
		return
	}
	for _, entity := range entities {
		useCases.requestCharacteristics(entity)
	}
	useCases.recordInboundCommand(ski, payload)
	useCases.publishReadings(ski, payload)
}

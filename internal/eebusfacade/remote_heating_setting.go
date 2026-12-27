package eebusfacade

import (
	"context"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

// QualifiedSetting carries the native address, reported constraints, and write callback for a heating setting.
type QualifiedSetting struct {
	Device    string
	Entity    []uint64
	Operation string
	Field     string
	Modes     []string
	Minimum   string
	Maximum   string
	Step      string
	Execute   func(context.Context, string) (bool, *uint)
}

const (
	settingHotWaterTemperature = "thermal.operation.set_dhw_temperature"
	settingHotWaterMode        = "thermal.operation.set_dhw_mode"
	settingOneTimeHotWater     = "thermal.operation.set_overrun_one_time_dhw"
	settingZoneTemperature     = "thermal.operation.set_temperature"
	settingZoneMode            = "thermal.operation.set_zone_mode"
	settingRoomMode            = "thermal.room.operation_set_zone_mode"
)

type settingTarget struct {
	QualifiedSetting
	server   spineapi.FeatureRemoteInterface
	readback []model.FunctionType
	write    func(string) (model.CmdType, bool)
}

type writeResultKey struct {
	ski     string
	counter model.MsgCounterType
}

func partialWritable(feature spineapi.FeatureRemoteInterface, function model.FunctionType) bool {
	access := feature.Operations()[function]
	return access != nil && access.WritePartial()
}

func partialCommand(function model.FunctionType) model.CmdType {
	return model.CmdType{Function: &function, Filter: []model.FilterType{*model.NewFilterTypePartial()}}
}

func settingNumber(text string) (*model.ScaledNumberType, bool) {
	coefficient, exponent, found := strings.Cut(text, "e")
	number, numberErr := strconv.ParseInt(coefficient, 10, 64)
	scale, scaleErr := strconv.ParseInt(exponent, 10, 8)
	if !found || numberErr != nil || scaleErr != nil {
		return nil, false
	}
	native, nativeScale := model.NumberType(number), model.ScaleType(scale)
	return &model.ScaledNumberType{Number: &native, Scale: &nativeScale}, true
}

func (useCases *remoteUseCases) boundClient(ski string, generation uint64, server spineapi.FeatureRemoteInterface) (spineapi.FeatureLocalInterface, bool) {
	client, _ := remoteSubscriptionClient(useCases.local, server.Type(), false)
	binding := useCases.commandRequests[ski][server.Address().String()]
	if binding.generation != generation || !binding.bound || !sameRawRuntimeValue(binding.feature, server) ||
		isNilRawRuntimeValue(client) || !client.HasBindingToRemote(server.Address()) {
		return nil, false
	}
	return client, true
}

func (useCases *remoteUseCases) settingServers(ski string, remote *remoteRetainedRemote) []spineapi.FeatureRemoteInterface {
	if remote == nil || isNilRawRuntimeValue(useCases.local) {
		return nil
	}
	device := useCases.local.RemoteDeviceForSki(ski)
	if isNilRawRuntimeValue(device) || device.Address() == nil || string(*device.Address()) != remote.deviceAddress {
		return nil
	}
	var out []spineapi.FeatureRemoteInterface
	for _, entity := range device.Entities() {
		if isNilRawRuntimeValue(entity) || (entity.EntityType() != model.EntityTypeTypeDHWCircuit && entity.EntityType() != model.EntityTypeTypeHvacRoom) {
			continue
		}
		for _, kind := range []model.FeatureTypeType{model.FeatureTypeTypeSetpoint, model.FeatureTypeTypeHvac} {
			server := uniqueInboundServer(entity, kind)
			if isNilRawRuntimeValue(server) || server.Address() == nil || server.Address().Feature == nil || server.Address().Device == nil {
				continue
			}
			if partialWritable(server, model.FunctionTypeSetpointListData) || partialWritable(server, model.FunctionTypeHvacSystemFunctionListData) ||
				partialWritable(server, model.FunctionTypeHvacOverrunListData) {
				out = append(out, server)
			}
		}
	}
	return out
}

type settingQualification struct {
	heatingQualification
	useCases *remoteUseCases
	ski      string
	targets  []settingTarget
}

func (useCases *remoteUseCases) settingTargets(ski string, remote *remoteRetainedRemote, session uint64) []settingTarget {
	if remote == nil || isNilRawRuntimeValue(useCases.local) {
		return nil
	}
	device := useCases.local.RemoteDeviceForSki(ski)
	if isNilRawRuntimeValue(device) || device.Address() == nil || string(*device.Address()) != remote.deviceAddress {
		return nil
	}
	entities := heatingEntities(device)
	qualification := &settingQualification{heatingQualification: heatingQualification{remote: remote, session: session}, useCases: useCases, ski: ski}
	if circuits := entities[model.EntityTypeTypeDHWCircuit]; len(circuits) == 1 {
		qualification.hotWaterTemperature(circuits[0])
		qualification.mode(circuits[0], circuits[0], model.HvacSystemFunctionTypeTypeDhw, "dhw_mode", settingHotWaterMode)
		qualification.oneTimeHotWater(circuits[0])
	}
	zones, rooms := entities[model.EntityTypeTypeHeatingZone], entities[model.EntityTypeTypeHvacRoom]
	for _, room := range rooms {
		qualification.mode(room, room, model.HvacSystemFunctionTypeTypeHeating, "room_mode", settingRoomMode)
	}
	for _, zone := range zones {
		room, ok := heatingRoomForZone(zone, zones, rooms)
		if !ok && len(zones) == 1 && len(rooms) == 1 && flatHeatingEntities(zones) && flatHeatingEntities(rooms) {
			room, ok = rooms[0], true
		}
		if ok {
			qualification.mode(zone, room, model.HvacSystemFunctionTypeTypeHeating, "zone_mode", settingZoneMode)
			qualification.zoneTemperature(zone, room)
		}
	}
	return qualification.targets
}

func (qualification *settingQualification) offer(
	published spineapi.EntityRemoteInterface, server spineapi.FeatureRemoteInterface, target settingTarget,
) {
	if _, bound := qualification.useCases.boundClient(qualification.ski, qualification.session, server); !bound {
		return
	}
	address, _ := remoteEntityKey(published.Address().Entity)
	if published.EntityType() == model.EntityTypeTypeDHWCircuit && target.Operation == settingOneTimeHotWater {
		address = nil
	}
	target.Device, target.Entity, target.server = qualification.remote.deviceAddress, address, server
	qualification.targets = append(qualification.targets, target)
}

func (qualification *settingQualification) hotWaterTemperature(circuit spineapi.EntityRemoteInterface) {
	stored, id, value, ok := qualification.hotWaterScalar(circuit)
	if !ok || !remoteDeref(value.IsSetpointChangeable) || !partialWritable(stored.feature, model.FunctionTypeSetpointListData) {
		return
	}
	target := settingTarget{
		QualifiedSetting: QualifiedSetting{Operation: settingHotWaterTemperature, Field: "dhw_temperature_setpoint"},
		readback:         []model.FunctionType{model.FunctionTypeSetpointListData},
		write:            setpointWrite(id),
	}
	if roomSetpointReadable(stored.feature, model.FunctionTypeSetpointConstraintsListData) {
		constraints := stored.constraints.current(qualification.session)
		if constraints == nil || !target.limit(constraints.SetpointConstraintsData, id) {
			return
		}
	}
	qualification.offer(circuit, stored.feature, target)
}

func (target *settingTarget) limit(constraints []model.SetpointConstraintsDataType, id model.SetpointIdType) bool {
	matched := false
	for _, row := range constraints {
		if row.SetpointId == nil || *row.SetpointId != id {
			continue
		}
		if matched {
			return false
		}
		matched = true
		for _, bound := range []struct {
			native *model.ScaledNumberType
			text   *string
		}{{row.SetpointRangeMin, &target.Minimum}, {row.SetpointRangeMax, &target.Maximum}, {row.SetpointStepSize, &target.Step}} {
			if bound.native != nil && bound.native.Number != nil {
				*bound.text = heatingNumber(nativeSetpointNumber(bound.native))
			}
		}
	}
	return true
}

func setpointWrite(id model.SetpointIdType) func(string) (model.CmdType, bool) {
	return func(text string) (model.CmdType, bool) {
		number, ok := settingNumber(text)
		if !ok {
			return model.CmdType{}, false
		}
		command := partialCommand(model.FunctionTypeSetpointListData)
		command.SetpointListData = &model.SetpointListDataType{SetpointData: []model.SetpointDataType{{SetpointId: &id, Value: number}}}
		return command, true
	}
}

func (qualification *settingQualification) zoneTemperature(zone, room spineapi.EntityRemoteInterface) {
	retained := qualification.retained(room)
	if retained == nil {
		return
	}
	value, ok := retained.qualifiedRoomSetpoint(room.Features(), qualification.session)
	if !ok {
		return
	}
	stored := retained.roomSetpoints[model.AddressFeatureType(value.Feature)]
	id := model.SetpointIdType(value.Selector)
	if stored == nil || !stored.valueWriteEvidence || !partialWritable(stored.feature, model.FunctionTypeSetpointListData) {
		return
	}
	values := stored.values.DataCopy()
	if values == nil {
		return
	}
	row, ok := onlyRow(values.SetpointData, func(row model.SetpointDataType) bool {
		return row.SetpointId != nil && *row.SetpointId == id
	})
	if !ok || !remoteDeref(row.IsSetpointChangeable) {
		return
	}
	target := settingTarget{
		QualifiedSetting: QualifiedSetting{Operation: settingZoneTemperature, Field: "temperature_setpoint"},
		readback:         []model.FunctionType{model.FunctionTypeSetpointListData},
		write:            setpointWrite(id),
	}
	if roomSetpointReadable(stored.feature, model.FunctionTypeSetpointConstraintsListData) {
		constraints := stored.constraints.DataCopy()
		if constraints == nil || stored.constraintsUncertain || stored.uncertainLimits[id] || !target.limit(constraints.SetpointConstraintsData, id) {
			return
		}
	}
	qualification.offer(zone, stored.feature, target)
}

func (qualification *settingQualification) mode(
	published, origin spineapi.EntityRemoteInterface, functionType model.HvacSystemFunctionTypeType, field, operation string,
) {
	stored, id, state, ok := qualification.systemFunctionState(origin, functionType)
	if !ok || !remoteDeref(state.IsOperationModeIdChangeable) || !partialWritable(stored.feature, model.FunctionTypeHvacSystemFunctionListData) {
		return
	}
	modes := stored.listedModes(qualification.session, id)
	if len(modes) == 0 {
		return
	}
	target := settingTarget{
		QualifiedSetting: QualifiedSetting{Operation: operation, Field: field},
		readback:         []model.FunctionType{model.FunctionTypeHvacSystemFunctionListData},
		write: func(token string) (model.CmdType, bool) {
			mode, listed := modes[token]
			if !listed {
				return model.CmdType{}, false
			}
			command := partialCommand(model.FunctionTypeHvacSystemFunctionListData)
			command.HvacSystemFunctionListData = &model.HvacSystemFunctionListDataType{
				HvacSystemFunctionData: []model.HvacSystemFunctionDataType{{SystemFunctionId: &id, CurrentOperationModeId: &mode}},
			}
			return command, true
		},
	}
	for token := range modes {
		target.Modes = append(target.Modes, token)
	}
	slices.Sort(target.Modes)
	qualification.offer(published, stored.feature, target)
}

func (stored *remoteHeatingFeature) listedModes(session uint64, function model.HvacSystemFunctionIdType) map[string]model.HvacOperationModeIdType {
	modes, relations := stored.modes.current(session), stored.relations.current(session)
	if modes == nil || relations == nil {
		return nil
	}
	relation, ok := onlyRow(relations.HvacSystemFunctionOperationModeRelationData,
		func(row model.HvacSystemFunctionOperationModeRelationDataType) bool {
			return row.SystemFunctionId != nil && *row.SystemFunctionId == function
		})
	if !ok {
		return nil
	}
	listed, seen := map[string]model.HvacOperationModeIdType{}, map[string]int{}
	for _, mode := range relation.OperationModeId {
		if token := stored.operationMode(session, function, mode); token != "" {
			listed[token] = mode
			seen[token]++
		}
	}
	for token, count := range seen {
		if count != 1 {
			delete(listed, token)
		}
	}
	return listed
}

func (qualification *settingQualification) oneTimeHotWater(circuit spineapi.EntityRemoteInterface) {
	stored, function, _, ok := qualification.systemFunctionState(circuit, model.HvacSystemFunctionTypeTypeDhw)
	if !ok || !partialWritable(stored.feature, model.FunctionTypeHvacOverrunListData) ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeHvacOverrunDescriptionListData) ||
		!roomSetpointReadable(stored.feature, model.FunctionTypeHvacOverrunListData) {
		return
	}
	descriptions, states := stored.overruns.current(qualification.session), stored.overrunStates.current(qualification.session)
	if descriptions == nil || states == nil {
		return
	}
	description, ok := onlyRow(descriptions.HvacOverrunDescriptionData, func(row model.HvacOverrunDescriptionDataType) bool {
		return remoteDeref(row.OverrunType) == model.HvacOverrunTypeTypeOneTimeDhw && slices.Contains(row.AffectedSystemFunctionId, function)
	})
	if !ok || description.OverrunId == nil {
		return
	}
	id := *description.OverrunId
	state, ok := onlyRow(states.HvacOverrunData, func(row model.HvacOverrunDataType) bool {
		return row.OverrunId != nil && *row.OverrunId == id
	})
	if !ok || !remoteDeref(state.IsOverrunStatusChangeable) {
		return
	}
	qualification.offer(circuit, stored.feature, settingTarget{
		QualifiedSetting: QualifiedSetting{Operation: settingOneTimeHotWater, Field: "one_time_dhw"},
		readback:         []model.FunctionType{model.FunctionTypeHvacOverrunListData, model.FunctionTypeHvacSystemFunctionListData},
		write: func(token string) (model.CmdType, bool) {
			status := model.HvacOverrunStatusType(token)
			if status != model.HvacOverrunStatusTypeActive && status != model.HvacOverrunStatusTypeInactive {
				return model.CmdType{}, false
			}
			command := partialCommand(model.FunctionTypeHvacOverrunListData)
			command.HvacOverrunListData = &model.HvacOverrunListDataType{
				HvacOverrunData: []model.HvacOverrunDataType{{OverrunId: &id, OverrunStatus: &status}},
			}
			return command, true
		},
	})
}

func (useCases *remoteUseCases) qualifiedSettings(ski string, remote *remoteRetainedRemote, generation uint64) []QualifiedSetting {
	var out []QualifiedSetting
	for _, target := range useCases.settingTargets(ski, remote, generation) {
		target := target
		setting := target.QualifiedSetting
		setting.Execute = func(ctx context.Context, value string) (bool, *uint) {
			return useCases.executeSetting(ctx, ski, generation, target, value)
		}
		out = append(out, setting)
	}
	return out
}

func (useCases *remoteUseCases) writable(ctx context.Context, ski string, generation uint64) bool {
	current, connected := useCases.session(ski)
	return ctx.Err() == nil && !useCases.stopped && connected && current == generation &&
		(useCases.revoked == nil || !useCases.revoked(ski))
}

func (useCases *remoteUseCases) executeSetting(ctx context.Context, ski string, generation uint64, target settingTarget, value string) (bool, *uint) {
	useCases.mu.Lock()
	if !useCases.writable(ctx, ski, generation) {
		useCases.mu.Unlock()
		return false, nil
	}
	for _, live := range useCases.settingTargets(ski, useCases.remotes[ski], generation) {
		if live.Operation != target.Operation || !slices.Equal(live.Entity, target.Entity) || !sameRawRuntimeValue(live.server, target.server) {
			continue
		}
		command, ok := live.write(value)
		client, bound := useCases.boundClient(ski, generation, live.server)
		if !ok || !bound || !withinSettingBounds(value, live.Minimum, live.Maximum) {
			break
		}
		pending, err := useCases.sendWrite(ski, client, live.server, command)
		useCases.mu.Unlock()
		if err != nil {
			return false, nil
		}
		reply := useCases.awaitWrite(ctx, live.server, pending)
		for _, function := range live.readback {
			_, _ = client.RequestRemoteData(function, nil, nil, live.server)
		}
		return true, reply
	}
	useCases.mu.Unlock()
	return false, nil
}

type pendingWrite struct {
	key    writeResultKey
	result chan uint
}

func (useCases *remoteUseCases) sendWrite(
	ski string, client spineapi.FeatureLocalInterface, server spineapi.FeatureRemoteInterface, command model.CmdType,
) (pendingWrite, error) {
	if useCases.resultClients == nil {
		useCases.resultClients = make(map[spineapi.FeatureLocalInterface]bool)
		useCases.writeResults = make(map[writeResultKey]chan uint)
	}
	if !useCases.resultClients[client] {
		client.AddResultCallback(useCases.noteWriteResult)
		useCases.resultClients[client] = true
	}
	counter, err := server.Device().Sender().Write(client.Address(), server.Address(), command)
	if err != nil {
		return pendingWrite{}, err
	}
	pending := pendingWrite{result: make(chan uint, 1)}
	if counter != nil {
		pending.key = writeResultKey{ski, *counter}
		useCases.writeResults[pending.key] = pending.result
	}
	return pending, nil
}

func (useCases *remoteUseCases) awaitWrite(ctx context.Context, server spineapi.FeatureRemoteInterface, pending pendingWrite) *uint {
	defer func() {
		useCases.mu.Lock()
		delete(useCases.writeResults, pending.key)
		useCases.mu.Unlock()
	}()
	delay := time.NewTimer(server.MaxResponseDelayDuration())
	defer delay.Stop()
	select {
	case number := <-pending.result:
		return &number
	case <-delay.C:
	case <-ctx.Done():
	}
	return nil
}

func (useCases *remoteUseCases) noteWriteResult(message spineapi.ResponseMessage) {
	result, ok := message.Data.(*model.ResultDataType)
	if !ok || result == nil || result.ErrorNumber == nil || isNilRawRuntimeValue(message.DeviceRemote) {
		return
	}
	key := writeResultKey{message.DeviceRemote.Ski(), message.MsgCounterReference}
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	if pending := useCases.writeResults[key]; pending != nil {
		pending <- uint(*result.ErrorNumber)
		delete(useCases.writeResults, key)
	}
}

func withinSettingBounds(value, minimum, maximum string) bool {
	if minimum == "" && maximum == "" {
		return true
	}
	number, ok := new(big.Rat).SetString(value)
	if !ok {
		return false
	}
	if minimum != "" {
		bound, ok := new(big.Rat).SetString(minimum)
		if !ok || number.Cmp(bound) < 0 {
			return false
		}
	}
	if maximum != "" {
		bound, ok := new(big.Rat).SetString(maximum)
		if !ok || number.Cmp(bound) > 0 {
			return false
		}
	}
	return true
}

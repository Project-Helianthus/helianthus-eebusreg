package heating

import (
	"math/big"
	"reflect"
	"strconv"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func (state *settings) advertised(row settingRow) bool {
	return advertised(state.owner, thermalRef(row.capability))
}

func advertised(owner route, definition semreg.DefinitionRef) bool {
	snapshot := owner.Snapshot
	count := 0
	for _, capability := range snapshot.Capabilities {
		if capability.Definition != definition ||
			capability.Qualification != semreg.QualificationQualified || capability.Availability != semreg.AvailabilityAvailable {
			continue
		}
		for _, service := range snapshot.Services {
			if service.InstanceID == capability.ServiceInstance && service.Resource != nil && string(*service.Resource) == owner.Resource &&
				service.Qualification == semreg.QualificationQualified && service.Availability == semreg.AvailabilityAvailable {
				count++
			}
		}
	}
	return count == 1
}

func thermalRef(id string) semreg.DefinitionRef {
	const version = "1.0.0"
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.thermal", Version: version}, ID: semreg.DefinitionID(id), Version: version}
}

func (state *settings) onSetpoint(msg *spineapi.Message) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.setpoint.ApproveOrDenyWrite(msg, state.writeSetpoint(msg))
}

func (state *settings) writeSetpoint(msg *spineapi.Message) model.ErrorType {
	list := msg.Cmd.SetpointListData
	if !configurationPeer(msg) || list == nil || len(list.SetpointData) != 1 {
		return reject("setpoint write")
	}
	item := list.SetpointData[0]
	if item.SetpointId == nil || !reflect.DeepEqual(item, model.SetpointDataType{SetpointId: item.SetpointId, Value: item.Value}) ||
		!setpointFilter(msg, *item.SetpointId) {
		return reject("setpoint write")
	}
	row, found := state.row(model.HvacSystemFunctionIdType(*item.SetpointId))
	if !found {
		return reject("setpoint ID")
	}
	value := inKelvin(item.Value)
	if value.Quantity == nil || state.outsideBounds(row, value.Quantity.Number) {
		return reject(row.setpoint.element)
	}
	stored, _ := spine.LocalFeatureDataCopyOfType[*model.SetpointListDataType](state.setpoint, model.FunctionTypeSetpointListData)
	if stored != nil {
		for index, old := range stored.SetpointData {
			if old.SetpointId == nil || *old.SetpointId != *item.SetpointId {
				continue
			}
			result := state.dispatch(msg, row.setpoint, value)
			if result.ErrorNumber == model.ErrorNumberTypeNoError {
				rows := append([]model.SetpointDataType(nil), stored.SetpointData...)
				rows[index].Value = scaled(int64(*item.Value.Number), scaleOrZero(item.Value))
				msg.Cmd.SetpointListData = &model.SetpointListDataType{SetpointData: rows}
				msg.FilterPartial = nil
				state.facts[row.setpoint.element] = fact{Element: row.setpoint.element, Value: value}
			}
			return result
		}
	}
	return reject(row.setpoint.operation + ": capability instance")
}

func (state *settings) onMode(msg *spineapi.Message) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.hvac.ApproveOrDenyWrite(msg, state.writeMode(msg))
}

func (state *settings) writeMode(msg *spineapi.Message) model.ErrorType {
	list := msg.Cmd.HvacSystemFunctionListData
	if !configurationPeer(msg) || list == nil || len(list.HvacSystemFunctionData) != 1 ||
		msg.FilterDelete != nil || (msg.FilterPartial != nil && !reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial())) {
		return reject("HVAC mode write")
	}
	item := list.HvacSystemFunctionData[0]
	if item.SystemFunctionId == nil || item.CurrentOperationModeId == nil ||
		item != (model.HvacSystemFunctionDataType{SystemFunctionId: item.SystemFunctionId, CurrentOperationModeId: item.CurrentOperationModeId}) {
		return reject("HVAC mode write")
	}
	row, found := state.row(*item.SystemFunctionId)
	if !found {
		return reject("system function ID")
	}
	if !state.advertised(row.mode) {
		return reject(row.mode.operation + ": capability instance")
	}
	modes := state.modes(row)
	for index, mode := range modeNames {
		if modes[index] && modeID(row, index) == *item.CurrentOperationModeId {
			return state.applyMode(msg, row, mode, *item.CurrentOperationModeId)
		}
	}
	return reject(row.mode.element)
}

func (state *settings) applyMode(msg *spineapi.Message, row systemRow, mode model.HvacOperationModeTypeType, modeID model.HvacOperationModeIdType) model.ErrorType {
	stored, _ := spine.LocalFeatureDataCopyOfType[*model.HvacSystemFunctionListDataType](state.hvac, model.FunctionTypeHvacSystemFunctionListData)
	if stored == nil {
		return reject(row.mode.operation)
	}
	for index, old := range stored.HvacSystemFunctionData {
		if old.SystemFunctionId == nil || *old.SystemFunctionId != row.id {
			continue
		}
		value := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
			Namespace: semreg.DefinitionID(row.mode.element), Known: true, Token: string(mode),
		}}
		result := state.dispatch(msg, row.mode, value)
		if result.ErrorNumber == model.ErrorNumberTypeNoError {
			rows := append([]model.HvacSystemFunctionDataType(nil), stored.HvacSystemFunctionData...)
			rows[index].CurrentOperationModeId = &modeID
			msg.Cmd.HvacSystemFunctionListData = &model.HvacSystemFunctionListDataType{HvacSystemFunctionData: rows}
			msg.FilterPartial = nil
			state.facts[row.mode.element] = fact{Element: row.mode.element, Value: value}
		}
		return result
	}
	return reject(row.mode.operation)
}

func (state *settings) row(id model.HvacSystemFunctionIdType) (systemRow, bool) {
	for _, row := range systems {
		if row.entity == state.entity.EntityType() && row.id == id {
			return row, true
		}
	}
	return systemRow{}, false
}

func setpointFilter(msg *spineapi.Message, id model.SetpointIdType) bool {
	if msg.FilterDelete != nil {
		return false
	}
	if msg.FilterPartial == nil || reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial()) {
		return true
	}
	filter, err := msg.FilterPartial.Data()
	if err != nil || filter.Elements != nil {
		return false
	}
	selector, ok := filter.Selector.(*model.SetpointListDataSelectorsType)
	return ok && selector.SetpointId != nil && *selector.SetpointId == id
}

func (state *settings) outsideBounds(row systemRow, value semreg.Decimal) bool {
	number := decimalRat(value)
	bound := func(element string) *big.Rat {
		fact := state.facts[element].Value
		if fact.Kind != semreg.ValueQuantity || fact.Quantity == nil || fact.Quantity.Unit != kelvin || fact.Quantity.Number.Validate() != nil {
			return nil
		}
		return decimalRat(fact.Quantity.Number)
	}
	minimum, maximum := bound(row.minimum), bound(row.maximum)
	return minimum != nil && number.Cmp(minimum) < 0 || maximum != nil && number.Cmp(maximum) > 0
}

func decimalRat(number semreg.Decimal) *big.Rat {
	value, _ := new(big.Rat).SetString(number.Coefficient + "e" + strconv.FormatInt(int64(number.Exponent10), 10))
	return value
}

func configurationPeer(msg *spineapi.Message) bool {
	return msg.EntityRemote != nil && msg.FeatureRemote != nil && msg.FeatureRemote.Role() == model.RoleTypeClient
}

func (state *settings) dispatch(msg *spineapi.Message, row settingRow, value semreg.Value) model.ErrorType {
	owner := state.owner
	if state.entity.Device().Entity(state.entity.Address().Entity) != state.entity || owner.PeerWrite == nil {
		return reject(row.operation + ": capability instance")
	}
	arguments := []semreg.TypedField{{ID: semreg.DefinitionID(row.element), Value: value}}
	accepted, reason := owner.PeerWrite(owner.Snapshot, owner.Resource, thermalRef(row.operation), arguments,
		string(msg.EntityRemote.EntityType()), row.scenario)
	if accepted {
		return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
	}
	return reject(row.operation + ": " + reason)
}

func reject(reason string) model.ErrorType {
	return *model.NewErrorType(model.ErrorNumberTypeCommandRejected, reason)
}

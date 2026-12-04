package heating

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type roomSetpoints struct {
	descriptions model.SetpointDescriptionListDataType
	constraints  model.SetpointConstraintsListDataType
	values       model.SetpointListDataType
	relations    model.HvacSystemFunctionSetpointRelationListDataType
	targets      map[model.SetpointIdType]roomSetpointTarget
}

func (data *roomSetpoints) addScalar(hvac *roomModeFeature, scalar eebusfacade.RoomScalarSetpoint) bool {
	value := inCelsius(scalar.Value)
	if value == nil {
		return false
	}
	identity := roomSetpointIdentity{
		binding: scalar.Route.BindingID, source: scalar.Route.SourceID,
		producer: scalar.Owner.Producer, path: scalar.Owner.PathKey,
	}
	id, retained := hvac.setpointIDs[identity]
	if !retained {
		used := make(map[model.SetpointIdType]bool, len(hvac.setpointIDs))
		for _, existing := range hvac.setpointIDs {
			used[existing] = true
		}
		id = 1
		for used[id] {
			id++
		}
		hvac.setpointIDs[identity] = id
	}
	data.targets[id] = roomSetpointTarget{function: "scalar"}
	data.descriptions.SetpointDescriptionData = append(data.descriptions.SetpointDescriptionData, model.SetpointDescriptionDataType{
		SetpointId: &id, ScopeType: ptr(roomTemperature), Unit: ptr(celsius), SetpointType: ptr(model.SetpointTypeTypeValueAbsolute),
	})
	data.values.SetpointData = append(data.values.SetpointData, model.SetpointDataType{
		SetpointId: &id, Value: value, IsSetpointChangeable: ptr(true),
	})
	return true
}

func roomSetpointID(selector semreg.Value) (model.SetpointIdType, bool) {
	if selector.Kind != semreg.ValueQuantity || selector.Quantity == nil || selector.Quantity.Unit != "unit.one" {
		return 0, false
	}
	number := selector.Quantity.Number
	if number.Validate() != nil || number.Exponent10 < 0 {
		return 0, false
	}
	id, err := strconv.ParseUint(number.Coefficient+strings.Repeat("0", int(number.Exponent10)), 10, strconv.IntSize)
	return model.SetpointIdType(id), err == nil
}

func roomSetpointStep(value semreg.Value) (*model.ScaledNumberType, bool) {
	if value.Kind == "" {
		return nil, true
	}
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != kelvin {
		return nil, false
	}
	number := value.Quantity.Number
	coefficient, err := strconv.ParseInt(number.Coefficient, 10, 64)
	if err != nil || number.Validate() != nil || coefficient <= 0 {
		return nil, false
	}
	return scaled(coefficient, number.Exponent10), true
}

func roomSetpointModeRelations(row systemRow, supported []string, members map[string][]model.SetpointIdType) (model.HvacSystemFunctionSetpointRelationListDataType, bool) {
	var result model.HvacSystemFunctionSetpointRelationListDataType
	if len(supported) < 2 {
		return result, false
	}
	matched := 0
	for index, mode := range modeNames {
		token := string(mode)
		ids := members[token]
		if !slices.Contains(supported, token) {
			if len(ids) != 0 {
				return result, false
			}
			continue
		}
		matched++
		switch token {
		case "auto":
			if len(ids) == 0 || len(ids) > 4 {
				return result, false
			}
		case "off":
			if len(ids) > 1 {
				return result, false
			}
		default:
			if len(ids) != 1 {
				return result, false
			}
		}
		if len(ids) != 0 {
			slices.Sort(ids)
			result.HvacSystemFunctionSetpointRelationData = append(result.HvacSystemFunctionSetpointRelationData,
				model.HvacSystemFunctionSetpointRelationDataType{
					SystemFunctionId: ptr(row.id), OperationModeId: ptr(modeID(row, index)), SetpointId: ids,
				})
		}
	}
	return result, matched == len(supported)
}

func prepareRoomSetpoints(row systemRow, records []eebusfacade.RoomSetpoint, supported []string, wireIDs map[model.SetpointIdType]model.SetpointIdType, function string) (roomSetpoints, bool) {
	var result roomSetpoints
	if len(records) < 1 || len(records) > 4 {
		return result, false
	}
	result.targets = make(map[model.SetpointIdType]roomSetpointTarget, len(records))
	members := make(map[string][]model.SetpointIdType)
	scope := roomTemperature
	if row.entity == dhw {
		scope = dhwTemperature
	}
	for _, record := range records {
		selector, valid := roomSetpointID(record.Selector)
		id := selector
		if wireIDs != nil {
			id = wireIDs[selector]
		}
		value, minimum, maximum := inCelsius(record.Value), inCelsius(record.Minimum), inCelsius(record.Maximum)
		step, stepValid := roomSetpointStep(record.Step)
		if !valid || !stepValid || value == nil || minimum == nil || maximum == nil ||
			decimalRat(record.Minimum.Quantity.Number).Cmp(decimalRat(record.Maximum.Quantity.Number)) > 0 ||
			len(record.Modes) == 0 {
			return roomSetpoints{}, false
		}
		if _, duplicate := result.targets[id]; duplicate {
			return roomSetpoints{}, false
		}
		result.targets[id] = roomSetpointTarget{function: function, record: record}
		for _, mode := range record.Modes {
			if !slices.Contains(supported, mode) || slices.Contains(members[mode], id) {
				return roomSetpoints{}, false
			}
			members[mode] = append(members[mode], id)
		}
		result.descriptions.SetpointDescriptionData = append(result.descriptions.SetpointDescriptionData,
			model.SetpointDescriptionDataType{
				SetpointId: &id, MeasurementId: ptr(temperatureMeasurementID), ScopeType: &scope,
				Unit: ptr(celsius), SetpointType: ptr(model.SetpointTypeTypeValueAbsolute),
			})
		result.constraints.SetpointConstraintsData = append(result.constraints.SetpointConstraintsData,
			model.SetpointConstraintsDataType{SetpointId: &id, SetpointRangeMin: minimum, SetpointRangeMax: maximum, SetpointStepSize: step})
		result.values.SetpointData = append(result.values.SetpointData, model.SetpointDataType{SetpointId: &id, Value: value})
	}
	slices.SortFunc(result.descriptions.SetpointDescriptionData, func(a, b model.SetpointDescriptionDataType) int {
		return cmp.Compare(*a.SetpointId, *b.SetpointId)
	})
	slices.SortFunc(result.constraints.SetpointConstraintsData, func(a, b model.SetpointConstraintsDataType) int {
		return cmp.Compare(*a.SetpointId, *b.SetpointId)
	})
	slices.SortFunc(result.values.SetpointData, func(a, b model.SetpointDataType) int {
		return cmp.Compare(*a.SetpointId, *b.SetpointId)
	})
	relations, valid := roomSetpointModeRelations(row, supported, members)
	result.relations = relations
	return result, valid
}

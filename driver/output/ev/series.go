package ev

import (
	"cmp"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const coordination = "evse.coordination."
const curveOperation = "change_vehicle_power_curve"

type seriesRow struct {
	prefix   string
	kind     model.TimeSeriesTypeType
	unit     model.UnitOfMeasurementType
	scenario model.UseCaseScenarioSupportType
	read     string
}

var seriesRows = []seriesRow{
	{"demand.", model.TimeSeriesTypeTypeSingleDemand, model.UnitOfMeasurementTypeWh, 1, "read.vehicle_charging_demand"},
	{"curve.", model.TimeSeriesTypeTypeConstraints, model.UnitOfMeasurementTypeW, 2, "read.vehicle_power_curve"},
	{"plan.", model.TimeSeriesTypeTypePlan, model.UnitOfMeasurementTypeW, 4, "read.vehicle_charging_plan"},
}

type seriesFactKey struct {
	field string
	id    model.TimeSeriesIdType
	slot  model.TimeSeriesSlotIdType
}

type seriesFeature struct {
	spineapi.FeatureLocalInterface
	mu     sync.Mutex
	entity spineapi.EntityLocalInterface
	target setting
	curves map[model.TimeSeriesIdType]bool
}

func publishSeries(entity spineapi.EntityLocalInterface, facts []fact, owner routes, ready map[scenarioKey]bool) error {
	prior := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeTimeSeries, model.RoleTypeServer)
	selected := seriesFacts(facts)
	target := owner.Settings[owner.Owner]
	curveOwner := target.Write != nil && hasCapability(target, owner.Owner, curveOperation)
	descriptions := &model.TimeSeriesDescriptionListDataType{}
	values := &model.TimeSeriesListDataType{}
	curves := map[model.TimeSeriesIdType]bool{}
	used := map[model.TimeSeriesIdType]bool{}
	ambiguous := map[model.TimeSeriesIdType]bool{}
	for _, row := range seriesRows {
		for _, id := range seriesIDs(selected, row.prefix) {
			if used[id] {
				ambiguous[id] = true
			}
			used[id] = true
		}
	}
	for _, row := range seriesRows {
		readable := hasCapability(target, owner.Owner, row.read) || (owner.Partial && target.Capture.Snapshot.AssetID == "" && prior != nil)
		for _, id := range seriesIDs(selected, row.prefix) {
			if ambiguous[id] || (!readable && (row.scenario != 2 || !curveOwner)) {
				continue
			}
			selection := seriesEntry(selected, row, id)
			writable := row.scenario == 2 && curveOwner
			if selection.TimeSeriesSlot == nil && !writable && row.scenario != 1 {
				continue
			}
			description := model.TimeSeriesDescriptionDataType{TimeSeriesId: &id, TimeSeriesType: &row.kind, Unit: &row.unit, TimeSeriesWriteable: &writable}
			if row.scenario == 2 {
				description.UpdateRequired = seriesValue(selected, id, 0, "curve.update_requested").Boolean
				if writable {
					curves[id] = true
				}
			}
			descriptions.TimeSeriesDescriptionData = append(descriptions.TimeSeriesDescriptionData, description)
			values.TimeSeriesData = append(values.TimeSeriesData, selection)
			if row.scenario != 2 || writable {
				ready[scenarioKey{cevc, row.scenario}] = true
			}
		}
	}
	const description = model.FunctionTypeTimeSeriesDescriptionListData
	const data = model.FunctionTypeTimeSeriesListData
	if prior == nil && len(values.TimeSeriesData) == 0 {
		return nil
	}
	feature, ok := prior.(*seriesFeature)
	if prior != nil && !ok {
		return errors.New("existing EV TimeSeries server is unavailable")
	}
	if feature == nil {
		feature = &seriesFeature{entity: entity, FeatureLocalInterface: spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeTimeSeries, model.RoleTypeServer)}
		feature.AddFunctionType(description, true, false)
		feature.AddFunctionType(data, true, true)
		if err := feature.AddWriteApprovalCallback(feature.onWrite); err != nil {
			return err
		}
		entity.AddFeature(feature)
	}
	feature.mu.Lock()
	defer feature.mu.Unlock()
	feature.curves, feature.target = curves, target
	if err := writeData(feature, description, descriptions); err != nil {
		return err
	}
	return writeData(feature, data, values)
}

func seriesFacts(facts []fact) map[seriesFactKey]semreg.Value {
	values := map[seriesFactKey]semreg.Value{}
	for _, input := range facts {
		field := input.Element
		if input.Key == nil || !strings.HasPrefix(field, coordination) {
			continue
		}
		field = field[len(coordination):]
		if !strings.HasPrefix(field, "curve.") && !strings.HasPrefix(field, "demand.") && !strings.HasPrefix(field, "plan.") {
			continue
		}
		series, ok := dimensionIndex(input.Key, "series")
		if !ok {
			continue
		}
		slot, hasSlot := dimensionIndex(input.Key, "series_slot")
		slotField := field == "curve.slot_record" || field == "curve.slot_present" ||
			(strings.HasPrefix(field, "plan.") && field != "plan.start" && field != "plan.end")
		if slotField != hasSlot || (!hasSlot && len(input.Key.Dimensions) != 2) || (hasSlot && len(input.Key.Dimensions) != 3) {
			continue
		}
		key := seriesFactKey{field, model.TimeSeriesIdType(series), model.TimeSeriesSlotIdType(slot)}
		if _, duplicate := values[key]; duplicate || input.Assertion != semreg.AssertionObserved {
			values[key] = semreg.Value{}
		} else {
			values[key] = input.Value
		}
	}
	return values
}

func dimensionIndex(key *semreg.FactKey, name string) (uint, bool) {
	for _, dimension := range key.Dimensions {
		if dimension.ID == semreg.DefinitionID("evse.dimension.coordination_"+name) {
			return indexValue(dimension.Value)
		}
	}
	return 0, false
}

func indexValue(value semreg.Value) (uint, bool) {
	number := scaled(value, quantityRow{"unit.one", identity})
	if number == nil || *number.Number < 0 || *number.Scale < 0 {
		return 0, false
	}
	index, err := strconv.ParseUint(strconv.FormatInt(int64(*number.Number), 10)+strings.Repeat("0", int(*number.Scale)), 10, strconv.IntSize)
	return uint(index), err == nil
}

func seriesIDs(facts map[seriesFactKey]semreg.Value, prefix string) []model.TimeSeriesIdType {
	var ids []model.TimeSeriesIdType
	for key := range facts {
		if strings.HasPrefix(key.field, prefix) {
			ids = append(ids, key.id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func seriesValue(facts map[seriesFactKey]semreg.Value, id model.TimeSeriesIdType, slot model.TimeSeriesSlotIdType, field string) semreg.Value {
	return facts[seriesFactKey{field, id, slot}]
}

func seriesEntry(facts map[seriesFactKey]semreg.Value, row seriesRow, id model.TimeSeriesIdType) model.TimeSeriesDataType {
	get := func(field string) semreg.Value { return seriesValue(facts, id, 0, row.prefix+field) }
	result := model.TimeSeriesDataType{TimeSeriesId: &id}
	start, end := get("start"), get("end")
	if start.Kind != "" || end.Kind != "" {
		result.TimePeriod = &model.TimePeriodType{StartTime: relativeSeconds(start), EndTime: relativeSeconds(end)}
	}
	switch row.scenario {
	case 1:
		converter := quantityRow{"unit.joule", jouleToWattHour}
		slot := model.TimeSeriesSlotType{
			Value: scaled(get("optimum_energy"), converter), MinValue: scaled(get("minimum_energy"), converter), MaxValue: scaled(get("maximum_energy"), converter),
		}
		if slot.Value != nil || slot.MinValue != nil || slot.MaxValue != nil {
			result.TimeSeriesSlot = []model.TimeSeriesSlotType{slot}
		}
	case 2:
		present := get("slots_present")
		if present.Boolean != nil && *present.Boolean {
			result.TimeSeriesSlot = curveSlots(facts, id)
			if records := get("records").Records; records != nil {
				result.TimeSeriesSlot, result.TimePeriod = publishedCurveRecords(*records, result.TimePeriod, facts, id)
			}
		}
	case 4:
		result.TimeSeriesSlot = planSlots(facts, id)
	}
	return result
}

func curveSlots(facts map[seriesFactKey]semreg.Value, id model.TimeSeriesIdType) []model.TimeSeriesSlotType {
	var slots []model.TimeSeriesSlotType
	for key, value := range facts {
		if key.field != "curve.slot_record" || key.id != id || value.Text == nil {
			continue
		}
		present := seriesValue(facts, id, key.slot, "curve.slot_present").Boolean
		if present != nil && !*present {
			continue
		}
		record := coordinationRecord(value)
		if record == nil {
			continue
		}
		decode := func(field string) semreg.Value { return record["curve."+field] }
		maximum := scaled(decode("maximum_power"), quantityRow{"unit.watt", identity})
		duration := durationSeconds(decode("duration"))
		if maximum != nil && duration != nil {
			slots = append(slots, model.TimeSeriesSlotType{TimeSeriesSlotId: &key.slot, Duration: duration, MaxValue: maximum})
		}
	}
	slices.SortFunc(slots, func(a, b model.TimeSeriesSlotType) int { return cmp.Compare(*a.TimeSeriesSlotId, *b.TimeSeriesSlotId) })
	return slots
}

func coordinationRecord(value semreg.Value) map[string]semreg.Value {
	if value.Kind != semreg.ValueText || value.Text == nil {
		return nil
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(*value.Text), &raw) != nil {
		return nil
	}
	record := make(map[string]semreg.Value, len(raw))
	for field, wire := range raw {
		value, err := semreg.DecodeValue(wire)
		if err != nil {
			return nil
		}
		record[field] = value
	}
	return record
}

func planSlots(facts map[seriesFactKey]semreg.Value, id model.TimeSeriesIdType) []model.TimeSeriesSlotType {
	type orderedSlot struct {
		slot  model.TimeSeriesSlotType
		order uint
	}
	var entries []orderedSlot
	for key, value := range facts {
		if key.field != "plan.slot_order" || key.id != id {
			continue
		}
		order, ok := indexValue(value)
		get := func(field string) semreg.Value { return seriesValue(facts, id, key.slot, "plan."+field) }
		power := quantityRow{"unit.watt", identity}
		maximum, duration := scaled(get("maximum_power"), power), durationSeconds(get("duration"))
		if ok && maximum != nil && duration != nil {
			entries = append(entries, orderedSlot{model.TimeSeriesSlotType{
				TimeSeriesSlotId: &key.slot, Duration: duration, MaxValue: maximum,
				MinValue: scaled(get("minimum_power"), power), Value: scaled(get("nominal_power"), power),
			}, order})
		}
	}
	slices.SortFunc(entries, func(a, b orderedSlot) int {
		if order := cmp.Compare(a.order, b.order); order != 0 {
			return order
		}
		return cmp.Compare(*a.slot.TimeSeriesSlotId, *b.slot.TimeSeriesSlotId)
	})
	var slots []model.TimeSeriesSlotType
	for _, entry := range entries {
		slots = append(slots, entry.slot)
	}
	return slots
}

func durationSeconds(value semreg.Value) *model.DurationType {
	if value.Quantity == nil || value.Quantity.Unit != "unit.second" || value.Quantity.Number.Validate() != nil {
		return nil
	}
	number := value.Quantity.Number
	nanos, ok := new(big.Rat).SetString(number.Coefficient + "e" + strconv.Itoa(int(number.Exponent10)+9))
	if !ok || !nanos.IsInt() || !nanos.Num().IsInt64() {
		return nil
	}
	return model.NewDurationType(time.Duration(nanos.Num().Int64()))
}

func relativeSeconds(value semreg.Value) *model.AbsoluteOrRelativeTimeType {
	d := durationSeconds(value)
	if d == nil {
		return nil
	}
	return ptr(model.AbsoluteOrRelativeTimeType(*d))
}

func (f *seriesFeature) onWrite(msg *spineapi.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ApproveOrDenyWrite(msg, f.write(msg))
}

func (f *seriesFeature) write(msg *spineapi.Message) model.ErrorType {
	if !boundEVPeer(f.entity, f, msg) || msg.Cmd.TimeSeriesListData == nil {
		return rejected("vehicle maximum-power curve write")
	}
	if msg.FilterDelete != nil {
		if msg.FilterPartial != nil {
			return f.writeCompoundCurve(msg)
		}
		return f.deleteCurve(msg)
	}
	if len(msg.Cmd.TimeSeriesListData.TimeSeriesData) != 1 ||
		(msg.FilterPartial != nil && !reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial())) {
		return rejected("vehicle maximum-power curve write")
	}
	row := msg.Cmd.TimeSeriesListData.TimeSeriesData[0]
	if row.TimeSeriesId == nil || !f.curves[*row.TimeSeriesId] || row.TimePeriod == nil ||
		row.TimePeriod.StartTime == nil {
		return rejected("vehicle maximum-power curve selector")
	}
	committed := f.committedSeries(*row.TimeSeriesId)
	if len(row.TimeSeriesSlot) != 0 && row.TimeSeriesSlot[0].TimePeriod != nil {
		return f.writeCurvePeriods(msg, row, committed, nil)
	}
	slot, ok := curveWriteSlot(row.TimeSeriesSlot, committed.TimeSeriesSlot)
	if !ok {
		return rejected("vehicle maximum-power curve selector")
	}
	if !reflect.DeepEqual(slot, model.TimeSeriesSlotType{
		TimeSeriesSlotId: slot.TimeSeriesSlotId, Duration: slot.Duration, MaxValue: slot.MaxValue,
	}) || slot.Duration == nil {
		return rejected("vehicle maximum-power curve fields")
	}
	start, startErr := row.TimePeriod.StartTime.GetTimeDuration()
	duration, durationErr := slot.Duration.GetTimeDuration()
	if startErr != nil || durationErr != nil || duration <= 0 {
		return rejected("vehicle maximum-power curve period")
	}
	endTime := row.TimePeriod.EndTime
	if endTime == nil && committed.TimePeriod != nil {
		endTime = committed.TimePeriod.EndTime
	}
	if endTime == nil {
		return rejected("vehicle maximum-power curve end")
	}
	end, err := endTime.GetTimeDuration()
	if err != nil || end <= start {
		return rejected("vehicle maximum-power curve end")
	}
	maximum := wireQuantity(slot.MaxValue, "unit.watt")
	if maximum.Quantity == nil || *slot.MaxValue.Number < 0 {
		return rejected("vehicle maximum-power curve maximum")
	}
	slotID := model.TimeSeriesSlotIdType(0)
	if slot.TimeSeriesSlotId != nil {
		slotID = *slot.TimeSeriesSlotId
	}
	args := []semreg.TypedField{
		coordinationField("key.series", unsignedValue(uint(*row.TimeSeriesId))),
		coordinationField("key.series_slot", unsignedValue(uint(slotID))),
		coordinationField("curve.start", secondsValue(start)),
		coordinationField("curve.end", secondsValue(end)),
		coordinationField("curve.duration", secondsValue(duration)),
		coordinationField("curve.maximum_power", maximum),
		coordinationField("curve.slots_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}),
	}
	return f.dispatchCurve(msg, args)
}

func (f *seriesFeature) deleteCurve(msg *spineapi.Message) model.ErrorType {
	filter, err := msg.FilterDelete.Data()
	if err != nil || filter.Elements != nil || msg.FilterPartial != nil || len(msg.Cmd.TimeSeriesListData.TimeSeriesData) != 0 {
		return rejected("vehicle maximum-power curve delete")
	}
	selector, ok := filter.Selector.(*model.TimeSeriesListDataSelectorsType)
	if !ok || selector.TimeSeriesId == nil || !f.curves[*selector.TimeSeriesId] {
		return rejected("vehicle maximum-power curve delete selector")
	}
	args := []semreg.TypedField{
		coordinationField("key.series", unsignedValue(uint(*selector.TimeSeriesId))),
		coordinationField("curve.slots_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}),
	}
	if selector.TimeSeriesSlotId != nil {
		args = append(args, coordinationField("key.series_slot", unsignedValue(uint(*selector.TimeSeriesSlotId))))
	}
	return f.dispatchCurve(msg, args)
}

func (f *seriesFeature) dispatchCurve(msg *spineapi.Message, args []semreg.TypedField) model.ErrorType {
	outcome := dispatchCEVC(f.target, f, msg, curveOperation, model.UseCaseActorTypeEnergyGuard, 2, args)
	if outcome.ErrorNumber == model.ErrorNumberTypeNoError {
		msg.Cmd.TimeSeriesListData = localData[*model.TimeSeriesListDataType](f, model.FunctionTypeTimeSeriesListData)
		msg.FilterPartial, msg.FilterDelete = nil, nil
	}
	return outcome
}

func (f *seriesFeature) committedSeries(id model.TimeSeriesIdType) model.TimeSeriesDataType {
	data := localData[*model.TimeSeriesListDataType](f, model.FunctionTypeTimeSeriesListData)
	if data != nil {
		for _, series := range data.TimeSeriesData {
			if series.TimeSeriesId != nil && *series.TimeSeriesId == id {
				return series
			}
		}
	}
	return model.TimeSeriesDataType{}
}

// The owner operation addresses one slot. A peer may echo other published slots
// alongside that update, so compare them with the committed view before dispatch.
func curveWriteSlot(requested, committed []model.TimeSeriesSlotType) (model.TimeSeriesSlotType, bool) {
	if len(requested) == 1 {
		return requested[0], true
	}
	var changed model.TimeSeriesSlotType
	published := map[model.TimeSeriesSlotIdType]model.TimeSeriesSlotType{}
	for _, slot := range committed {
		published[curveSlotID(slot)] = slot
	}
	for _, slot := range requested {
		if slot.TimeSeriesSlotId == nil {
			return changed, false
		}
		id := *slot.TimeSeriesSlotId
		previous, exists := published[id]
		if !exists {
			return changed, false
		}
		delete(published, id)
		if sameCurveSlot(slot, previous) {
			continue
		}
		if changed.TimeSeriesSlotId != nil {
			return changed, false
		}
		changed = slot
	}
	return changed, changed.TimeSeriesSlotId != nil
}

func sameCurveSlot(slot, previous model.TimeSeriesSlotType) bool {
	if slot.Duration == nil || previous.Duration == nil {
		return false
	}
	duration, err := slot.Duration.GetTimeDuration()
	before, priorErr := previous.Duration.GetTimeDuration()
	if err != nil || priorErr != nil || duration != before ||
		!reflect.DeepEqual(wireQuantity(slot.MaxValue, "unit.watt"), wireQuantity(previous.MaxValue, "unit.watt")) {
		return false
	}
	slot.Duration, slot.MaxValue = previous.Duration, previous.MaxValue
	return reflect.DeepEqual(slot, previous)
}

func coordinationField(name string, value semreg.Value) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(coordination + name), Value: value}
}

func unsignedValue(value uint) semreg.Value {
	coefficient := strconv.FormatUint(uint64(value), 10)
	var exponent int32
	if value != 0 {
		exponent = int32(len(coefficient) - len(strings.TrimRight(coefficient, "0")))
		coefficient = coefficient[:len(coefficient)-int(exponent)]
	}
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Unit: "unit.one", Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}}}
}

func secondsValue(d time.Duration) semreg.Value {
	return wireQuantity(scaledNumber(int64(d), -9), "unit.second")
}

package ev

import (
	"cmp"
	"errors"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	tariffOperation    = "change_vehicle_tariff_description"
	incentiveOperation = "change_vehicle_incentives"
	tariffDescription  = model.FunctionTypeIncentiveTableDescriptionData
	tariffValues       = model.FunctionTypeIncentiveTableData
	joulesPerWattHour  = 3600
)

type tariffKey struct {
	tariff, tier, boundary, incentive, table, slot uint
}

type tariffFactKey struct {
	field string
	tariffKey
}

type incentiveRow struct {
	wire  model.IncentiveTypeType
	token string
	field string
	unit  semreg.DefinitionID
	ratio int64
}

var incentives = []incentiveRow{
	{model.IncentiveTypeTypeAbsoluteCost, "absolute_cost", "absolute_cost_per_energy", "unit.currency_per_joule", joulesPerWattHour},
	{model.IncentiveTypeTypeRelativeCost, "relative_cost", "relative_cost", "unit.ratio", 100},
	{model.IncentiveTypeTypeRenewableEnergyPercentage, "renewable_ratio", "renewable_ratio", "unit.ratio", 100},
	{model.IncentiveTypeTypeCo2Emission, "carbon_intensity", "carbon_intensity", "unit.kilogram_per_joule", joulesPerWattHour},
}

type tariffFeature struct {
	spineapi.FeatureLocalInterface
	entity       spineapi.EntityLocalInterface
	mu           sync.Mutex
	owner        setting
	descriptions map[tariffKey]incentiveRow
	writable     map[uint]bool
}

func tariffFacts(facts []fact) map[tariffFactKey]semreg.Value {
	values := map[tariffFactKey]semreg.Value{}
	for _, f := range facts {
		field, ok := strings.CutPrefix(f.Element, coordination+"tariff.")
		if !ok || f.Key == nil {
			continue
		}
		key := tariffFactKey{field: field}
		selectors := []string{"tariff"}
		destinations := []*uint{&key.tariff}
		switch field {
		case "description_record", "values_record":
			selectors = append(selectors, "tier", "boundary", "incentive")
			destinations = append(destinations, &key.tier, &key.boundary, &key.incentive)
		case "description_present", "update_requested", "values_present", "interval_records":
		default:
			continue
		}
		if field == "values_record" {
			selectors = append(selectors, "time_table", "time_slot")
			destinations = append(destinations, &key.table, &key.slot)
		}
		if len(f.Key.Dimensions) != len(selectors)+1 {
			continue
		}
		for i, name := range selectors {
			selector, found := dimensionIndex(f.Key, name)
			if !found {
				ok = false
				break
			}
			*destinations[i] = selector
		}
		if !ok {
			continue
		}
		if _, duplicate := values[key]; duplicate || f.Assertion != semreg.AssertionObserved {
			values[key] = semreg.Value{}
		} else {
			values[key] = f.Value
		}
	}
	return values
}

func sortedTariffKeys(facts map[tariffFactKey]semreg.Value) []tariffFactKey {
	keys := make([]tariffFactKey, 0, len(facts))
	for key := range facts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b tariffFactKey) int {
		return cmp.Or(cmp.Compare(a.tariff, b.tariff), cmp.Compare(a.table, b.table), cmp.Compare(a.slot, b.slot),
			cmp.Compare(a.tier, b.tier), cmp.Compare(a.boundary, b.boundary), cmp.Compare(a.incentive, b.incentive), cmp.Compare(a.field, b.field))
	})
	return keys
}

func publishTariff(entity spineapi.EntityLocalInterface, facts []fact, routes routes, ready map[scenarioKey]bool) error {
	prior := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeIncentiveTable, model.RoleTypeServer)
	selected := tariffFacts(facts)
	owner := routes.Settings[routes.Owner]
	writeDescription := owner.Write != nil && hasCapability(owner, routes.Owner, tariffOperation)
	valuesCapability := qualifiedVehicleCapability(owner, routes.Owner, incentiveOperation)
	writeValues := owner.Write != nil && valuesCapability != nil
	retained := routes.Partial && owner.Capture.Snapshot.AssetID == "" && prior != nil
	readDescription := hasCapability(owner, routes.Owner, "read.vehicle_tariff_description") || retained
	readValues := hasCapability(owner, routes.Owner, "read.vehicle_incentives") || retained
	descriptions := &model.IncentiveTableDescriptionDataType{}
	values := &model.IncentiveTableDataType{}
	registry := map[tariffKey]incentiveRow{}
	writable := map[uint]bool{}
	keys := sortedTariffKeys(selected)
	for _, key := range keys {
		if key.field != "description_present" || (!writeDescription && !readDescription) {
			continue
		}
		present := selected[key].Boolean
		if present == nil {
			continue
		}
		id := model.TariffIdType(key.tariff)
		description := model.IncentiveTableDescriptionType{TariffDescription: &model.TariffDescriptionDataType{
			TariffId: &id, ScopeType: ptr(model.ScopeTypeTypeSimpleIncentiveTable), TariffWriteable: ptr(writeDescription && writeValues),
			UpdateRequired: selected[tariffFactKey{field: "update_requested", tariffKey: key.tariffKey}].Boolean,
		}}
		if *present {
			for _, record := range keys {
				if record.tariff == key.tariff && record.field == "description_record" {
					applyTariffDescription(&description, registry, record.tariffKey, coordinationRecord(selected[record]))
				}
			}
		}
		aggregate := selected[tariffFactKey{field: "interval_records", tariffKey: key.tariffKey}].Records
		description.TariffDescription.SlotIdSupport = tariffSlotIDSupport(valuesCapability, aggregate != nil)
		descriptions.IncentiveTableDescription = append(descriptions.IncentiveTableDescription, description)
		writable[key.tariff] = writeDescription && writeValues
		if writeDescription && writeValues {
			ready[scenarioKey{cevc, 3}] = true
		}
		if present := selected[tariffFactKey{field: "values_present", tariffKey: key.tariffKey}].Boolean; (!readValues && !writeValues) || present == nil || !*present {
			continue
		}
		table := model.IncentiveTableType{Tariff: &model.TariffDataType{TariffId: &id}}
		if aggregate != nil {
			if *description.TariffDescription.SlotIdSupport {
				continue
			}
			if slots, ok := publishedTariffIntervals(*aggregate, key.tariff, registry); ok {
				table.IncentiveSlot = slots
				values.IncentiveTable = append(values.IncentiveTable, table)
			}
			continue
		}
		if !*description.TariffDescription.SlotIdSupport {
			continue
		}
		for _, record := range keys {
			lookup := record.tariffKey
			lookup.table, lookup.slot = 0, 0
			if incentive, ok := registry[lookup]; ok && record.tariff == key.tariff && record.field == "values_record" {
				applyTariffValue(&table, incentive, record.tariffKey, coordinationRecord(selected[record]))
			}
		}
		values.IncentiveTable = append(values.IncentiveTable, table)
	}

	if prior == nil && len(descriptions.IncentiveTableDescription) == 0 {
		return nil
	}
	feature, ok := prior.(*tariffFeature)
	if prior != nil && !ok {
		return errors.New("existing EV IncentiveTable server is unavailable")
	}
	if feature == nil {
		feature = &tariffFeature{entity: entity, FeatureLocalInterface: spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeIncentiveTable, model.RoleTypeServer)}
		feature.AddFunctionType(tariffDescription, true, true)
		feature.AddFunctionType(tariffValues, true, true)
		if err := feature.AddWriteApprovalCallback(feature.onWrite); err != nil {
			return err
		}
		entity.AddFeature(feature)
	}
	feature.mu.Lock()
	defer feature.mu.Unlock()
	feature.owner, feature.descriptions, feature.writable = owner, registry, writable
	if err := writeData(feature, tariffDescription, descriptions); err != nil {
		return err
	}
	return writeData(feature, tariffValues, values)
}

func applyTariffDescription(out *model.IncentiveTableDescriptionType, registry map[tariffKey]incentiveRow, key tariffKey, record map[string]semreg.Value) {
	if !recordSymbol(record, "tier_kind", "dynamic_cost") || !recordSymbol(record, "boundary_kind", "power") {
		return
	}
	index := slices.IndexFunc(incentives, func(row incentiveRow) bool { return recordSymbol(record, "incentive_kind", row.token) })
	if index < 0 {
		return
	}
	row := incentives[index]
	registry[key] = row
	tierID := model.TierIdType(key.tier)
	tier := slices.IndexFunc(out.Tier, func(t model.IncentiveTableDescriptionTierType) bool { return *t.TierDescription.TierId == tierID })
	if tier < 0 {
		tier = len(out.Tier)
		out.Tier = append(out.Tier, model.IncentiveTableDescriptionTierType{TierDescription: &model.TierDescriptionDataType{
			TierId: &tierID, TierType: ptr(model.TierTypeTypeDynamicCost),
		}})
	}
	target := &out.Tier[tier]
	boundaryID := model.TierBoundaryIdType(key.boundary)
	if !slices.ContainsFunc(target.BoundaryDescription, func(b model.TierBoundaryDescriptionDataType) bool { return *b.BoundaryId == boundaryID }) {
		target.BoundaryDescription = append(target.BoundaryDescription, model.TierBoundaryDescriptionDataType{
			BoundaryId: &boundaryID, BoundaryType: ptr(model.TierBoundaryTypeTypePowerBoundary), BoundaryUnit: ptr(model.UnitOfMeasurementTypeW),
		})
	}
	incentiveID := model.IncentiveIdType(key.incentive)
	if !slices.ContainsFunc(target.IncentiveDescription, func(i model.IncentiveDescriptionDataType) bool { return *i.IncentiveId == incentiveID }) {
		entry := model.IncentiveDescriptionDataType{IncentiveId: &incentiveID, IncentiveType: &row.wire}
		if currency := record["tariff.currency"].Text; currency != nil && row.wire == model.IncentiveTypeTypeAbsoluteCost {
			entry.Currency = ptr(model.CurrencyType(*currency))
		}
		target.IncentiveDescription = append(target.IncentiveDescription, entry)
	}
}

func recordSymbol(record map[string]semreg.Value, field, token string) bool {
	id := "tariff." + field
	value := record[id]
	return value.Kind == semreg.ValueSymbol && value.Symbol != nil && value.Symbol.Known &&
		value.Symbol.Namespace == semreg.DefinitionID(coordination+id) && value.Symbol.Token == token
}

func applyTariffValue(out *model.IncentiveTableType, row incentiveRow, key tariffKey, record map[string]semreg.Value) {
	start, end := durationSeconds(record["tariff.slot_start"]), durationSeconds(record["tariff.slot_end"])
	lower := scaled(record["tariff.lower_power"], quantityRow{"unit.watt", identity})
	upper := scaled(record["tariff.upper_power"], quantityRow{"unit.watt", identity})
	value := wireIncentive(record["tariff."+row.field], row)
	if start == nil || end == nil || value == nil {
		return
	}
	tableID, slotID := model.TimeTableIdType(key.table), model.TimeSlotIdType(key.slot)
	slot := slices.IndexFunc(out.IncentiveSlot, func(s model.IncentiveTableIncentiveSlotType) bool {
		return *s.TimeInterval.TimeTableId == tableID && *s.TimeInterval.TimeSlotId == slotID
	})
	if slot < 0 {
		slot = len(out.IncentiveSlot)
		out.IncentiveSlot = append(out.IncentiveSlot, model.IncentiveTableIncentiveSlotType{TimeInterval: &model.TimeTableDataType{
			TimeTableId: &tableID, TimeSlotId: &slotID,
			StartTime: &model.AbsoluteOrRecurringTimeType{Relative: start}, EndTime: &model.AbsoluteOrRecurringTimeType{Relative: end},
		}})
	}
	tiers := &out.IncentiveSlot[slot].Tier
	tierID := model.TierIdType(key.tier)
	tier := slices.IndexFunc(*tiers, func(t model.IncentiveTableTierType) bool { return *t.Tier.TierId == tierID })
	if tier < 0 {
		tier = len(*tiers)
		*tiers = append(*tiers, model.IncentiveTableTierType{Tier: &model.TierDataType{TierId: &tierID}})
	}
	target := &(*tiers)[tier]
	boundaryID := model.TierBoundaryIdType(key.boundary)
	if !slices.ContainsFunc(target.Boundary, func(b model.TierBoundaryDataType) bool { return *b.BoundaryId == boundaryID }) {
		target.Boundary = append(target.Boundary, model.TierBoundaryDataType{BoundaryId: &boundaryID, LowerBoundaryValue: lower, UpperBoundaryValue: upper})
	}
	incentiveID := model.IncentiveIdType(key.incentive)
	if !slices.ContainsFunc(target.Incentive, func(i model.IncentiveDataType) bool { return *i.IncentiveId == incentiveID }) {
		target.Incentive = append(target.Incentive, model.IncentiveDataType{IncentiveId: &incentiveID, Value: value})
	}
}

func wireIncentive(value semreg.Value, row incentiveRow) *model.ScaledNumberType {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || value.Quantity.Unit != row.unit || value.Quantity.Number.Validate() != nil {
		return nil
	}
	decimal := value.Quantity.Number
	number, ok := new(big.Rat).SetString(decimal.Coefficient + "e" + strconv.Itoa(int(decimal.Exponent10)))
	if !ok {
		return nil
	}
	number.Mul(number, big.NewRat(row.ratio, 1))
	places, _ := number.FloatPrec() // Multiplying a decimal by an integer terminates.
	return scaledRational(number, -places)
}

func incentiveQuantity(wire *model.ScaledNumberType, row incentiveRow) semreg.Value {
	if wire == nil || wire.Number == nil {
		return semreg.Value{}
	}
	var scale int
	if wire.Scale != nil {
		scale = int(*wire.Scale)
	}
	number, ok := new(big.Rat).SetString(strconv.FormatInt(int64(*wire.Number), 10) + "e" + strconv.Itoa(scale))
	if !ok {
		return semreg.Value{}
	}
	number.Quo(number, big.NewRat(row.ratio, 1))
	places, exact := number.FloatPrec()
	const semregPlaces = 18 // Finest exponent accepted by semreg.Decimal.Validate.
	if !exact || places > semregPlaces {
		if row.ratio != joulesPerWattHour {
			return semreg.Value{}
		}
		places = semregPlaces
	}
	// Per-energy quotients use the finest SemReg decimal when exact conversion
	// is impossible. FloatString rounds halfway values away from zero.
	digits, negative := strings.CutPrefix(strings.Replace(number.FloatString(places), ".", "", 1), "-")
	digits = strings.TrimLeft(digits, "0")
	decimal := semreg.Decimal{Coefficient: "0"}
	if digits != "" {
		coefficient := strings.TrimRight(digits, "0")
		decimal.Exponent10 = int32(len(digits) - len(coefficient) - places)
		if negative {
			coefficient = "-" + coefficient
		}
		decimal.Coefficient = coefficient
	}
	if decimal.Validate() != nil {
		return semreg.Value{}
	}
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Unit: row.unit, Number: decimal}}
}

func (f *tariffFeature) onWrite(msg *spineapi.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := rejected("vehicle tariff write")
	if boundEVPeer(f.entity, f, msg) && (msg.FilterPartial == nil || reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial())) {
		switch {
		case msg.Cmd.IncentiveTableDescriptionData != nil:
			result = f.writeDescription(msg)
		case msg.Cmd.IncentiveTableData != nil:
			result = f.writeValues(msg)
		}
	}
	f.ApproveOrDenyWrite(msg, result)
}

func (f *tariffFeature) writeDescription(msg *spineapi.Message) model.ErrorType {
	rows := msg.Cmd.IncentiveTableDescriptionData.IncentiveTableDescription
	if msg.FilterDelete != nil || len(rows) != 1 {
		return rejected("tariff description selector")
	}
	row := rows[0]
	tariff := row.TariffDescription
	if tariff == nil || tariff.TariffId == nil || !f.writable[uint(*tariff.TariffId)] ||
		!reflect.DeepEqual(*tariff, model.TariffDescriptionDataType{TariffId: tariff.TariffId}) || len(row.Tier) != 1 {
		return rejected("tariff description fields")
	}
	tier := row.Tier[0]
	if tier.TierDescription == nil || len(tier.BoundaryDescription) != 1 || len(tier.IncentiveDescription) != 1 {
		return rejected("tariff description tier")
	}
	td, bd, inc := tier.TierDescription, tier.BoundaryDescription[0], tier.IncentiveDescription[0]
	if td.TierType == nil || *td.TierType != model.TierTypeTypeDynamicCost ||
		bd.BoundaryType == nil || *bd.BoundaryType != model.TierBoundaryTypeTypePowerBoundary ||
		(bd.BoundaryUnit != nil && *bd.BoundaryUnit != model.UnitOfMeasurementTypeW) ||
		!reflect.DeepEqual(*td, model.TierDescriptionDataType{TierId: td.TierId, TierType: td.TierType}) ||
		!reflect.DeepEqual(bd, model.TierBoundaryDescriptionDataType{BoundaryId: bd.BoundaryId, BoundaryType: bd.BoundaryType, BoundaryUnit: bd.BoundaryUnit}) ||
		!reflect.DeepEqual(inc, model.IncentiveDescriptionDataType{IncentiveId: inc.IncentiveId, IncentiveType: inc.IncentiveType, Currency: inc.Currency}) {
		return rejected("tariff description members")
	}
	idx := slices.IndexFunc(incentives, func(row incentiveRow) bool { return inc.IncentiveType != nil && *inc.IncentiveType == row.wire })
	if idx < 0 || (inc.Currency != nil && incentives[idx].wire != model.IncentiveTypeTypeAbsoluteCost) {
		return rejected("tariff incentive description")
	}
	key := tariffKey{tariff: uint(*tariff.TariffId), tier: defaultSelector(td.TierId), boundary: defaultSelector(bd.BoundaryId), incentive: defaultSelector(inc.IncentiveId)}
	args := append(key.arguments(), coordinationField("tariff.description_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}),
		tariffSymbol("tier_kind", "dynamic_cost"), tariffSymbol("boundary_kind", "power"), tariffSymbol("incentive_kind", incentives[idx].token))
	if inc.Currency != nil {
		args = append(args, coordinationField("tariff.currency", semreg.Value{Kind: semreg.ValueText, Text: ptr(string(*inc.Currency))}))
	}
	outcome := dispatchCEVC(f.owner, f, msg, tariffOperation, model.UseCaseActorTypeEnergyBroker, 3, args)
	if outcome.ErrorNumber == model.ErrorNumberTypeNoError {
		msg.Cmd.IncentiveTableDescriptionData = localData[*model.IncentiveTableDescriptionDataType](f, tariffDescription)
		msg.FilterPartial = nil
	}
	return outcome
}

func (f *tariffFeature) writeValues(msg *spineapi.Message) model.ErrorType {
	if msg.FilterDelete != nil {
		return f.deleteValues(msg)
	}
	rows := msg.Cmd.IncentiveTableData.IncentiveTable
	if len(rows) != 1 || rows[0].Tariff == nil || rows[0].Tariff.TariffId == nil || len(rows[0].IncentiveSlot) == 0 {
		return rejected("vehicle incentive selector")
	}
	table := rows[0]
	first := table.IncentiveSlot[0].TimeInterval
	if first == nil || (first.TimeTableId == nil && first.TimeSlotId == nil) {
		return f.writeUnnumberedValues(msg, table)
	}
	if len(table.IncentiveSlot) != 1 {
		return rejected("vehicle incentive selector")
	}
	tariff, slot := table.Tariff, table.IncentiveSlot[0]
	if !f.writable[uint(*tariff.TariffId)] || len(tariff.ActiveTierId) != 0 || slot.TimeInterval == nil || len(slot.Tier) != 1 {
		return rejected("vehicle incentive fields")
	}
	timeSlot, tier := slot.TimeInterval, slot.Tier[0]
	if tier.Tier == nil || len(tier.Boundary) != 1 || len(tier.Incentive) != 1 || timeSlot.TimeTableId == nil || timeSlot.TimeSlotId == nil ||
		timeSlot.RecurrenceInformation != nil || !relativeTariffTime(timeSlot.StartTime) || !relativeTariffTime(timeSlot.EndTime) {
		return rejected("vehicle incentive slot")
	}
	boundary, inc := tier.Boundary[0], tier.Incentive[0]
	if !reflect.DeepEqual(*tier.Tier, model.TierDataType{TierId: tier.Tier.TierId}) ||
		!reflect.DeepEqual(boundary, model.TierBoundaryDataType{BoundaryId: boundary.BoundaryId, LowerBoundaryValue: boundary.LowerBoundaryValue, UpperBoundaryValue: boundary.UpperBoundaryValue}) ||
		!reflect.DeepEqual(inc, model.IncentiveDataType{IncentiveId: inc.IncentiveId, Value: inc.Value}) {
		return rejected("vehicle incentive members")
	}
	key := tariffKey{tariff: uint(*tariff.TariffId), tier: defaultSelector(tier.Tier.TierId), boundary: defaultSelector(boundary.BoundaryId), incentive: defaultSelector(inc.IncentiveId)}
	rule, known := f.descriptions[key]
	if !known {
		return rejected("vehicle incentive description")
	}
	start, startErr := timeSlot.StartTime.Relative.GetTimeDuration()
	end, endErr := timeSlot.EndTime.Relative.GetTimeDuration()
	lower := wireQuantity(boundary.LowerBoundaryValue, "unit.watt")
	value := incentiveQuantity(inc.Value, rule)
	if startErr != nil || endErr != nil || start >= end || lower.Quantity == nil || value.Quantity == nil {
		return rejected("vehicle incentive values")
	}
	args := append(key.arguments(), coordinationField("key.time_table", unsignedValue(uint(*timeSlot.TimeTableId))),
		coordinationField("key.time_slot", unsignedValue(uint(*timeSlot.TimeSlotId))),
		coordinationField("tariff.slot_start", secondsValue(start)), coordinationField("tariff.slot_end", secondsValue(end)),
		coordinationField("tariff.lower_power", lower), coordinationField("tariff."+rule.field, value),
		coordinationField("tariff.values_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}))
	if boundary.UpperBoundaryValue != nil {
		upper := wireQuantity(boundary.UpperBoundaryValue, "unit.watt")
		if upper.Quantity == nil {
			return rejected("vehicle incentive upper boundary")
		}
		args = append(args, coordinationField("tariff.upper_power", upper))
	}
	return f.dispatchValues(msg, args)
}

func (f *tariffFeature) deleteValues(msg *spineapi.Message) model.ErrorType {
	filter, err := msg.FilterDelete.Data()
	if err != nil || filter.Elements != nil || len(msg.Cmd.IncentiveTableData.IncentiveTable) != 0 {
		return rejected("vehicle incentive delete")
	}
	selector, ok := filter.Selector.(*model.IncentiveTableDataSelectorsType)
	if !ok || selector.Tariff == nil || selector.Tariff.TariffId == nil || selector.Tariff.ActiveTierId != nil ||
		!f.writable[uint(*selector.Tariff.TariffId)] {
		return rejected("vehicle incentive delete selector")
	}
	return f.dispatchValues(msg, []semreg.TypedField{
		coordinationField("key.tariff", unsignedValue(uint(*selector.Tariff.TariffId))),
		coordinationField("tariff.values_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}),
	})
}

func (f *tariffFeature) dispatchValues(msg *spineapi.Message, args []semreg.TypedField) model.ErrorType {
	outcome := dispatchCEVC(f.owner, f, msg, incentiveOperation, model.UseCaseActorTypeEnergyBroker, 3, args)
	if outcome.ErrorNumber == model.ErrorNumberTypeNoError {
		msg.Cmd.IncentiveTableData = localData[*model.IncentiveTableDataType](f, tariffValues)
		msg.FilterPartial, msg.FilterDelete = nil, nil
	}
	return outcome
}

func relativeTariffTime(time *model.AbsoluteOrRecurringTimeType) bool {
	return time != nil && time.Relative != nil && reflect.DeepEqual(*time, model.AbsoluteOrRecurringTimeType{Relative: time.Relative})
}

func defaultSelector[T ~uint](id *T) uint {
	if id == nil {
		return 1
	}
	return uint(*id)
}

func (k tariffKey) arguments() []semreg.TypedField {
	return []semreg.TypedField{
		coordinationField("key.tariff", unsignedValue(k.tariff)),
		coordinationField("key.tier", unsignedValue(k.tier)),
		coordinationField("key.boundary", unsignedValue(k.boundary)),
		coordinationField("key.incentive", unsignedValue(k.incentive)),
	}
}

func tariffSymbol(field, token string) semreg.TypedField {
	id := semreg.DefinitionID(coordination + "tariff." + field)
	return coordinationField("tariff."+field, semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: id, Token: token, Known: true}})
}

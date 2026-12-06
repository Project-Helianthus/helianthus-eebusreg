package inbound

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/manifestresult"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

type operandObject map[string]any

func (o operandObject) object(key string) operandObject { return o[key].(map[string]any) }
func (o operandObject) number(key string) float64       { return o[key].(float64) }
func (o operandObject) string(key string) string        { return o[key].(string) }

type releasedCommand struct {
	Case      string
	Inputs    map[string]string
	Selectors operandObject
	Fields    map[string]string
}

func TestReleasedCommandBindings(t *testing.T) {
	dir := os.Getenv("BB05_COMMAND_OPERANDS")
	manifestCase := os.Getenv("MANIFEST_CASE")
	if manifestCase == "" && dir == "" {
		t.Skip("set BB05_COMMAND_OPERANDS to the directory of released command operands")
	}
	cases := []struct {
		name string
		row  string
		run  func(*testing.T, operandObject, operandObject) (operandObject, operandObject)
	}{
		{"phase-obligation", "eebus.remote.opev_oscev", replayPhaseObligation},
		{"cevc-time-series", "eebus.remote.cevc.time_series", replayMaximumSeries},
		{"cevc-tariff", "eebus.remote.cevc.incentive_table", replayIncentiveTariff},
	}
	for _, tc := range cases {
		if manifestCase != "" && manifestCase != tc.name {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			var released releasedCommand
			if manifestCase == "" {
				data, err := os.ReadFile(filepath.Join(dir, tc.name+".json"))
				if err != nil {
					t.Fatal(err)
				}
				decodeOperand(t, data, &released)
			} else {
				released.Case = manifestCase
				released.Inputs = map[string]string{"raw": os.Getenv("MANIFEST_RAW"), "state": os.Getenv("MANIFEST_STATE")}
				decodeOperand(t, []byte(os.Getenv("MANIFEST_PINNED_FIELDS")), &released.Fields)
			}
			if released.Case != tc.name {
				t.Fatalf("operand case = %q", released.Case)
			}
			var raw, state operandObject
			decodeOperand(t, []byte(released.Inputs["raw"]), &raw)
			decodeOperand(t, []byte(released.Inputs["state"]), &state)
			selectors, fields := tc.run(t, raw, state)
			t.Run("compare", func(t *testing.T) {
				if manifestCase != "" {
					t.Logf("MANIFEST_RESULT case=%s row=%s assertion=%s", released.Case, tc.row, tc.name)
					if receipt := manifestresult.New(released.Case); receipt != nil {
						for key, actual := range fields {
							receipt.Observe(key, fmt.Sprint(actual))
						}
						receipt.Record(t)
					}
					t.Log("MANIFEST_INPUT " + commandMarkerJSON(t, map[string]string{
						"raw": commandMarkerJSON(t, raw), "state": commandMarkerJSON(t, state),
						"qualifiers": "", "clock": "",
					}))
				} else {
					for key, actual := range selectors {
						if !reflect.DeepEqual(actual, released.Selectors[key]) {
							t.Errorf("selector %s: observed %v, released %v", key, actual, released.Selectors[key])
						}
					}
					for key := range released.Selectors {
						if _, ok := selectors[key]; !ok {
							t.Errorf("selector %s: unsupported or unobserved", key)
						}
					}
				}
				for key, want := range released.Fields {
					actual, ok := fields[key]
					if !ok {
						t.Errorf("%s: unsupported or unobserved (released %s)", key, want)
						continue
					}
					observed := fmt.Sprint(actual)
					if observed != want {
						t.Errorf("%s: observed %s, released %s", key, observed, want)
					}
					if manifestCase != "" {
						t.Log("MANIFEST_FIELD " + commandMarkerJSON(t, map[string]string{
							"field": key, "expected": want, "observed": observed,
						}))
					}
				}
			})
		})
	}
}

func commandMarkerJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func decodeOperand(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatal(err)
	}
}

func replayRow(t *testing.T, operation, argument semreg.DefinitionID, useCase model.UseCaseNameType, scenario uint) CommandRow {
	t.Helper()
	row, ok := SelectCommand(operation, true, useCase, []uint{scenario}, argument)
	if !ok {
		t.Fatal("released command route is unavailable")
	}
	return row
}

func replayPhaseObligation(t *testing.T, raw, state operandObject) (operandObject, operandObject) {
	row := replayRow(t, "evse.operation.set_allocated_current_phase", "evse.limit.allocated_current_phase",
		model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment, 1)
	var descriptions model.LoadControlLimitDescriptionListDataType
	var initial model.LoadControlLimitListDataType
	for _, item := range state["limits"].([]any) {
		entry := operandObject(item.(map[string]any))
		id := model.LoadControlLimitIdType(entry.number("id"))
		category := model.LoadControlCategoryType(entry.string("category"))
		descriptions.LoadControlLimitDescriptionData = append(descriptions.LoadControlLimitDescriptionData, model.LoadControlLimitDescriptionDataType{
			LimitId: &id, LimitType: pointer(model.LoadControlLimitTypeTypeMaxValueLimit), LimitCategory: &category,
			ScopeType: pointer(model.ScopeTypeTypeOverloadProtection), Unit: pointer(model.UnitOfMeasurementTypeA),
			MeasurementId: pointer(model.MeasurementIdType(entry.number("measurement"))),
		})
		initial.LoadControlLimitData = append(initial.LoadControlLimitData, model.LoadControlLimitDataType{
			LimitId: &id, IsLimitChangeable: pointer(state["limits_changeable"].(bool)),
			IsLimitActive: pointer(state["limits_initially_active"].(bool)), Value: model.NewScaledNumberType(entry.number("amperes")),
		})
	}
	const parameters = model.FunctionTypeElectricalConnectionParameterDescriptionListData
	var phases model.ElectricalConnectionParameterDescriptionListDataType
	for _, phase := range []string{"a", "b", "c"} {
		id := state.object("phase_measurements").number(phase)
		phases.ElectricalConnectionParameterDescriptionData = append(phases.ElectricalConnectionParameterDescriptionData,
			model.ElectricalConnectionParameterDescriptionDataType{ParameterId: pointer(model.ElectricalConnectionParameterIdType(id)),
				MeasurementId: pointer(model.MeasurementIdType(id)), AcMeasuredPhases: pointer(model.ElectricalConnectionPhaseNameType(phase))})
	}
	const address = "d:_n:opev-peer"
	send, read := boundCommandPeer(t, address, row.Feature, map[model.FunctionType]any{
		row.Function: &initial, row.Description: &descriptions, parameters: &phases,
	})
	if state["bound"] != true {
		t.Fatal("phase operand requires a bound peer")
	}
	catalog := read(row.Description).(*model.LoadControlLimitDescriptionListDataType)
	phaseData := read(parameters).(*model.ElectricalConnectionParameterDescriptionListDataType)
	seed := read(row.Function).(*model.LoadControlLimitListDataType)
	if !reflect.DeepEqual(&initial, seed) || !reflect.DeepEqual(&descriptions, catalog) || !reflect.DeepEqual(&phases, phaseData) {
		t.Fatal("phase peer readback differs from the native inputs")
	}
	selectLimit := func(phase string) model.LoadControlLimitDescriptionDataType {
		t.Helper()
		var matches []model.LoadControlLimitDescriptionDataType
		for _, parameter := range phaseData.ElectricalConnectionParameterDescriptionData {
			for _, entry := range catalog.LoadControlLimitDescriptionData {
				if row.MatchesPhaseLimit(entry, parameter, model.ElectricalConnectionPhaseNameType(phase)) {
					matches = append(matches, entry)
				}
			}
		}
		if len(matches) != 1 {
			t.Fatalf("phase %s matched %d limits", phase, len(matches))
		}
		return matches[0]
	}
	a, b := selectLimit("a"), selectLimit("b")
	t.Run("wrong-phase", func(t *testing.T) {
		for _, parameter := range phaseData.ElectricalConnectionParameterDescriptionData {
			if row.MatchesPhaseLimit(b, parameter, model.ElectricalConnectionPhaseNameTypeA) {
				t.Fatal("phase B obligation binds to phase A")
			}
		}
	})
	fields := operandObject{"select.a.limit_id": *a.LimitId, "select.a.measurement_id": *a.MeasurementId, "select.b.limit_id": *b.LimitId}
	count := 0
	write := func(id model.LoadControlLimitIdType, value *model.ScaledNumberType) model.LoadControlLimitDataType {
		cmd := send(PhaseLimitWrite(id, value))
		count++
		return cmd.LoadControlLimitListData.LoadControlLimitData[0]
	}
	for _, phase := range []string{"a", "b"} {
		got := write(*selectLimit(phase).LimitId, model.NewScaledNumberType(raw.number("set_"+phase+"_amperes")))
		prefix := "set." + phase + "."
		fields[prefix+"limit_id"], fields[prefix+"active"], fields[prefix+"amperes"] = *got.LimitId, *got.IsLimitActive, got.Value.GetValue()
	}
	inversePhase := raw.string("inverse_phase")
	selected := selectLimit(inversePhase)
	inverse := write(*selected.LimitId, nil)
	fields["inverse.limit_id"], fields["inverse.active"], fields["write.count"] = *inverse.LimitId, *inverse.IsLimitActive, count
	readback := read(row.Function).(*model.LoadControlLimitListDataType)
	for i, entry := range initial.LoadControlLimitData {
		label := fmt.Sprintf("limit_%d", *entry.LimitId)
		switch *entry.LimitId {
		case *a.LimitId:
			label = "a"
		case *b.LimitId:
			label = "b"
		}
		got, ok := ReadPhaseLimit(*readback, *entry.LimitId)
		if !ok || got.IsLimitActive == nil || got.Value == nil {
			t.Fatalf("missing keyed readback at input index %d", i)
		}
		prefix := "readback.after_inverse." + label + "."
		fields[prefix+"amperes"], fields[prefix+"active"] = got.Value.GetValue(), *got.IsLimitActive
	}
	return operandObject{
		"driver_instance": "alpha", "remote_device": address, "entity": []any{float64(1)},
		"feature_type": string(row.Feature), "function": string(row.Function), "description_key": "limitId",
		"phase": inversePhase, "limit_type": string(*selected.LimitType), "limit_category": string(*selected.LimitCategory),
		"scope_type": string(*selected.ScopeType), "unit": string(*selected.Unit),
	}, fields
}

func operandPeriod(o operandObject) *model.TimePeriodType {
	return &model.TimePeriodType{
		StartTime: pointer(model.AbsoluteOrRelativeTimeType(o.string("start"))),
		EndTime:   pointer(model.AbsoluteOrRelativeTimeType(o.string("end"))),
	}
}

func replayMaximumSeries(t *testing.T, raw, state operandObject) (operandObject, operandObject) {
	row := replayRow(t, "energy.operation.modify_series_slot", "energy.series.slot_power_maximum", model.UseCaseNameTypeCoordinatedEVCharging, 2)
	var initial model.TimeSeriesListDataType
	for _, item := range state["series"].([]any) {
		entry := operandObject(item.(map[string]any))
		series := model.TimeSeriesDataType{TimeSeriesId: pointer(model.TimeSeriesIdType(entry.number("id"))), TimePeriod: operandPeriod(entry)}
		for _, value := range entry["slots"].([]any) {
			data := operandObject(value.(map[string]any))
			slot := model.TimeSeriesSlotType{TimeSeriesSlotId: pointer(model.TimeSeriesSlotIdType(data.number("id"))),
				Duration: pointer(model.DurationType(data.string("duration"))), MaxValue: model.NewScaledNumberType(data.number("max_watts"))}
			if forecast, ok := data["value_watts"].(float64); ok {
				slot.Value = model.NewScaledNumberType(forecast)
			}
			series.TimeSeriesSlot = append(series.TimeSeriesSlot, slot)
		}
		initial.TimeSeriesData = append(initial.TimeSeriesData, series)
	}
	const address = "d:_n:cevc-peer"
	series, other := *initial.TimeSeriesData[0].TimeSeriesId, *initial.TimeSeriesData[1].TimeSeriesId
	slot := model.TimeSeriesSlotIdType(raw.number("slot"))
	description := model.TimeSeriesDescriptionDataType{TimeSeriesId: &series, TimeSeriesType: pointer(model.TimeSeriesTypeTypeConstraints),
		TimeSeriesWriteable: pointer(true), Unit: pointer(model.UnitOfMeasurementTypeW)}
	send, read := boundCommandPeer(t, address, row.Feature, map[model.FunctionType]any{
		row.Function: &initial, row.Description: &model.TimeSeriesDescriptionListDataType{TimeSeriesDescriptionData: []model.TimeSeriesDescriptionDataType{description}},
	})
	if state["bound"] != true {
		t.Fatal("series operand requires a bound peer")
	}
	description = read(row.Description).(*model.TimeSeriesDescriptionListDataType).TimeSeriesDescriptionData[0]
	if !row.MatchesSeries(description) {
		t.Fatal("series description failed to bind")
	}
	before := read(row.Function).(*model.TimeSeriesListDataType)
	if !reflect.DeepEqual(&initial, before) {
		t.Fatal("series peer readback differs from the native inputs")
	}
	lookup := func(list *model.TimeSeriesListDataType, id model.TimeSeriesIdType) model.TimeSeriesDataType {
		t.Helper()
		for _, entry := range list.TimeSeriesData {
			if equalPointer(entry.TimeSeriesId, id) {
				return entry
			}
		}
		t.Fatalf("series %d missing from readback", id)
		return model.TimeSeriesDataType{}
	}
	siblings := func(entry model.TimeSeriesDataType) []model.TimeSeriesSlotType {
		return slices.DeleteFunc(slices.Clone(entry.TimeSeriesSlot), func(candidate model.TimeSeriesSlotType) bool { return matchesSeriesSlot(candidate, slot) })
	}
	period, duration, maximum := *operandPeriod(raw), model.DurationType(raw.string("duration")), *model.NewScaledNumberType(raw.number("max_watts"))
	t.Run("missing-slot", func(t *testing.T) {
		if _, ok := SeriesSlotWrite(*before, other, slot+1, period, duration, maximum); ok {
			t.Fatal("absent slot accepted")
		}
	})
	write, ok := SeriesSlotWrite(*before, series, slot, period, duration, maximum)
	if !ok {
		t.Fatal("maximum series write rejected")
	}
	var writes []model.CmdType
	transmit := func(cmd model.CmdType) model.CmdType {
		wire := send(cmd)
		writes = append(writes, wire)
		return wire
	}
	wire := transmit(write)
	sent := lookup(wire.TimeSeriesListData, series)
	after := read(row.Function).(*model.TimeSeriesListDataType)
	got := lookup(after, series)
	inverse, ok := SeriesSlotInverse(*after, series, slot)
	if !ok {
		t.Fatal("selected-slot inverse unavailable")
	}
	filter := transmit(inverse).Filter[0]
	final := read(row.Function).(*model.TimeSeriesListDataType)
	if _, found := ReadSeriesSlot(*final, series, slot); found {
		t.Fatal("the keyed inverse left the selected slot in readback")
	}
	recordSlot := func(fields operandObject, prefix string, data *model.TimeSeriesListDataType) {
		t.Helper()
		entry, found := ReadSeriesSlot(*data, series, slot)
		if !found {
			t.Fatalf("no matching %s", prefix)
		}
		fields[prefix+"max_watts"], fields[prefix+"value_watts"], fields[prefix+"duration"] = entry.MaxValue.GetValue(), entry.Value.GetValue(), *entry.Duration
		if prefix == "write.slot." {
			fields[prefix+"id"] = *entry.TimeSeriesSlotId
		}
	}
	fields := operandObject{
		"write.count": len(writes), "write.series": *sent.TimeSeriesId, "write.partial": wire.Filter[0].CmdControl.Partial != nil,
		"write.start": *sent.TimePeriod.StartTime, "write.end": *sent.TimePeriod.EndTime, "write.slot_count": len(sent.TimeSeriesSlot),
		"write.sibling_unchanged": reflect.DeepEqual(siblings(sent), siblings(lookup(before, series))),
		"readback.series":         *got.TimeSeriesId, "readback.start": *got.TimePeriod.StartTime, "readback.end": *got.TimePeriod.EndTime,
		"readback.slot_count_after_write":        len(got.TimeSeriesSlot),
		"readback.sibling_unchanged_after_write": reflect.DeepEqual(siblings(got), siblings(lookup(before, series))),
		"inverse.series":                         *filter.TimeSeriesListDataSelectors.TimeSeriesId, "inverse.delete": filter.CmdControl.Delete != nil,
		"inverse.slot_selector_present":     filter.TimeSeriesListDataSelectors.TimeSeriesSlotId != nil,
		"inverse.slot_element_marked":       filter.TimeSeriesDataElements.TimeSeriesSlot != nil,
		"readback.slot_count_after_inverse": len(lookup(final, series).TimeSeriesSlot),
		"readback.other_series_unchanged":   reflect.DeepEqual(lookup(final, other), lookup(before, other)),
	}
	recordSlot(fields, "write.slot.", wire.TimeSeriesListData)
	recordSlot(fields, "readback.slot.", after)
	return operandObject{"driver_instance": "alpha", "remote_device": address, "entity": []any{float64(1)},
		"feature_type": string(row.Feature), "function": string(*wire.Function), "description_key": "timeSeriesId",
		"series": float64(*description.TimeSeriesId), "slot": float64(slot), "series_type": string(*description.TimeSeriesType),
		"writeable": *description.TimeSeriesWriteable, "unit": string(*description.Unit)}, fields
}

func operandTariffDescription(id model.TariffIdType, item operandObject, scope model.ScopeTypeType, writable bool) model.IncentiveTableDescriptionType {
	return model.IncentiveTableDescriptionType{
		TariffDescription: &model.TariffDescriptionDataType{
			TariffId: &id, ScopeType: &scope, TariffWriteable: &writable, Label: pointer(model.LabelType(item.string("label"))),
		},
		Tier: []model.IncentiveTableDescriptionTierType{{
			TierDescription: &model.TierDescriptionDataType{TierId: pointer(model.TierIdType(item.number("tier"))), TierType: pointer(model.TierTypeType(item.string("tier_type")))},
			BoundaryDescription: []model.TierBoundaryDescriptionDataType{{
				BoundaryId: pointer(model.TierBoundaryIdType(item.number("boundary"))), BoundaryType: pointer(model.TierBoundaryTypeType(item.string("boundary_type"))),
			}},
			IncentiveDescription: []model.IncentiveDescriptionDataType{{
				IncentiveId: pointer(model.IncentiveIdType(item.number("incentive"))), IncentiveType: pointer(model.IncentiveTypeType(item.string("incentive_type"))),
			}},
		}},
	}
}

func operandTariffValues(id model.TariffIdType, item operandObject) model.IncentiveTableType {
	relative := func(key string) *model.AbsoluteOrRecurringTimeType {
		return &model.AbsoluteOrRecurringTimeType{Relative: pointer(model.DurationType(item.string(key)))}
	}
	return model.IncentiveTableType{
		Tariff: &model.TariffDataType{TariffId: &id},
		IncentiveSlot: []model.IncentiveTableIncentiveSlotType{{
			TimeInterval: &model.TimeTableDataType{
				TimeTableId: pointer(model.TimeTableIdType(item.number("table"))), TimeSlotId: pointer(model.TimeSlotIdType(item.number("slot"))),
				StartTime: relative("start_relative"), EndTime: relative("end_relative"),
			},
			Tier: []model.IncentiveTableTierType{{
				Tier: &model.TierDataType{TierId: pointer(model.TierIdType(item.number("tier")))},
				Boundary: []model.TierBoundaryDataType{{
					BoundaryId:         pointer(model.TierBoundaryIdType(item.number("boundary"))),
					LowerBoundaryValue: model.NewScaledNumberType(item.number("lower")), UpperBoundaryValue: model.NewScaledNumberType(item.number("upper")),
				}},
				Incentive: []model.IncentiveDataType{{IncentiveId: pointer(model.IncentiveIdType(item.number("incentive"))), Value: model.NewScaledNumberType(item.number("value"))}},
			}},
		}},
	}
}

func replayIncentiveTariff(t *testing.T, raw, state operandObject) (operandObject, operandObject) {
	row := replayRow(t, "energy.operation.write_incentive_slot", "energy.incentive.incentive_value", model.UseCaseNameTypeCoordinatedEVCharging, 3)
	scope, writable := model.ScopeTypeType(state.string("scope_type")), state["writeable"].(bool)
	var initialDescriptions model.IncentiveTableDescriptionDataType
	var initialValues model.IncentiveTableDataType
	for _, item := range state["tariffs"].([]any) {
		entry := operandObject(item.(map[string]any))
		id := model.TariffIdType(entry.number("id"))
		initialDescriptions.IncentiveTableDescription = append(initialDescriptions.IncentiveTableDescription, operandTariffDescription(id, entry.object("description"), scope, writable))
		initialValues.IncentiveTable = append(initialValues.IncentiveTable, operandTariffValues(id, entry.object("values")))
	}
	const address = "d:_n:cevc-peer"
	send, read := boundCommandPeer(t, address, row.Feature, map[model.FunctionType]any{row.Description: &initialDescriptions, row.Function: &initialValues})
	if state["bound"] != true {
		t.Fatal("tariff operand requires a bound peer")
	}
	id := model.TariffIdType(raw.number("tariff"))
	description := operandTariffDescription(id, raw.object("description"), scope, writable)
	values := operandTariffValues(id, raw.object("values"))
	readDescriptions := func() *model.IncentiveTableDescriptionDataType {
		return read(row.Description).(*model.IncentiveTableDescriptionDataType)
	}
	readValues := func() *model.IncentiveTableDataType { return read(row.Function).(*model.IncentiveTableDataType) }
	findDescription := func(data *model.IncentiveTableDescriptionDataType, tariff model.TariffIdType) *model.IncentiveTableDescriptionType {
		for _, entry := range data.IncentiveTableDescription {
			if entry.TariffDescription != nil && equalPointer(entry.TariffDescription.TariffId, tariff) {
				return &entry
			}
		}
		return nil
	}
	beforeDescriptions, beforeValues := readDescriptions(), readValues()
	if !reflect.DeepEqual(&initialDescriptions, beforeDescriptions) || !reflect.DeepEqual(&initialValues, beforeValues) {
		t.Fatal("tariff peer readback differs from the native inputs")
	}
	selected := findDescription(beforeDescriptions, id)
	if selected == nil || !row.MatchesTariff(*selected.TariffDescription) {
		t.Fatal("tariff description failed to bind")
	}
	t.Run("different-tariff", func(t *testing.T) {
		foreign := values
		foreign.Tariff = &model.TariffDataType{TariffId: pointer(id + 1)}
		if _, ok := IncentiveTariffWrite(row, *beforeDescriptions, *beforeValues, description, foreign); ok {
			t.Fatal("foreign tariff values accepted with the selected description")
		}
	})

	commands, ok := IncentiveTariffWrite(row, *beforeDescriptions, *beforeValues, description, values)
	if !ok {
		t.Fatal("tariff write rejected")
	}
	fields := operandObject{}
	var count, filters int
	transmit := func(cmd model.CmdType) model.CmdType {
		wire := send(cmd)
		count++
		filters += len(wire.Filter)
		return wire
	}
	var descriptionAfterWrite *model.IncentiveTableDescriptionType
	var valuesFunction model.FunctionType
	for _, step := range raw["sequence"].([]any) {
		switch step {
		case "WriteDescription":
			wire := transmit(commands[0])
			sent := findDescription(wire.IncentiveTableDescriptionData, id)
			if sent == nil {
				t.Fatal("keyed description missing from write")
			}
			fields["write.description.tariff"] = *sent.TariffDescription.TariffId
		case "WriteValues":
			wire := transmit(commands[1])
			valuesFunction = *wire.Function
			sent, found := ReadIncentiveTariff(*wire.IncentiveTableData, id)
			if !found {
				t.Fatal("keyed values missing from write")
			}
			fields["write.values.tariff"] = *sent.Tariff.TariffId
			descriptionAfterWrite = findDescription(readDescriptions(), id)
			got, found := ReadIncentiveTariff(*readValues(), id)
			if descriptionAfterWrite == nil || !found {
				t.Fatal("keyed tariff readback missing")
			}
			recordTariffReadback(fields, *descriptionAfterWrite, got)
		case "InverseValues":
			wire := transmit(IncentiveTariffInverse(*readValues(), id))
			fields["inverse.values.tariff"] = *wire.Filter[0].IncentiveTableDataSelectors.Tariff.TariffId
			_, present := ReadIncentiveTariff(*readValues(), id)
			fields["readback.after_values_inverse.values_present"] = present
			fields["readback.after_values_inverse.description_unchanged"] = reflect.DeepEqual(findDescription(readDescriptions(), id), descriptionAfterWrite)
		case "InverseDescription":
			_, valuesPresent := ReadIncentiveTariff(*readValues(), id)
			t.Logf("unsupported InverseDescription: after the values inverse, description present = %t, values present = %t",
				findDescription(readDescriptions(), id) != nil, valuesPresent)
		default:
			t.Fatalf("unknown tariff sequence step: %v", step)
		}
	}
	finalDescriptions, finalValues := readDescriptions(), readValues()
	otherUnchanged := true
	for _, entry := range beforeValues.IncentiveTable {
		other := *entry.Tariff.TariffId
		if other == id {
			continue
		}
		got, found := ReadIncentiveTariff(*finalValues, other)
		otherUnchanged = otherUnchanged && found && reflect.DeepEqual(got, entry) &&
			reflect.DeepEqual(findDescription(beforeDescriptions, other), findDescription(finalDescriptions, other))
	}
	fields["readback.other_tariff_unchanged"], fields["write.count"], fields["write.filter_count"] = otherUnchanged, count, filters
	return operandObject{"driver_instance": "alpha", "remote_device": address, "entity": []any{float64(1)},
		"feature_type": string(row.Feature), "function": string(row.Description), "description_key": "tariffId",
		"values_function": string(valuesFunction), "tariff": float64(*selected.TariffDescription.TariffId),
		"scope_type": string(*selected.TariffDescription.ScopeType), "writeable": *selected.TariffDescription.TariffWriteable}, fields
}

func recordTariffReadback(fields operandObject, description model.IncentiveTableDescriptionType, values model.IncentiveTableType) {
	d, tier := description.TariffDescription, description.Tier[0]
	fields["readback.tariff"] = *d.TariffId
	descriptionFields := operandObject{
		"scope_type": *d.ScopeType, "writeable": *d.TariffWriteable, "label": *d.Label,
		"tier": *tier.TierDescription.TierId, "tier_type": *tier.TierDescription.TierType,
		"boundary": *tier.BoundaryDescription[0].BoundaryId, "boundary_type": *tier.BoundaryDescription[0].BoundaryType,
		"incentive": *tier.IncentiveDescription[0].IncentiveId, "incentive_type": *tier.IncentiveDescription[0].IncentiveType,
	}
	slot := values.IncentiveSlot[0]
	valueTier := slot.Tier[0]
	boundary, incentive := valueTier.Boundary[0], valueTier.Incentive[0]
	valueFields := operandObject{
		"table": *slot.TimeInterval.TimeTableId, "slot": *slot.TimeInterval.TimeSlotId,
		"start_relative": *slot.TimeInterval.StartTime.Relative, "end_relative": *slot.TimeInterval.EndTime.Relative,
		"tier": *valueTier.Tier.TierId, "boundary": *boundary.BoundaryId,
		"lower": boundary.LowerBoundaryValue.GetValue(), "upper": boundary.UpperBoundaryValue.GetValue(),
		"incentive": *incentive.IncentiveId, "value": incentive.Value.GetValue(),
	}
	for key, value := range descriptionFields {
		fields["readback.description."+key] = value
	}
	for key, value := range valueFields {
		fields["readback.values."+key] = value
	}
}

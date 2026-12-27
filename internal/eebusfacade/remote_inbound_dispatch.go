package eebusfacade

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	rows "github.com/Project-Helianthus/helianthus-eebusreg/driver/rows/inbound"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type inboundCommandTarget struct {
	QualifiedInboundCommand
	feature inboundCommandFeature
	limit   spinemodel.LoadControlLimitIdType
	series  spinemodel.TimeSeriesIdType
	// permitted is the device-reported current set; its envelope is Minimum and Maximum.
	permitted []spinemodel.ScaledNumberSetType
}

func (useCases *remoteUseCases) inboundTargets(ski string, remote *remoteRetainedRemote, generation uint64) []inboundCommandTarget {
	var out []inboundCommandTarget
	for _, feature := range useCases.inboundFeatures(ski, remote, generation) {
		if _, bound := useCases.boundClient(ski, generation, feature.server); !bound {
			continue
		}
		base := QualifiedInboundCommand{Device: remote.deviceAddress, Entity: slices.Clone(feature.entity.address),
			EntityType: feature.entity.entityType, Operation: feature.operation, Connector: slices.Clone(feature.connector)}
		descriptions := useCases.inboundData(ski, generation, feature.server, feature.row.Description)
		values := useCases.inboundData(ski, generation, feature.server, feature.row.Function)
		switch data := descriptions.(type) {
		case *spinemodel.LoadControlLimitDescriptionListDataType:
			limits, _ := values.(*spinemodel.LoadControlLimitListDataType)
			parameters, _ := useCases.inboundData(ski, generation, feature.circuit, inboundParameters).(*spinemodel.ElectricalConnectionParameterDescriptionListDataType)
			if data == nil || limits == nil || parameters == nil {
				continue
			}
			permitted, _ := useCases.inboundData(ski, generation, feature.circuit, inboundPermitted).(*spinemodel.ElectricalConnectionPermittedValueSetListDataType)
			limited := roomSetpointReadable(feature.circuit, inboundPermitted)
			if limited && permitted == nil {
				continue
			}
			for _, phase := range []spinemodel.ElectricalConnectionPhaseNameType{"a", "b", "c"} {
				var id spinemodel.LoadControlLimitIdType
				var matched spinemodel.ElectricalConnectionParameterDescriptionDataType
				matches := 0
				for _, description := range data.LoadControlLimitDescriptionData {
					for _, parameter := range parameters.ElectricalConnectionParameterDescriptionData {
						if feature.row.MatchesPhaseLimit(description, parameter, phase) {
							id, matched = *description.LimitId, parameter
							matches++
						}
					}
				}
				value, present := rows.ReadPhaseLimit(*limits, id)
				if matches != 1 || !present || !remoteDeref(value.IsLimitChangeable) || value.IsLimitActive == nil {
					continue
				}
				current := inboundQuantity(value.Value, "unit.ampere")
				if current == nil {
					continue
				}
				target := inboundCommandTarget{QualifiedInboundCommand: base, feature: feature, limit: id}
				if limited {
					var bounded bool
					target.Minimum, target.Maximum, target.permitted, bounded = permittedCurrent(*permitted, matched)
					if !bounded {
						continue
					}
				}
				target.Feature = fmt.Sprintf("LoadControl/%v/%d/%d/%s", base.Entity, *feature.server.Address().Feature, id, phase)
				target.Phase, target.Current = string(phase), current
				out = append(out, target)
			}
		case *spinemodel.TimeSeriesDescriptionListDataType:
			series, _ := values.(*spinemodel.TimeSeriesListDataType)
			if data == nil || series == nil {
				continue
			}
			for _, description := range data.TimeSeriesDescriptionData {
				if !feature.row.MatchesSeries(description) {
					continue
				}
				id := *description.TimeSeriesId
				duplicates := 0
				for _, entry := range data.TimeSeriesDescriptionData {
					if entry.TimeSeriesId != nil && *entry.TimeSeriesId == id {
						duplicates++
					}
				}
				if duplicates != 1 {
					continue
				}
				for _, entry := range series.TimeSeriesData {
					if entry.TimeSeriesId == nil || *entry.TimeSeriesId != id || entry.TimePeriod == nil {
						continue
					}
					for _, slot := range entry.TimeSeriesSlot {
						slotID := uint64(remoteDeref(slot.TimeSeriesSlotId))
						if _, unique := rows.ReadSeriesSlot(*series, id, spinemodel.TimeSeriesSlotIdType(slotID)); !unique {
							continue
						}
						target := inboundCommandTarget{QualifiedInboundCommand: base, feature: feature, series: id}
						target.Feature = fmt.Sprintf("TimeSeries/%v/%d/%d/%d", base.Entity, *feature.server.Address().Feature, id, slotID)
						target.Series, target.Slot = uint64(id), &slotID
						out = append(out, target)
						if target.EntityType == string(spinemodel.EntityTypeTypeEV) && slot.TimeSeriesSlotId != nil {
							target.Operation = inboundCurve
							target.Observed = useCases.commandData[ski][inboundObservationKey(feature.server, feature.row.Function)].observed
							out = append(out, target)
						}
					}
				}
			}
		}
	}
	return out
}

func permittedCurrent(
	permitted spinemodel.ElectricalConnectionPermittedValueSetListDataType, parameter spinemodel.ElectricalConnectionParameterDescriptionDataType,
) (minimum, maximum *semreg.Quantity, sets []spinemodel.ScaledNumberSetType, ok bool) {
	var found []spinemodel.ScaledNumberSetType
	entries := 0
	for _, entry := range permitted.ElectricalConnectionPermittedValueSetData {
		if parameter.ParameterId == nil || entry.ParameterId == nil || *entry.ParameterId != *parameter.ParameterId ||
			remoteDeref(entry.ElectricalConnectionId) != remoteDeref(parameter.ElectricalConnectionId) {
			continue
		}
		entries++
		found = entry.PermittedValueSet
	}
	if entries > 1 {
		return nil, nil, nil, false
	}
	var ranges []spinemodel.ScaledNumberRangeType
	for _, set := range found {
		ranges = append(ranges, set.Range...)
	}
	envelope := func(bound func(spinemodel.ScaledNumberRangeType) *spinemodel.ScaledNumberType, direction float64) *semreg.Quantity {
		var widest *spinemodel.ScaledNumberType
		for _, entry := range ranges {
			value := bound(entry)
			if value == nil || value.Number == nil {
				return nil
			}
			if widest == nil || (value.GetValue()-widest.GetValue())*direction > 0 {
				widest = value
			}
		}
		return inboundQuantity(widest, "unit.ampere")
	}
	minimum = envelope(func(entry spinemodel.ScaledNumberRangeType) *spinemodel.ScaledNumberType { return entry.Min }, -1)
	maximum = envelope(func(entry spinemodel.ScaledNumberRangeType) *spinemodel.ScaledNumberType { return entry.Max }, 1)
	return minimum, maximum, found, true
}

// currentPermitted reports whether the number is a member of the device-reported
// set, so that the gaps inside its envelope stay refused. An absent set permits it.
func currentPermitted(sets []spinemodel.ScaledNumberSetType, number *spinemodel.ScaledNumberType) bool {
	value := heatingNumber(nativeSetpointNumber(number))
	listed := false
	for _, set := range sets {
		for _, entry := range set.Value {
			if entry.Number == nil {
				continue
			}
			listed = true
			exact := heatingNumber(nativeSetpointNumber(&entry))
			if withinSettingBounds(value, exact, exact) {
				return true
			}
		}
		for _, entry := range set.Range {
			var minimum, maximum string
			if entry.Min != nil && entry.Min.Number != nil {
				minimum = heatingNumber(nativeSetpointNumber(entry.Min))
			}
			if entry.Max != nil && entry.Max.Number != nil {
				maximum = heatingNumber(nativeSetpointNumber(entry.Max))
			}
			listed = true
			if withinSettingBounds(value, minimum, maximum) {
				return true
			}
		}
	}
	return !listed
}

func inboundQuantity(value *spinemodel.ScaledNumberType, unit semreg.DefinitionID) *semreg.Quantity {
	if value == nil || value.Number == nil || *value.Number < 0 {
		return nil
	}
	coefficient := strconv.FormatInt(int64(*value.Number), 10)
	exponent := int32(remoteDeref(value.Scale))
	if coefficient == "0" {
		exponent = 0
	} else {
		trimmed := strings.TrimRight(coefficient, "0")
		exponent += int32(len(coefficient) - len(trimmed))
		coefficient = trimmed
	}
	quantity := &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit}
	if quantity.Validate() != nil {
		return nil
	}
	return quantity
}

func (useCases *remoteUseCases) qualifiedInboundCommands(ski string, remote *remoteRetainedRemote, generation uint64) []QualifiedInboundCommand {
	var out []QualifiedInboundCommand
	for _, target := range useCases.inboundTargets(ski, remote, generation) {
		target := target
		command := target.QualifiedInboundCommand
		command.Execute = func(ctx context.Context, args []semreg.TypedField) (bool, *uint) {
			return useCases.executeInboundCommand(ctx, ski, generation, target, args)
		}
		out = append(out, command)
	}
	return out
}

func (useCases *remoteUseCases) executeInboundCommand(ctx context.Context, ski string, generation uint64, target inboundCommandTarget, args []semreg.TypedField) (bool, *uint) {
	useCases.mu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			useCases.mu.Unlock()
		}
	}
	defer unlock()
	if !useCases.writable(ctx, ski, generation) {
		return false, nil
	}
	for _, live := range useCases.inboundTargets(ski, useCases.remotes[ski], generation) {
		if live.Operation != target.Operation || live.Feature != target.Feature || !slices.Equal(live.Connector, target.Connector) || !sameRawRuntimeValue(live.feature.server, target.feature.server) {
			continue
		}
		cmd, ok := live.write(useCases.inboundData(ski, generation, live.feature.server, live.feature.row.Function), args)
		if !ok {
			return false, nil
		}
		client, _ := remoteSubscriptionClient(useCases.local, live.feature.row.Feature, false)
		server := live.feature.server
		pending, err := useCases.sendWrite(ski, client, server, cmd)
		if err != nil {
			return false, nil
		}
		if live.Operation == inboundSeries || live.Operation == inboundCurve {
			// A concurrent edit must not reuse sibling slots from before this write.
			delete(useCases.commandData[ski], inboundObservationKey(server, live.feature.row.Function))
		}
		unlock()
		reply := useCases.awaitWrite(ctx, server, pending)
		// A full list reply keeps the sibling baseline intact. Selection always uses the exact native IDs.
		_, _ = client.RequestRemoteData(live.feature.row.Function, nil, nil, server)
		return true, reply
	}
	return false, nil
}

func (target inboundCommandTarget) write(observed any, args []semreg.TypedField) (spinemodel.CmdType, bool) {
	fields := make(map[semreg.DefinitionID]semreg.Value, len(args))
	for _, arg := range args {
		if _, duplicate := fields[arg.ID]; duplicate {
			return spinemodel.CmdType{}, false
		}
		fields[arg.ID] = arg.Value
	}
	primary := fields[target.feature.row.CaseArgument]
	switch target.Operation {
	case inboundAllocation, inboundRecommendation:
		active := fields[target.feature.row.CaseArgument+"_active"].Boolean
		if active == nil || len(fields) != 1 && (len(fields) != 2 || primary.Quantity == nil) {
			break
		}
		if !*active {
			return rows.PhaseLimitWrite(target.limit, nil), true
		}
		number := inboundScaled(primary, "unit.ampere")
		if number != nil && withinSettingBounds(heatingNumber(nativeSetpointNumber(number)),
			currentBoundText(target.Minimum), currentBoundText(target.Maximum)) && currentPermitted(target.permitted, number) {
			return rows.PhaseLimitWrite(target.limit, number), true
		}
	case inboundCurve:
		series, _ := observed.(*spinemodel.TimeSeriesListDataType)
		present := fields["evse.coordination.curve.slots_present"].Boolean
		if series == nil || target.Slot == nil || len(fields) != 3 || present == nil || *present ||
			!inboundCurveKey(fields["evse.coordination.key.series"], uint64(target.series)) ||
			!inboundCurveKey(fields["evse.coordination.key.series_slot"], *target.Slot) {
			break
		}
		return rows.SeriesSlotInverse(*series, target.series, spinemodel.TimeSeriesSlotIdType(*target.Slot))
	case inboundSeries:
		identifier, hasIdentifier := fields["energy.series.identifier"]
		if hasIdentifier && (identifier.Text == nil || *identifier.Text != strconv.FormatUint(uint64(target.series), 10)) {
			break
		}
		permitted := 2
		if hasIdentifier {
			permitted++
		}
		maximum := inboundScaled(primary, "unit.watt")
		duration := inboundScaled(fields["energy.series.slot_duration"], "unit.second")
		series, _ := observed.(*spinemodel.TimeSeriesListDataType)
		if len(fields) != permitted || maximum == nil || duration == nil || duration.GetValue() <= 0 ||
			series == nil || target.Slot == nil {
			break
		}
		seconds := fields["energy.series.slot_duration"].Quantity.Number.Coefficient
		scale := int(remoteDeref(duration.Scale))
		switch {
		case scale >= 0:
			seconds += strings.Repeat("0", scale)
		case -scale >= len(seconds):
			seconds = "0." + strings.Repeat("0", -scale-len(seconds)) + seconds
		default:
			point := len(seconds) + scale
			seconds = seconds[:point] + "." + seconds[point:]
		}
		for _, entry := range series.TimeSeriesData {
			if entry.TimeSeriesId != nil && *entry.TimeSeriesId == target.series && entry.TimePeriod != nil {
				return rows.SeriesSlotWrite(*series, target.series, spinemodel.TimeSeriesSlotIdType(*target.Slot), *entry.TimePeriod, spinemodel.DurationType("PT"+seconds+"S"), *maximum)
			}
		}
	}
	return spinemodel.CmdType{}, false
}

func currentBoundText(bound *semreg.Quantity) string {
	if bound == nil {
		return ""
	}
	return bound.Number.Coefficient + "e" + strconv.Itoa(int(bound.Number.Exponent10))
}

func inboundCurveKey(value semreg.Value, id uint64) bool {
	q := value.Quantity
	if q == nil || q.Unit != "unit.one" || q.Validate() != nil || q.Number.Exponent10 < 0 || q.Number.Exponent10 > 19 {
		return false
	}
	return q.Number.Coefficient+strings.Repeat("0", int(q.Number.Exponent10)) == strconv.FormatUint(id, 10)
}

func inboundScaled(value semreg.Value, unit semreg.DefinitionID) *spinemodel.ScaledNumberType {
	q := value.Quantity
	if q == nil || q.Unit != unit || q.Validate() != nil || q.Number.Exponent10 < -128 || q.Number.Exponent10 > 127 {
		return nil
	}
	coefficient, err := strconv.ParseInt(q.Number.Coefficient, 10, 64)
	native := spinemodel.NumberType(coefficient)
	if err != nil || coefficient < 0 || int64(native) != coefficient {
		return nil
	}
	scale := spinemodel.ScaleType(q.Number.Exponent10)
	return &spinemodel.ScaledNumberType{Number: &native, Scale: &scale}
}

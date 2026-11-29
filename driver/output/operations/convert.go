package operations

import (
	"math"
	"math/big"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type convertedCurrent struct {
	amperes  int64
	declared bool
	inputs   []int64
}

func productionWatts(watts int64, activeWire bool) (int64, bool) {
	if !activeWire {
		return watts, watts >= 0
	}
	if watts == math.MinInt64 || watts > 0 {
		return 0, false
	}
	return -watts, true
}

func convertConsumption(capture Capture, evse, connector string, watts int64) (convertedCurrent, Outcome, bool) {
	view, err := evaluateCapture(capture)
	if err != nil {
		return convertedCurrent{}, unknownOutcome(reasonEvaluation), true
	}
	phases := phaseRecords(capture.Snapshot, view, connector)
	active, declared, inputs, ok := activeVoltages(phases)
	if !ok {
		return convertedCurrent{}, refusedOutcome(reasonPhases), true
	}
	amperes, ok := floorAmperes(watts, active)
	if !ok {
		return convertedCurrent{}, refusedOutcome(reasonVoltage), true
	}
	amperes = capAmperes(amperes, configuredCurrent(capture.Snapshot, view, evse))
	if belowFloor(amperes, publishedFloor(capture.Snapshot, view, connector, phases, activePhaseIDs(phases))) {
		amperes = 0
	}
	return convertedCurrent{amperes: amperes, declared: declared, inputs: inputs}, Outcome{}, false
}

func activeVoltages(phases []phaseRecord) ([]*big.Rat, bool, []int64, bool) {
	carrying := false
	for _, phase := range phases {
		if phase.carrying {
			carrying = true
			break
		}
	}
	var voltages []*big.Rat
	var inputs []int64
	declared := false
	for _, phase := range phases {
		use := phase.carrying
		if !carrying {
			use = phase.voltagePresent
		}
		if !use {
			continue
		}
		voltage := phase.voltage
		if voltage == nil {
			voltage = big.NewRat(nominalPhaseVoltage, 1)
			declared = true
		}
		whole, ok := ratInt(voltage)
		if ok {
			inputs = append(inputs, whole)
		}
		voltages = append(voltages, voltage)
	}
	return voltages, declared, inputs, len(voltages) > 0
}

func activePhaseIDs(phases []phaseRecord) map[string]struct{} {
	carrying := false
	for _, phase := range phases {
		if phase.carrying {
			carrying = true
			break
		}
	}
	ids := map[string]struct{}{}
	for _, phase := range phases {
		if phase.carrying || (!carrying && phase.voltagePresent) {
			ids[phase.id] = struct{}{}
		}
	}
	return ids
}

func floorAmperes(watts int64, voltages []*big.Rat) (int64, bool) {
	if watts < 0 {
		return 0, false
	}
	sum := new(big.Rat)
	for _, voltage := range voltages {
		if voltage == nil {
			return 0, false
		}
		sum.Add(sum, voltage)
	}
	if sum.Sign() <= 0 {
		return 0, false
	}
	quotient := new(big.Rat).SetInt64(watts)
	quotient.Quo(quotient, sum)
	if quotient.Sign() < 0 {
		return 0, false
	}
	whole := new(big.Int).Quo(quotient.Num(), quotient.Denom())
	if !whole.IsInt64() {
		return 0, false
	}
	return whole.Int64(), true
}

func capAmperes(amperes int64, configured *big.Rat) int64 {
	if configured == nil || configured.Sign() < 0 {
		return amperes
	}
	limit := floorRat(configured)
	if amperes > limit {
		return limit
	}
	return amperes
}

func belowFloor(amperes int64, floor *big.Rat) bool {
	if floor == nil {
		return amperes < minimumSignalledCurrent
	}
	return new(big.Rat).SetInt64(amperes).Cmp(floor) < 0
}

func floorRat(value *big.Rat) int64 {
	if value == nil || value.Sign() <= 0 {
		return 0
	}
	whole := new(big.Int).Quo(value.Num(), value.Denom())
	if !whole.IsInt64() {
		return math.MaxInt64
	}
	return whole.Int64()
}

func ratInt(value *big.Rat) (int64, bool) {
	if value == nil || !value.IsInt() || !value.Num().IsInt64() {
		return 0, false
	}
	return value.Num().Int64(), true
}

func quantityRat(value semreg.Value, unit string) (*big.Rat, bool) {
	if value.Kind != semreg.ValueQuantity || value.Quantity == nil || string(value.Quantity.Unit) != unit {
		return nil, false
	}
	coefficient := new(big.Int)
	if _, ok := coefficient.SetString(value.Quantity.Number.Coefficient, 10); !ok {
		return nil, false
	}
	number := new(big.Rat).SetInt(coefficient)
	exponent := value.Quantity.Number.Exponent10
	if exponent == 0 {
		return number, true
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(absExponent(exponent))), nil)
	if exponent > 0 {
		return number.Mul(number, new(big.Rat).SetInt(scale)), true
	}
	return number.Quo(number, new(big.Rat).SetInt(scale)), true
}

func absExponent(exponent int32) int32 {
	if exponent < 0 {
		return -exponent
	}
	return exponent
}

func quantityArgument(id string, whole int64, unit string) semreg.TypedField {
	coefficient, exponent := canonicalInteger(whole)
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{
		Kind: semreg.ValueQuantity,
		Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent},
			Unit:   semreg.DefinitionID(unit),
		},
	}}
}

func canonicalInteger(value int64) (string, int32) {
	if value == 0 {
		return "0", 0
	}
	sign := ""
	magnitude := value
	if value < 0 {
		sign = "-"
		magnitude = -value
	}
	text := big.NewInt(magnitude).String()
	exponent := int32(0)
	for strings.HasSuffix(text, "0") {
		text = strings.TrimSuffix(text, "0")
		exponent++
	}
	return sign + text, exponent
}

func booleanArgument(id string, value bool) semreg.TypedField {
	bit := value
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &bit}}
}

package operations

import (
	"math"
	"math/big"
	"sort"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type phaseSet map[string]struct{}

type phaseMemory struct {
	session string
	carried phaseSet
}

type convertedCurrent struct {
	amperes  int64
	declared bool
	inputs   []int64
	// capped reports that the station's configured current bounded the result.
	capped bool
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

func (m phaseMemory) follow(session, connection string) phaseMemory {
	if session != m.session || connection == connectionDisconnected {
		return phaseMemory{session: session}
	}
	return m
}

func (m phaseMemory) observe(carrying phaseSet) phaseMemory {
	carried := phaseSet{}
	for id := range m.carried {
		carried[id] = struct{}{}
	}
	for id := range carrying {
		carried[id] = struct{}{}
	}
	m.carried = carried
	return m
}

func (m phaseMemory) released(capture Capture, connector string) phaseMemory {
	view, err := evaluateCapture(capture)
	if err != nil {
		return phaseMemory{}
	}
	session := connectorSession(capture.Snapshot, connector)
	connection := connectionState(capture.Snapshot, view, connector)
	m = m.follow(session, connection)
	switch {
	case connection == connectionConnected || (connection == "" && session != ""):
		return m.observe(carryingPhases(phaseRecords(capture.Snapshot, view, connector)))
	case connection == "":
		m.carried = nil
	}
	return m
}

func (m phaseMemory) counted(phases []phaseRecord, carrying phaseSet) phaseSet {
	counted := m.observe(carrying).carried
	if len(counted) == 0 {
		for _, phase := range phases {
			counted[phase.id] = struct{}{}
		}
	}
	return counted
}

func carryingPhases(phases []phaseRecord) phaseSet {
	carrying := phaseSet{}
	for _, phase := range phases {
		if phase.carrying {
			carrying[phase.id] = struct{}{}
		}
	}
	return carrying
}

func convertConsumption(capture Capture, evse, connector string, watts int64, memory *phaseMemory) (convertedCurrent, Outcome, bool) {
	view, err := evaluateCapture(capture)
	if err != nil {
		return convertedCurrent{}, unknownOutcome(reasonEvaluation), true
	}
	phases := phaseRecords(capture.Snapshot, view, connector)
	connection := connectionState(capture.Snapshot, view, connector)
	*memory = memory.follow(connectorSession(capture.Snapshot, connector), connection)
	carrying := carryingPhases(phases)
	if connection != connectionDisconnected {
		*memory = memory.observe(carrying)
	}
	if len(phases) == 0 {
		return convertedCurrent{}, refusedOutcome(reasonPhases), true
	}
	counted := memory.counted(phases, carrying)
	active, declared, inputs, ok := activeVoltages(phases, counted, stationSource(capture.Snapshot, connector))
	if !ok {
		return convertedCurrent{}, refusedOutcome(reasonPhases), true
	}
	amperes, ok := floorAmperes(watts, active)
	if !ok {
		return convertedCurrent{}, refusedOutcome(reasonVoltage), true
	}
	configured := configuredCurrent(capture.Snapshot, view, evse)
	amperes = capAmperes(amperes, configured)
	if belowFloor(amperes, publishedFloor(capture.Snapshot, view, connector, phases, counted)) {
		amperes = 0
	}
	capped := configured != nil && configured.Sign() >= 0
	return convertedCurrent{amperes: amperes, declared: declared, inputs: inputs, capped: capped}, Outcome{}, false
}

func activeVoltages(phases []phaseRecord, counted phaseSet, station semreg.SourceID) ([]*big.Rat, bool, []int64, bool) {
	measured := map[string]map[semreg.SourceID]*big.Rat{}
	others := map[semreg.SourceID]struct{}{}
	for _, phase := range phases {
		measured[phase.id] = phase.voltages
		if _, active := counted[phase.id]; !active {
			continue
		}
		for source := range phase.voltages {
			if source != station {
				others[source] = struct{}{}
			}
		}
	}
	ids := make([]string, 0, len(counted))
	for id := range counted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var voltages []*big.Rat
	var inputs []int64
	declared := false
	for _, id := range ids {
		voltage := measured[id][station]
		if voltage == nil && len(others) == 1 {
			for source := range others {
				voltage = measured[id][source]
			}
		}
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

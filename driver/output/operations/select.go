package operations

import (
	"math/big"
	"sort"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type phaseRecord struct {
	id              string
	voltages        map[semreg.SourceID]*big.Rat
	published       bool // the capture holds a voltage or a current of the phase
	currentMeasured bool
	carrying        bool
	currentChoices  int
	vehicleMinimums []*big.Rat
}

func evaluateCapture(capture Capture) (map[semreg.CandidateID]semreg.EvaluatedFact, error) {
	view, err := semreg.EvaluateSnapshot(capture.Snapshot, capture.Context)
	if err != nil {
		return nil, err
	}
	index := make(map[semreg.CandidateID]semreg.EvaluatedFact, len(view.Facts))
	for _, fact := range view.Facts {
		index[fact.CandidateID] = fact
	}
	return index, nil
}

func oneConnector(snapshot semreg.Snapshot, evse string) (string, Outcome, bool) {
	var connectors []string
	for _, relation := range snapshot.Relations {
		if relation.State != semreg.LinkQualified || relation.Definition != semreg.PackElement(definitionRef(packEVSE, relationEVSEConnector)) ||
			string(relation.From) != evse {
			continue
		}
		connectors = append(connectors, string(relation.To))
	}
	sort.Strings(connectors)
	connectors = uniqueStrings(connectors)
	if len(connectors) != 1 {
		return "", refusedOutcome(reasonConnectors), true
	}
	return connectors[0], Outcome{}, false
}

func connectorSession(snapshot semreg.Snapshot, connector string) string {
	var sessions []string
	for _, relation := range snapshot.Relations {
		if relation.State != semreg.LinkQualified || relation.Definition != semreg.PackElement(definitionRef(packEVSE, relationConnectorSession)) ||
			string(relation.From) != connector {
			continue
		}
		sessions = append(sessions, string(relation.To))
	}
	sort.Strings(sessions)
	return strings.Join(uniqueStrings(sessions), "\x00")
}

func connectionState(snapshot semreg.Snapshot, view map[semreg.CandidateID]semreg.EvaluatedFact, connector string) string {
	found := ""
	count := 0
	for _, envelope := range snapshot.Facts {
		if !factOn(envelope.Key, factConnection, dimensionConnector, connector) {
			continue
		}
		for _, candidate := range envelope.Candidates {
			value, ok := usableValue(candidate, view, factConnection)
			if !ok || value.Kind != semreg.ValueSymbol || value.Symbol == nil || !value.Symbol.Known {
				continue
			}
			count++
			found = value.Symbol.Token
		}
	}
	if count != 1 {
		return ""
	}
	return found
}

func phaseRecords(snapshot semreg.Snapshot, view map[semreg.CandidateID]semreg.EvaluatedFact, connector string) []phaseRecord {
	byID := map[string]*phaseRecord{}
	for id := range connectorPhases(snapshot, connector) {
		byID[id] = &phaseRecord{id: id, voltages: map[semreg.SourceID]*big.Rat{}}
	}
	for _, envelope := range snapshot.Facts {
		phaseID, kind, ok := phaseFact(envelope.Key)
		if !ok {
			continue
		}
		phase := byID[phaseID]
		if phase == nil {
			continue
		}
		phase.published = phase.published || kind == factVoltage || kind == factCurrent
		switch kind {
		case factVoltage:
			phase.measureVoltage(envelope, view)
		case factCurrent:
			current, usable := oneQuantity(envelope, view, factCurrent, unitAmpere)
			phase.currentMeasured = phase.currentMeasured || usable
			if !usable || current.Sign() <= 0 {
				break
			}
			phase.currentChoices++
			phase.carrying = phase.currentChoices == 1
		case factVehicleMinimumCurrent:
			if minimum, usable := oneQuantity(envelope, view, factVehicleMinimumCurrent, unitAmpere); usable {
				phase.vehicleMinimums = append(phase.vehicleMinimums, minimum)
			}
		}
	}
	records := make([]phaseRecord, 0, len(byID))
	for _, phase := range byID {
		records = append(records, *phase)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].id < records[j].id })
	return records
}

func (phase *phaseRecord) measureVoltage(envelope semreg.FactEnvelope, view map[semreg.CandidateID]semreg.EvaluatedFact) {
	for _, candidate := range envelope.Candidates {
		value, ok := usableValue(candidate, view, factVoltage)
		if !ok || candidate.Origin.Kind == semreg.OriginDeclared {
			continue
		}
		voltage, ok := quantityRat(value, unitVolt)
		if !ok || voltage.Sign() <= 0 {
			continue
		}
		var source semreg.SourceID
		if candidate.Origin.SourceID != nil {
			source = *candidate.Origin.SourceID
		}
		if _, again := phase.voltages[source]; again {
			voltage = nil
		}
		phase.voltages[source] = voltage
	}
}

func stationSource(snapshot semreg.Snapshot, connector string) semreg.SourceID {
	capability, ok := admittedCapability(snapshot, definitionRef(packEVSE, capabilityAllocatedCurrent), connector)
	if !ok {
		return ""
	}
	for _, binding := range snapshot.Bindings {
		if binding.BindingID == capability.BindingID {
			return binding.SourceID
		}
	}
	return ""
}

func phaseFact(key semreg.FactKey) (string, string, bool) {
	if key.PackID != packEVSE || string(key.PackVersion) != packVersion {
		return "", "", false
	}
	switch string(key.FactID) {
	case factVoltage, factCurrent, factVehicleMinimumCurrent:
	default:
		return "", "", false
	}
	text, ok := dimensionText(key, dimensionPhase)
	if !ok {
		return "", "", false
	}
	return text, string(key.FactID), true
}

// measuredQuality is the candidate SemReg has selected. Stored freshness and
// availability are not used; evaluation supplies those separately.
func measuredQuality(quality semreg.Quality) bool {
	return quality.Validity == semreg.ValidityGood &&
		quality.Qualification == semreg.QualificationQualified &&
		quality.Promotion == semreg.PromotionPromoted
}

func usableValue(candidate semreg.FactCandidate, view map[semreg.CandidateID]semreg.EvaluatedFact, fact string) (semreg.Value, bool) {
	if string(candidate.Key.FactID) != fact || candidate.Value == nil || !measuredQuality(candidate.Quality) {
		return semreg.Value{}, false
	}
	evaluated, ok := view[candidate.CandidateID]
	if !ok || evaluated.Freshness != semreg.FreshnessFresh || evaluated.EffectiveAvailability != semreg.AvailabilityAvailable {
		return semreg.Value{}, false
	}
	return *candidate.Value, true
}

func oneQuantity(envelope semreg.FactEnvelope, view map[semreg.CandidateID]semreg.EvaluatedFact, fact, unit string) (*big.Rat, bool) {
	var found *big.Rat
	count := 0
	for _, candidate := range envelope.Candidates {
		value, ok := usableValue(candidate, view, fact)
		if !ok {
			continue
		}
		number, ok := quantityRat(value, unit)
		if !ok {
			continue
		}
		count++
		found = number
	}
	if count != 1 {
		return nil, false
	}
	return found, true
}

func configuredCurrent(snapshot semreg.Snapshot, view map[semreg.CandidateID]semreg.EvaluatedFact, evse string) *big.Rat {
	var found *big.Rat
	count := 0
	for _, envelope := range snapshot.Facts {
		if !factOn(envelope.Key, factConfiguredCurrent, dimensionEVSE, evse) {
			continue
		}
		number, ok := oneQuantity(envelope, view, factConfiguredCurrent, unitAmpere)
		if !ok {
			continue
		}
		count++
		found = number
	}
	if count != 1 {
		return nil
	}
	return found
}

func publishedFloor(snapshot semreg.Snapshot, view map[semreg.CandidateID]semreg.EvaluatedFact, connector string, phases []phaseRecord, active map[string]struct{}) *big.Rat {
	for _, envelope := range snapshot.Facts {
		if factOn(envelope.Key, factMinimumChargeCurrent, dimensionConnector, connector) {
			if number, ok := oneQuantity(envelope, view, factMinimumChargeCurrent, unitAmpere); ok {
				return number
			}
		}
	}
	var floor *big.Rat
	for _, phase := range phases {
		if _, ok := active[phase.id]; !ok {
			continue
		}
		for _, minimum := range phase.vehicleMinimums {
			// One current is sent for every active phase, so the highest minimum is the floor.
			if floor == nil || minimum.Cmp(floor) > 0 {
				floor = minimum
			}
		}
	}
	return floor
}

func connectorPhases(snapshot semreg.Snapshot, connector string) map[string]struct{} {
	allowed := map[string]struct{}{}
	for _, relation := range snapshot.Relations {
		if relation.State != semreg.LinkQualified || relation.Definition != semreg.PackElement(definitionRef(packEVSE, relationConnectorPhase)) ||
			string(relation.From) != connector {
			continue
		}
		allowed[string(relation.To)] = struct{}{}
	}
	return allowed
}

func factOn(key semreg.FactKey, fact, dimension, text string) bool {
	if key.PackID != packEVSE || string(key.PackVersion) != packVersion || string(key.FactID) != fact {
		return false
	}
	got, ok := dimensionText(key, dimension)
	return ok && got == text
}

func dimensionText(key semreg.FactKey, id string) (string, bool) {
	for _, dimension := range key.Dimensions {
		if string(dimension.ID) != id {
			continue
		}
		if dimension.Value.Kind != semreg.ValueText || dimension.Value.Text == nil {
			return "", false
		}
		return *dimension.Value.Text, true
	}
	return "", false
}

func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := []string{values[0]}
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

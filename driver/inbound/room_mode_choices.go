package inbound

import (
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const roomModeOperation = "thermal.room.operation_set_zone_mode"
const roomModeSupported = "thermal.room.mode_zone_supported"
const dhwModeOperation = "thermal.operation.set_dhw_mode"
const dhwModeSupported = "thermal.mode.dhw_supported"

func observedRoomChoice(value *semreg.Value) (semreg.TypedField, bool) {
	if value == nil || value.Symbol == nil || !value.Symbol.Known ||
		value.Symbol.Namespace != "thermal.room.mode_zone" {
		return semreg.TypedField{}, false
	}
	token := strings.TrimPrefix(value.Symbol.Token, "thermal.room.mode_zone.")
	return semreg.TypedField{ID: roomModeSupported, Value: semreg.Value{
		Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{{Namespace: roomModeSupported, Token: token, Known: true}},
	}}, true
}

func modeChoice(operationID string, value *semreg.Value, listed []string) (semreg.TypedField, bool) {
	var supported semreg.DefinitionID
	switch operationID {
	case roomModeOperation:
		if len(listed) == 0 {
			return observedRoomChoice(value)
		}
		supported = roomModeSupported
	case dhwModeOperation:
		supported = dhwModeSupported
	}
	if supported == "" || len(listed) == 0 {
		return semreg.TypedField{}, false
	}
	symbols := make([]semreg.Symbol, 0, len(listed))
	for _, token := range listed {
		symbols = append(symbols, semreg.Symbol{Namespace: supported, Token: token, Known: true})
	}
	return semreg.TypedField{ID: supported, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: symbols}}, true
}

func modeChoiceSample(fact placedFact, sample driver.Sample, listed []string) (driver.Sample, bool) {
	choice, ok := modeChoice(fact.operation, factValue(fact), listed)
	if !ok {
		return driver.Sample{}, false
	}
	sample.From.For.Key.FactID = choice.ID
	sample.From.PathKey += "/supported-choice"
	sample.Candidate.Key = sample.From.For.Key
	sample.Candidate.CandidateID = roomChoiceCandidateID(sample.Candidate.CandidateID)
	sample.Candidate.Value = &choice.Value
	sample.Candidate.Revision = semreg.Uint64(strconv.FormatUint(fact.choiceRevision, 10))
	if len(listed) != 0 && fact.freshness == semreg.FreshnessFresh && fact.availability == semreg.AvailabilityAvailable {
		sample.Candidate.FreshnessPolicy = semreg.FreshnessPolicy{
			PolicyID: "policy.declared_choices", Version: "1.0.0",
			FreshForNS: "9223372036854775806", RetainForNS: "9223372036854775807", MaxWallUncertaintyNS: "0",
		}
	}
	return sample, true
}

func roomChoiceCandidateID(id semreg.CandidateID) semreg.CandidateID {
	return id + ".supported-choice"
}

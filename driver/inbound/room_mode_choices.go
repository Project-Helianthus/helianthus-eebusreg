package inbound

import (
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const roomModeOperation = "thermal.room.operation_set_zone_mode"
const roomModeSupported = "thermal.room.mode_zone_supported"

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

func roomChoiceSample(fact placedFact, sample driver.Sample) (driver.Sample, bool) {
	if fact.operation != roomModeOperation {
		return driver.Sample{}, false
	}
	choice, ok := observedRoomChoice(factValue(fact))
	if !ok {
		return driver.Sample{}, false
	}
	sample.From.For.Key.FactID = choice.ID
	sample.From.PathKey += "/supported-choice"
	sample.Candidate.Key = sample.From.For.Key
	sample.Candidate.CandidateID = roomChoiceCandidateID(sample.Candidate.CandidateID)
	sample.Candidate.Value = &choice.Value
	return sample, true
}

func roomChoiceCandidateID(id semreg.CandidateID) semreg.CandidateID {
	return id + ".supported-choice"
}

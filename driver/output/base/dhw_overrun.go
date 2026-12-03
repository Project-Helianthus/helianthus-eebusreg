package base

import (
	"strconv"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func effectiveFreshness(fact graph.LensFact, candidate *semreg.FactCandidate) semreg.Freshness {
	if evaluation, ok := evaluationFor(fact.Evaluation, candidate.CandidateID); ok {
		return evaluation.Freshness
	}
	return candidate.Quality.Freshness
}

func overrunObservation(element string, candidate *semreg.FactCandidate) *eebusruntime.DHWOverrunObservation {
	if element != "thermal.dhw.one_time_overrun" || candidate.Quality.Assertion != semreg.AssertionObserved ||
		candidate.BindingID == nil || candidate.SourceEpochID == nil || candidate.DriverGeneration == nil {
		return nil
	}
	receipt := candidate.Times.ReceiptMonotonic
	tick, err := strconv.ParseUint(string(receipt.Nanoseconds), 10, 64)
	if err != nil || receipt.ClockEpochID == "" {
		return nil
	}
	return &eebusruntime.DHWOverrunObservation{
		Binding: string(*candidate.BindingID), Epoch: string(*candidate.SourceEpochID),
		Generation: string(*candidate.DriverGeneration), Candidate: string(candidate.CandidateID),
		Revision: string(candidate.Revision), ClockEpoch: string(receipt.ClockEpochID), ReceiptNS: tick,
	}
}

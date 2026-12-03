package base

import (
	"strconv"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func (cut *preparedCut) retainOverrun(resource string, overrun *eebusfacade.DHWOverrunObservation) {
	if overrun == nil {
		return
	}
	if cut.overruns == nil {
		cut.overruns = make(map[string]*eebusfacade.DHWOverrunObservation)
	}
	cut.overruns[resource] = overrun
}

func effectiveFreshness(fact graph.LensFact, candidate *semreg.FactCandidate) semreg.Freshness {
	if evaluation, ok := evaluationFor(fact.Evaluation, candidate.CandidateID); ok {
		return evaluation.Freshness
	}
	return candidate.Quality.Freshness
}

func overrunObservation(candidate *semreg.FactCandidate) *eebusfacade.DHWOverrunObservation {
	if candidate.BindingID == nil || candidate.SourceEpochID == nil || candidate.DriverGeneration == nil {
		return nil
	}
	symbol := candidate.Value.Symbol
	if symbol == nil || !symbol.Known || symbol.Namespace != "thermal.dhw.one_time_overrun" {
		return nil
	}
	receipt := candidate.Times.ReceiptMonotonic
	tick, err := strconv.ParseUint(string(receipt.Nanoseconds), 10, 64)
	if err != nil || receipt.ClockEpochID == "" {
		return nil
	}
	return &eebusfacade.DHWOverrunObservation{
		Binding: string(*candidate.BindingID), Epoch: string(*candidate.SourceEpochID),
		Generation: string(*candidate.DriverGeneration), Candidate: string(candidate.CandidateID),
		Symbol: symbol.Token, Revision: string(candidate.Revision), ClockEpoch: string(receipt.ClockEpochID), ReceiptNS: tick,
	}
}

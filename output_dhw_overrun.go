package eebusruntime

import "slices"

const dhwOverrunElement = "thermal.dhw.one_time_overrun"

type dhwOverrunState struct {
	observation DHWOverrunObservation
	finished    bool
}

func (entity *boundEntity) observeDHWOverrun(result LensResult) bool {
	if result.Family != "dhw" {
		return false
	}
	if slices.Contains(result.MissingElements, dhwOverrunElement) {
		entity.dhwOverrun = nil
		return false
	}
	matches := func(fact LensFact) bool { return fact.Element == dhwOverrunElement }
	index := slices.IndexFunc(result.Facts, matches)
	if index < 0 {
		return false
	}
	fact := result.Facts[index]
	if slices.ContainsFunc(result.Facts[index+1:], matches) || fact.DHWOverrun == nil ||
		fact.Quality.Assertion != "observed" || fact.Value.Kind != "symbol" || fact.Value.Symbol == "" {
		entity.dhwOverrun = nil
		return false
	}
	current := *fact.DHWOverrun
	finished := fact.Value.Symbol == dhwOverrunElement+".finished"
	previous := entity.dhwOverrun
	entity.dhwOverrun = &dhwOverrunState{observation: current, finished: finished}
	return finished && current.Live && previous != nil && !previous.finished &&
		newDHWOverrunObservation(previous.observation, current)
}

func newDHWOverrunObservation(previous, current DHWOverrunObservation) bool {
	return current.Binding == previous.Binding && current.Epoch == previous.Epoch &&
		current.Generation == previous.Generation && current.ClockEpoch == previous.ClockEpoch &&
		current.ReceiptNS > previous.ReceiptNS &&
		(current.Candidate != previous.Candidate || current.Revision != previous.Revision)
}

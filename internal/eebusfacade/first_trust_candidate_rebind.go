package eebusfacade

import "bytes"

type firstTrustCandidateGenerationRebind struct {
	remote               []byte
	connection           uint64
	storeGeneration      uint64
	successfulRetirement bool
}

func (coordinator *firstTrustCoordinator) outgoingAttemptCandidateGenerationRebindLocked(
	remote []byte,
	connection uint64,
	successfulRetirement bool,
) *firstTrustCandidateGenerationRebind {
	candidate := coordinator.currentCandidate
	if !coordinator.outgoingAttemptCandidateCanRebindLocked(candidate, successfulRetirement) ||
		connection == 0 || connection != candidate.connection || !bytes.Equal(remote, candidate.remote) ||
		candidate.storeGeneration == 0 ||
		candidate.storeGeneration != coordinator.controlView.manifest.current.sequence ||
		candidate.storeGeneration != coordinator.selectedFirstTrustGenerationLocked() {
		return nil
	}
	return &firstTrustCandidateGenerationRebind{
		remote:               bytes.Clone(remote),
		connection:           connection,
		storeGeneration:      candidate.storeGeneration,
		successfulRetirement: successfulRetirement,
	}
}

func (coordinator *firstTrustCoordinator) outgoingAttemptCandidateCanRebindLocked(candidate *firstTrustCandidate, successfulRetirement bool) bool {
	if candidate == nil {
		return false
	}
	if successfulRetirement && coordinator.phase == firstTrustTransientTrusted {
		return candidate.transientAuthorized
	}
	return coordinator.phase == firstTrustCandidatePending && !candidate.transientAuthorized
}

func (coordinator *firstTrustCoordinator) rebindOutgoingAttemptCandidateGenerationLocked(
	rebind *firstTrustCandidateGenerationRebind,
	publication firstTrustPreparedPublication,
) bool {
	candidate := coordinator.currentCandidate
	previous := publication.previous.manifest.current.sequence
	target := publication.target.manifest.current.sequence
	if rebind == nil || !coordinator.outgoingAttemptCandidateCanRebindLocked(candidate, rebind.successfulRetirement) ||
		rebind.connection == 0 || rebind.connection != candidate.connection ||
		!bytes.Equal(rebind.remote, candidate.remote) ||
		rebind.storeGeneration == 0 || rebind.storeGeneration != previous ||
		candidate.storeGeneration != previous || target == 0 || target == previous ||
		coordinator.controlView.manifest.current.sequence != target ||
		coordinator.selectedFirstTrustGenerationLocked() != target {
		return false
	}
	candidate.storeGeneration = target
	return true
}

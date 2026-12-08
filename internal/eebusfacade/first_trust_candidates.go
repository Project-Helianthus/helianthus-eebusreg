package eebusfacade

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"time"
	"unicode/utf8"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
)

const (
	firstTrustMaximumDiscoveredCandidates = 128
	firstTrustMaximumCandidateRefBytes    = 128
)

type firstTrustCandidateQueuer interface {
	queuePairingCandidate(string, string) error
}

type firstTrustCandidateSelectionSink interface {
	configureCandidateSelection(firstTrustCandidateQueuer)
	visiblePairingCandidatesUpdated([]shipapi.PairingCandidateRef)
	awaitingOperatorConnect([]byte) bool
}

type firstTrustTLSBindingSink interface {
	remoteSKIConnected([]byte, uint64) string
}

type firstTrustDiscoveredCandidate struct {
	ref           string
	claimedSKI    string
	name          string
	identifier    string
	brand         string
	typeName      string
	model         string
	firstReceived time.Time
	lastReceived  time.Time
	revision      uint64
	lifecycle     string
}

type firstTrustDiscoveredCandidateView struct {
	ref           string
	name          string
	identifier    string
	brand         string
	typeName      string
	model         string
	firstReceived time.Time
	lastReceived  time.Time
	revision      uint64
	lifecycle     string
}

type firstTrustCandidateSnapshotView struct {
	state         string
	invalidReason string
	revision      uint64
	candidates    []firstTrustDiscoveredCandidateView
}

type firstTrustCandidateSelection struct {
	key                 string
	request             firstTrustRequest
	candidateRef        string
	expectedSKI         string
	remote              []byte
	done                chan struct{}
	operatorReservation bool
	completed           bool
	connectIssued       bool
	cancelled           bool
	cancelIssued        bool
	abortOutcome        string
	outcome             string
}

func (coordinator *firstTrustCoordinator) configureCandidateSelection(queuer firstTrustCandidateQueuer) {
	if coordinator == nil || queuer == nil {
		return
	}
	coordinator.mu.Lock()
	coordinator.candidateQueuer = queuer
	coordinator.candidateSelectionRequired = true
	if coordinator.candidateSnapshotState == "" {
		coordinator.candidateSnapshotState = "empty"
	}
	coordinator.mu.Unlock()
}

func (coordinator *firstTrustCoordinator) visiblePairingCandidatesUpdated(candidates []shipapi.PairingCandidateRef) {
	if coordinator == nil {
		return
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()

	coordinator.candidateSnapshotRevision++
	if coordinator.candidateSnapshotRevision == 0 {
		coordinator.candidateSnapshotRevision++
	}
	revision := coordinator.candidateSnapshotRevision
	now := coordinator.now()
	if len(candidates) == 0 {
		coordinator.discoveredCandidates = nil
		coordinator.candidateSnapshotState = "empty"
		coordinator.candidateSnapshotInvalidReason = ""
		return
	}
	if len(candidates) > firstTrustMaximumDiscoveredCandidates {
		coordinator.invalidateCandidateSnapshotLocked("candidate_snapshot_overflow")
		return
	}

	next := make(map[string]firstTrustDiscoveredCandidate, len(candidates))
	for _, candidate := range candidates {
		if !validFirstTrustCandidateRef(candidate.CandidateRef) {
			coordinator.invalidateCandidateSnapshotLocked("invalid_candidate_ref")
			return
		}
		remote, _, ok := decodeFirstTrustSKI(candidate.SKI)
		if !ok || len(remote) != 20 {
			coordinator.invalidateCandidateSnapshotLocked("invalid_claimed_ski")
			return
		}
		if _, duplicate := next[candidate.CandidateRef]; duplicate {
			coordinator.invalidateCandidateSnapshotLocked("duplicate_candidate_ref")
			return
		}
		entry := firstTrustDiscoveredCandidate{
			ref:           candidate.CandidateRef,
			claimedSKI:    candidate.SKI,
			name:          candidate.Name,
			identifier:    candidate.Identifier,
			brand:         candidate.Brand,
			typeName:      candidate.Type,
			model:         candidate.Model,
			firstReceived: now,
			lastReceived:  now,
			revision:      revision,
			lifecycle:     "visible",
		}
		if previous, exists := coordinator.discoveredCandidates[candidate.CandidateRef]; exists && previous.claimedSKI == candidate.SKI {
			entry.firstReceived = previous.firstReceived
			if previous.lifecycle == "consumed" {
				entry.lifecycle = "consumed"
			}
		}
		if selection := coordinator.candidateSelection; selection != nil &&
			selection.candidateRef == candidate.CandidateRef && selection.expectedSKI == candidate.SKI {
			if selection.connectIssued || selection.completed && selection.outcome == "candidate_queued" {
				entry.lifecycle = "consumed"
			} else if !selection.completed {
				entry.lifecycle = "reserved"
			}
		}
		next[candidate.CandidateRef] = entry
	}
	coordinator.discoveredCandidates = next
	coordinator.candidateSnapshotState = "valid"
	coordinator.candidateSnapshotInvalidReason = ""
}

func (coordinator *firstTrustCoordinator) invalidateCandidateSnapshotLocked(reason string) {
	coordinator.discoveredCandidates = nil
	coordinator.candidateSnapshotState = "invalid"
	coordinator.candidateSnapshotInvalidReason = reason
}

func (coordinator *firstTrustCoordinator) discoveredCandidateSnapshot() firstTrustCandidateSnapshotView {
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	state := coordinator.candidateSnapshotState
	if state == "" {
		state = "empty"
	}
	view := firstTrustCandidateSnapshotView{
		state:         state,
		invalidReason: coordinator.candidateSnapshotInvalidReason,
		revision:      coordinator.candidateSnapshotRevision,
		candidates:    make([]firstTrustDiscoveredCandidateView, 0, len(coordinator.discoveredCandidates)),
	}
	for _, candidate := range coordinator.discoveredCandidates {
		view.candidates = append(view.candidates, firstTrustDiscoveredCandidateView{
			ref:           candidate.ref,
			name:          candidate.name,
			identifier:    candidate.identifier,
			brand:         candidate.brand,
			typeName:      candidate.typeName,
			model:         candidate.model,
			firstReceived: candidate.firstReceived,
			lastReceived:  candidate.lastReceived,
			revision:      candidate.revision,
			lifecycle:     candidate.lifecycle,
		})
	}
	sort.Slice(view.candidates, func(left, right int) bool {
		return view.candidates[left].ref < view.candidates[right].ref
	})
	return view
}

func (coordinator *firstTrustCoordinator) operatorAdminV1ObservationCurrent(candidateRef, expectedSKI string, revision uint64) bool {
	if coordinator == nil || revision == 0 || !validFirstTrustCandidateRef(candidateRef) {
		return false
	}
	remote, normalized, ok := decodeFirstTrustSKI(expectedSKI)
	if !ok || normalized != expectedSKI {
		return false
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	coordinator.expireLocked(coordinator.now())
	if coordinator.phase != firstTrustOpenEmpty || coordinator.window == nil ||
		coordinator.candidateSnapshotState != "valid" {
		return false
	}
	if selection := coordinator.candidateSelection; selection != nil && !selection.replaceableBy(candidateRef, expectedSKI) {
		return false
	}
	candidate, exists := coordinator.discoveredCandidates[candidateRef]
	return exists && candidate.lifecycle == "visible" && candidate.revision == revision &&
		candidate.claimedSKI == expectedSKI && constantTimeFingerprintMatch(candidate.claimedSKI, remote)
}

func (coordinator *firstTrustCoordinator) reserveOperatorAdminV1Selection(candidateRef, expectedSKI string) (*firstTrustCandidateSelection, string) {
	if coordinator == nil || !validFirstTrustCandidateRef(candidateRef) {
		return nil, "candidate_unavailable"
	}
	remote, normalized, ok := decodeFirstTrustSKI(expectedSKI)
	if !ok || normalized != expectedSKI {
		return nil, "candidate_ski_mismatch"
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	coordinator.expireLocked(coordinator.now())
	if coordinator.phase == firstTrustDisabled || coordinator.reopening {
		return nil, "mutation_disabled"
	}
	if coordinator.phase != firstTrustOpenEmpty || coordinator.window == nil {
		return nil, "pairing_closed"
	}
	if selection := coordinator.candidateSelection; selection != nil &&
		!selection.replaceableBy(candidateRef, expectedSKI) {
		return nil, "candidate_busy"
	}
	if coordinator.candidateSnapshotState == "invalid" {
		return nil, "candidate_snapshot_invalid"
	}
	candidate, exists := coordinator.discoveredCandidates[candidateRef]
	if !exists {
		return nil, "candidate_unavailable"
	}
	if candidate.lifecycle == "consumed" {
		return nil, "candidate_consumed"
	}
	if candidate.lifecycle != "visible" {
		return nil, "candidate_busy"
	}
	if candidate.claimedSKI != expectedSKI || !constantTimeFingerprintMatch(candidate.claimedSKI, remote) {
		return nil, "candidate_ski_mismatch"
	}
	if _, record, exists := coordinator.firstTrustQuarantineLocked(firstTrustRuntimeRetryScope(expectedSKI)); exists {
		if !firstTrustQuarantineRecordValid(record, coordinator.backoffPolicy) {
			return nil, "reconciliation_required"
		}
		if record.state == "ADMIN_HOLD" {
			return nil, "admin_hold"
		}
		if !coordinator.firstTrustOutgoingAttemptRetryReadyLocked(record) {
			return nil, "backoff_active"
		}
	}
	selection := &firstTrustCandidateSelection{
		request: firstTrustRequest{
			operation:    "select_candidate",
			candidateRef: candidateRef,
			expectedSKI:  expectedSKI,
		},
		candidateRef:        candidateRef,
		expectedSKI:         expectedSKI,
		remote:              bytes.Clone(remote),
		done:                make(chan struct{}),
		operatorReservation: true,
	}
	coordinator.candidateSelection = selection
	candidate.lifecycle = "reserved"
	coordinator.discoveredCandidates[candidateRef] = candidate
	return selection, ""
}

func (coordinator *firstTrustCoordinator) finishOperatorAdminV1Selection(selection *firstTrustCandidateSelection, accepted bool) string {
	if coordinator == nil || selection == nil {
		return "candidate_unavailable"
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	if coordinator.candidateSelection != selection || selection.completed {
		return "stale_request"
	}
	outcome := "candidate_selected"
	if !accepted {
		outcome = "candidate_queue_failed"
	}
	if selection.abortOutcome != "" {
		outcome = selection.abortOutcome
	} else if selection.cancelled {
		outcome = "pairing_closed"
	}
	selection.outcome = outcome
	selection.completed = true
	if outcome == "candidate_selected" {
		coordinator.setSelectedCandidateLifecycleLocked(selection, "visible")
	} else {
		coordinator.cancelCandidateSelectionLocked(selection)
		coordinator.invalidateCandidateSnapshotLocked("candidate_selection_failed")
		coordinator.candidateSelection = nil
	}
	close(selection.done)
	return outcome
}

func (coordinator *firstTrustCoordinator) operatorAdminV1SelectionCurrent(candidateRef, expectedSKI string) bool {
	if coordinator == nil {
		return false
	}
	remote, normalized, ok := decodeFirstTrustSKI(expectedSKI)
	if !ok || normalized != expectedSKI {
		return false
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	coordinator.expireLocked(coordinator.now())
	selection := coordinator.candidateSelection
	if selection == nil || selection.cancelled || !selection.completed || selection.outcome != "candidate_selected" ||
		selection.candidateRef != candidateRef || selection.expectedSKI != expectedSKI || !bytes.Equal(selection.remote, remote) {
		return false
	}
	return coordinator.phase == firstTrustOpenEmpty || coordinator.phase == firstTrustCandidatePending ||
		coordinator.phase == firstTrustTransientTrusted || coordinator.phase == firstTrustCommitting
}

func (selection *firstTrustCandidateSelection) replaceableBy(candidateRef, expectedSKI string) bool {
	return selection.completed && !selection.cancelled && !selection.connectIssued &&
		selection.outcome == "candidate_selected" &&
		selection.candidateRef == candidateRef && selection.expectedSKI == expectedSKI
}

func (facade *firstTrustFacade) beginAttemptFromPairingDetail(remote []byte, normalized string, state shipapi.ConnectionState) {
	// Select can report Queued while the operator still holds a reservation.
	if state == shipapi.ConnectionStateQueued {
		if sink, ok := facade.coordinator.(firstTrustCandidateSelectionSink); ok && sink.awaitingOperatorConnect(remote) {
			return
		}
	}
	facade.beginAttempt(remote, normalized)
}

func (coordinator *firstTrustCoordinator) awaitingOperatorConnect(remote []byte) bool {
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	selection := coordinator.candidateSelection
	return selection != nil && selection.operatorReservation && !selection.connectIssued && bytes.Equal(selection.remote, remote)
}

func (coordinator *firstTrustCoordinator) markSelectedConnectIssued(candidateRef, expectedSKI string) *firstTrustCandidateSelection {
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	coordinator.expireLocked(coordinator.now())
	selection := coordinator.candidateSelection
	if selection == nil || !selection.replaceableBy(candidateRef, expectedSKI) || coordinator.window == nil {
		return nil
	}
	selection.connectIssued = true
	coordinator.setSelectedCandidateLifecycleLocked(selection, "consumed")
	return selection
}

func (coordinator *firstTrustCoordinator) reofferCandidateAfterConnectRefusal(selection *firstTrustCandidateSelection) {
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	if coordinator.candidateSelection == selection && coordinator.currentCandidate == nil {
		coordinator.setSelectedCandidateLifecycleLocked(selection, "visible")
		coordinator.candidateSelection = nil
	}
}

func (coordinator *firstTrustCoordinator) setSelectedCandidateLifecycleLocked(selection *firstTrustCandidateSelection, lifecycle string) {
	if candidate, exists := coordinator.discoveredCandidates[selection.candidateRef]; exists && candidate.claimedSKI == selection.expectedSKI {
		candidate.lifecycle = lifecycle
		coordinator.discoveredCandidates[selection.candidateRef] = candidate
	}
}

func (coordinator *firstTrustCoordinator) reselectAfterConnectionClosed(remote []byte, connection uint64) bool {
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	return coordinator.reselectAfterConnectionClosedLocked(remote, connection)
}

func (coordinator *firstTrustCoordinator) reselectAfterConnectionClosedLocked(remote []byte, connection uint64) bool {
	candidate := coordinator.currentCandidate
	selection := coordinator.candidateSelection
	return selection != nil && selection.connectIssued && bytes.Equal(selection.remote, remote) &&
		candidate != nil && candidate.connection == connection && bytes.Equal(candidate.remote, remote) &&
		coordinator.phase == firstTrustCandidatePending && !candidate.transientAuthorized
}

func (coordinator *firstTrustCoordinator) selectCandidate(ctx context.Context, key, candidateRef, expectedSKI string) string {
	ctx = firstTrustContext(ctx)
	if ctx.Err() != nil {
		return "request_cancelled"
	}
	if !validFirstTrustKey(key) {
		return "invalid_idempotency_key"
	}
	if !validFirstTrustCandidateRef(candidateRef) {
		return "invalid_candidate_ref"
	}
	remote, _, ok := decodeFirstTrustSKI(expectedSKI)
	if !ok {
		return "invalid_expected_ski"
	}
	request := firstTrustRequest{
		operation:    "select_candidate",
		candidateRef: candidateRef,
		expectedSKI:  expectedSKI,
	}

	for {
		coordinator.mu.Lock()
		now := coordinator.now()
		coordinator.expireLocked(now)
		if result, replayed := coordinator.replayLocked(key, request, now); replayed {
			coordinator.mu.Unlock()
			return result
		}
		if selection := coordinator.candidateSelection; selection != nil {
			if selection.key == key {
				if !selection.request.equal(request) {
					coordinator.mu.Unlock()
					return "idempotency_conflict"
				}
				if selection.completed {
					coordinator.mu.Unlock()
					return selection.outcome
				}
				done := selection.done
				coordinator.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return "request_cancelled"
				}
			}
			if selection.completed && selection.candidateRef == candidateRef {
				coordinator.mu.Unlock()
				return "candidate_consumed"
			}
			coordinator.mu.Unlock()
			return "candidate_busy"
		}
		if coordinator.activeKeyConflictLocked(key, request) {
			coordinator.mu.Unlock()
			return "idempotency_conflict"
		}
		if coordinator.phase == firstTrustDisabled || coordinator.reopening {
			coordinator.mu.Unlock()
			return "mutation_disabled"
		}
		if coordinator.phase != firstTrustOpenEmpty || coordinator.window == nil {
			coordinator.mu.Unlock()
			return "pairing_closed"
		}
		if coordinator.candidateSnapshotState == "invalid" {
			coordinator.mu.Unlock()
			return "candidate_snapshot_invalid"
		}
		candidate, exists := coordinator.discoveredCandidates[candidateRef]
		if !exists {
			coordinator.mu.Unlock()
			return "candidate_unavailable"
		}
		if candidate.lifecycle == "consumed" {
			coordinator.mu.Unlock()
			return "candidate_consumed"
		}
		if candidate.lifecycle != "visible" {
			coordinator.mu.Unlock()
			return "candidate_busy"
		}
		if candidate.claimedSKI != expectedSKI || !constantTimeFingerprintMatch(candidate.claimedSKI, remote) {
			coordinator.mu.Unlock()
			return "candidate_ski_mismatch"
		}
		if coordinator.idempotencyCapacityLocked(key, 1) {
			coordinator.mu.Unlock()
			return "idempotency_capacity"
		}
		if coordinator.candidateQueuer == nil {
			coordinator.mu.Unlock()
			return "candidate_queue_unavailable"
		}
		selection := &firstTrustCandidateSelection{
			key:          key,
			request:      request,
			candidateRef: candidateRef,
			expectedSKI:  expectedSKI,
			remote:       bytes.Clone(remote),
			done:         make(chan struct{}),
		}
		candidate.lifecycle = "reserved"
		coordinator.discoveredCandidates[candidateRef] = candidate
		coordinator.candidateSelection = selection
		queuer := coordinator.candidateQueuer
		coordinator.mu.Unlock()

		queueErr := callFirstTrustCandidateQueue(queuer, candidateRef, expectedSKI)

		coordinator.mu.Lock()
		result := mapFirstTrustCandidateQueueError(queueErr)
		if ctx.Err() != nil && selection.abortOutcome == "" {
			selection.abortOutcome = "request_cancelled"
		}
		if selection.abortOutcome != "" {
			result = selection.abortOutcome
		}
		selection.outcome = result
		selection.completed = true
		if result == "candidate_queued" {
			if candidate, exists := coordinator.discoveredCandidates[candidateRef]; exists && candidate.claimedSKI == expectedSKI {
				candidate.lifecycle = "consumed"
				coordinator.discoveredCandidates[candidateRef] = candidate
			}
		} else {
			coordinator.failCandidateQueueLocked(selection, result)
			coordinator.invalidateCandidateSnapshotLocked("candidate_queue_failed")
			if coordinator.candidateSelection == selection {
				coordinator.candidateSelection = nil
			}
		}
		coordinator.recordReplayLocked(key, request, result, coordinator.now())
		close(selection.done)
		coordinator.mu.Unlock()
		return result
	}
}

func (coordinator *firstTrustCoordinator) failCandidateQueueLocked(selection *firstTrustCandidateSelection, result string) {
	candidate := coordinator.currentCandidate
	if candidate != nil && bytes.Equal(candidate.remote, selection.remote) {
		now := coordinator.now()
		coordinator.finishCandidateRequestsLocked(result, now)
		coordinator.revokeTransientTrustLocked(candidate)
		coordinator.cancelRemoteLocked(candidate.remote, candidate.connection)
		coordinator.currentCandidate = nil
		selection.cancelled = true
		selection.cancelIssued = true
		if coordinator.window != nil && now.Before(coordinator.window.deadline) {
			coordinator.phase = firstTrustOpenEmpty
			coordinator.scheduleExpiryLocked(coordinator.window.deadline)
		}
		return
	}
	coordinator.cancelCandidateSelectionLocked(selection)
}

func callFirstTrustCandidateQueue(queuer firstTrustCandidateQueuer, candidateRef, expectedSKI string) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("pairing candidate queue panicked")
		}
	}()
	return queuer.queuePairingCandidate(candidateRef, expectedSKI)
}

func mapFirstTrustCandidateQueueError(err error) string {
	switch {
	case err == nil:
		return "candidate_queued"
	case errors.Is(err, shipapi.ErrPairingCandidateUnavailable):
		return "candidate_unavailable"
	case errors.Is(err, shipapi.ErrPairingCandidateSKIMismatch):
		return "candidate_ski_mismatch"
	case errors.Is(err, shipapi.ErrPairingCandidateConsumed):
		return "candidate_consumed"
	case errors.Is(err, shipapi.ErrPairingCandidateActive):
		return "candidate_active"
	case errors.Is(err, shipapi.ErrOutgoingAttemptGateRequired):
		return "transport_gate_unavailable"
	case errors.Is(err, shipapi.ErrRemoteAlreadyTrusted):
		return "already_trusted"
	default:
		return "candidate_queue_failed"
	}
}

func (coordinator *firstTrustCoordinator) selectedCandidateMatchesLocked(remote []byte) bool {
	selection := coordinator.candidateSelection
	return selection != nil && !selection.cancelled && len(remote) == 20 &&
		bytes.Equal(selection.remote, remote) &&
		(coordinator.phase == firstTrustOpenEmpty ||
			coordinator.phase == firstTrustCandidatePending ||
			coordinator.phase == firstTrustTransientTrusted ||
			coordinator.phase == firstTrustCommitting)
}

func (coordinator *firstTrustCoordinator) remoteSKIConnected(remote []byte, connection uint64) string {
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	coordinator.expireLocked(coordinator.now())
	candidate := coordinator.currentCandidate
	if candidate == nil || coordinator.phase != firstTrustCandidatePending ||
		connection == 0 || connection != candidate.connection ||
		!bytes.Equal(remote, candidate.remote) {
		return "ignored"
	}
	if candidate.tlsRequired && !coordinator.selectedCandidateMatchesLocked(remote) {
		return "ignored"
	}
	candidate.tlsBound = true
	return "tls_bound"
}

func (coordinator *firstTrustCoordinator) finishCandidateSelectionLocked(outcome string, cancel bool) {
	selection := coordinator.candidateSelection
	if selection == nil {
		return
	}
	if selection.outcome == "candidate_selected" && !selection.connectIssued && coordinator.currentCandidate == nil {
		cancel = false
	}
	if cancel {
		coordinator.cancelCandidateSelectionLocked(selection)
	}
	if !selection.completed {
		if selection.abortOutcome == "" {
			selection.abortOutcome = outcome
		}
		return
	}
	coordinator.candidateSelection = nil
}

func (coordinator *firstTrustCoordinator) cancelCandidateSelectionLocked(selection *firstTrustCandidateSelection) {
	if selection == nil || selection.cancelIssued {
		return
	}
	selection.cancelled = true
	selection.cancelIssued = true
	coordinator.cancelUnboundRemoteLocked(selection.remote)
}

func (coordinator *firstTrustCoordinator) resetCandidateDiscoveryLocked(state string) {
	if state == "" {
		state = "empty"
	}
	coordinator.discoveredCandidates = nil
	coordinator.candidateSnapshotState = state
	coordinator.candidateSnapshotInvalidReason = ""
	coordinator.candidateSnapshotRevision = 0
	coordinator.finishCandidateSelectionLocked("stale_request", true)
	if coordinator.candidateSelection != nil && coordinator.candidateSelection.completed {
		coordinator.candidateSelection = nil
	}
}

func validFirstTrustCandidateRef(value string) bool {
	if len(value) < 1 || len(value) > firstTrustMaximumCandidateRefBytes || !utf8.ValidString(value) {
		return false
	}
	for _, character := range []byte(value) {
		if character < '!' || character > '~' ||
			character == '"' || character == '&' || character == '<' ||
			character == '>' || character == '\\' {
			return false
		}
	}
	return true
}

type pairingCandidateLegacyReader interface {
	VisiblePairingCandidatesUpdated(service eebusapi.ServiceInterface, candidates []shipapi.PairingCandidateRef)
}

var _ pairingCandidateLegacyReader = (*firstTrustFacade)(nil)

func validFirstTrustKey(value string) bool {
	return len(value) > 0 && len(value) <= firstTrustMaximumKeyBytes
}

func (bridge *operatorAdminV1Bridge) pruneSelectionsLocked() {
	for reference, binding := range bridge.selections {
		if binding.consumed || !bridge.coordinator.operatorAdminV1SelectionCurrent(binding.candidateRef, binding.ski) {
			delete(bridge.selections, reference)
		}
	}
}

package driver

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	maximumMutationReplays = 128
	mutationReplayLife     = 2 * time.Minute
)

type pairingArgs struct {
	SKI                   string          `json:"ski"`
	DurationNS            int64           `json:"duration_ns"`
	PIN                   json.RawMessage `json:"pin,omitempty"`
	IdempotencyKey        string          `json:"idempotency_key"`
	ExpectedStateRevision uint64          `json:"expected_state_revision"`
	ObservationID         string          `json:"observation_id"`
	SelectionID           string          `json:"selection_id"`
	PartnerID             string          `json:"partner_id"`
}

type pairingCallResult struct {
	StateRevision uint64 `json:"state_revision,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
	Replayed      bool   `json:"replayed,omitempty"`
	ActionID      string `json:"action_id,omitempty"`
	SelectionID   string `json:"selection_id,omitempty"`
	Code          string `json:"code,omitempty"`
}

type pairingCall struct {
	console *operatorConsole
	args    pairingArgs
	pin     []byte
	invoked bool
}

type pairingMutationFunc func(context.Context, *pairingCall) (pairingCallResult, error)

type mutationReplay struct {
	binding   string
	result    pairingCallResult
	expiresAt time.Time
}

type connectReplay struct {
	binding   [32]byte
	result    pairingCallResult
	failure   eebusruntime.AdminErrorCodeV1
	expiresAt time.Time
}

type connectInFlight struct {
	binding [32]byte
	done    chan struct{}
	replay  *connectReplay
	failure error
}

func adminFailure(code eebusruntime.AdminErrorCodeV1) error {
	return &eebusruntime.AdminErrorV1{Code: code}
}

func (instance *peerInstance) pairingMutation(action string, run pairingMutationFunc) semdriver.NativeMethod {
	return func(ctx context.Context, raw []byte) ([]byte, error) {
		console, err := instance.operatorConsole()
		if err != nil {
			return nil, err
		}
		args, err := decodePairingArgs(raw)
		clear(args.PIN)
		args.PIN = nil
		if err != nil {
			console.auditMutation(action, "rejected", false, "", adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest))
			return nil, err
		}
		call := &pairingCall{console: console, args: args}
		if !instance.administered() {
			run = refuseUnadministered
		}
		result, disposition, err := console.runMutation(ctx, action, call, run)
		console.auditMutation(action, disposition, call.invoked, result.Outcome, err)
		return encodeMutation(result, err)
	}
}

func (console *operatorConsole) runMutation(ctx context.Context, action string, call *pairingCall, run pairingMutationFunc) (pairingCallResult, string, error) {
	key := call.args.IdempotencyKey
	if key == "" {
		result, err := run(ctx, call)
		return result, mutationDisposition(call), err
	}
	if !validIdempotencyKey(key) {
		return pairingCallResult{}, "rejected", adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
	}
	canonical, err := json.Marshal(call.args)
	if err != nil {
		return pairingCallResult{}, "rejected", adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
	}
	binding := action + "\x00" + string(canonical)
	console.mutationMu.Lock()
	defer console.mutationMu.Unlock()
	now := console.now()
	for current, replay := range console.mutationReplays {
		if !now.Before(replay.expiresAt) {
			delete(console.mutationReplays, current)
		}
	}
	if replay, ok := console.mutationReplays[key]; ok {
		if replay.binding != binding {
			return pairingCallResult{}, "conflict", adminFailure(eebusruntime.AdminErrorCodeV1IdempotencyConflict)
		}
		replay.result.Replayed = true
		return replay.result, "replayed", nil
	}
	if len(console.mutationReplays) >= maximumMutationReplays {
		return pairingCallResult{}, "rejected", adminFailure(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
	}
	result, err := run(ctx, call)
	if err == nil && call.invoked {
		console.mutationReplays[key] = mutationReplay{binding: binding, result: result, expiresAt: now.Add(mutationReplayLife)}
	}
	return result, "executed", err
}

func refuseUnadministered(context.Context, *pairingCall) (pairingCallResult, error) {
	return pairingCallResult{}, adminFailure(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
}

func (instance *peerInstance) administered() bool {
	instance.mu.Lock()
	defer instance.mu.Unlock()
	return instance.admin != nil
}

func mutationDisposition(call *pairingCall) string {
	if call.invoked {
		return "executed"
	}
	return "rejected"
}

func (instance *peerInstance) connectMutation(withPIN bool) semdriver.NativeMethod {
	return func(ctx context.Context, raw []byte) ([]byte, error) {
		const action = "connect_selection"
		console, err := instance.operatorConsole()
		if err != nil {
			return nil, err
		}
		args, err := decodePairingArgs(raw)
		encodedPIN := args.PIN
		args.PIN = nil
		defer clear(encodedPIN)
		if err != nil {
			console.auditMutation(action, "rejected", false, "", adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest))
			return nil, err
		}
		call := &pairingCall{console: console, args: args}
		if withPIN {
			pin, ok := decodeConnectPIN(encodedPIN)
			defer clear(pin)
			if !ok {
				failure := adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
				console.auditMutation(action, "rejected", false, "", failure)
				if len(encodedPIN) == 0 || string(encodedPIN) == `""` {
					return nil, errors.New("pin is required")
				}
				return encodeMutation(pairingCallResult{}, failure)
			}
			call.pin = pin
		}
		result, disposition, err := instance.runConnect(ctx, call)
		console.auditMutation(action, disposition, call.invoked, result.Outcome, err)
		return encodeMutation(result, err)
	}
}

func (instance *peerInstance) runConnect(ctx context.Context, call *pairingCall) (pairingCallResult, string, error) {
	key := call.args.IdempotencyKey
	if key == "" {
		result, err := instance.connect(ctx, call)
		return result, mutationDisposition(call), err
	}
	if !validIdempotencyKey(key) {
		return pairingCallResult{}, "rejected", adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
	}
	console := call.console
	reservation, leader, conflict := console.reserveConnect(key, console.connectBinding(call))
	if conflict {
		return pairingCallResult{}, "conflict", adminFailure(eebusruntime.AdminErrorCodeV1IdempotencyConflict)
	}
	if !leader {
		select {
		case <-reservation.done:
		case <-ctx.Done():
			return pairingCallResult{}, "rejected", adminFailure(eebusruntime.AdminErrorCodeV1AttemptTimeout)
		}
		if reservation.replay == nil {
			return pairingCallResult{}, "rejected", reservation.failure
		}
		if reservation.replay.failure != "" {
			return pairingCallResult{}, "replayed", adminFailure(reservation.replay.failure)
		}
		result := reservation.replay.result
		result.Replayed = true
		return result, "replayed", nil
	}
	result, err := instance.connectReserved(ctx, call, reservation)
	return result, mutationDisposition(call), err
}

func (instance *peerInstance) connectReserved(ctx context.Context, call *pairingCall, reservation *connectInFlight) (result pairingCallResult, err error) {
	replay := &connectReplay{
		binding: reservation.binding, failure: eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable,
	}
	defer func() {
		if recover() != nil {
			result, err = pairingCallResult{}, adminFailure(replay.failure)
		}
		call.console.finishConnect(call.args.IdempotencyKey, reservation, replay, err)
	}()
	result, err = instance.connect(ctx, call)
	if err != nil {
		replay = nil
		return pairingCallResult{}, err
	}
	replay.result, replay.failure = result, ""
	return result, nil
}

func (console *operatorConsole) connectBinding(call *pairingCall) [32]byte {
	hash := hmac.New(sha256.New, console.pinBindingKey[:])
	for _, part := range []string{call.args.SelectionID, normalizeSKI(call.args.SKI)} {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(part))
	}
	var revision [8]byte
	binary.BigEndian.PutUint64(revision[:], call.args.ExpectedStateRevision)
	_, _ = hash.Write(revision[:])
	if call.pin == nil {
		_, _ = hash.Write([]byte{0})
	} else {
		_, _ = hash.Write([]byte{1})
		_, _ = hash.Write(call.pin)
	}
	return [32]byte(hash.Sum(nil))
}

func (console *operatorConsole) reserveConnect(key string, binding [32]byte) (*connectInFlight, bool, bool) {
	console.connectMu.Lock()
	defer console.connectMu.Unlock()
	now := console.now()
	for current, replay := range console.connectReplays {
		if !now.Before(replay.expiresAt) {
			delete(console.connectReplays, current)
		}
	}
	if replay, ok := console.connectReplays[key]; ok {
		if !hmac.Equal(replay.binding[:], binding[:]) {
			return nil, false, true
		}
		done := make(chan struct{})
		close(done)
		return &connectInFlight{done: done, replay: &replay}, false, false
	}
	if current := console.connectInFlight[key]; current != nil {
		if !hmac.Equal(current.binding[:], binding[:]) {
			return nil, false, true
		}
		return current, false, false
	}
	reservation := &connectInFlight{binding: binding, done: make(chan struct{})}
	console.connectInFlight[key] = reservation
	return reservation, true, false
}

func (console *operatorConsole) finishConnect(key string, reservation *connectInFlight, replay *connectReplay, failure error) {
	console.connectMu.Lock()
	defer console.connectMu.Unlock()
	if replay != nil {
		replay.expiresAt = console.now().Add(mutationReplayLife)
		console.connectReplays[key] = *replay
	}
	reservation.replay, reservation.failure = replay, failure
	delete(console.connectInFlight, key)
	close(reservation.done)
}

func (instance *peerInstance) openPairingWindow(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Trusted)
	if err != nil {
		return pairingCallResult{}, err
	}
	call.invoked = true
	result, failure := instance.admin.OpenPairingWindow(ctx, eebusruntime.OpenPairingWindowRequestV1{
		MutationPreconditionV1: instance.precondition(call.args, snapshot.StateRevision),
		Duration:               time.Duration(call.args.DurationNS),
	})
	return call.finish(result, failure)
}

func (instance *peerInstance) closePairingWindow(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Trusted)
	if err != nil {
		return pairingCallResult{}, err
	}
	call.invoked = true
	result, failure := instance.admin.ClosePairingWindow(ctx, eebusruntime.ClosePairingWindowRequestV1{
		MutationPreconditionV1: instance.precondition(call.args, snapshot.StateRevision),
	})
	if failure == nil {
		instance.dropTerminalAction()
	}
	return call.finish(result, failure)
}

func (instance *peerInstance) selectRemote(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	request := eebusruntime.SelectRequestV1{ExpectedSKI: normalizeSKI(call.args.SKI)}
	if call.args.ObservationID != "" {
		if !call.identified() || !validSKI(call.args.SKI) {
			return pairingCallResult{}, adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
		}
		record, ok := call.console.resolveCapability(call.args.ObservationID, capabilityObservation, call.args.ExpectedStateRevision)
		if !ok {
			return pairingCallResult{}, adminFailure(eebusruntime.AdminErrorCodeV1ObservationStale)
		}
		request.MutationPreconditionV1 = instance.precondition(call.args, record.revision)
		request.Observation = record.observation
	} else {
		snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Discovered)
		if err != nil {
			return pairingCallResult{}, err
		}
		observation, ok := discoveredObservation(snapshot, call.args.SKI)
		if !ok {
			return pairingCallResult{}, errors.New("discovered partner is absent")
		}
		request.MutationPreconditionV1 = instance.precondition(call.args, snapshot.StateRevision)
		request.Observation = observation
	}
	call.invoked = true
	selected, failure := instance.admin.Select(ctx, request)
	result, err := call.finish(selected.AdminMutationResultV1, failure)
	if err != nil {
		return result, err
	}
	instance.rememberSelection(call.args.SKI, selected.Selection)
	result.SelectionID, err = call.console.issueCapability(capabilityRecord{
		kind: capabilitySelection, revision: selected.StateRevision, ski: request.ExpectedSKI, selection: selected.Selection,
	}, "selection|current")
	if err != nil {
		return pairingCallResult{}, adminFailure(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
	}
	return result, nil
}

func (instance *peerInstance) connect(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	if !instance.administered() {
		return refuseUnadministered(ctx, call)
	}
	request := eebusruntime.ConnectRequestV1{PIN: call.pin}
	if call.args.SelectionID != "" {
		if !call.identified() {
			return pairingCallResult{}, adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
		}
		record, ok := call.console.resolveCapability(call.args.SelectionID, capabilitySelection, call.args.ExpectedStateRevision)
		if !ok {
			return pairingCallResult{}, adminFailure(eebusruntime.AdminErrorCodeV1ObservationStale)
		}
		if err := matchCapabilitySKI(call.args.SKI, record.ski); err != nil {
			return pairingCallResult{}, err
		}
		request.MutationPreconditionV1 = instance.precondition(call.args, record.revision)
		request.Selection = record.selection
	} else {
		selection, ok := instance.selectionFor(call.args.SKI)
		if !ok {
			return pairingCallResult{}, errors.New("selection is absent")
		}
		snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Trusted)
		if err != nil {
			return pairingCallResult{}, err
		}
		request.MutationPreconditionV1 = instance.precondition(call.args, snapshot.StateRevision)
		request.Selection = selection
	}
	call.invoked = true
	connected, failure := instance.admin.Connect(ctx, request)
	result, err := call.finish(connected.AdminMutationResultV1, failure)
	if err != nil {
		return result, err
	}
	instance.dropTerminalAction()
	if call.args.SelectionID != "" {
		call.console.deleteCapability(call.args.SelectionID)
	}
	result.ActionID = connected.ActionID
	return result, nil
}

func (instance *peerInstance) confirmRemote(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	return instance.answerCandidate(ctx, call, true)
}

func (instance *peerInstance) cancelRemote(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	return instance.answerCandidate(ctx, call, false)
}

func (instance *peerInstance) answerCandidate(ctx context.Context, call *pairingCall, confirm bool) (pairingCallResult, error) {
	snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Candidate)
	if err != nil {
		return pairingCallResult{}, err
	}
	candidate, ok := candidateHandle(snapshot, call.args.SKI)
	if !ok {
		return pairingCallResult{}, errors.New("candidate is absent")
	}
	precondition := instance.precondition(call.args, snapshot.StateRevision)
	call.invoked = true
	if confirm {
		result, failure := instance.admin.Confirm(ctx, eebusruntime.ConfirmRequestV1{
			MutationPreconditionV1: precondition, Candidate: candidate, ExpectedSKI: normalizeSKI(call.args.SKI),
		})
		return call.finish(result, failure)
	}
	result, failure := instance.admin.Cancel(ctx, eebusruntime.CancelRequestV1{
		MutationPreconditionV1: precondition, Candidate: candidate,
	})
	if failure == nil {
		instance.dropTerminalAction()
	}
	return call.finish(result, failure)
}

func (instance *peerInstance) retryTrusted(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	partner, _, precondition, err := instance.trustedPartner(ctx, call)
	if err != nil {
		return pairingCallResult{}, err
	}
	call.invoked = true
	result, failure := instance.admin.RetryTrusted(ctx, eebusruntime.RetryTrustedRequestV1{
		MutationPreconditionV1: precondition, Partner: partner,
	})
	return call.finish(result, failure)
}

func (instance *peerInstance) untrustRemote(ctx context.Context, call *pairingCall) (pairingCallResult, error) {
	partner, ski, precondition, err := instance.trustedPartner(ctx, call)
	if err != nil {
		return pairingCallResult{}, err
	}
	call.invoked = true
	result, failure := instance.admin.Untrust(ctx, eebusruntime.UntrustRequestV1{
		MutationPreconditionV1: precondition, Partner: partner,
	})
	if failure == nil {
		instance.withdrawRemote(ski)
		instance.mu.Lock()
		monitoring := instance.monitoring
		instance.mu.Unlock()
		if err := monitoring.revoke(ctx, ski); err != nil && ctx.Err() == nil {
			slog.Error("eeBUS monitoring withdrawal failed")
		}
	}
	return call.finish(result, failure)
}

func (instance *peerInstance) trustedPartner(ctx context.Context, call *pairingCall) (eebusruntime.PartnerHandleV1, string, eebusruntime.MutationPreconditionV1, error) {
	none := eebusruntime.PartnerHandleV1{}
	if call.args.PartnerID != "" {
		if !call.identified() {
			return none, "", eebusruntime.MutationPreconditionV1{}, adminFailure(eebusruntime.AdminErrorCodeV1InvalidRequest)
		}
		record, ok := call.console.resolveCapability(call.args.PartnerID, capabilityPartner, call.args.ExpectedStateRevision)
		if !ok || !record.trustAction {
			return none, "", eebusruntime.MutationPreconditionV1{}, adminFailure(eebusruntime.AdminErrorCodeV1SnapshotExpired)
		}
		if err := matchCapabilitySKI(call.args.SKI, record.ski); err != nil {
			return none, "", eebusruntime.MutationPreconditionV1{}, err
		}
		return record.partner, normalizeSKI(record.ski), instance.precondition(call.args, record.revision), nil
	}
	snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Trusted)
	if err != nil {
		return none, "", eebusruntime.MutationPreconditionV1{}, err
	}
	partner, ok := trustedHandle(snapshot, call.args.SKI)
	if !ok {
		return none, "", eebusruntime.MutationPreconditionV1{}, errors.New("trusted partner is absent")
	}
	return partner, normalizeSKI(call.args.SKI), instance.precondition(call.args, snapshot.StateRevision), nil
}

func (instance *peerInstance) precondition(args pairingArgs, revision uint64) eebusruntime.MutationPreconditionV1 {
	key := args.IdempotencyKey
	if key == "" {
		instance.pairing.mu.Lock()
		instance.pairing.seq++
		seq := instance.pairing.seq
		instance.pairing.mu.Unlock()
		key = "pairing-" + strconv.FormatUint(seq, 10)
	}
	expected := args.ExpectedStateRevision
	if expected == 0 {
		expected = revision
	}
	return eebusruntime.MutationPreconditionV1{IdempotencyKey: key, ExpectedStateRevision: expected}
}

func (call *pairingCall) identified() bool {
	return call.args.IdempotencyKey != "" && call.args.ExpectedStateRevision != 0
}

func (call *pairingCall) finish(result eebusruntime.AdminMutationResultV1, failure *eebusruntime.AdminErrorV1) (pairingCallResult, error) {
	if failure != nil {
		call.console.invalidateCapabilities()
		return pairingCallResult{}, failure
	}
	call.console.resetCapabilities(result.StateRevision)
	return pairingCallResult{StateRevision: result.StateRevision, Outcome: string(result.Outcome), Replayed: result.Replayed}, nil
}

func matchCapabilitySKI(requested, held string) error {
	if requested != "" && normalizeSKI(requested) != normalizeSKI(held) {
		return adminFailure(eebusruntime.AdminErrorCodeV1IdentityMismatch)
	}
	return nil
}

func (console *operatorConsole) auditMutation(action, disposition string, invoked bool, outcome string, failure error) {
	event := operatorAuditEvent{
		Action: action, RequestID: console.requestID(), IdempotencyOutcome: disposition,
		PriorStateClass: "request_received", ResultingStateClass: "changed",
		Timestamp: console.now(), Reason: auditReason(outcome),
	}
	if invoked {
		event.PriorStateClass = "precondition_accepted"
	}
	if failure != nil {
		event.ResultingStateClass = "rejected"
		event.Reason = auditReason(failure.Error())
	}
	defer func() { _ = recover() }()
	console.audit(event)
}

func auditReason(value string) string {
	if value == "" || len(value) > 64 {
		return "unknown_state"
	}
	for index, character := range value {
		if (character < 'a' || character > 'z') && (index == 0 || character < '0' || character > '9') && character != '_' {
			return "unknown_state"
		}
	}
	return value
}

func decodePairingArgs(raw []byte) (pairingArgs, error) {
	args := pairingArgs{}
	if err := decodeOperatorInput(raw, &args); err != nil {
		clear(args.PIN)
		return pairingArgs{}, errors.New("pairing request is invalid")
	}
	return args, nil
}

func decodeConnectPIN(raw []byte) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, false
	}
	pin := append([]byte(nil), raw[1:len(raw)-1]...)
	if len(pin) < 8 || len(pin) > 16 {
		return pin, false
	}
	for _, character := range pin {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') && (character < 'A' || character > 'F') {
			return pin, false
		}
	}
	return pin, true
}

func validIdempotencyKey(value string) bool {
	return value != "" && len(value) <= 128 && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00")
}

func validSKI(value string) bool {
	if len(value) != 40 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func encodeMutation(result pairingCallResult, err error) ([]byte, error) {
	var failure *eebusruntime.AdminErrorV1
	if errors.As(err, &failure) {
		code := failure.Error()
		body, encodeErr := json.Marshal(pairingCallResult{Code: code})
		if encodeErr != nil {
			return nil, encodeErr
		}
		return body, errors.New(code)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

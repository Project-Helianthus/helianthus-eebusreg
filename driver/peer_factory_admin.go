package driver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

const (
	maximumOperatorInputBytes  = 4096
	maximumCapabilities        = 512
	maximumCapabilitiesPerKind = 128
	capabilityLife             = 2 * time.Minute
)

type operatorConsole struct {
	now           func() time.Time
	random        io.Reader
	audit         func(operatorAuditEvent)
	pinBindingKey [32]byte

	capabilityMu       sync.Mutex
	capabilityRevision uint64
	capabilities       map[string]capabilityRecord
	capabilityByTarget map[string]string

	spineMu        sync.Mutex
	spineSnapshots map[string]*spineSnapshot

	mutationMu      sync.Mutex
	mutationReplays map[string]mutationReplay

	connectMu       sync.Mutex
	connectReplays  map[string]connectReplay
	connectInFlight map[string]*connectInFlight
}

func newOperatorConsole(now func() time.Time, random io.Reader, audit func(operatorAuditEvent)) (*operatorConsole, error) {
	console := &operatorConsole{
		now: now, random: random, audit: audit,
		capabilities: map[string]capabilityRecord{}, capabilityByTarget: map[string]string{},
		spineSnapshots: map[string]*spineSnapshot{}, mutationReplays: map[string]mutationReplay{},
		connectReplays: map[string]connectReplay{}, connectInFlight: map[string]*connectInFlight{},
	}
	if _, err := io.ReadFull(random, console.pinBindingKey[:]); err != nil {
		return nil, errors.New("PIN replay binding unavailable")
	}
	return console, nil
}

func (instance *peerInstance) operatorConsole() (*operatorConsole, error) {
	instance.mu.Lock()
	defer instance.mu.Unlock()
	if instance.console == nil {
		console, err := newOperatorConsole(time.Now, rand.Reader, logOperatorAudit)
		if err != nil {
			return nil, err
		}
		instance.console = console
	}
	return instance.console, nil
}

func logOperatorAudit(event operatorAuditEvent) {
	slog.Info("eebus_admin_audit",
		"action", event.Action, "request_id", event.RequestID, "idempotency", event.IdempotencyOutcome,
		"prior", event.PriorStateClass, "resulting", event.ResultingStateClass, "reason", event.Reason,
		"timestamp", event.Timestamp.UTC().Format(time.RFC3339Nano))
}

func (instance *peerInstance) readiness() operatorReadiness {
	instance.mu.Lock()
	enabled, started, degraded, endpoint := instance.config.Enabled, instance.started, instance.degraded, instance.endpoint
	monitoring := instance.monitoring
	instance.mu.Unlock()
	result := operatorReadiness{Process: processReady, EEBus: readinessReady}
	switch {
	case !enabled:
		result.EEBus = readinessDisabled
	case degraded != "":
		result.EEBus, result.Degraded = readinessDegraded, degraded
	case monitoring.identityUnavailable():
		result.EEBus, result.Degraded = readinessDegraded, degradedResourceIdentityUnavailable
	case !started:
		result.EEBus = readinessStarting
	case endpoint.unavailable():
		result.EEBus, result.Degraded = readinessDegraded, degradedAdminBoundaryUnavailable
	}
	return result
}

func (instance *peerInstance) operatorAvailable() bool {
	instance.mu.Lock()
	defer instance.mu.Unlock()
	return instance.admin != nil && instance.config.Enabled
}

func (instance *peerInstance) operatorStatus(ctx context.Context, raw []byte) ([]byte, error) {
	console, err := instance.operatorConsole()
	if err != nil {
		return nil, err
	}
	if decodeOperatorInput(raw, &struct{}{}) != nil {
		return console.failure("invalid_request")
	}
	if !instance.operatorAvailable() {
		return console.reply(0, operatorStatus{Readiness: instance.readiness()}, string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable))
	}
	snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Trusted)
	if err != nil {
		return console.failure(adminFailureCode(err))
	}
	data := operatorStatus{
		Readiness: instance.readiness(),
		Status:    snapshot.Status, Window: snapshot.Window, WindowDeadline: snapshot.WindowDeadline,
		Register: snapshot.Register, Listener: snapshot.Listener, Discovery: snapshot.Discovery,
		TrustedCount: snapshot.TrustedCount, ConnectedCount: snapshot.ConnectedCount,
		DiscoveredCount: snapshot.DiscoveredCount, CandidateCount: snapshot.CandidateCount,
		DegradedCode: string(snapshot.DegradedCode),
	}
	if links := instance.linkStatus(); len(links) != 0 {
		data.RemoteLinks = &links
	}
	if action := instance.takeActiveAction(snapshot.ActiveAction, console.now()); action != nil {
		data.ActiveAction = &operatorActiveAction{
			ActionID: action.ActionID, Kind: action.Kind, State: action.State,
			Retryable: action.Retryable, ExpiresAt: action.Expiry,
		}
		if action.Outcome != nil {
			data.ActiveAction.Outcome = string(*action.Outcome)
		}
	}
	return console.reply(snapshot.StateRevision, data, "")
}

func (instance *peerInstance) retainTerminalAction(action *eebusruntime.ActiveActionV1) {
	if action == nil {
		return
	}
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	instance.pairing.terminal = nil
	if action.State == "terminal" {
		retained := *action
		instance.pairing.terminal = &retained
	}
}

func (instance *peerInstance) takeActiveAction(current *eebusruntime.ActiveActionV1, now time.Time) *eebusruntime.ActiveActionV1 {
	instance.pairing.mu.Lock()
	defer instance.pairing.mu.Unlock()
	retained := instance.pairing.terminal
	instance.pairing.terminal = nil
	if current != nil {
		return current
	}
	if retained == nil || !now.Before(retained.Expiry) {
		return nil
	}
	return retained
}

func (instance *peerInstance) dropTerminalAction() {
	instance.pairing.mu.Lock()
	instance.pairing.terminal = nil
	instance.pairing.mu.Unlock()
}

func (instance *peerInstance) operatorPartners(ctx context.Context, raw []byte) ([]byte, error) {
	console, err := instance.operatorConsole()
	if err != nil {
		return nil, err
	}
	var input struct {
		View eebusruntime.AdminViewV1 `json:"view"`
	}
	if decodeOperatorInput(raw, &input) != nil {
		return console.failure("invalid_request")
	}
	switch input.View {
	case eebusruntime.AdminViewV1Trusted, eebusruntime.AdminViewV1Connected,
		eebusruntime.AdminViewV1Discovered, eebusruntime.AdminViewV1Candidate:
	default:
		return console.failure("invalid_request")
	}
	if !instance.operatorAvailable() {
		return console.failure(string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable))
	}
	snapshot, err := instance.adminSnapshot(ctx, input.View)
	if err != nil {
		return console.failure(adminFailureCode(err))
	}
	rows, err := console.projectPartners(input.View, snapshot)
	if err != nil {
		return console.failure(string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable))
	}
	return console.reply(snapshot.StateRevision, operatorPartners{Partners: rows}, "")
}

func (console *operatorConsole) projectPartners(view eebusruntime.AdminViewV1, snapshot eebusruntime.AdminSnapshotV1) ([]operatorPartnerRow, error) {
	rows := []operatorPartnerRow{}
	console.resetCapabilities(snapshot.StateRevision)
	switch view {
	case eebusruntime.AdminViewV1Trusted:
		for _, partner := range snapshot.Trusted {
			id, err := console.issueCapability(capabilityRecord{
				kind: capabilityPartner, view: view, revision: snapshot.StateRevision,
				ski: partner.SKI, partner: partner.Partner, trustAction: true,
			}, "partner|"+partner.SKI)
			if err != nil {
				return nil, err
			}
			rows = append(rows, operatorPartnerRow{
				PartnerID: id, View: string(view), RemoteSKI: partner.SKI, RemoteSHIPID: partner.SHIPID,
				TrustState: partner.TrustState, LastSeen: partner.LastSeen,
			})
		}
	case eebusruntime.AdminViewV1Connected:
		for _, partner := range snapshot.Connected {
			id, err := console.issueCapability(capabilityRecord{
				kind: capabilityPartner, view: view, revision: snapshot.StateRevision, ski: partner.SKI,
			}, "connected|"+partner.SKI)
			if err != nil {
				return nil, err
			}
			rows = append(rows, operatorPartnerRow{
				PartnerID: id, View: string(view), RemoteSKI: partner.SKI, RemoteSHIPID: partner.SHIPID,
				Endpoint: partner.Endpoint, TrustState: partner.TrustState,
				ConnectionState: partner.ConnectionState, LastSeen: partner.LastSeen,
			})
		}
	case eebusruntime.AdminViewV1Discovered:
		for _, partner := range snapshot.Discovered {
			id, err := console.issueCapability(capabilityRecord{
				kind: capabilityObservation, revision: snapshot.StateRevision,
				ski: partner.SKI, observation: partner.Observation,
			}, "observation|"+partner.SKI+"|"+partner.Endpoint+"|"+strconv.FormatUint(partner.ObservationRevision, 10))
			if err != nil {
				return nil, err
			}
			rows = append(rows, operatorPartnerRow{
				ObservationID: id, View: string(view), RemoteSKI: partner.SKI, Brand: partner.Brand,
				DeviceType: partner.Type, Model: partner.Model, Endpoint: partner.Endpoint,
				LastSeen: partner.LastSeen, ObservationRevision: partner.ObservationRevision,
			})
		}
	case eebusruntime.AdminViewV1Candidate:
		if len(snapshot.Candidates) > 1 {
			return nil, errors.New("multiple current candidates")
		}
		for _, candidate := range snapshot.Candidates {
			rows = append(rows, operatorPartnerRow{
				View: string(view), RemoteSKI: candidate.SKI,
				CandidateState: candidate.State, CandidateExpiresAt: candidate.ExpiresAt,
			})
		}
	}
	return rows, nil
}

func (console *operatorConsole) resetCapabilities(revision uint64) {
	console.capabilityMu.Lock()
	defer console.capabilityMu.Unlock()
	if console.capabilityRevision == revision {
		return
	}
	console.capabilityRevision = revision
	clear(console.capabilities)
	clear(console.capabilityByTarget)
}

func (console *operatorConsole) invalidateCapabilities() { console.resetCapabilities(0) }

func (console *operatorConsole) issueCapability(record capabilityRecord, target string) (string, error) {
	console.capabilityMu.Lock()
	defer console.capabilityMu.Unlock()
	now := console.now()
	kindCount := 0
	for id, current := range console.capabilities {
		if !now.Before(current.expiresAt) {
			delete(console.capabilities, id)
		} else if current.kind == record.kind {
			kindCount++
		}
	}
	if id := console.capabilityByTarget[target]; id != "" {
		if record.kind == capabilitySelection {
			delete(console.capabilities, id)
		} else if _, ok := console.capabilities[id]; ok {
			return id, nil
		}
	}
	if len(console.capabilities) >= maximumCapabilities {
		return "", errors.New("capability capacity exhausted")
	}
	if kindCount >= maximumCapabilitiesPerKind {
		return "", errors.New("capability kind capacity exhausted")
	}
	id, err := randomToken(console.random)
	if err != nil {
		return "", err
	}
	record.expiresAt = now.Add(capabilityLife)
	console.capabilities[id] = record
	console.capabilityByTarget[target] = id
	return id, nil
}

func (console *operatorConsole) resolveCapability(id string, kind capabilityKind, revision uint64) (capabilityRecord, bool) {
	record, ok := console.resolveCurrentCapability(id, kind)
	return record, ok && record.revision == revision
}

func (console *operatorConsole) resolveCurrentCapability(id string, kind capabilityKind) (capabilityRecord, bool) {
	console.capabilityMu.Lock()
	defer console.capabilityMu.Unlock()
	record, ok := console.capabilities[id]
	return record, ok && record.kind == kind && record.revision == console.capabilityRevision && console.now().Before(record.expiresAt)
}

func (console *operatorConsole) deleteCapability(id string) {
	console.capabilityMu.Lock()
	defer console.capabilityMu.Unlock()
	delete(console.capabilities, id)
}

func (console *operatorConsole) reply(revision uint64, data any, code string) ([]byte, error) {
	envelope := operatorEnvelope{Contract: operatorAdminContract, RequestID: console.requestID(), StateRevision: revision, Data: data}
	var failure error
	if code != "" {
		envelope.Error = &operatorErrorData{Code: code}
		failure = errors.New(code)
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return nil, errors.New("operator reply encoding failed")
	}
	return body, failure
}

func (console *operatorConsole) failure(code string) ([]byte, error) {
	return console.reply(0, nil, code)
}

func (console *operatorConsole) requestID() string {
	buffer := make([]byte, 16)
	if _, err := io.ReadFull(console.random, buffer); err != nil {
		return "request-unavailable"
	}
	return hex.EncodeToString(buffer)
}

func randomToken(random io.Reader) (string, error) {
	buffer := make([]byte, 32)
	if _, err := io.ReadFull(random, buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func adminFailureCode(err error) string {
	var failure *eebusruntime.AdminErrorV1
	if !errors.As(err, &failure) {
		return string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
	}
	switch failure.Code {
	case eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable,
		eebusruntime.AdminErrorCodeV1InvalidRequest,
		eebusruntime.AdminErrorCodeV1StateConflict,
		eebusruntime.AdminErrorCodeV1SnapshotExpired,
		eebusruntime.AdminErrorCodeV1IdempotencyConflict,
		eebusruntime.AdminErrorCodeV1PairingClosed,
		eebusruntime.AdminErrorCodeV1ObservationStale,
		eebusruntime.AdminErrorCodeV1IdentityMismatch,
		eebusruntime.AdminErrorCodeV1AssociationIncomplete,
		eebusruntime.AdminErrorCodeV1CandidateExpired,
		eebusruntime.AdminErrorCodeV1CandidateBusy,
		eebusruntime.AdminErrorCodeV1TrustDenied,
		eebusruntime.AdminErrorCodeV1ListenerUnavailable,
		eebusruntime.AdminErrorCodeV1DiscoveryUnavailable,
		eebusruntime.AdminErrorCodeV1AttemptTimeout,
		eebusruntime.AdminErrorCodeV1Disconnected,
		eebusruntime.AdminErrorCodeV1BackoffActive,
		eebusruntime.AdminErrorCodeV1TerminalQuarantine,
		eebusruntime.AdminErrorCodeV1PersistenceFailure:
		return string(failure.Code)
	default:
		return string(eebusruntime.AdminErrorCodeV1UnknownState)
	}
}

func decodeOperatorInput(raw []byte, target any) error {
	if len(raw) > maximumOperatorInputBytes {
		return errors.New("operator input exceeds limit")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return decodeStrictJSON(raw, target)
}

func decodeStrictJSON(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("input has trailing data")
	}
	return nil
}

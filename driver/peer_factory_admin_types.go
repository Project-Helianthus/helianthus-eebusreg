package driver

import (
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
)

const operatorAdminContract = "helianthus.eebus.operator-admin.v1"

type readinessState string

const (
	processReady      readinessState = "READY"
	readinessDisabled readinessState = "DISABLED"
	readinessStarting readinessState = "STARTING"
	readinessReady    readinessState = "READY"
	readinessDegraded readinessState = "DEGRADED"
)

type degradedReason string

const (
	degradedConfigurationInvalid      degradedReason = "CONFIGURATION_INVALID"
	degradedLocalIdentityUnavailable  degradedReason = "LOCAL_IDENTITY_UNAVAILABLE"
	degradedListenerUnavailable       degradedReason = "LISTENER_UNAVAILABLE"
	degradedRuntimeFactoryUnavailable degradedReason = "RUNTIME_FACTORY_UNAVAILABLE"
	degradedAdminBoundaryUnavailable  degradedReason = "ADMIN_BOUNDARY_UNAVAILABLE"
	degradedUnknownStartupFailure     degradedReason = "UNKNOWN_STARTUP_FAILURE"
)

type operatorReadiness struct {
	Process  readinessState `json:"process_readiness"`
	EEBus    readinessState `json:"eebus_readiness"`
	Degraded degradedReason `json:"eebus_degraded_reason,omitempty"`
}

type operatorAuditEvent struct {
	Action              string
	RequestID           string
	IdempotencyOutcome  string
	PriorStateClass     string
	ResultingStateClass string
	Timestamp           time.Time
	Reason              string
}

type operatorErrorData struct {
	Code string `json:"code"`
}

type operatorEnvelope struct {
	Contract      string             `json:"contract"`
	RequestID     string             `json:"request_id,omitempty"`
	StateRevision uint64             `json:"state_revision"`
	Data          any                `json:"data"`
	Error         *operatorErrorData `json:"error"`
}

type operatorStatus struct {
	Readiness       operatorReadiness     `json:"readiness"`
	Status          string                `json:"status"`
	Window          string                `json:"pairing_window"`
	WindowDeadline  time.Time             `json:"pairing_window_deadline,omitempty"`
	Register        string                `json:"register"`
	Listener        string                `json:"listener"`
	Discovery       string                `json:"discovery"`
	TrustedCount    uint16                `json:"trusted_count"`
	ConnectedCount  uint16                `json:"connected_count"`
	DiscoveredCount uint16                `json:"discovered_count"`
	CandidateCount  uint16                `json:"candidate_count"`
	DegradedCode    string                `json:"degraded_code,omitempty"`
	ActiveAction    *operatorActiveAction `json:"active_action,omitempty"`
	RemoteLinks     *[]inbound.LinkStatus `json:"remote_links,omitempty"`
}

type operatorActiveAction struct {
	ActionID  string    `json:"action_id"`
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	Outcome   string    `json:"outcome,omitempty"`
	Retryable bool      `json:"retryable"`
	ExpiresAt time.Time `json:"expiry"`
}

type operatorPartners struct {
	Partners []operatorPartnerRow `json:"partners"`
}

type operatorPartnerRow struct {
	PartnerID           string    `json:"partner_id,omitempty"`
	ObservationID       string    `json:"observation_id,omitempty"`
	View                string    `json:"view"`
	RemoteSKI           string    `json:"remote_ski,omitempty"`
	RemoteSHIPID        string    `json:"remote_ship_id,omitempty"`
	Brand               string    `json:"brand,omitempty"`
	DeviceType          string    `json:"device_type,omitempty"`
	Model               string    `json:"model,omitempty"`
	Endpoint            string    `json:"endpoint,omitempty"`
	TrustState          string    `json:"trust_state,omitempty"`
	ConnectionState     string    `json:"connection_state,omitempty"`
	LastSeen            time.Time `json:"last_seen,omitempty"`
	ObservationRevision uint64    `json:"observation_revision,omitempty"`
	CandidateState      string    `json:"candidate_state,omitempty"`
	CandidateExpiresAt  time.Time `json:"candidate_expires_at,omitempty"`
}

type capabilityKind string

const (
	capabilityPartner     capabilityKind = "partner"
	capabilityObservation capabilityKind = "observation"
	capabilitySelection   capabilityKind = "selection"
)

type capabilityRecord struct {
	kind        capabilityKind
	view        eebusruntime.AdminViewV1
	revision    uint64
	expiresAt   time.Time
	ski         string
	partner     eebusruntime.PartnerHandleV1
	observation eebusruntime.ObservationHandleV1
	selection   eebusruntime.SelectionHandleV1
	trustAction bool
}

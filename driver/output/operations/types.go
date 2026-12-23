package operations

import "time"

// UseCase selects Limitation of Power Consumption or Limitation of Power Production.
type UseCase string

const (
	// UseCaseConsumption is the consumption limit use case.
	UseCaseConsumption UseCase = "consumption"
	// UseCaseProduction is the production limit use case.
	UseCaseProduction UseCase = "production"
)

// State is one controllable-system state.
type State string

const (
	// StateInit is the state entered when the service starts.
	StateInit State = "init"
	// StateUnlimitedControlled is the controlled state with no active limit.
	StateUnlimitedControlled State = "unlimited/controlled"
	// StateLimited is the state enforcing an accepted active limit.
	StateLimited State = "limited"
	// StateFailsafe is the state enforcing the failsafe power limit.
	StateFailsafe State = "failsafe"
	// StateUnlimitedAutonomous is the state with no active limit after the init or failsafe window.
	StateUnlimitedAutonomous State = "unlimited/autonomous"
)

// Reply is the acknowledgement of one write.
type Reply string

const (
	// ReplyACK accepts the write.
	ReplyACK Reply = "ack"
	// ReplyNACK rejects the write.
	ReplyNACK Reply = "nack"
)

// Report is how a route result is reported. Accepted is not applied.
type Report string

const (
	// ReportAccepted records an accepted route result that is not applied.
	ReportAccepted Report = "accepted"
	// ReportApplied records a readback-confirmed route result.
	ReportApplied Report = "applied"
	// ReportRejected records a failed or refused route result.
	ReportRejected Report = "rejected"
	// ReportUnknown records an unknown route result and is not success.
	ReportUnknown Report = "unknown"
)

// RouteResult is the setting-owner result of one limit write.
type RouteResult string

const (
	// RouteResultAccepted is an accepted result and is not applied.
	RouteResultAccepted RouteResult = "accepted"
	// RouteResultProtocolAck is a protocol acknowledgement and is not applied.
	RouteResultProtocolAck RouteResult = "protocol_ack"
	// RouteResultReadbackConfirmed is the only applied result.
	RouteResultReadbackConfirmed RouteResult = "readback_confirmed"
	// RouteResultFailed is a failed result.
	RouteResultFailed RouteResult = "failed"
	// RouteResultRefused is a request-level refusal.
	RouteResultRefused RouteResult = "refused"
	// RouteResultUnknown is an unknown result and is not success.
	RouteResultUnknown RouteResult = "unknown"
)

// Origin names where a failsafe value came from.
type Origin string

const (
	// OriginDevice is a value the device publishes.
	OriginDevice Origin = "device"
	// OriginNominal is the device nominal maximum or production upper bound.
	OriginNominal Origin = "nominal"
	// OriginDeclared is the instance fallback and is not a measured value.
	OriginDeclared Origin = "declared"
	// OriginEnergyGuard is a value accepted from the energy guard.
	OriginEnergyGuard Origin = "energy-guard"
	// OriginRangeMinimum is the low end of the failsafe duration range.
	OriginRangeMinimum Origin = "range-minimum"
)

// ObligationKind names which value is in force.
type ObligationKind string

const (
	// ObligationKindFailsafe means the failsafe power limit is in force.
	ObligationKindFailsafe ObligationKind = "failsafe"
	// ObligationKindLimit means the accepted active limit is in force.
	ObligationKindLimit ObligationKind = "limit"
	// ObligationKindNone means no power obligation is in force.
	ObligationKindNone ObligationKind = "none"
)

// Source is the power and duration available when a service opens.
// A nil power field is not a configured zero. DeviceFailsafe is the device
// failsafe limit. Nominal is the nominal maximum consumption or the production
// upper bound. Declared is the instance fallback for this resource and direction.
type Source struct {
	Family         string
	DeviceFailsafe *int64
	Nominal        *int64
	Configured     *int64
	Declared       *int64
	DeviceDuration *time.Duration
	Follow         func(apply func(Source) bool)
	Surface        any
	Address        string
}

// LimitWrite is one active-power limit write. WireWatts uses the use-case sign:
// consumption is at least zero and production is at most zero. Duration zero
// does not expire. Route may be nil only when the caller has no result; that
// result is unknown.
type LimitWrite struct {
	Active    bool
	WireWatts int64
	Duration  time.Duration
	Route     Route

	OnChange   bool
	InputsOnly bool
}

// Route returns the setting-owner result of one evaluated limit write.
// The service calls it only for a well-formed write inside the evaluation
// window. Route must not call the service.
type Route func() RouteResult

// LimitData is the most recent accepted limit. Accepted is false until a
// limit write is accepted. A rejected write leaves the previous value in place.
type LimitData struct {
	Accepted  bool
	Active    bool
	WireWatts int64
	Duration  time.Duration
}

// Failsafe is the failsafe power limit, in whole watts, and the failsafe duration minimum.
type Failsafe struct {
	Watts          int64
	Duration       time.Duration
	PowerOrigin    Origin
	DurationOrigin Origin
}

// Obligation is the power obligation of the current state.
// Watts and WireWatts are whole watts. A production limit keeps its wire sign.
type Obligation struct {
	State       State
	InForce     bool
	Kind        ObligationKind
	Watts       int64
	WireWatts   int64
	PowerOrigin Origin
}

// Decision is the outcome of one clock advance or write.
// Applied is true only for a readback-confirmed limit write.
// Release is true when this call enters a released condition: a deactivated
// limit, an expired limit, or unlimited/autonomous.
type Decision struct {
	Reply        Reply
	Report       Report
	Applied      bool
	Evaluated    bool
	Clause       string
	Reason       string
	KeptPrevious bool
	Release      bool
	State        State
	Obligation   Obligation
}

const (
	evaluationWindow        = 60 * time.Second
	heartbeatAbsence        = 120 * time.Second
	initWindow              = 120 * time.Second
	failsafeDurationMinimum = 2 * time.Hour
	failsafeDurationMaximum = 24 * time.Hour

	dimensionSubject  = "energy.dimension.subject"
	dimensionInverter = "pv.dimension.inverter"
	unitSecond        = "unit.second"

	reasonNotEvaluated = "not-evaluated"
	reasonWireSign     = "wire-sign"
	reasonDuration     = "duration-range"
	reasonRoute        = "route"
)

const originConfigured Origin = "configured-current"

func knownUse(use UseCase) bool {
	return use == UseCaseConsumption || use == UseCaseProduction
}

func durationInRange(duration time.Duration) bool {
	return duration >= failsafeDurationMinimum && duration <= failsafeDurationMaximum
}

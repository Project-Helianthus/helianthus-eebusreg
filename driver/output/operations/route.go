package operations

import (
	"context"
	"errors"
	"sync"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	packEVSE    = "helianthus.pack.evse"
	packPV      = "helianthus.pack.pv"
	packVersion = "1.0.0"

	operationAllocatedCurrent  = "evse.operation.set_allocated_current"
	capabilityAllocatedCurrent = "evse.capability.set_allocated_current"
	argumentAllocatedCurrent   = "evse.limit.allocated_current"
	operationProductionLimit   = "pv.operation.set_active_power_limit"
	capabilityProductionLimit  = "pv.capability.set_active_power_limit"
	argumentProductionLimit    = "pv.limit.active_power"
	factVoltage                = "evse.ac.voltage"
	factCurrent                = "evse.ac.current"
	factConfiguredCurrent      = "evse.limit.configured_current"
	factMinimumChargeCurrent   = "evse.limit.minimum_charge_current"
	factVehicleMinimumCurrent  = "evse.limit.vehicle_minimum_current_phase"
	dimensionPhase             = "evse.dimension.phase"
	dimensionEVSE              = "evse.dimension.evse"
	dimensionConnector         = "evse.dimension.connector"
	relationEVSEConnector      = "evse.relation.evse_connector"
	unitAmpere                 = "unit.ampere"
	unitVolt                   = "unit.volt"
	unitWatt                   = "unit.watt"

	// nominalPhaseVoltage is the nominal phase voltage of a 230/400 V system,
	// IEC 60038 Table 1. It is declared, not measured.
	nominalPhaseVoltage int64 = 230
	// minimumSignalledCurrent is the lowest signalled charging current,
	// IEC 61851-1 Annex A, used when the capture publishes no minimum.
	minimumSignalledCurrent int64 = 6

	reasonBudget     = "execution-budget"
	reasonConnectors = "evse.relation.evse_connector"
	reasonPhases     = "active phases"
	reasonCapability = "capability instance"
	reasonUnchanged  = "unchanged"
	reasonOperations = "operations"
	reasonContext    = "context"
	reasonVoltage    = "evse.ac.voltage"
	reasonEvaluation = "evaluation"
	reasonArguments  = "arguments"
)

var errRelay = errors.New("power limit relay is absent")

// Capture is the one semantic snapshot and evaluation context of a relay call.
// Every request field and every measured input comes from this value.
type Capture struct {
	Snapshot semreg.Snapshot
	Context  semreg.EvaluationContext
}

// Budget is the finite execution allowance of one relay call.
// Timeout is the remaining duration placed on the request. Absolute, when set,
// is the original deadline and bounds that duration. The state-machine timers
// are not a budget. A non-positive Timeout holds the call.
type Budget struct {
	Timeout  time.Duration
	Absolute time.Time
}

// Outcome is the result of one relay call.
// Declared is true when a phase voltage used the nominal declared value.
// Sent is true when Invoke returned a result. Held means no budget was available.
type Outcome struct {
	Result   RouteResult
	Report   Report
	Reply    Reply
	Held     bool
	Sent     bool
	Reason   string
	Declared bool
	inputs   []int64
}

// Relay sends one setting-owner request for a consumption limit, a production
// limit, or one peer write. The caller owns the relay. It remembers an admitted
// consumption or production argument so an unchanged value is not sent again.
type Relay struct {
	mu   serviceLock
	last map[string]string
}

// NewRelay returns a relay with no remembered argument.
func NewRelay() *Relay {
	return &Relay{mu: new(sync.Mutex), last: map[string]string{}}
}

type relayCall struct {
	resource    string
	operation   semreg.DefinitionRef
	capability  string
	target      string
	watts       int64
	release     bool
	consumption bool
	activeWire  bool
	peer        bool
	arguments   []semreg.TypedField
	budget      Budget
	declared    bool
	inputs      []int64
}

// Consumption converts one consumption limit in watts into
// evse.operation.set_allocated_current for the one connector related to resource.
// release sends that operation's boolean false case and does not convert.
// A non-positive budget holds the call and sends nothing.
func (r *Relay) Consumption(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, resource string, watts int64, release bool, budget Budget) (Outcome, error) {
	if r == nil {
		return Outcome{}, errRelay
	}
	return r.relay(ctx, ops, capture, relayCall{
		resource: resource, operation: definitionRef(packEVSE, operationAllocatedCurrent),
		capability: capabilityAllocatedCurrent, watts: watts, release: release, consumption: true, budget: budget,
	})
}

// Production sends pv.operation.set_active_power_limit for resource.
// release sends that operation's boolean false case.
// activeWire is the signed production limit: a value above zero is refused,
// and a value of -w watts is sent as +w watts. A passthrough value, activeWire
// and release both false, is sent unchanged and must be nonnegative.
// A non-positive budget holds the call and sends nothing.
func (r *Relay) Production(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, resource string, watts int64, activeWire bool, release bool, budget Budget) (Outcome, error) {
	if r == nil {
		return Outcome{}, errRelay
	}
	return r.relay(ctx, ops, capture, relayCall{
		resource: resource, operation: definitionRef(packPV, operationProductionLimit),
		capability: capabilityProductionLimit, target: resource, watts: watts,
		release: release, activeWire: activeWire, budget: budget,
	})
}

// PeerWrite sends one request for operation, with arguments ordered by field ID.
// The capability instance is the admitted instance of that operation on resource
// in capture. An operation this package does not know is not sent.
func (r *Relay) PeerWrite(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, operation semreg.DefinitionRef, arguments []semreg.TypedField, resource string, budget Budget) (Outcome, error) {
	if r == nil {
		return Outcome{}, errRelay
	}
	capability, ok := knownCapability(operation)
	if !ok {
		return unknownOutcome(reasonCapability), nil
	}
	return r.relay(ctx, ops, capture, relayCall{
		resource: resource, operation: operation, capability: capability, target: resource,
		peer: true, arguments: arguments, budget: budget,
	})
}

func (r *Relay) relay(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, call relayCall) (Outcome, error) {
	if outcome, stop := refusedSign(call); stop {
		return outcome, nil
	}
	if call.budget.Timeout <= 0 {
		return heldOutcome(), nil
	}
	if ctx == nil {
		return unknownOutcome(reasonContext), nil
	}
	bound, timeout, cancel, ok := bindBudget(ctx, call.budget)
	if !ok {
		return heldOutcome(), nil
	}
	defer cancel()
	if outcome, stop := prepareCall(capture, &call); stop {
		return outcome, nil
	}
	request, outcome, stop := requestFor(capture, call, timeout)
	if stop {
		return outcome, nil
	}
	if !call.peer && r.remembered(call.resource, request) {
		return unchangedOutcome(call.declared, call.inputs), nil
	}
	if ops == nil {
		return unknownOutcome(reasonOperations), nil
	}
	result, err := ops.Invoke(bound, request)
	if err == nil && admittedStatus(string(result.Status)) && !call.peer {
		r.remember(call.resource, request)
	}
	mapped := mapResult(result, err)
	mapped.Declared = call.declared
	mapped.inputs = call.inputs
	mapped.Sent = err == nil
	return mapped, err
}

func prepareCall(capture Capture, call *relayCall) (Outcome, bool) {
	if call.peer {
		args, ok := canonicalArguments(call.arguments)
		if !ok {
			return refusedOutcome(reasonArguments), true
		}
		call.arguments = args
		return Outcome{}, false
	}
	if call.release {
		call.arguments = []semreg.TypedField{booleanArgument(releaseArgumentID(call.operation), false)}
		call.target = call.resource
		if call.consumption {
			connector, outcome, stop := oneConnector(capture.Snapshot, call.resource)
			if stop {
				return outcome, true
			}
			call.target = connector
		}
		return Outcome{}, false
	}
	if call.consumption {
		return prepareConsumption(capture, call)
	}
	watts, ok := productionWatts(call.watts, call.activeWire)
	if !ok {
		return refusedOutcome(reasonWireSign), true
	}
	call.arguments = []semreg.TypedField{quantityArgument(argumentProductionLimit, watts, unitWatt)}
	call.target = call.resource
	return Outcome{}, false
}

func prepareConsumption(capture Capture, call *relayCall) (Outcome, bool) {
	connector, outcome, stop := oneConnector(capture.Snapshot, call.resource)
	if stop {
		return outcome, true
	}
	converted, outcome, stop := convertConsumption(capture, call.resource, connector, call.watts)
	if stop {
		return outcome, true
	}
	call.target = connector
	call.declared = converted.declared
	call.inputs = converted.inputs
	call.arguments = []semreg.TypedField{quantityArgument(argumentAllocatedCurrent, converted.amperes, unitAmpere)}
	return Outcome{}, false
}

func (r *Relay) remembered(resource string, request semdriver.OperationRequest) bool {
	key := requestKey(resource, request)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = map[string]string{}
	}
	return r.last[key] == argumentKey(request.Arguments)
}

func (r *Relay) remember(resource string, request semdriver.OperationRequest) {
	key := requestKey(resource, request)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = map[string]string{}
	}
	r.last[key] = argumentKey(request.Arguments)
}

func requestKey(resource string, request semdriver.OperationRequest) string {
	return resource + "\x00" + string(request.Operation.Pack.ID) + "\x00" + string(request.Operation.ID)
}

func refusedSign(call relayCall) (Outcome, bool) {
	if call.peer || call.release {
		return Outcome{}, false
	}
	if call.consumption && call.watts < 0 {
		return refusedOutcome(reasonWireSign), true
	}
	if !call.consumption && call.activeWire && call.watts > 0 {
		return refusedOutcome(reasonWireSign), true
	}
	if !call.consumption && !call.activeWire && call.watts < 0 {
		return refusedOutcome(reasonWireSign), true
	}
	return Outcome{}, false
}

func heldOutcome() Outcome {
	return Outcome{Result: RouteResultUnknown, Report: ReportUnknown, Reply: ReplyNACK, Held: true, Reason: reasonBudget}
}

func refusedOutcome(reason string) Outcome {
	return Outcome{Result: RouteResultRefused, Report: ReportRejected, Reply: ReplyNACK, Reason: reason}
}

func unknownOutcome(reason string) Outcome {
	return Outcome{Result: RouteResultUnknown, Report: ReportUnknown, Reply: ReplyNACK, Reason: reason}
}

func unchangedOutcome(declared bool, inputs []int64) Outcome {
	return Outcome{Result: RouteResultAccepted, Report: ReportAccepted, Reply: ReplyACK, Reason: reasonUnchanged, Declared: declared, inputs: inputs}
}

func bindBudget(ctx context.Context, budget Budget) (context.Context, time.Duration, func(), bool) {
	timeout := budget.Timeout
	cancel := func() {}
	if !budget.Absolute.IsZero() {
		var done context.CancelFunc
		ctx, done = context.WithDeadline(ctx, budget.Absolute)
		cancel = done
	}
	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		if remain := time.Until(deadline); remain < timeout {
			timeout = remain
		}
	}
	if timeout <= 0 {
		cancel()
		return ctx, 0, func() {}, false
	}
	return ctx, timeout, cancel, true
}

func knownCapability(operation semreg.DefinitionRef) (string, bool) {
	if operation.Version != packVersion {
		return "", false
	}
	switch string(operation.ID) {
	case operationAllocatedCurrent:
		if operation.Pack == packRef(packEVSE) {
			return capabilityAllocatedCurrent, true
		}
	case operationProductionLimit:
		if operation.Pack == packRef(packPV) {
			return capabilityProductionLimit, true
		}
	}
	return "", false
}

func releaseArgumentID(operation semreg.DefinitionRef) string {
	if operation.ID == operationProductionLimit {
		return argumentProductionLimit
	}
	return argumentAllocatedCurrent
}

func definitionRef(pack, id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: packRef(pack), ID: semreg.DefinitionID(id), Version: packVersion}
}

func packRef(id string) semreg.PackRef {
	return semreg.PackRef{ID: semreg.DefinitionID(id), Version: packVersion}
}

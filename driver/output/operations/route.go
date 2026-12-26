package operations

import (
	"context"
	"errors"
	"sync"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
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
	relationConnectorPhase     = "evse.relation.connector_phase"
	relationConnectorSession   = "evse.relation.connector_session"
	factConnection             = "evse.status.connection"
	connectionConnected        = "connected"
	connectionDisconnected     = "disconnected"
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
type Outcome struct {
	Result        RouteResult
	Report        Report
	Reply         Reply
	Held          bool
	Sent          bool
	Reason        string
	Declared      bool
	KernelOutcome operation.Outcome
	Delivery      operation.DeliveryState
	inputs        []int64
}

// Relay sends one setting-owner request for a consumption limit, a production
// limit, or one peer write. The caller owns the relay. It remembers an admitted
// consumption or production argument for one setting owner so an unchanged
// value is not sent again.
type Relay struct {
	mu       serviceLock
	last     map[string]string
	inflight map[string]*relayFlight
	phases   map[string]phaseMemory
	// capped holds the connectors whose station has published a configured
	// current. For them its absence is a missing input.
	capped map[string]bool
}

type relayFlight struct {
	done chan struct{}
}

// NewRelay returns a relay with no remembered argument.
func NewRelay() *Relay {
	return &Relay{
		mu:       new(sync.Mutex),
		last:     map[string]string{},
		inflight: map[string]*relayFlight{},
		phases:   map[string]phaseMemory{},
		capped:   map[string]bool{},
	}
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
	peerLimit   bool
	callBound   bool
	onChange    bool
	capped      bool
	inputsOnly  bool
	arguments   []semreg.TypedField
	budget      Budget
	declared    bool
	inputs      []int64
	memory      phaseMemory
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
func (r *Relay) PeerWrite(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, operation semreg.DefinitionRef, arguments []semreg.TypedField, resource string, budget Budget, actorAndScenario ...string) (Outcome, error) {
	if r == nil {
		return Outcome{}, errRelay
	}
	capability, outcome, stop := peerCapability(operation, arguments, actorAndScenario)
	if stop {
		return outcome, nil
	}
	return r.relay(ctx, ops, capture, relayCall{
		resource: resource, operation: operation, capability: capability, target: resource,
		peer: true, arguments: arguments, budget: budget,
	})
}

// PeerLimit relays one addressed consumption or production write through ops.
// It uses the absolute SPINE write approval deadline, bounded by any earlier
// caller deadline. The remaining time sets the request timeout. A zero or
// expired approval deadline holds the call. An inactive write sends the
// operation's typed release argument.
func (r *Relay) PeerLimit(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, resource string, use UseCase, write LimitWrite, deadline time.Time) (Outcome, error) {
	if r == nil {
		return Outcome{}, errRelay
	}
	if deadline.IsZero() {
		return heldOutcome(), nil
	}
	call := limitCall(resource, use, write)
	call.budget, call.peerLimit = Budget{Absolute: deadline}, true
	return r.relay(ctx, ops, capture, call)
}

// CallBoundLimit reconciles one local consumption or production limit through
// a live cancellable caller, outside the pending approval of a peer write.
// A lifetime with an absolute deadline cannot run this path.
func (r *Relay) CallBoundLimit(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, resource string, use UseCase, write LimitWrite) (Outcome, error) {
	if r == nil {
		return Outcome{}, errRelay
	}
	call := limitCall(resource, use, write)
	call.callBound, call.onChange, call.inputsOnly = true, write.OnChange, write.InputsOnly
	return r.relay(ctx, ops, capture, call)
}

// PowerLimitOwnerKey identifies the admitted owner and its generation for a
// resource's consumption or production limit. A new generation is a new owner
// even if the resource ID stayed the same.
func (c Capture) PowerLimitOwnerKey(resource string, use UseCase) (string, bool) {
	call := limitCall(resource, use, LimitWrite{})
	if call.capability == "" {
		return "", false
	}
	if _, stop := prepareCall(c, &call); stop {
		return "", false
	}
	request, _, stop := requestFor(c, call, 0)
	if stop {
		return "", false
	}
	return ownerKey(request), true
}

func limitCall(resource string, use UseCase, write LimitWrite) relayCall {
	call := relayCall{resource: resource, watts: write.WireWatts, release: !write.Active}
	switch use {
	case UseCaseConsumption:
		call.operation = definitionRef(packEVSE, operationAllocatedCurrent)
		call.capability, call.consumption = capabilityAllocatedCurrent, true
	case UseCaseProduction:
		call.operation = definitionRef(packPV, operationProductionLimit)
		call.capability, call.target, call.activeWire = capabilityProductionLimit, resource, write.Active
	}
	return call
}

func (r *Relay) relay(ctx context.Context, ops semdriver.ScopedOperations, capture Capture, call relayCall) (Outcome, error) {
	if call.capability == "" {
		return unknownOutcome(reasonCapability), nil
	}
	if outcome, stop := refusedSign(call); stop {
		return outcome, nil
	}
	if !call.peerLimit && !call.callBound && call.budget.Timeout <= 0 {
		return heldOutcome(), nil
	}
	if ctx == nil {
		return unknownOutcome(reasonContext), nil
	}
	bound, timeout, cancel, ok := call.bindBudget(ctx)
	defer cancel()
	if !ok {
		return heldOutcome(), nil
	}
	if call.inputsOnly {
		if !call.consumption {
			return Outcome{}, nil
		}
		return Outcome{Reason: r.missingConsumptionInput(capture, call.resource, !call.release)}, nil
	}
	request, outcome, stop := r.prepare(capture, &call, timeout)
	if stop {
		return outcome, nil
	}
	if call.peer || call.peerLimit {
		return r.sendPeer(bound, ops, call, request)
	}
	return r.sendOwned(bound, ops, call, request)
}

func (r *Relay) prepare(capture Capture, call *relayCall, timeout time.Duration) (semdriver.OperationRequest, Outcome, bool) {
	if call.consumption {
		if connector, _, stop := oneConnector(capture.Snapshot, call.resource); !stop {
			r.mu.Lock()
			defer r.mu.Unlock()
			key := string(capture.Snapshot.AssetID) + "\x00" + connector
			call.memory = r.phases[key]
			if call.release {
				call.memory = call.memory.released(capture, connector)
			}
			defer func() {
				r.phases[key] = call.memory
				if call.capped {
					r.capped[key] = true
				}
			}()
		}
	}
	if outcome, stop := prepareCall(capture, call); stop {
		return semdriver.OperationRequest{}, outcome, true
	}
	return requestFor(capture, *call, timeout)
}

func (r *Relay) missingConsumptionInput(capture Capture, evse string, effective bool) string {
	connector, outcome, stop := oneConnector(capture.Snapshot, evse)
	if stop {
		return outcome.Reason
	}
	view, err := evaluateCapture(capture)
	if err != nil {
		return reasonEvaluation
	}
	phases := phaseRecords(capture.Snapshot, view, connector)
	connection := connectionState(capture.Snapshot, view, connector)
	r.mu.Lock()
	defer r.mu.Unlock()
	key := string(capture.Snapshot.AssetID) + "\x00" + connector
	// A disconnect or another session ends the remembered phases even when an
	// input is missing in this cut.
	memory := r.phases[key].follow(connectorSession(capture.Snapshot, connector), connection)
	carrying := carryingPhases(phases)
	switch {
	case connection == connectionDisconnected:
	case effective || memory.session != "" || connection != "":
		memory = memory.observe(carrying)
	default:
		memory.carried = nil
	}
	r.phases[key] = memory
	if !effective {
		return ""
	}
	configured := configuredCurrent(capture.Snapshot, view, evse)
	bounded := configured != nil && configured.Sign() >= 0
	if bounded {
		r.capped[key] = true
	}
	if len(phases) == 0 {
		return reasonPhases
	}
	// A phase that publishes nothing is idle and needs no current, unless no
	// phase publishes anything.
	published := false
	for _, phase := range phases {
		if phase.published && !phase.currentMeasured {
			return factCurrent
		}
		published = published || phase.published
	}
	if !published {
		return factCurrent
	}
	// A station that published its configured current and lost it would lose the
	// upper bound of the result. A station that publishes none never had one.
	if !bounded && r.capped[key] {
		return factConfiguredCurrent
	}
	return ""
}

func (r *Relay) sendPeer(ctx context.Context, ops semdriver.ScopedOperations, call relayCall, request semdriver.OperationRequest) (Outcome, error) {
	if ops == nil {
		return unknownOutcome(reasonOperations), nil
	}
	key := ownerKey(request)
	arg := argumentKey(request.Arguments)
	for {
		// A peer write always dispatches. It still joins the owner flight so its
		// acknowledgement cannot be overwritten by an owned call that started earlier.
		_, flight, owned := r.claim(key, arg, false)
		if !owned {
			select {
			case <-flight.done:
				continue
			case <-ctx.Done():
				return heldOutcome(), nil
			}
		}
		if ctx.Err() != nil {
			r.finish(key, flight, arg, argumentKeep)
			return heldOutcome(), nil
		}
		if call.peerLimit {
			deadline, _ := ctx.Deadline()
			request.Timeout = min(request.Timeout, time.Until(deadline))
			if request.Timeout <= 0 {
				r.finish(key, flight, arg, argumentKeep)
				return heldOutcome(), nil
			}
		}
		result, err := ops.Invoke(ctx, request)
		r.finish(key, flight, arg, argumentMemoryFor(result, err))
		return finishOutcome(call, result, err), err
	}
}

func (r *Relay) sendOwned(ctx context.Context, ops semdriver.ScopedOperations, call relayCall, request semdriver.OperationRequest) (Outcome, error) {
	key := ownerKey(request)
	arg := argumentKey(request.Arguments)
	for {
		unchanged, flight, owned := r.claim(key, arg, !call.callBound || call.onChange)
		if unchanged {
			return unchangedOutcome(call.declared, call.inputs), nil
		}
		if !owned {
			select {
			case <-flight.done:
				continue
			case <-ctx.Done():
				return heldOutcome(), nil
			}
		}
		if ops == nil || ctx.Err() != nil {
			r.finish(key, flight, arg, argumentKeep)
			if ops == nil {
				return unknownOutcome(reasonOperations), nil
			}
			return heldOutcome(), nil
		}
		invoke := ops.Invoke
		if call.callBound {
			invoke = ops.InvokeCallBound
		}
		result, err := invoke(ctx, request)
		r.finish(key, flight, arg, argumentMemoryFor(result, err))
		return finishOutcome(call, result, err), err
	}
}

func finishOutcome(call relayCall, result semdriver.OperationResult, err error) Outcome {
	mapped := mapResult(result, err)
	mapped.Declared = call.declared
	mapped.inputs = call.inputs
	mapped.KernelOutcome = result.KernelOutcome
	mapped.Delivery = result.Delivery
	mapped.Sent = err == nil && (result.Delivery != operation.DeliveryNotSent || (!call.peer && !call.peerLimit && !call.callBound))
	return mapped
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
	converted, outcome, stop := convertConsumption(capture, call.resource, connector, call.watts, &call.memory)
	if stop {
		return outcome, true
	}
	call.target = connector
	call.declared = converted.declared
	call.capped = converted.capped
	call.inputs = converted.inputs
	call.arguments = []semreg.TypedField{quantityArgument(argumentAllocatedCurrent, converted.amperes, unitAmpere)}
	return Outcome{}, false
}

func (r *Relay) claim(key, arg string, suppressDuplicate bool) (bool, *relayFlight, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inflight == nil {
		r.inflight = map[string]*relayFlight{}
	}
	if flight := r.inflight[key]; flight != nil {
		return false, flight, false
	}
	if suppressDuplicate && r.last != nil && r.last[key] == arg {
		return true, nil, false
	}
	flight := &relayFlight{done: make(chan struct{})}
	r.inflight[key] = flight
	return false, flight, true
}

func (r *Relay) finish(key string, flight *relayFlight, arg string, memory argumentMemory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch memory {
	case argumentStore:
		r.rememberLocked(key, arg)
	case argumentDrop:
		delete(r.last, key)
	}
	if r.inflight[key] == flight {
		delete(r.inflight, key)
	}
	close(flight.done)
}

func (r *Relay) rememberLocked(key, arg string) {
	if r.last == nil {
		r.last = map[string]string{}
	}
	r.last[key] = arg
}

func ownerKey(request semdriver.OperationRequest) string {
	return string(request.AssetID) + "\x00" +
		string(request.BindingID) + "\x00" +
		string(request.CapabilityInstanceID) + "\x00" +
		string(request.ExpectedSourceEpochID) + "\x00" +
		string(request.ExpectedDriverGeneration) + "\x00" +
		string(request.Operation.Pack.ID) + "\x00" +
		string(request.Operation.ID)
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

func (call relayCall) bindBudget(ctx context.Context) (context.Context, time.Duration, func(), bool) {
	budget := call.budget
	if call.callBound {
		_, deadline := ctx.Deadline()
		return ctx, 0, func() {}, !deadline && ctx.Done() != nil && ctx.Err() == nil
	}
	if call.peerLimit {
		bound, cancel := context.WithDeadline(ctx, budget.Absolute)
		deadline, _ := bound.Deadline()
		remaining := time.Until(deadline)
		return bound, remaining, cancel, remaining > 0 && bound.Err() == nil
	}
	timeout := budget.Timeout
	cancel := func() {}
	if !budget.Absolute.IsZero() {
		var done context.CancelFunc
		ctx, done = context.WithDeadline(ctx, budget.Absolute)
		cancel = done
	}
	// An existing deadline only shortens the allowance when it is earlier.
	// A later parent deadline must not leave the context open past Timeout:
	// the pinned router checks that context before it dispatches.
	bounded := false
	if deadline, ok := ctx.Deadline(); ok {
		if remain := time.Until(deadline); remain < timeout {
			timeout = remain
			bounded = true
		}
	}
	if timeout <= 0 {
		cancel()
		return ctx, 0, func() {}, false
	}
	if !bounded {
		ctx, cancel = withAllowance(ctx, timeout, cancel)
	}
	return ctx, timeout, cancel, true
}

func withAllowance(ctx context.Context, timeout time.Duration, cancel func()) (context.Context, func()) {
	bound, stop := context.WithTimeout(ctx, timeout)
	return bound, func() {
		stop()
		cancel()
	}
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

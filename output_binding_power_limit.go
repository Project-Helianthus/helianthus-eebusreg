package eebusruntime

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type settingWrite = func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type outputSetting struct {
	Capture operations.Capture
	Write   settingWrite
}

type outputSettingFeed = func(string) (semdriver.ScopedOperations, operations.Capture, settingWrite)

type powerLimitWrite = func(operations.LimitWrite, time.Time) (operations.Outcome, error)

type outputPowerLimitFeed interface {
	PowerLimitFor(string, operations.UseCase) (operations.Capture, powerLimitWrite)
}

type powerLimitOwnerWrite = func(context.Context, operations.LimitWrite) (operations.Outcome, error)

type outputPowerLimitOwnerFeed interface {
	PowerLimitOwnerFor(string, operations.UseCase) (context.Context, string, powerLimitOwnerWrite)
}

type outputPowerLimitSessionFeed interface {
	ObservePowerLimitSession(string)
}

// observePowerLimitSession keeps the charging session of a charger followed
// while its consumption limit is not served.
func (b *OutputBinding) observePowerLimitSession(resource string, use operations.UseCase) {
	if feed, ok := b.retainedSession().operations.(outputPowerLimitSessionFeed); ok && use == operations.UseCaseConsumption {
		feed.ObservePowerLimitSession(resource)
	}
}

type powerLimitOwnerLifetime struct {
	context.Context
}

func (powerLimitOwnerLifetime) Deadline() (time.Time, bool) {
	return time.Time{}, false
}

func (b *OutputBinding) settingFeed() outputSettingFeed {
	switch feed := b.retainedSession().operations.(type) {
	case outputSettingFeed:
		return feed
	case outputSessionFeed:
		return feed.SettingFor
	case interface {
		SettingFor(string) (semdriver.ScopedOperations, operations.Capture, settingWrite)
	}:
		return feed.SettingFor
	default:
		return nil
	}
}

type retainedBindingSession struct {
	operations interface{}
	diagnosis  vehiclePeerObservations
	limits     *keptPowerLimits // kept when the operation port is replaced
}

func (b *OutputBinding) retainedSession() retainedBindingSession {
	if session, ok := b.operations.(retainedBindingSession); ok {
		return session
	}
	return retainedBindingSession{operations: b.operations}
}

// keptPowerLimits keeps the latest machine of each limit, so that a limit the
// device may still hold is released after the machine has been replaced.
type keptPowerLimits struct {
	mu       sync.Mutex
	machines map[powerLimitID]*powerLimitMachine
}

func (m *keptPowerLimits) store(id powerLimitID, machine *powerLimitMachine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.machines == nil {
		m.machines = make(map[powerLimitID]*powerLimitMachine)
	}
	m.machines[id] = machine
}

func (m *keptPowerLimits) load(id powerLimitID) (*powerLimitMachine, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	return machine, ok
}

type powerLimitMachine struct {
	mu          sync.Mutex
	service     *operations.Service
	pending     *operations.LimitWrite
	owned       bool // the device holds a limit of this output for the obligation in force
	stale       bool // the device holds an earlier limit of this output, not yet released
	managed     bool // a manager has written a limit through this output
	inFlight    *operations.LimitWrite
	interrupt   context.CancelFunc
	current     *boundPowerLimit
	peerVersion uint64
	follow      func(operations.Source) bool
	configured  *int64
}

type boundPowerLimit struct {
	*powerLimitMachine
	address   string
	kind      eebusfacade.PowerLimitKind
	write     powerLimitWrite
	ownerKey  string
	owner     powerLimitOwnerWrite
	ctx       context.Context
	cancel    context.CancelFunc
	life      context.Context
	end       context.CancelFunc
	timer     *time.Timer
	attempted *operations.LimitWrite
}

func (b *OutputBinding) serveBoundPowerLimit(result LensResult, kind eebusfacade.PowerLimitKind) (bool, string, bool) {
	feed, managed := b.retainedSession().operations.(outputPowerLimitFeed)
	node, real := b.node.(*eebusfacade.OutputNode)
	if !managed || !real {
		return false, "", false
	}
	entity := b.byResource[result.ResourceID]
	use := operations.UseCase(kind)
	capture, write := feed.PowerLimitFor(result.ResourceID, use)
	source, admitted := capture.PowerLimitSource(result.ResourceID, use, b.declaredPowerLimit(result.ResourceID, use))
	previous, _ := entity.powerLimit.(*boundPowerLimit)
	if write == nil || !admitted {
		b.observePowerLimitSession(result.ResourceID, use)
		previous.retire()
		if err := node.WithdrawPowerLimit(entity.address, kind); err != nil {
			return false, err.Error(), true
		}
		entity.powerLimit = nil
		b.byResource[result.ResourceID] = entity
		return false, "power limit operation unavailable", true
	}
	var parent context.Context
	var ownerKey string
	var owner powerLimitOwnerWrite
	if feed, ok := b.retainedSession().operations.(outputPowerLimitOwnerFeed); ok {
		parent, ownerKey, owner = feed.PowerLimitOwnerFor(result.ResourceID, use)
	}
	source.Surface, source.Address = node, entity.address
	var machine *powerLimitMachine
	if previous != nil && previous.ownerKey == ownerKey {
		machine = previous.powerLimitMachine
		machine.refresh(source, kind, owner != nil)
	} else {
		machine = &powerLimitMachine{configured: source.Configured}
		source.Follow = func(follow func(operations.Source) bool) { machine.follow = follow }
		service, err := operations.Open(b.directory, result.ResourceID, use, source, time.Now())
		if err != nil {
			return false, err.Error(), true
		}
		if !service.Started() {
			b.observePowerLimitSession(result.ResourceID, use)
			previous.retire()
			if err := node.WithdrawPowerLimit(entity.address, kind); err != nil {
				return false, err.Error(), true
			}
			entity.powerLimit = nil
			b.byResource[result.ResourceID] = entity
			return false, service.Loss(), true
		}
		machine.service = service
		machine.follow(source)
		// The replaced handler takes no more events before its history is read.
		previous.retire()
		id := powerLimitID{result.ResourceID, use}
		limits := b.retainedSession().limits
		var held bool
		var release *operations.LimitWrite
		if prior, ok := limits.load(id); ok {
			held, machine.managed, release = prior.history()
		}
		limits.store(id, machine)
		if owner != nil {
			machine.queueUnpromptedFailsafe(service.Obligation(), kind)
		}
		// The earlier limit is taken over after the decision on opening, so
		// that it governs the release and not what is written on open. It is
		// not the obligation in force of this machine.
		machine.stale = held
		if machine.pending == nil {
			machine.pending = release
		}
	}
	limit := &boundPowerLimit{
		powerLimitMachine: machine, address: entity.address, kind: kind,
		write: write, ownerKey: ownerKey, owner: owner,
	}
	if owner != nil {
		lifetime := powerLimitOwnerLifetime{parent}
		limit.ctx, limit.cancel = context.WithCancel(lifetime)
		if previous != nil && previous.powerLimitMachine == machine && previous.life != nil && previous.life.Err() == nil {
			limit.life, limit.end = previous.life, previous.end
		} else {
			limit.life, limit.end = context.WithCancel(lifetime)
		}
	}
	failsafe := machine.service.Failsafe()
	config := eebusfacade.PowerLimitConfiguration{Watts: float64(failsafe.Watts), Duration: failsafe.Duration}
	if err := node.ServeConfiguredPowerLimit(entity.address, kind, limit.handle, config); err != nil {
		limit.retireKeeping(previous)
		return false, err.Error(), true
	}
	previous.retireKeeping(limit)
	missing := limit.followMeasurement(time.Now())
	go limit.startTimer()
	entity.powerLimit = limit
	b.byResource[result.ResourceID] = entity
	return true, missing, true
}

func (limit *boundPowerLimit) followMeasurement(now time.Time) string {
	if limit.owner == nil || limit.kind != eebusfacade.PowerLimitKindConsumption {
		return ""
	}
	limit.mu.Lock()
	defer limit.mu.Unlock()
	limit.observeLocked(now)
	if limit.pending != nil && limit.pending.OnChange {
		limit.pending = nil
	}
	obligation := limit.service.Obligation()
	effective := obligation.InForce && (limit.owned || limit.pending != nil && limit.pending.Active)
	write := operations.LimitWrite{Active: effective, WireWatts: obligation.WireWatts}
	check := write
	check.InputsOnly = true
	outcome, err := limit.owner(limit.ctx, check)
	switch {
	case !limit.owned || limit.pending != nil || !obligation.InForce:
		return ""
	case err != nil || outcome.Held:
		return ""
	case outcome.Reason != "":
		return "power limit input missing: " + outcome.Reason
	}
	write.OnChange = true
	limit.pending = &write
	return ""
}

type powerLimitID struct {
	resource string
	use      operations.UseCase
}

// history reports whether the device may still hold a limit of the output,
// whether a manager has written one, and a release that no owner has taken yet.
func (m *powerLimitMachine) history() (held, managed bool, release *operations.LimitWrite) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil && !m.pending.Active {
		release = &operations.LimitWrite{}
	}
	return m.owned || m.stale || m.inFlight != nil && m.inFlight.Active, m.managed, release
}

func (m *powerLimitMachine) refresh(source operations.Source, kind eebusfacade.PowerLimitKind, owned bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configured = source.Configured
	before := m.service.Failsafe()
	if m.follow != nil {
		m.follow(source)
	}
	after := m.service.Failsafe()
	// A nominal maximum that no manager has made due was not written, so an equal
	// limit that the device states now still has to be.
	unsent := !m.managed && before.PowerOrigin == operations.OriginNominal && after.PowerOrigin != operations.OriginNominal
	if owned && (after.Watts != before.Watts || unsent) {
		m.queueUnpromptedFailsafe(m.service.Obligation(), kind)
	}
	// A source can become a nominal maximum and keep its value.
	m.supersedeLocked()
}

func (b *OutputBinding) declaredPowerLimit(resource string, use operations.UseCase) *semreg.Quantity {
	for _, fallback := range b.fallbacks {
		if string(fallback.Resource) == resource && operations.UseCase(fallback.Direction) == use {
			return &fallback.Power
		}
	}
	return nil
}

func (limit *boundPowerLimit) handle(event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
	if event.Address != limit.address || event.Kind != limit.kind {
		return eebusfacade.PowerLimitAnswer{}
	}
	limit.mu.Lock()
	defer limit.mu.Unlock()
	now := time.Now()
	if limit.ctx != nil {
		if limit.ctx.Err() != nil {
			return eebusfacade.PowerLimitAnswer{}
		}
		defer func() { limit.armTimerLocked(limit.readyLocked()) }()
	}
	if limit.owner != nil {
		limit.observeLocked(now)
	}
	previous := limit.service.Obligation()
	switch event.Signal {
	case eebusfacade.PowerLimitSignalHeartbeat:
		decision, err := limit.service.Heartbeat(now)
		if err == nil && limit.owner != nil {
			limit.queueDecision(previous.State, decision)
		}
	case eebusfacade.PowerLimitSignalFailsafeLimit, eebusfacade.PowerLimitSignalFailsafeDuration, eebusfacade.PowerLimitSignalFailsafePair:
		if deadline := event.WriteApprovalDeadline; !deadline.IsZero() && !time.Now().Before(deadline) {
			return eebusfacade.PowerLimitAnswer{Answered: true}
		}
		return limit.writeFailsafe(now, event, previous)
	case eebusfacade.PowerLimitSignalLimit:
		decision, outcome := limit.evaluate(now, event)
		if limit.owner != nil {
			if decision.Reply == operations.ReplyACK {
				limit.peerVersion++
				limit.pending, limit.owned, limit.stale = nil, event.Active, false
				limit.managed = true
			} else {
				if event.Active && mayHaveApplied(outcome) {
					limit.peerVersion++
					limit.owned = true
					limit.managed = true
				}
				limit.queueDecision(previous.State, decision)
			}
		}
		return eebusfacade.PowerLimitAnswer{Answered: true, Approve: decision.Reply == operations.ReplyACK}
	}
	return eebusfacade.PowerLimitAnswer{}
}

func (limit *boundPowerLimit) writeFailsafe(now time.Time, event eebusfacade.PowerLimitEvent, previous operations.Obligation) eebusfacade.PowerLimitAnswer {
	deadline := event.WriteApprovalDeadline
	approvalOpen := func() bool {
		return deadline.IsZero() || time.Now().Before(deadline)
	}
	switch event.Signal {
	case eebusfacade.PowerLimitSignalFailsafeLimit:
		if watts, ok := powerLimitWatts(event.Watts); ok && event.Changeable {
			decision, err := limit.service.WriteFailsafePower(now, watts, approvalOpen)
			return limit.finishFailsafeWrite(previous, decision, err)
		}
	case eebusfacade.PowerLimitSignalFailsafeDuration:
		if event.Changeable {
			decision, err := limit.service.WriteFailsafeDuration(now, event.Duration, approvalOpen)
			return limit.finishFailsafeWrite(previous, decision, err)
		}
	case eebusfacade.PowerLimitSignalFailsafePair:
		watts, ok := powerLimitWatts(event.Watts)
		if ok && event.Changeable {
			decision, err := limit.service.WriteFailsafePair(now, watts, event.Duration, approvalOpen)
			return limit.finishFailsafeWrite(previous, decision, err)
		}
	}
	return eebusfacade.PowerLimitAnswer{}
}

func (limit *boundPowerLimit) finishFailsafeWrite(previous operations.Obligation, decision operations.Decision, err error) eebusfacade.PowerLimitAnswer {
	approved := err == nil && decision.Reply == operations.ReplyACK
	if err == nil && limit.owner != nil {
		limit.queueDecision(previous.State, decision)
		if approved && previous.State == decision.State && previous.Watts != decision.Obligation.Watts {
			limit.queueFailsafe(decision.Obligation, limit.kind)
		}
	}
	return eebusfacade.PowerLimitAnswer{Answered: true, Approve: approved}
}

func (limit *boundPowerLimit) evaluate(now time.Time, event eebusfacade.PowerLimitEvent) (operations.Decision, operations.Outcome) {
	if !now.Before(event.WriteApprovalDeadline) || !event.ActivePresent {
		return operations.Decision{Reply: operations.ReplyNACK, Report: operations.ReportUnknown}, operations.Outcome{}
	}
	request := operations.LimitWrite{Active: event.Active, Duration: event.Duration}
	if event.Active {
		watts, ok := powerLimitWatts(event.Watts)
		if !ok {
			return operations.Decision{Reply: operations.ReplyNACK, Report: operations.ReportUnknown}, operations.Outcome{}
		}
		request.WireWatts = watts
	}
	var outcome operations.Outcome
	request.Route = func() operations.RouteResult {
		limit.interruptDispatchLocked()
		outcome, _ = limit.write(request, event.WriteApprovalDeadline)
		return outcome.Result
	}
	decision, err := limit.service.WriteLimit(now, request)
	if err != nil {
		return operations.Decision{Reply: operations.ReplyNACK, Report: operations.ReportUnknown}, operations.Outcome{}
	}
	return decision, outcome
}

func powerLimitWatts(watts float64) (int64, bool) {
	return int64(watts), watts >= math.MinInt64 && watts < -float64(math.MinInt64) && math.Trunc(watts) == watts
}

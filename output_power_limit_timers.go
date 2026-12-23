package eebusruntime

import (
	"context"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func (limit *boundPowerLimit) startTimer() {
	if limit.ctx == nil {
		return
	}
	context.AfterFunc(limit.ctx, func() {
		limit.mu.Lock()
		defer limit.mu.Unlock()
		limit.stopTimerLocked()
	})
	limit.mu.Lock()
	defer limit.mu.Unlock()
	if limit.ctx.Err() != nil {
		return
	}
	limit.current = limit
	limit.armTimerLocked(limit.readyLocked())
}

// retire stops the handler and waits for an event it is already serving, so
// that a manager limit in flight is recorded when retire returns.
func (limit *boundPowerLimit) retire() {
	if limit != nil && limit.cancel != nil {
		limit.cancel()
		limit.await()
	}
	if limit != nil && limit.end != nil {
		limit.end()
	}
}

func (limit *boundPowerLimit) retireKeeping(other *boundPowerLimit) {
	if limit != nil && other != nil && other.life != nil && limit.life == other.life {
		limit.cancel()
		return
	}
	limit.retire()
}

// await returns once the event that holds the machine has been served.
func (m *powerLimitMachine) await() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
}

func (limit *boundPowerLimit) stopTimerLocked() {
	if limit.timer != nil {
		limit.timer.Stop()
		limit.timer = nil
	}
}

func (limit *boundPowerLimit) armTimerLocked(ready bool) {
	limit.stopTimerLocked()
	if limit.ctx.Err() != nil {
		return
	}
	delay := time.Duration(0)
	if !ready {
		at, ok := limit.service.NextTransition()
		if !ok {
			return
		}
		delay = time.Until(at)
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		limit.mu.Lock()
		defer limit.mu.Unlock()
		if limit.timer != timer || limit.ctx.Err() != nil {
			return
		}
		limit.reconcileLocked(time.Now())
		if limit.timer == timer {
			limit.armTimerLocked(limit.readyLocked())
		}
	})
	limit.timer = timer
}

func (limit *boundPowerLimit) observeLocked(at time.Time) {
	previous := limit.service.State()
	decision, err := limit.service.Observe(at)
	if err != nil {
		return
	}
	limit.queueDecision(previous, decision)
}

func (limit *boundPowerLimit) queueDecision(previous operations.State, decision operations.Decision) {
	if previous != decision.State && decision.State == operations.StateFailsafe {
		limit.queueUnpromptedFailsafe(decision.Obligation, limit.kind)
	}
	limit.queueRelease(decision)
	limit.supersedeLocked()
}

func (m *powerLimitMachine) queueFailsafe(obligation operations.Obligation, kind eebusfacade.PowerLimitKind) {
	if !obligation.InForce || obligation.Kind != operations.ObligationKindFailsafe {
		return
	}
	watts := obligation.Watts
	if kind == eebusfacade.PowerLimitKindProduction {
		watts = -watts
	}
	m.interruptDispatchLocked()
	m.pending = &operations.LimitWrite{Active: true, WireWatts: watts}
}

func (m *powerLimitMachine) queueUnpromptedFailsafe(obligation operations.Obligation, kind eebusfacade.PowerLimitKind) {
	untouched := !m.owned && !m.stale && m.pending == nil && m.inFlight == nil
	m.supersedeLocked()
	// A nominal maximum is written only once a manager has written a limit, even
	// one deactivated since. owned does not show that: it is cleared by a
	// deactivation and set by the output's own failsafe write.
	if obligation.PowerOrigin == operations.OriginNominal && !m.managed ||
		untouched && obligation.State == operations.StateInit && m.configured != nil && obligation.Watts >= *m.configured {
		return
	}
	m.queueFailsafe(obligation, kind)
}

// supersedeLocked applies the rule for a failsafe limit that is a nominal
// maximum while no manager has written a limit: the output writes no limit by
// itself. A write that waits is dropped, a write with the setting owner is
// interrupted, and what the device may still hold is taken for an earlier limit.
// A release stays due. The rule follows the failsafe limit of the service, so it
// also holds while that limit is not the obligation in force.
func (m *powerLimitMachine) supersedeLocked() {
	if m.managed || m.service.Failsafe().PowerOrigin != operations.OriginNominal {
		return
	}
	if m.owned {
		m.owned, m.stale = false, true
	}
	if m.pending != nil && m.pending.Active {
		m.pending = nil
	}
	if m.inFlight != nil && m.inFlight.Active {
		m.interruptDispatchLocked()
	}
}

func (m *powerLimitMachine) queueRelease(decision operations.Decision) {
	if decision.Release {
		m.interruptDispatchLocked()
		m.pending = nil
		if m.owned || m.stale || (m.inFlight != nil && m.inFlight.Active) {
			m.pending = &operations.LimitWrite{}
		}
	}
}

func (m *powerLimitMachine) interruptDispatchLocked() {
	if m.interrupt != nil {
		m.interrupt()
		m.interrupt = nil
	}
}

func (limit *boundPowerLimit) readyLocked() bool {
	return limit.inFlight == nil && limit.pending != nil && limit.pending != limit.attempted
}

func (limit *boundPowerLimit) reconcileLocked(at time.Time) {
	limit.observeLocked(at)
	if !limit.readyLocked() {
		return
	}
	attempt := limit.pending
	parent := limit.ctx
	if attempt.OnChange {
		if obligation := limit.service.Obligation(); !obligation.InForce || obligation.WireWatts != attempt.WireWatts {
			limit.pending = nil
			return
		}
		if limit.life != nil {
			parent = limit.life
		}
	}
	limit.attempted, limit.inFlight = attempt, attempt
	peerVersion := limit.peerVersion
	ctx, cancel := context.WithCancel(parent)
	limit.interrupt = cancel
	if limit.timer != nil {
		limit.armTimerLocked(false)
	}
	limit.mu.Unlock()
	outcome, err := limit.owner(ctx, *attempt)
	cancel()
	limit.mu.Lock()
	interrupted := limit.interrupt == nil
	limit.inFlight, limit.interrupt = nil, nil

	// A later finite peer write has already settled ownership.
	if peerVersion == limit.peerVersion {
		switch {
		case err == nil && outcome.Reply == operations.ReplyACK:
			limit.owned, limit.stale = attempt.Active, false
		case attempt.Active && mayHaveApplied(outcome):
			limit.owned = true
		}
	}
	// The source can have become a nominal maximum while the call ran.
	limit.supersedeLocked()
	if limit.pending == attempt {
		switch {
		case outcome.Delivery == operation.DeliverySent, outcome.Delivery == operation.DeliveryUnknown,
			err == nil && outcome.Reply == operations.ReplyACK:
			limit.pending = nil
		case interrupted:
			// A peer event interrupted this attempt. Resume the transition
			// only if the peer write did not settle it and nothing was sent.
			limit.attempted = nil
		case attempt.OnChange:
			limit.pending = nil
		}
	}
	if !limit.owned && !limit.stale && limit.pending != nil && !limit.pending.Active {
		limit.pending = nil
	}
	if current := limit.current; current != nil && current.readyLocked() {
		current.armTimerLocked(true)
	}
}

func mayHaveApplied(outcome operations.Outcome) bool {
	return outcome.Delivery == operation.DeliveryUnknown ||
		outcome.Delivery == operation.DeliverySent && outcome.Result == operations.RouteResultUnknown
}

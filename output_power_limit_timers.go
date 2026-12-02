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
	limit.armTimerLocked(limit.pending != nil && limit.pending != limit.attempted)
}

func (limit *boundPowerLimit) retire() {
	if limit != nil && limit.cancel != nil {
		limit.cancel()
	}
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
		limit.armTimerLocked(false)
	})
	limit.timer = timer
}

func (limit *boundPowerLimit) observeLocked(at time.Time) {
	previous := limit.service.State()
	decision, err := limit.service.Observe(at)
	if err != nil {
		return
	}
	if previous != decision.State && decision.State == operations.StateFailsafe {
		limit.queueFailsafe(decision.Obligation, limit.kind)
	}
	limit.queueRelease(decision)
}

func (m *powerLimitMachine) queueFailsafe(obligation operations.Obligation, kind eebusfacade.PowerLimitKind) {
	watts := obligation.Watts
	if kind == eebusfacade.PowerLimitKindProduction {
		watts = -watts
	}
	m.pending = &operations.LimitWrite{Active: true, WireWatts: watts}
}

func (m *powerLimitMachine) queueRelease(decision operations.Decision) {
	if decision.Release {
		m.pending = nil
		if m.owned {
			m.pending = &operations.LimitWrite{}
		}
	}
}

func (limit *boundPowerLimit) reconcileLocked(at time.Time) {
	limit.observeLocked(at)
	if limit.pending == nil || limit.pending == limit.attempted {
		return
	}
	limit.attempted = limit.pending
	write := *limit.pending
	outcome, err := limit.owner(limit.ctx, write)
	if err == nil && outcome.Reply == operations.ReplyACK {
		limit.owned, limit.pending = write.Active, nil
		return
	}
	if outcome.Held {
		// No owner contact: a later cut can rebind the same owner. Keep the
		// desired value without creating a retry timer.
		return
	}
	if write.Active && (outcome.Delivery == operation.DeliveryUnknown ||
		outcome.Delivery == operation.DeliverySent && outcome.Result == operations.RouteResultUnknown) {
		limit.owned = true
	}
	// An uncertain result might have been sent. Do not replay that request.
	limit.pending = nil
}

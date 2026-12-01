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

func (b *OutputBinding) settingFeed() outputSettingFeed {
	switch feed := b.operations.(type) {
	case outputSettingFeed:
		return feed
	case interface {
		SettingFor(string) (semdriver.ScopedOperations, operations.Capture, settingWrite)
	}:
		return feed.SettingFor
	default:
		return nil
	}
}

type powerLimitMachine struct {
	mu      sync.Mutex
	service *operations.Service
}

type boundPowerLimit struct {
	*powerLimitMachine
	address string
	kind    eebusfacade.PowerLimitKind
	write   powerLimitWrite
}

func (b *OutputBinding) serveBoundPowerLimit(result LensResult, kind eebusfacade.PowerLimitKind) (bool, string, bool) {
	feed, managed := b.operations.(outputPowerLimitFeed)
	node, real := b.node.(*eebusfacade.OutputNode)
	if !managed || !real {
		return false, "", false
	}
	entity := b.byResource[result.ResourceID]
	use := operations.UseCase(kind)
	capture, write := feed.PowerLimitFor(result.ResourceID, use)
	source, admitted := capture.PowerLimitSource(result.ResourceID, use, b.declaredPowerLimit(result.ResourceID, use))
	if write == nil || !admitted {
		if err := node.WithdrawPowerLimit(entity.address, kind); err != nil {
			return false, err.Error(), true
		}
		entity.powerLimit = nil
		b.byResource[result.ResourceID] = entity
		return false, "power limit operation unavailable", true
	}
	previous, _ := entity.powerLimit.(*boundPowerLimit)
	var machine *powerLimitMachine
	if previous != nil {
		machine = previous.powerLimitMachine
	} else {
		service, err := operations.Open(b.directory, result.ResourceID, use, source, time.Now())
		if err != nil {
			return false, err.Error(), true
		}
		if !service.Started() {
			if err := node.WithdrawPowerLimit(entity.address, kind); err != nil {
				return false, err.Error(), true
			}
			return false, service.Loss(), true
		}
		machine = &powerLimitMachine{service: service}
	}
	limit := &boundPowerLimit{powerLimitMachine: machine, address: entity.address, kind: kind, write: write}
	failsafe := machine.service.Failsafe()
	config := eebusfacade.PowerLimitConfiguration{Watts: float64(failsafe.Watts), Duration: failsafe.Duration}
	if err := node.ServeConfiguredPowerLimit(entity.address, kind, limit.handle, config); err != nil {
		return false, err.Error(), true
	}
	entity.powerLimit = limit
	b.byResource[result.ResourceID] = entity
	return true, "", true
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
	switch event.Signal {
	case eebusfacade.PowerLimitSignalHeartbeat:
		_, _ = limit.service.Heartbeat(now)
	case eebusfacade.PowerLimitSignalFailsafeLimit:
		if watts, ok := powerLimitWatts(event.Watts); ok && event.Changeable {
			decision, err := limit.service.WriteFailsafePower(now, watts)
			return eebusfacade.PowerLimitAnswer{Answered: true, Approve: err == nil && decision.Reply == operations.ReplyACK}
		}
	case eebusfacade.PowerLimitSignalFailsafeDuration:
		if event.Changeable {
			decision, err := limit.service.WriteFailsafeDuration(now, event.Duration)
			return eebusfacade.PowerLimitAnswer{Answered: true, Approve: err == nil && decision.Reply == operations.ReplyACK}
		}
	case eebusfacade.PowerLimitSignalFailsafePair:
		watts, ok := powerLimitWatts(event.Watts)
		if ok && event.Changeable {
			decision, err := limit.service.WriteFailsafePair(now, watts, event.Duration)
			return eebusfacade.PowerLimitAnswer{Answered: true, Approve: err == nil && decision.Reply == operations.ReplyACK}
		}
	case eebusfacade.PowerLimitSignalLimit:
		decision := limit.evaluate(now, event)
		return eebusfacade.PowerLimitAnswer{Answered: true, Approve: decision.Reply == operations.ReplyACK}
	}
	return eebusfacade.PowerLimitAnswer{}
}

func (limit *boundPowerLimit) evaluate(now time.Time, event eebusfacade.PowerLimitEvent) operations.Decision {
	if !now.Before(event.WriteApprovalDeadline) || !event.ActivePresent {
		return operations.Decision{Reply: operations.ReplyNACK, Report: operations.ReportUnknown}
	}
	request := operations.LimitWrite{Active: event.Active, Duration: event.Duration}
	if event.Active {
		watts, ok := powerLimitWatts(event.Watts)
		if !ok {
			return operations.Decision{Reply: operations.ReplyNACK, Report: operations.ReportUnknown}
		}
		request.WireWatts = watts
	}
	request.Route = func() operations.RouteResult {
		outcome, _ := limit.write(request, event.WriteApprovalDeadline)
		return outcome.Result
	}
	decision, err := limit.service.WriteLimit(now, request)
	if err != nil {
		return operations.Decision{Reply: operations.ReplyNACK, Report: operations.ReportUnknown}
	}
	return decision
}

func powerLimitWatts(watts float64) (int64, bool) {
	return int64(watts), watts >= math.MinInt64 && watts < -float64(math.MinInt64) && math.Trunc(watts) == watts
}

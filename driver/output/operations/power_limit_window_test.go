package operations

import (
	"testing"
	"time"
)

func TestPowerLimitHeartbeatAtTheZeroInstantOpensTheWindow(t *testing.T) {
	at := time.Time{}
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, service, at)
			var calls int
			decision, err := service.WriteLimit(later(at, time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use),
				Route:     routeResult(RouteResultAccepted, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "reply", decision.Reply, ReplyACK)
			requireEqual(t, "evaluated", decision.Evaluated, true)
			requireEqual(t, "state", decision.State, StateLimited)
		})
	}
}

func TestPowerLimitEvaluationWindowAcceptsTheFiftyNinthSecondOnly(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		for _, name := range []string{"init", "failsafe", "autonomous"} {
			t.Run(string(use)+" "+name, func(t *testing.T) {
				assertEvaluationWindow(t, use, name)
			})
		}
	}
}

func assertEvaluationWindow(t *testing.T, use UseCase, name string) {
	t.Helper()
	at := baseTime()
	inside := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
	reached := reachPowerLimitState(t, inside, use, name, at)
	heartbeatAt := later(reached, time.Second)
	sendHeartbeat(t, inside, heartbeatAt)
	var calls int
	decision, err := inside.WriteLimit(later(heartbeatAt, evaluationWindow-time.Second), LimitWrite{
		Active:    true,
		WireWatts: activeWire(use),
		Route:     routeResult(RouteResultAccepted, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "inside calls", calls, 1)
	requireEqual(t, "inside evaluated", decision.Evaluated, true)
	requireEqual(t, "inside reply", decision.Reply, ReplyACK)
	requireEqual(t, "inside state", decision.State, StateLimited)

	outside := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
	reached = reachPowerLimitState(t, outside, use, name, at)
	heartbeatAt = later(reached, time.Second)
	sendHeartbeat(t, outside, heartbeatAt)
	before := outside.Limit()
	stateBefore := outside.State()
	calls = 0
	decision, err = outside.WriteLimit(later(heartbeatAt, evaluationWindow+time.Second), LimitWrite{
		Active:    true,
		WireWatts: activeWire(use),
		Route:     routeResult(RouteResultReadbackConfirmed, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "outside calls", calls, 0)
	requireEqual(t, "outside evaluated", decision.Evaluated, false)
	requireEqual(t, "outside reply", decision.Reply, ReplyNACK)
	requireEqual(t, "outside reason", decision.Reason, reasonNotEvaluated)
	requireEqual(t, "outside state", decision.State, stateBefore)
	requireEqual(t, "outside limit", outside.Limit(), before)
}

func reachPowerLimitState(t *testing.T, service *Service, use UseCase, name string, at time.Time) time.Time {
	t.Helper()
	switch name {
	case "failsafe":
		enterLimited(t, service, at, activeWire(use), 0)
		due := later(at, heartbeatAbsence)
		if _, err := service.Observe(due); err != nil {
			t.Fatal(err)
		}
		return due
	case "autonomous":
		due := later(at, initWindow)
		if _, err := service.Observe(due); err != nil {
			t.Fatal(err)
		}
		return due
	default:
		return at
	}
}

func TestPowerLimitOtherDataPointsUseTheSameHeartbeatWindow(t *testing.T) {
	at := baseTime()
	service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	missed, err := service.WriteFailsafePower(later(at, time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "before heartbeat", missed.Evaluated, false)
	requireEqual(t, "before reply", missed.Reply, ReplyNACK)
	requireEqual(t, "watts", service.Failsafe().Watts, int64(815))

	sendHeartbeat(t, service, later(at, 2*time.Second))
	accepted, err := service.WriteFailsafePower(later(at, 2*time.Second+evaluationWindow-time.Second), 900)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "inside reply", accepted.Reply, ReplyACK)
	requireEqual(t, "inside clause", accepted.Clause, "LPC-002/2")
	requireEqual(t, "stored", service.Failsafe().Watts, int64(900))

	late, err := service.WriteFailsafeDuration(later(at, 2*time.Second+evaluationWindow+time.Second), 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "late evaluated", late.Evaluated, false)
	requireEqual(t, "late reply", late.Reply, ReplyNACK)
	requireEqual(t, "duration", service.Failsafe().Duration, failsafeDurationMinimum)
}

func TestPowerLimitControlledAndLimitedEvaluateWithoutTheShortWindow(t *testing.T) {
	at := baseTime()
	service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseProduction, 640, "synthetic-inverter", at)
	limitedAt := enterLimited(t, service, at, -1000, 0)
	var calls int
	decision, err := service.WriteFailsafePower(later(limitedAt, evaluationWindow+time.Second), 700)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "power reply", decision.Reply, ReplyACK)
	requireEqual(t, "power watts", service.Failsafe().Watts, int64(700))
	decision, err = service.WriteLimit(later(limitedAt, evaluationWindow+2*time.Second), LimitWrite{
		Active:    true,
		WireWatts: -5000,
		Route:     routeResult(RouteResultProtocolAck, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "calls", calls, 1)
	requireEqual(t, "state", decision.State, StateLimited)
	requireEqual(t, "report", decision.Report, ReportAccepted)
	requireEqual(t, "applied", decision.Applied, false)
	requireEqual(t, "wire", service.Limit().WireWatts, int64(-5000))
}

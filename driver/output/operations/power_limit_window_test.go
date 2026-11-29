package operations

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestPowerLimitLateWriteNACKIsTheRowInterpretation(t *testing.T) {
	payload, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatal(err)
	}
	var canonical string
	var interpretation string
	for _, paragraph := range packageCommentParagraphs(string(payload)) {
		if strings.Contains(paragraph, "helianthus-docs-eebus") {
			canonical = paragraph
		}
		if strings.Contains(paragraph, "documented interpretation of this row") {
			interpretation = paragraph
		}
	}
	if canonical == "" {
		t.Fatal("package documentation does not cite the canonical timer rules")
	}
	lower := strings.ToLower(canonical)
	if strings.Contains(lower, "acknowledg") || strings.Contains(canonical, "NACK") {
		t.Fatalf("canonical timer paragraph attributes a reply the specification does not state: %s", canonical)
	}
	if interpretation == "" || !strings.Contains(interpretation, "not a prescribed protocol reply") {
		t.Fatal("late-write negative acknowledgement is not recorded as this row's interpretation")
	}
	if strings.Contains(interpretation, "changes nothing") {
		t.Fatal("late write at the init deadline is described as changing nothing")
	}
	if !strings.Contains(interpretation, "init deadline") || !strings.Contains(interpretation, "releases the failsafe obligation") {
		t.Fatal("late write at the init deadline does not say that the call releases the failsafe obligation")
	}
	if strings.Contains(interpretation, "next call") || !strings.Contains(interpretation, "same call") {
		t.Fatal("late write at the init deadline does not release the failsafe obligation in that same call")
	}
}

func packageCommentParagraphs(payload string) []string {
	var paragraphs []string
	var current []string
	for _, line := range strings.Split(payload, "\n") {
		if !strings.HasPrefix(line, "//") {
			break
		}
		body := strings.TrimSpace(strings.TrimPrefix(line, "//"))
		if body == "" {
			if len(current) > 0 {
				paragraphs = append(paragraphs, strings.Join(current, " "))
				current = nil
			}
			continue
		}
		current = append(current, body)
	}
	if len(current) > 0 {
		paragraphs = append(paragraphs, strings.Join(current, " "))
	}
	return paragraphs
}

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

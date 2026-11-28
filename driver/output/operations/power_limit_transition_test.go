package operations

import (
	"testing"
	"time"
)

func TestPowerLimitStartsInInitWithTheConfiguredFailsafe(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", baseTime())
			requireEqual(t, "state", service.State(), StateInit)
			failsafe := service.Failsafe()
			requireEqual(t, "watts", failsafe.Watts, int64(815))
			requireEqual(t, "origin", failsafe.PowerOrigin, OriginDeclared)
			requireEqual(t, "duration origin", failsafe.DurationOrigin, OriginRangeMinimum)
			requireEqual(t, "duration", failsafe.Duration, failsafeDurationMinimum)
			obligation := service.Obligation()
			requireEqual(t, "in force", obligation.InForce, true)
			requireEqual(t, "kind", obligation.Kind, ObligationKindFailsafe)
			requireEqual(t, "obligation watts", obligation.Watts, int64(815))
			if service.Limit().Accepted {
				t.Fatal("init adopted a limit write that did not happen")
			}
		})
	}
}

func TestPowerLimitInitHeartbeatThenLimitWrite(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, service, later(at, time.Second))
			accepted := acceptActive(t, service, later(at, 2*time.Second), activeWire(use), time.Minute)
			requireEqual(t, "clause", accepted.Clause, serviceClause(use, "904"))
			requireEqual(t, "release", accepted.Release, false)
			requireEqual(t, "wire", service.Limit().WireWatts, activeWire(use))

			again := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 640, "synthetic-inverter", at)
			sendHeartbeat(t, again, later(at, time.Second))
			var calls int
			deactivated, err := again.WriteLimit(later(at, 2*time.Second), LimitWrite{
				Active: false,
				Route:  routeResult(RouteResultAccepted, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "state", deactivated.State, StateUnlimitedControlled)
			requireEqual(t, "clause", deactivated.Clause, serviceClause(use, "905"))
			requireEqual(t, "release", deactivated.Release, true)
			requireEqual(t, "in force", deactivated.Obligation.InForce, false)

			rejectedService := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 640, "synthetic-evse", at)
			sendHeartbeat(t, rejectedService, later(at, time.Second))
			calls = 0
			rejected, err := rejectedService.WriteLimit(later(at, 2*time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use),
				Route:     routeResult(RouteResultFailed, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "state", rejected.State, StateUnlimitedControlled)
			requireEqual(t, "clause", rejected.Clause, serviceClause(use, "902"))
			requireEqual(t, "kept", rejected.KeptPrevious, true)
			requireEqual(t, "release", rejected.Release, false)
			requireEqual(t, "accepted", rejectedService.Limit().Accepted, false)
		})
	}
}

func TestPowerLimitRejectedWriteKeepsThePreviousLimit(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			controlled := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			entered := enterControlled(t, controlled, later(at, time.Second))
			before := controlled.Limit()
			var calls int
			decision, err := controlled.WriteLimit(later(entered, time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use),
				Duration:  time.Minute,
				Route:     routeResult(RouteResultRefused, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "state", decision.State, StateUnlimitedControlled)
			requireEqual(t, "clause", decision.Clause, serviceClause(use, "907/1"))
			requireEqual(t, "kept", decision.KeptPrevious, true)
			requireEqual(t, "reply", decision.Reply, ReplyNACK)
			requireEqual(t, "limit", controlled.Limit(), before)

			limited := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			limitedAt := enterLimited(t, limited, later(at, time.Second), activeWire(use), time.Minute)
			previous := limited.Limit()
			calls = 0
			decision, err = limited.WriteLimit(later(limitedAt, time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use) * 2,
				Route:     routeResult(RouteResultFailed, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "limited state", decision.State, StateLimited)
			requireEqual(t, "limited clause", decision.Clause, serviceClause(use, "907/2"))
			requireEqual(t, "limited kept", decision.KeptPrevious, true)
			requireEqual(t, "limited data", limited.Limit(), previous)
			requireEqual(t, "obligation", limited.Obligation().Watts, activeWire(use))
		})
	}
}

func TestPowerLimitRejectedActivatedLimitLeavesFailsafeAndAutonomous(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			failsafe := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			limitedAt := enterLimited(t, failsafe, at, activeWire(use), 0)
			observed, err := failsafe.Observe(later(at, heartbeatAbsence))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "failsafe", observed.State, StateFailsafe)
			sendHeartbeat(t, failsafe, later(limitedAt, heartbeatAbsence))
			var calls int
			left, err := failsafe.WriteLimit(later(limitedAt, heartbeatAbsence+time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use),
				Route:     routeResult(RouteResultFailed, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "state", left.State, StateUnlimitedControlled)
			requireEqual(t, "clause", left.Clause, serviceClause(use, "918"))
			requireEqual(t, "kept", left.KeptPrevious, true)
			requireEqual(t, "release", left.Release, false)
			requireEqual(t, "in force", left.Obligation.InForce, false)

			autonomous := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-inverter", at)
			expired, err := autonomous.Observe(later(at, initWindow))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "autonomous", expired.State, StateUnlimitedAutonomous)
			requireEqual(t, "autonomous release", expired.Release, true)
			sendHeartbeat(t, autonomous, later(at, initWindow+time.Second))
			calls = 0
			left, err = autonomous.WriteLimit(later(at, initWindow+2*time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use),
				Route:     routeResult(RouteResultUnknown, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "unknown report", left.Report, ReportUnknown)
			requireEqual(t, "unknown reply", left.Reply, ReplyNACK)
			requireEqual(t, "unknown applied", left.Applied, false)
			requireEqual(t, "unknown state", left.State, StateUnlimitedControlled)
			requireEqual(t, "unknown clause", left.Clause, serviceClause(use, "918"))
		})
	}
}

func TestPowerLimitHeartbeatAbsenceAndInitExpiryUseTheFullWindow(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			limited := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			enterLimited(t, limited, at, activeWire(use), 0)
			early, err := limited.Observe(later(at, heartbeatAbsence-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "limited early", early.State, StateLimited)
			due, err := limited.Observe(later(at, heartbeatAbsence))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "limited due", due.State, StateFailsafe)
			requireEqual(t, "limited clause", due.Clause, serviceClause(use, "912"))
			requireEqual(t, "failsafe kind", due.Obligation.Kind, ObligationKindFailsafe)
			requireEqual(t, "failsafe watts", due.Obligation.Watts, int64(815))

			controlled := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 700, "synthetic-evse", at)
			enterControlled(t, controlled, at)
			early, err = controlled.Observe(later(at, heartbeatAbsence-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "controlled early", early.State, StateUnlimitedControlled)
			due, err = controlled.Observe(later(at, heartbeatAbsence))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "controlled due", due.State, StateFailsafe)
			requireEqual(t, "controlled clause", due.Clause, serviceClause(use, "911"))

			quiet := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 700, "synthetic-inverter", at)
			early, err = quiet.Observe(later(at, initWindow-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "init early", early.State, StateInit)
			due, err = quiet.Observe(later(at, initWindow))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "init due", due.State, StateUnlimitedAutonomous)
			requireEqual(t, "init clause", due.Clause, serviceClause(use, "906"))
			requireEqual(t, "init release", due.Release, true)

			followed := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 700, "synthetic-inverter", at)
			sendHeartbeat(t, followed, later(at, 10*time.Second))
			early, err = followed.Observe(later(at, initWindow-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "followed early", early.State, StateInit)
			due, err = followed.Observe(later(at, initWindow))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "followed due", due.State, StateUnlimitedAutonomous)
			requireEqual(t, "followed clause", due.Clause, serviceClause(use, "906"))
		})
	}
}

func TestPowerLimitFailsafeExitsAfterHeartbeatQuietOrDuration(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			quiet := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			enterLimited(t, quiet, at, activeWire(use), 0)
			if _, err := quiet.Observe(later(at, heartbeatAbsence)); err != nil {
				t.Fatal(err)
			}
			heartbeatAt := later(at, heartbeatAbsence+time.Second)
			sendHeartbeat(t, quiet, heartbeatAt)
			early, err := quiet.Observe(later(heartbeatAt, heartbeatAbsence-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "quiet early", early.State, StateFailsafe)
			due, err := quiet.Observe(later(heartbeatAt, heartbeatAbsence))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "quiet due", due.State, StateUnlimitedAutonomous)
			requireEqual(t, "quiet clause", due.Clause, serviceClause(use, "921"))
			requireEqual(t, "quiet release", due.Release, true)

			durationService := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			enterLimited(t, durationService, at, activeWire(use), 0)
			failedAt := later(at, heartbeatAbsence)
			if _, err := durationService.Observe(failedAt); err != nil {
				t.Fatal(err)
			}
			early, err = durationService.Observe(later(failedAt, failsafeDurationMinimum-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "duration early", early.State, StateFailsafe)
			due, err = durationService.Observe(later(failedAt, failsafeDurationMinimum))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "duration due", due.State, StateUnlimitedAutonomous)
			requireEqual(t, "duration clause", due.Clause, serviceClause(use, "922"))
		})
	}
}

func TestPowerLimitDeactivationAndExpiryRelease(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			expiring := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			acceptedAt := enterLimited(t, expiring, at, activeWire(use), 30*time.Second)
			early, err := expiring.Observe(later(acceptedAt, 29*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "before expiry", early.State, StateLimited)
			due, err := expiring.Observe(later(acceptedAt, 30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "expired state", due.State, StateUnlimitedControlled)
			requireEqual(t, "expired clause", due.Clause, serviceClause(use, "908"))
			requireEqual(t, "expired release", due.Release, true)
			requireEqual(t, "expired active", expiring.Limit().Active, false)

			held := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			limitedAt := enterLimited(t, held, at, activeWire(use), 0)
			var calls int
			released, err := held.WriteLimit(later(limitedAt, time.Second), LimitWrite{
				Active: false,
				Route:  routeResult(RouteResultReadbackConfirmed, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "released state", released.State, StateUnlimitedControlled)
			requireEqual(t, "released clause", released.Clause, serviceClause(use, "909"))
			requireEqual(t, "released", released.Release, true)
			requireEqual(t, "applied", released.Applied, true)
		})
	}
}

func TestPowerLimitAcceptedActivationEntersLimited(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			controlled := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			entered := enterControlled(t, controlled, at)
			fromControlled := acceptActive(t, controlled, later(entered, time.Second), activeWire(use), time.Minute)
			requireEqual(t, "controlled clause", fromControlled.Clause, serviceClause(use, "910"))
			requireEqual(t, "controlled release", fromControlled.Release, false)
			requireEqual(t, "controlled watts", fromControlled.Obligation.Watts, activeWire(use))

			failsafe := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			enterLimited(t, failsafe, at, activeWire(use), 0)
			if _, err := failsafe.Observe(later(at, heartbeatAbsence)); err != nil {
				t.Fatal(err)
			}
			heartbeatAt := later(at, heartbeatAbsence+time.Second)
			sendHeartbeat(t, failsafe, heartbeatAt)
			fromFailsafe := acceptActive(t, failsafe, later(heartbeatAt, time.Second), activeWire(use), time.Minute)
			requireEqual(t, "failsafe clause", fromFailsafe.Clause, serviceClause(use, "919"))
			requireEqual(t, "failsafe release", fromFailsafe.Release, false)

			autonomous := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-inverter", at)
			if _, err := autonomous.Observe(later(at, initWindow)); err != nil {
				t.Fatal(err)
			}
			sendHeartbeat(t, autonomous, later(at, initWindow+time.Second))
			fromAutonomous := acceptActive(t, autonomous, later(at, initWindow+2*time.Second), activeWire(use), time.Minute)
			requireEqual(t, "autonomous clause", fromAutonomous.Clause, serviceClause(use, "919"))
			requireEqual(t, "autonomous state", fromAutonomous.State, StateLimited)
		})
	}
}

func TestPowerLimitUseCasesStayIndependent(t *testing.T) {
	directory := t.TempDir()
	at := baseTime()
	consumption := openDeclared(t, directory, "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	production := openDeclared(t, directory, "resource.synthetic.unit", UseCaseProduction, 640, "synthetic-inverter", at)
	enterLimited(t, consumption, at, 1000, time.Minute)
	requireEqual(t, "production state", production.State(), StateInit)
	requireEqual(t, "production watts", production.Failsafe().Watts, int64(640))
	requireEqual(t, "consumption watts", consumption.Obligation().Watts, int64(1000))
}

func serviceClause(use UseCase, id string) string {
	if use == UseCaseProduction {
		return "LPP-" + id
	}
	return "LPC-" + id
}

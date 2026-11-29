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

func TestPowerLimitLateObserveRunsFailsafeFromHeartbeatAbsence(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			late := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, late, at)
			acceptActive(t, late, at, activeWire(use), 0)
			caughtUp, err := late.Observe(later(at, 3*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "caught up state", caughtUp.State, StateUnlimitedAutonomous)
			requireEqual(t, "caught up clause", caughtUp.Clause, serviceClause(use, "922"))
			requireEqual(t, "caught up release", caughtUp.Release, true)
			requireEqual(t, "caught up force", caughtUp.Obligation.InForce, false)

			partial := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, partial, at)
			acceptActive(t, partial, at, activeWire(use), 0)
			entered, err := partial.Observe(later(at, time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "partial state", entered.State, StateFailsafe)
			requireEqual(t, "partial clause", entered.Clause, serviceClause(use, "912"))
			requireEqual(t, "partial watts", entered.Obligation.Watts, int64(815))
			early, err := partial.Observe(later(at, heartbeatAbsence+failsafeDurationMinimum-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "partial early", early.State, StateFailsafe)
			due, err := partial.Observe(later(at, heartbeatAbsence+failsafeDurationMinimum))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "partial due", due.State, StateUnlimitedAutonomous)
			requireEqual(t, "partial due clause", due.Clause, serviceClause(use, "922"))
			requireEqual(t, "partial due release", due.Release, true)

			controlled := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 700, "synthetic-evse", at)
			enterControlled(t, controlled, at)
			caughtUp, err = controlled.Observe(later(at, 3*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "controlled state", caughtUp.State, StateUnlimitedAutonomous)
			requireEqual(t, "controlled clause", caughtUp.Clause, serviceClause(use, "922"))
			requireEqual(t, "controlled release", caughtUp.Release, true)
		})
	}
}

func TestPowerLimitRefusedReplacementAtExpiryKeepsTheRelease(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			before := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			acceptedAt := enterLimited(t, before, at, activeWire(use), 30*time.Second)
			var calls int
			early, err := before.WriteLimit(later(acceptedAt, 29*time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use) * 2,
				Duration:  time.Minute,
				Route:     routeResult(RouteResultRefused, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "early calls", calls, 1)
			requireEqual(t, "early reply", early.Reply, ReplyNACK)
			requireEqual(t, "early release", early.Release, false)
			requireEqual(t, "early state", early.State, StateLimited)
			requireEqual(t, "early active", before.Limit().Active, true)

			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			acceptedAt = enterLimited(t, service, at, activeWire(use), 30*time.Second)
			calls = 0
			decision, err := service.WriteLimit(later(acceptedAt, 30*time.Second), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use) * 2,
				Duration:  time.Minute,
				Route:     routeResult(RouteResultRefused, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "reply", decision.Reply, ReplyNACK)
			requireEqual(t, "release", decision.Release, true)
			requireEqual(t, "kept", decision.KeptPrevious, true)
			requireEqual(t, "state", decision.State, StateUnlimitedControlled)
			requireEqual(t, "clause", decision.Clause, serviceClause(use, "907/1"))
			requireEqual(t, "active", service.Limit().Active, false)
			requireEqual(t, "wire", service.Limit().WireWatts, activeWire(use))
			followed, err := service.Observe(later(acceptedAt, 30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "followed release", followed.Release, false)
			requireEqual(t, "followed state", followed.State, StateUnlimitedControlled)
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

func TestPowerLimitAcceptedDeactivationAtExpiryReportsTheRelease(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			acceptedAt := enterLimited(t, service, at, activeWire(use), 30*time.Second)
			var calls int
			decision, err := service.WriteLimit(later(acceptedAt, 30*time.Second), LimitWrite{
				Active: false,
				Route:  routeResult(RouteResultAccepted, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "reply", decision.Reply, ReplyACK)
			requireEqual(t, "release", decision.Release, true)
			requireEqual(t, "state", decision.State, StateUnlimitedControlled)
			requireEqual(t, "active", service.Limit().Active, false)
			followed, err := service.Observe(later(acceptedAt, 30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "followed release", followed.Release, false)
			requireEqual(t, "followed state", followed.State, StateUnlimitedControlled)
		})
	}
}

func TestPowerLimitRepeatedFailsafeHeartbeatsKeepTheQuietExit(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			enterLimited(t, service, at, activeWire(use), 0)
			enteredAt := later(at, heartbeatAbsence)
			entered, err := service.Observe(enteredAt)
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "entered", entered.State, StateFailsafe)
			firstHeartbeat := later(enteredAt, evaluationWindow)
			sendHeartbeat(t, service, firstHeartbeat)
			sendHeartbeat(t, service, later(firstHeartbeat, evaluationWindow))
			requireEqual(t, "held", service.State(), StateFailsafe)
			early, err := service.Observe(later(firstHeartbeat, heartbeatAbsence-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "early", early.State, StateFailsafe)
			requireEqual(t, "early release", early.Release, false)
			due, err := service.Observe(later(firstHeartbeat, heartbeatAbsence))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "state", due.State, StateUnlimitedAutonomous)
			requireEqual(t, "clause", due.Clause, serviceClause(use, "921"))
			requireEqual(t, "release", due.Release, true)
			requireEqual(t, "in force", due.Obligation.InForce, false)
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

func TestPowerLimitFailsafeEnteredAtTheZeroInstantExpiresAsConfigured(t *testing.T) {
	entry := time.Time{}
	acceptedAt := entry.Add(-heartbeatAbsence)
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		watts := int64(815)
		family := "synthetic-evse"
		if use == UseCaseProduction {
			watts = 640
			family = "synthetic-inverter"
		}
		t.Run(string(use)+" default", func(t *testing.T) {
			assertZeroFailsafeExpiry(t, use, watts, family, acceptedAt, entry, 0)
		})
		t.Run(string(use)+" configured", func(t *testing.T) {
			assertZeroFailsafeExpiry(t, use, watts, family, acceptedAt, entry, 3*time.Hour)
		})
	}
}

func assertZeroFailsafeExpiry(t *testing.T, use UseCase, watts int64, family string, acceptedAt, entry time.Time, configured time.Duration) {
	t.Helper()
	service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, watts, family, acceptedAt)
	sendHeartbeat(t, service, acceptedAt)
	if configured != 0 {
		written, err := service.WriteFailsafeDuration(acceptedAt, configured)
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "duration reply", written.Reply, ReplyACK)
		requireEqual(t, "duration origin", service.Failsafe().DurationOrigin, OriginEnergyGuard)
	}
	acceptActive(t, service, acceptedAt, activeWire(use), 0)
	entered, err := service.Observe(entry)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "entered state", entered.State, StateFailsafe)
	requireEqual(t, "entered clause", entered.Clause, serviceClause(use, "912"))
	requireEqual(t, "entered force", entered.Obligation.InForce, true)
	requireEqual(t, "entered kind", entered.Obligation.Kind, ObligationKindFailsafe)
	requireEqual(t, "entered watts", entered.Obligation.Watts, watts)
	duration := service.Failsafe().Duration
	if configured == 0 {
		requireEqual(t, "default duration", duration, failsafeDurationMinimum)
		requireEqual(t, "default origin", service.Failsafe().DurationOrigin, OriginRangeMinimum)
	} else {
		requireEqual(t, "configured duration", duration, configured)
		held, err := service.Observe(entry.Add(2 * time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "two hour state", held.State, StateFailsafe)
		requireEqual(t, "two hour force", held.Obligation.InForce, true)
		requireEqual(t, "two hour watts", held.Obligation.Watts, watts)
	}
	early, err := service.Observe(entry.Add(duration - time.Second))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "early state", early.State, StateFailsafe)
	requireEqual(t, "early force", early.Obligation.InForce, true)
	requireEqual(t, "early watts", early.Obligation.Watts, watts)
	due, err := service.Observe(entry.Add(duration))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "due state", due.State, StateUnlimitedAutonomous)
	requireEqual(t, "due clause", due.Clause, serviceClause(use, "922"))
	requireEqual(t, "due release", due.Release, true)
	requireEqual(t, "due force", due.Obligation.InForce, false)
	requireEqual(t, "due kind", due.Obligation.Kind, ObligationKindNone)
}

func TestPowerLimitActiveLimitAcceptedAtTheZeroInstantExpires(t *testing.T) {
	at := time.Time{}
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, service, at)
			acceptActive(t, service, at, activeWire(use), 30*time.Second)
			early, err := service.Observe(later(at, 29*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "early state", early.State, StateLimited)
			requireEqual(t, "early release", early.Release, false)
			requireEqual(t, "early active", service.Limit().Active, true)
			due, err := service.Observe(later(at, 30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "state", due.State, StateUnlimitedControlled)
			requireEqual(t, "clause", due.Clause, serviceClause(use, "908"))
			requireEqual(t, "release", due.Release, true)
			requireEqual(t, "active", service.Limit().Active, false)
		})
	}
}

func TestPowerLimitRefusedActivationAtInitDeadlineKeepsTheRelease(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			observed := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, observed, later(at, 100*time.Second))
			alone, err := observed.Observe(later(at, initWindow))
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "observed release", alone.Release, true)
			requireEqual(t, "observed state", alone.State, StateUnlimitedAutonomous)
			requireEqual(t, "observed clause", alone.Clause, serviceClause(use, "906"))

			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			sendHeartbeat(t, service, later(at, 100*time.Second))
			var calls int
			decision, err := service.WriteLimit(later(at, initWindow), LimitWrite{
				Active:    true,
				WireWatts: activeWire(use),
				Duration:  time.Minute,
				Route:     routeResult(RouteResultRefused, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "reply", decision.Reply, ReplyNACK)
			requireEqual(t, "report", decision.Report, ReportRejected)
			requireEqual(t, "evaluated", decision.Evaluated, true)
			requireEqual(t, "release", decision.Release, true)
			requireEqual(t, "kept", decision.KeptPrevious, true)
			requireEqual(t, "state", decision.State, StateUnlimitedControlled)
			requireEqual(t, "clause", decision.Clause, serviceClause(use, "918"))
			requireEqual(t, "active", service.Limit().Active, false)
		})
	}
}

func serviceClause(use UseCase, id string) string {
	if use == UseCaseProduction {
		return "LPP-" + id
	}
	return "LPC-" + id
}

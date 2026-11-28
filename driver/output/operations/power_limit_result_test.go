package operations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPowerLimitRouteResultsMapForBothUseCases(t *testing.T) {
	cases := []struct {
		name     string
		result   RouteResult
		reply    Reply
		report   Report
		applied  bool
		admitted bool
	}{
		{name: "accepted", result: RouteResultAccepted, reply: ReplyACK, report: ReportAccepted, admitted: true},
		{name: "protocol ack", result: RouteResultProtocolAck, reply: ReplyACK, report: ReportAccepted, admitted: true},
		{name: "readback", result: RouteResultReadbackConfirmed, reply: ReplyACK, report: ReportApplied, applied: true, admitted: true},
		{name: "failed", result: RouteResultFailed, reply: ReplyNACK, report: ReportRejected},
		{name: "refused", result: RouteResultRefused, reply: ReplyNACK, report: ReportRejected},
		{name: "unknown", result: RouteResultUnknown, reply: ReplyNACK, report: ReportUnknown},
		{name: "unrecognized", result: RouteResult("unrecognized"), reply: ReplyNACK, report: ReportUnknown},
	}
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		for _, tc := range cases {
			t.Run(string(use)+" "+tc.name, func(t *testing.T) {
				at := baseTime()
				service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
				limitedAt := enterLimited(t, service, at, activeWire(use), time.Minute)
				previous := service.Limit()
				var calls int
				decision, err := service.WriteLimit(later(limitedAt, time.Second), LimitWrite{
					Active:    true,
					WireWatts: activeWire(use) - 1,
					Duration:  2 * time.Minute,
					Route:     routeResult(tc.result, &calls),
				})
				if err != nil {
					t.Fatal(err)
				}
				requireEqual(t, "calls", calls, 1)
				requireEqual(t, "reply", decision.Reply, tc.reply)
				requireEqual(t, "report", decision.Report, tc.report)
				requireEqual(t, "applied", decision.Applied, tc.applied)
				requireEqual(t, "evaluated", decision.Evaluated, true)
				requireEqual(t, "state", decision.State, StateLimited)
				if tc.admitted {
					requireEqual(t, "wire", service.Limit().WireWatts, activeWire(use)-1)
					requireEqual(t, "kept", decision.KeptPrevious, false)
				} else {
					requireEqual(t, "wire", service.Limit(), previous)
					requireEqual(t, "kept", decision.KeptPrevious, true)
					if decision.Report == ReportAccepted || decision.Report == ReportApplied || decision.Applied {
						t.Fatal("a rejected route result was reported as success")
					}
				}
			})
		}
	}
}

func TestPowerLimitWireSignIsRejectedBeforeTheRoute(t *testing.T) {
	at := baseTime()
	consumption := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, consumption, later(at, time.Second))
	var calls int
	decision, err := consumption.WriteLimit(later(at, 2*time.Second), LimitWrite{
		Active:    true,
		WireWatts: -1,
		Route:     routeResult(RouteResultReadbackConfirmed, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "consumption calls", calls, 0)
	requireEqual(t, "consumption reply", decision.Reply, ReplyNACK)
	requireEqual(t, "consumption reason", decision.Reason, reasonWireSign)
	requireEqual(t, "consumption state", decision.State, StateUnlimitedControlled)
	requireEqual(t, "consumption clause", decision.Clause, "LPC-902")
	requireEqual(t, "consumption kept", decision.KeptPrevious, true)

	production := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseProduction, 640, "synthetic-inverter", at)
	limitedAt := enterLimited(t, production, at, -1000, 0)
	previous := production.Limit()
	calls = 0
	decision, err = production.WriteLimit(later(limitedAt, time.Second), LimitWrite{
		Active:    true,
		WireWatts: 1,
		Route:     routeResult(RouteResultAccepted, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "production calls", calls, 0)
	requireEqual(t, "production reply", decision.Reply, ReplyNACK)
	requireEqual(t, "production state", decision.State, StateLimited)
	requireEqual(t, "production clause", decision.Clause, "LPP-907/2")
	requireEqual(t, "production data", production.Limit(), previous)

	calls = 0
	decision, err = production.WriteLimit(later(limitedAt, 2*time.Second), LimitWrite{
		Active:    false,
		WireWatts: 20,
		Route:     routeResult(RouteResultAccepted, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "inactive calls", calls, 0)
	requireEqual(t, "inactive state", decision.State, StateLimited)
	requireEqual(t, "inactive data", production.Limit(), previous)
}

func TestPowerLimitDeactivatedRejectionInFailsafeStillLeaves(t *testing.T) {
	for _, use := range []UseCase{UseCaseConsumption, UseCaseProduction} {
		t.Run(string(use), func(t *testing.T) {
			at := baseTime()
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", use, 815, "synthetic-evse", at)
			enterLimited(t, service, at, activeWire(use), 0)
			if _, err := service.Observe(later(at, heartbeatAbsence)); err != nil {
				t.Fatal(err)
			}
			sendHeartbeat(t, service, later(at, heartbeatAbsence+time.Second))
			previous := service.Limit()
			var calls int
			decision, err := service.WriteLimit(later(at, heartbeatAbsence+2*time.Second), LimitWrite{
				Active: false,
				Route:  routeResult(RouteResultFailed, &calls),
			})
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "calls", calls, 1)
			requireEqual(t, "state", decision.State, StateUnlimitedControlled)
			requireEqual(t, "clause", decision.Clause, serviceClause(use, "920"))
			requireEqual(t, "release", decision.Release, true)
			requireEqual(t, "kept", decision.KeptPrevious, true)
			requireEqual(t, "data", service.Limit(), previous)
		})
	}
}

func TestPowerLimitAppliesAWriteWithoutAConfirmationStep(t *testing.T) {
	at := baseTime()
	service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", UseCaseConsumption, 815, "synthetic-evse", at)
	sendHeartbeat(t, service, later(at, time.Second))
	var calls int
	first, err := service.WriteLimit(later(at, 2*time.Second), LimitWrite{
		Active:    true,
		WireWatts: 400,
		Route:     routeResult(RouteResultAccepted, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "state", first.State, StateLimited)
	second, err := service.WriteLimit(later(at, 3*time.Second), LimitWrite{
		Active:    true,
		WireWatts: 400,
		Route:     routeResult(RouteResultProtocolAck, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "calls", calls, 2)
	requireEqual(t, "second report", second.Report, ReportAccepted)
	requireEqual(t, "second applied", second.Applied, false)
	missing, err := service.WriteLimit(later(at, 4*time.Second), LimitWrite{Active: true, WireWatts: 20})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "nil route reply", missing.Reply, ReplyNACK)
	requireEqual(t, "nil route report", missing.Report, ReportUnknown)
	requireEqual(t, "nil route state", missing.State, StateLimited)
	requireEqual(t, "nil route data", service.Limit().WireWatts, int64(400))
}

func TestPowerLimitMachineDoesNotReadTheWallClockOrInventAWattFigure(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		payload, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatal(err)
		}
		text := string(payload)
		if strings.Contains(text, "time.Now") {
			t.Fatalf("%s reads the wall clock", name)
		}
		if strings.Contains(text, "4200") {
			t.Fatalf("%s introduces a watt figure", name)
		}
	}
}

package operations

import "testing"

func TestPowerLimitFailsafeObligationUsesTheUseCaseWireSign(t *testing.T) {
	for _, tc := range []struct {
		use  UseCase
		wire int64
	}{
		{UseCaseConsumption, 815},
		{UseCaseProduction, -815},
	} {
		t.Run(string(tc.use), func(t *testing.T) {
			at := baseTime()
			service := openDeclared(t, t.TempDir(), "resource.synthetic.unit", tc.use, 815, "synthetic-unit", at)
			assertFailsafe := func(state State, obligation Obligation) {
				t.Helper()
				requireEqual(t, "state", obligation.State, state)
				requireEqual(t, "kind", obligation.Kind, ObligationKindFailsafe)
				requireEqual(t, "watts", obligation.Watts, int64(815))
				requireEqual(t, "wire watts", obligation.WireWatts, tc.wire)
			}
			assertFailsafe(StateInit, service.Obligation())
			sendHeartbeat(t, service, at)
			acceptActive(t, service, at, activeWire(tc.use), 0)
			lost, err := service.Observe(later(at, heartbeatAbsence))
			if err != nil {
				t.Fatal(err)
			}
			assertFailsafe(StateFailsafe, lost.Obligation)
			assertFailsafe(StateFailsafe, service.Obligation())
		})
	}
}

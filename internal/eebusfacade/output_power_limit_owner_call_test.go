package eebusfacade

import (
	"sync"
	"testing"
	"time"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestOutputPowerLimitConfiguredOwnerCall(t *testing.T) {
	for _, tc := range []struct {
		entity string
		kind   PowerLimitKind
	}{
		{"EVSE", PowerLimitKindConsumption},
		{"Inverter", PowerLimitKindProduction},
	} {
		t.Run(tc.entity, func(t *testing.T) {
			for _, withdraw := range []bool{false, true} {
				name := "server_features"
				if withdraw {
					name = "withdraw"
				}
				t.Run(name, func(t *testing.T) {
					h, _ := newPowerLimitHarness(t, tc.entity, tc.kind)
					entered := make(chan PowerLimitEvent, 1)
					release := make(chan struct{})
					unblock := sync.OnceFunc(func() { close(release) })
					defer unblock()
					handler := func(event PowerLimitEvent) PowerLimitAnswer {
						entered <- event
						<-release
						return PowerLimitAnswer{Answered: true, Approve: true}
					}
					config := PowerLimitConfiguration{Watts: 6000, Duration: 2 * time.Hour}
					if err := h.node.ServeConfiguredPowerLimit("a", tc.kind, handler, config); err != nil {
						t.Fatal(err)
					}
					feature := h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
					feature.SetWriteApprovalTimeout(10 * time.Second)
					powerName := powerLimitFailsafeName(tc.kind)
					writeFailsafePair(t, h, powerName, 5000, 4*time.Hour)
					bound := time.NewTimer(3 * time.Second)
					defer bound.Stop()
					select {
					case event := <-entered:
						if event.Signal != PowerLimitSignalFailsafePair || event.Watts != 5000 || event.Duration != 4*time.Hour {
							t.Fatalf("owner received %+v", event)
						}
					case <-bound.C:
						t.Fatal("configured owner did not enter")
					}

					done := make(chan error, 1)
					go func() {
						if withdraw {
							done <- h.node.WithdrawPowerLimit("a", tc.kind)
							return
						}
						h.node.ServerFeatures("a")
						done <- nil
					}()
					select {
					case err := <-done:
						if err != nil {
							t.Fatal(err)
						}
					case <-bound.C:
						t.Fatalf("%s blocked while the configured owner was running", name)
					}
					unblock()

					if withdraw {
						assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeCommandRejected)
						return
					}
					assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeNoError)
					watts := powerLimitStoredNumber(t, h.entity, powerName)
					duration := powerLimitStoredDuration(t, h.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
					if watts != 5000 || duration != 4*time.Hour {
						t.Fatalf("stored failsafe = %g W, %v, want 5000 W, 4h", watts, duration)
					}
				})
			}
		})
	}
}

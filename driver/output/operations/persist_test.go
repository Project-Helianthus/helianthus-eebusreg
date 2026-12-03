package operations

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestPowerLimitFailsafeApprovalExpiresAtStorageCommit(t *testing.T) {
	tests := []struct {
		name string
		sync int
	}{
		{"replacement-synced", 2},
		{"journal-removal-synced", 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			at := baseTime()
			directory := t.TempDir()
			const resource = "resource.synthetic.unit"
			service := openDeclared(t, directory, resource, UseCaseConsumption, 815, "synthetic-evse", at)
			sendHeartbeat(t, service, at)
			if decision, err := service.WriteFailsafePair(at, 900, 3*time.Hour); err != nil || decision.Reply != ReplyACK {
				t.Fatalf("prime failsafe: decision %+v, error %v", decision, err)
			}
			previous := service.Failsafe()
			originalSync := syncDirectory
			t.Cleanup(func() { syncDirectory = originalSync })
			open := true
			syncs := 0
			syncDirectory = func(handle *os.File) error {
				syncs++
				if syncs == tt.sync {
					open = false
				}
				return originalSync(handle)
			}

			decision, err := service.WriteFailsafePair(at, 1100, 4*time.Hour, func() bool { return open })
			if syncs < tt.sync {
				t.Fatalf("storage stopped after %d directory syncs, wanted expiry at %d", syncs, tt.sync)
			}
			reopened := openDeclared(t, directory, resource, UseCaseConsumption, 815, "synthetic-evse", at)
			requireEqual(t, "durable failsafe", reopened.Failsafe(), previous)
			requireEqual(t, "live failsafe", service.Failsafe(), previous)
			if !errors.Is(err, errApprovalExpired) || decision.Reply == ReplyACK {
				t.Fatalf("expired storage write: decision %+v, error %v", decision, err)
			}
		})
	}
}

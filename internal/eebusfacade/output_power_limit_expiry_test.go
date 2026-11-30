package eebusfacade

import (
	"testing"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
)

func TestOutputPowerLimitApprovalDeadline(t *testing.T) {
	for _, tc := range []struct {
		entity string
		kind   PowerLimitKind
		watts  float64
	}{
		{"EVSE", PowerLimitKindConsumption, 11000},
		{"Inverter", PowerLimitKindProduction, -5000},
	} {
		t.Run(tc.entity, func(t *testing.T) {
			h, recorder := newPowerLimitHarness(t, tc.entity, tc.kind)
			original := make(chan time.Time, 1)
			if err := h.feature.AddWriteApprovalCallback(func(msg *spineapi.Message) {
				original <- msg.WriteApprovalDeadline
			}); err != nil {
				t.Fatal(err)
			}
			// Hold the node lock so SPINE starts approval before the facade can read the write.
			h.node.mu.Lock()
			locked := true
			defer func() {
				if locked {
					h.node.mu.Unlock()
				}
			}()
			h.write(t, tc.watts, true, time.Minute)
			var deadline time.Time
			select {
			case deadline = <-original:
			case <-time.After(time.Second):
				t.Fatal("SPINE approval callback did not start")
			}
			if deadline.IsZero() || recorder.count() != 0 {
				t.Fatalf("approval deadline %v, early handler calls %d", deadline, recorder.count())
			}
			h.node.mu.Unlock()
			locked = false
			event := waitPowerLimitEvent(t, recorder, 1)
			if !event.WriteApprovalDeadline.Equal(deadline) {
				t.Fatalf("handler deadline differs from the original pending approval: %+v", event)
			}
		})
	}
}

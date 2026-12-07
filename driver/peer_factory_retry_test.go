package driver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

func TestPairingNativeStatusReportsEachActiveRetryDeadline(t *testing.T) {
	world := newPairingWorld(t, "heating.east")
	deadline := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	east, west, ready := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	world.admin.trusted = []eebusruntime.TrustedPartnerV1{
		{SKI: east, RetryState: "BACKOFF_ACTIVE", RetryDeadline: deadline},
		{SKI: west, RetryState: "BACKOFF_ACTIVE", RetryDeadline: deadline.Add(time.Second)},
		{SKI: ready, RetryState: "RETRY_READY"},
	}
	var status struct {
		Backoffs []struct {
			SKI      string    `json:"ski"`
			Deadline time.Time `json:"deadline"`
		} `json:"backoffs"`
	}
	if err := json.Unmarshal(world.read(t, "pairing_status"), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Backoffs) != 2 || status.Backoffs[0].SKI != east || !status.Backoffs[0].Deadline.Equal(deadline) ||
		status.Backoffs[1].SKI != west || !status.Backoffs[1].Deadline.Equal(deadline.Add(time.Second)) {
		t.Fatalf("unexpected active retry deadlines: %+v", status.Backoffs)
	}
}

package operations

import (
	"context"
	"sync"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestPowerLimitUnselectedVoltageUsesNominal(t *testing.T) {
	// A fresh available 200 V reading that SemReg has not selected is not measured.
	// 3000/200 would be 15 A. The declared 230 V is 13 A.
	phases := []phaseInput{
		{slot: "a", voltage: "200", current: "10", voltageQualification: semreg.QualificationCandidate, voltagePromotion: semreg.PromotionUnpromoted},
		{slot: "a", voltage: "200", current: "10", voltageQualification: semreg.QualificationQualified, voltagePromotion: semreg.PromotionUnpromoted},
		{slot: "a", voltage: "200", current: "10", voltageQualification: semreg.QualificationCandidate, voltagePromotion: semreg.PromotionPromoted},
	}
	for _, phase := range phases {
		snapshot := publishEVSE(t, evseSpec{phases: []phaseInput{phase}})
		ops := &recordingOps{}
		outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 3000, false, Budget{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		requireAmpere(t, outcome, ops, "13")
		requireInputs(t, outcome, []int64{230})
		requireEqual(t, "declared", outcome.Declared, true)
	}
}

func TestPowerLimitTimeoutPrecedesParentDeadline(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	parent, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()

	// Leave time to prepare the request under the race detector. The shorter
	// allowance below exercises expiry separately.
	timeout := time.Second
	started := time.Now()
	ops := &recordingOps{}
	if _, err := NewRelay().Consumption(parent, ops, capture, plantEVSE, 11000, false, Budget{Timeout: timeout}); err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "calls", ops.count(), 1)
	deadline, ok := ops.contextAt(0).Deadline()
	if !ok || deadline.Before(started.Add(timeout)) || deadline.After(started.Add(timeout+200*time.Millisecond)) {
		t.Fatalf("deadline %s ok %v", deadline, ok)
	}
	requireEqual(t, "timeout", ops.last().Timeout, timeout)

	late := &delayedDispatchOps{delay: 100 * time.Millisecond}
	_, err := NewRelay().Consumption(parent, late, capture, plantEVSE, 11000, false, Budget{Timeout: 40 * time.Millisecond})
	if late.dispatches() != 0 {
		t.Fatalf("dispatches %d err %v", late.dispatches(), err)
	}
}

func TestPowerLimitPeerWriteWaitsForOwnedFlight(t *testing.T) {
	// An owned 15 A write is still at the executor when a peer writes 10 A.
	// The peer waits, and the next 15 A request is sent again.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: 2 * time.Second}
	ops := &gatingOps{entered: make(chan struct{}), release: make(chan struct{})}
	relay := NewRelay()
	ownedDone := make(chan error, 1)
	go func() {
		_, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
		ownedDone <- err
	}()
	<-ops.entered
	peerDone := make(chan error, 1)
	go func() {
		_, err := relay.PeerWrite(context.Background(), ops, capture, definitionRef(packEVSE, operationAllocatedCurrent), []semreg.TypedField{quantityArgument(argumentAllocatedCurrent, 10, unitAmpere)}, plantConnector, budget)
		peerDone <- err
	}()
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ops.entries() != 1 {
			t.Fatalf("peer reached the executor during the owned write: %d", ops.entries())
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(ops.release)
	if err := <-ownedDone; err != nil {
		t.Fatal(err)
	}
	if err := <-peerDone; err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "calls", ops.count(), 2)
	follow := &recordingOps{}
	outcome, err := relay.Consumption(context.Background(), follow, capture, plantEVSE, 11000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, follow, "15")
	requireEqual(t, "restored", outcome.Reason == reasonUnchanged, false)
	peer, err := relay.PeerWrite(context.Background(), follow, capture, definitionRef(packEVSE, operationAllocatedCurrent), []semreg.TypedField{quantityArgument(argumentAllocatedCurrent, 15, unitAmpere)}, plantConnector, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "peer calls", follow.count(), 2)
	requireEqual(t, "peer dispatched", peer.Reason == reasonUnchanged, false)
}

func TestPowerLimitUnknownDeliveryForgetsAllocatedCurrent(t *testing.T) {
	// An unknown result after a possible 10 A write invalidates the remembered 15 A.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: time.Second}
	for _, delivery := range []operation.DeliveryState{operation.DeliveryUnknown, operation.DeliverySent} {
		t.Run(string(delivery), func(t *testing.T) {
			relay := NewRelay()
			ops := &recordingOps{}
			if _, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget); err != nil {
				t.Fatal(err)
			}
			ops.status = string(RouteResultUnknown)
			ops.delivery = delivery
			outcome, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 6900, false, budget)
			if err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "unknown reply", outcome.Reply, ReplyNACK)
			requireEqual(t, "unknown calls", ops.count(), 2)
			ops.status = ""
			ops.delivery = ""
			outcome, err = relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
			if err != nil {
				t.Fatal(err)
			}
			requireAmpere(t, outcome, ops, "15")
			requireEqual(t, "restored calls", ops.count(), 3)
			requireEqual(t, "restored", outcome.Reason == reasonUnchanged, false)
		})
	}
}

func TestPowerLimitUnsentWriteKeepsAllocatedCurrent(t *testing.T) {
	// A 10 A write that was not sent leaves the remembered 15 A in place.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: time.Second}
	relay := NewRelay()
	ops := &recordingOps{}
	if _, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget); err != nil {
		t.Fatal(err)
	}
	ops.status = string(RouteResultFailed)
	ops.delivery = operation.DeliveryNotSent
	if _, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 6900, false, budget); err != nil {
		t.Fatal(err)
	}
	outcome, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "kept", outcome.Reason, reasonUnchanged)
	requireEqual(t, "kept calls", ops.count(), 2)
}

type delayedDispatchOps struct {
	mu         sync.Mutex
	delay      time.Duration
	dispatched int
}

func (o *delayedDispatchOps) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	timer := time.NewTimer(o.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return semdriver.OperationResult{}, ctx.Err()
	case <-timer.C:
	}
	if ctx.Err() != nil {
		return semdriver.OperationResult{}, ctx.Err()
	}
	o.mu.Lock()
	o.dispatched++
	o.mu.Unlock()
	return semdriver.OperationResult{Status: semdriver.OperationStatus(RouteResultAccepted)}, nil
}

func (o *delayedDispatchOps) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return semdriver.OperationResult{}, context.Canceled
}

func (o *delayedDispatchOps) dispatches() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.dispatched
}

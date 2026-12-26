package operations

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestPowerLimitConversionThreeVoltages(t *testing.T) {
	// floor(11000/(230+231+229)) is 15. A single phase voltage cannot produce these inputs.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 11000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "15")
	requireInputs(t, outcome, []int64{230, 231, 229})
	requireEqual(t, "declared", outcome.Declared, false)
	requireEqual(t, "preconditions", len(ops.last().Preconditions), 0)
	if ops.last().Preconditions == nil {
		t.Fatal("preconditions are nil")
	}
}

func TestPowerLimitConversionAgedVoltage(t *testing.T) {
	// A stored 200 V that is fresh at publication is not measured once evaluation ages it.
	// 3000/200 would be 15 A. The declared 230 V is 13 A.
	phase := phaseInput{slot: "a", voltage: "200", voltageFresh: plantStaleFresh, current: "10"}
	snapshot := publishEVSE(t, evseSpec{phases: []phaseInput{phase}})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, plantLateTicks), plantEVSE, 3000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "13")
	requireInputs(t, outcome, []int64{230})
	requireEqual(t, "declared", outcome.Declared, true)

	unavailable := phase
	unavailable.voltageFresh = ""
	unavailable.voltageAvailability = semreg.AvailabilityUnavailable
	unavailableSnap := publishEVSE(t, evseSpec{phases: []phaseInput{unavailable}})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(unavailableSnap, "1000"), plantEVSE, 3000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "13")
	requireEqual(t, "unavailable declared", outcome.Declared, true)
}

func TestPowerLimitConversionActivePhases(t *testing.T) {
	// One phase carries 232 V. A present zero current and its 100 V do not enter the denominator.
	carrying := publishEVSE(t, evseSpec{phases: []phaseInput{
		{slot: "a", voltage: "232", current: "8"},
		{slot: "b", voltage: "100", current: "0"},
	}})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(carrying, "1000"), plantEVSE, 3000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "12")
	requireInputs(t, outcome, []int64{232})

	// Every present current is zero, so both voltages count. 3000/(230+232) is 6 A, not 12 A or 13 A.
	resting := publishEVSE(t, evseSpec{phases: []phaseInput{
		{slot: "a", voltage: "230", current: "0"},
		{slot: "b", voltage: "232", current: "0"},
	}})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(resting, "1000"), plantEVSE, 3000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "6")
	requireInputs(t, outcome, []int64{230, 232})
}

func TestPowerLimitPhaseFactWithConnectorDimension(t *testing.T) {
	connector, phase := "1", "a"
	key := semreg.FactKey{
		PackID: packEVSE, PackVersion: packVersion, FactID: factVoltage,
		Dimensions: []semreg.Dimension{
			{ID: dimensionConnector, Value: semreg.Value{Kind: semreg.ValueText, Text: &connector}},
			{ID: dimensionPhase, Value: semreg.Value{Kind: semreg.ValueText, Text: &phase}},
		},
	}
	if gotPhase, gotKind, ok := phaseFact(key); !ok || gotPhase != phase || gotKind != factVoltage {
		t.Fatalf("voltage fact resolved to phase %q and kind %q, found %t", gotPhase, gotKind, ok)
	}
}

func TestPowerLimitConversionFloorAndCap(t *testing.T) {
	// 1000 W on three phases is below 6 A, so the set case is 0 A and not a release.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "230", "230")})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 1000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "0")
	if ops.last().Arguments[0].Value.Kind != semreg.ValueQuantity {
		t.Fatal("pause is not the set case")
	}

	// 30000 W is capped by the one usable configured current of 16 A.
	capped := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229"), configured: "16"})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(capped, "1000"), plantEVSE, 30000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "16")

	// A stale configured current is not a cap. 30000/(230+231+229) is 43 A.
	staleCap := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229"), configured: "16", configuredFresh: plantStaleFresh})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(staleCap, plantLateTicks), plantEVSE, 30000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "43")

	// No measured voltage on a carrying phase uses the declared 230 V.
	bare := publishEVSE(t, evseSpec{phases: []phaseInput{{slot: "a", current: "10"}}})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(bare, "1000"), plantEVSE, 3000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "13")
	requireEqual(t, "bare declared", outcome.Declared, true)
}

func TestPowerLimitConversionReleaseAndRepeat(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229"), configured: "32"})
	relay := NewRelay()
	ops := &recordingOps{}
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: 5 * time.Second}
	if _, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget); err != nil {
		t.Fatal(err)
	}
	outcome, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "unchanged", outcome.Reason, reasonUnchanged)
	requireEqual(t, "calls", ops.count(), 1)

	// 12000/(230+231+229) is 17 A, so a changed result is sent.
	outcome, err = relay.Consumption(context.Background(), ops, capture, plantEVSE, 12000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "calls after change", ops.count(), 2)
	requireEqual(t, "17", ops.last().Arguments[0].Value.Quantity.Number.Coefficient, "17")

	outcome, err = relay.Consumption(context.Background(), ops, capture, plantEVSE, -1, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "negative reply", outcome.Reply, ReplyNACK)
	requireEqual(t, "negative reason", outcome.Reason, reasonWireSign)
	requireEqual(t, "negative calls", ops.count(), 2)
	outcome, err = relay.Consumption(context.Background(), ops, capture, plantEVSE, 12000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "retained", outcome.Reason, reasonUnchanged)
	requireEqual(t, "retained calls", ops.count(), 2)

	outcome, err = relay.Consumption(context.Background(), ops, capture, plantEVSE, 0, true, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireRelease(t, ops.last(), argumentAllocatedCurrent)
	requireEqual(t, "release calls", ops.count(), 3)
}

func TestPowerLimitConversionRefusal(t *testing.T) {
	two := publishEVSE(t, evseSpec{connectors: []string{"resource:connector:01", "resource:connector:02"}, phases: threePhases("230", "230", "230")})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(two, "1000"), plantEVSE, 11000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "two connectors", outcome.Reason, reasonConnectors)
	requireEqual(t, "two calls", ops.count(), 0)

	none := publishEVSE(t, evseSpec{noConnector: true})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(none, "1000"), plantEVSE, 11000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "no connector", outcome.Reason, reasonConnectors)
	requireEqual(t, "no connector calls", ops.count(), 0)

	idle := publishEVSE(t, evseSpec{})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(idle, "1000"), plantEVSE, 11000, false, Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "phases", outcome.Reason, reasonPhases)
	requireEqual(t, "phase calls", ops.count(), 0)
}

func TestPowerLimitProductionRoute(t *testing.T) {
	snapshot := publishPV(t, pvSpec{})
	ops := &recordingOps{}
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: 5 * time.Second}
	outcome, err := NewRelay().Production(context.Background(), ops, capture, plantInverter, -5000, true, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireWatt(t, outcome, ops, 5000)

	outcome, err = NewRelay().Production(context.Background(), ops, capture, plantInverter, 1, true, false, Budget{})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "positive reply", outcome.Reply, ReplyNACK)
	requireEqual(t, "positive reason", outcome.Reason, reasonWireSign)
	requireEqual(t, "positive calls", ops.count(), 1)

	outcome, err = NewRelay().Production(context.Background(), ops, capture, plantInverter, 8000, false, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireWatt(t, outcome, ops, 8000)
	outcome, err = NewRelay().Production(context.Background(), ops, capture, plantInverter, -1, false, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "passthrough sign", outcome.Reason, reasonWireSign)
	requireEqual(t, "passthrough calls", ops.count(), 2)

	outcome, err = NewRelay().Production(context.Background(), ops, capture, plantInverter, 0, true, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireWatt(t, outcome, ops, 0)
	if ops.last().Arguments[0].Value.Kind != semreg.ValueQuantity {
		t.Fatal("zero watt active limit is not the set case")
	}

	outcome, err = NewRelay().Production(context.Background(), ops, capture, plantInverter, 0, false, true, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireRelease(t, ops.last(), argumentProductionLimit)
}

func TestPowerLimitBudgetAndStatus(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, Budget{})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "held", outcome.Held, true)
	requireEqual(t, "held reason", outcome.Reason, reasonBudget)
	requireEqual(t, "held calls", ops.count(), 0)

	outcome, err = NewRelay().Consumption(context.Background(), ops, capture, plantEVSE, -5, false, Budget{})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "sign before budget", outcome.Reason, reasonWireSign)
	requireEqual(t, "sign held", outcome.Held, false)

	outcome, err = NewRelay().Consumption(nil, ops, capture, plantEVSE, 11000, false, Budget{Timeout: time.Second}) //nolint:staticcheck // Exercise the relay's explicit nil-context refusal.
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "nil context", outcome.Reason, reasonContext)
	requireEqual(t, "nil context calls", ops.count(), 0)

	outcome, err = NewRelay().Consumption(context.Background(), nil, capture, plantEVSE, 11000, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "nil operations", outcome.Reason, reasonOperations)

	ops.err = context.DeadlineExceeded
	_, err = NewRelay().Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, Budget{Timeout: time.Second})
	if err == nil {
		t.Fatal("invoke error was dropped")
	}
	requireEqual(t, "invoke calls", ops.count(), 1)
	ops.err = nil

	for _, status := range []string{string(RouteResultAccepted), string(RouteResultProtocolAck), string(RouteResultReadbackConfirmed), string(RouteResultFailed), "unknown"} {
		ops = &recordingOps{status: status}
		relay := NewRelay()
		outcome, err = relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, Budget{Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		requireEqual(t, status+" result", string(outcome.Result), mapExpected(status))
		second, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, Budget{Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if admittedStatus(status) {
			requireEqual(t, status+" remembered", second.Reason, reasonUnchanged)
			requireEqual(t, status+" calls", ops.count(), 1)
		} else {
			requireEqual(t, status+" resent", ops.count(), 2)
		}
		if status == string(RouteResultReadbackConfirmed) {
			requireEqual(t, "applied", outcome.Report, ReportApplied)
		}
		if status == string(RouteResultAccepted) || status == string(RouteResultProtocolAck) {
			requireEqual(t, status+" report", outcome.Report, ReportAccepted)
			requireEqual(t, status+" reply", outcome.Reply, ReplyACK)
		}
		if status == "unknown" {
			requireEqual(t, "unknown reply", outcome.Reply, ReplyNACK)
			requireEqual(t, "unknown report", outcome.Report, ReportUnknown)
		}
	}
}

func TestPowerLimitRequestFields(t *testing.T) {
	base := evseSpec{phases: threePhases("230", "231", "229")}
	snapshot := publishEVSE(t, base)
	requireConsumptionRequest(t, snapshot, base.fill(), 3*time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{asset: "asset:site:other", phases: threePhases("230", "231", "229")}), evseSpec{asset: "asset:site:other"}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{binding: "binding:driver:other", phases: threePhases("230", "231", "229")}), evseSpec{binding: "binding:driver:other"}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{epoch: "source-epoch:driver:other", phases: threePhases("230", "231", "229")}), evseSpec{epoch: "source-epoch:driver:other"}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{generation: "4", phases: threePhases("230", "231", "229")}), evseSpec{generation: "4"}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{capabilityID: "cap:connector:other", phases: threePhases("230", "231", "229")}), evseSpec{capabilityID: "cap:connector:other"}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{capabilityRevision: "7", phases: threePhases("230", "231", "229")}), evseSpec{capabilityRevision: "7"}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{semanticBumps: 1, phases: threePhases("230", "231", "229")}), evseSpec{semanticBumps: 1}.fill(), time.Second)
	requireConsumptionRequest(t, publishEVSE(t, evseSpec{laterUnqualified: true, phases: threePhases("230", "231", "229")}), evseSpec{laterUnqualified: true}.fill(), time.Second)

	left := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	right := publishEVSE(t, evseSpec{generation: "4", phases: threePhases("230", "231", "229")})
	leftReq := oneConsumption(t, left, time.Second)
	rightReq := oneConsumption(t, right, time.Second)
	requireEqual(t, "generation follows the capture", string(leftReq.ExpectedDriverGeneration) == string(rightReq.ExpectedDriverGeneration), false)
	requireEqual(t, "asset stays", string(leftReq.AssetID), string(rightReq.AssetID))

	pv := publishPV(t, pvSpec{generation: "9", capabilityRevision: "7"})
	pvReq := oneProduction(t, pv)
	requireEqual(t, "pv generation", string(pvReq.ExpectedDriverGeneration), "9")
	requireEqual(t, "pv instance revision", string(pvReq.ExpectedCapabilityInstanceRevision), "7")
	requireEqual(t, "pv preconditions", len(pvReq.Preconditions), 0)

	unknown, err := NewRelay().PeerWrite(context.Background(), &recordingOps{}, measureCapture(snapshot, "1000"), definitionRef("helianthus.pack.storage", "storage.operation.set_charge_limit"), []semreg.TypedField{}, plantEVSE, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "unknown operation", unknown.Reason, reasonCapability)
}

func TestPowerLimitBudgetUsesTheEarlierDeadline(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	ops := &recordingOps{}
	parent, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if _, err := NewRelay().Consumption(parent, ops, capture, plantEVSE, 11000, false, Budget{Timeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if ops.last().Timeout <= 0 || ops.last().Timeout >= 5*time.Second {
		t.Fatalf("parent timeout %s", ops.last().Timeout)
	}
	absolute := time.Now().Add(1500 * time.Millisecond)
	ops = &recordingOps{}
	if _, err := NewRelay().Consumption(context.Background(), ops, capture, plantEVSE, 12000, false, Budget{Timeout: 5 * time.Second, Absolute: absolute}); err != nil {
		t.Fatal(err)
	}
	deadline, ok := ops.contextAt(0).Deadline()
	if !ok || !deadline.Equal(absolute) {
		t.Fatalf("absolute deadline %v ok %v", deadline, ok)
	}
	if ops.last().Timeout <= 0 || ops.last().Timeout >= 2*time.Second {
		t.Fatalf("absolute timeout %s", ops.last().Timeout)
	}
}

func TestPowerLimitPublishedFloor(t *testing.T) {
	// 5000/(230+231+229) is 7 A. A connector minimum of 10 A sends the 0 A set case.
	// The 6 A annex floor would have sent 7 A.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229"), minimum: "10"})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 5000, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "0")

	// The connector minimum of 4 A wins over a higher vehicle minimum, so 7 A is sent.
	vehicle := threePhases("230", "231", "229")
	vehicle[0].vehicleMinimum = "9"
	capped := publishEVSE(t, evseSpec{phases: vehicle, minimum: "4"})
	ops = &recordingOps{}
	outcome, err = NewRelay().Consumption(context.Background(), ops, measureCapture(capped, "1000"), plantEVSE, 5000, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "7")
}

func TestPowerLimitConversionUsesTheSelectedConnector(t *testing.T) {
	// Two three-phase EVSEs share the capture. 11000/(230+231+229) is 15 A.
	// Both voltage sets would send 7 A.
	other := threePhases("230", "231", "229")
	other[0].slot = "d"
	other[1].slot = "e"
	other[2].slot = "f"
	snapshot := publishEVSE(t, evseSpec{
		phases:           threePhases("230", "231", "229"),
		foreignEVSE:      "resource:evse:other",
		foreignConnector: "resource:connector:other",
		foreignPhases:    other,
	})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 11000, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "15")
	requireInputs(t, outcome, []int64{230, 231, 229})
}

func TestPowerLimitConversionZeroVoltageUsesNominal(t *testing.T) {
	// 11000 W on 230 V, 0 V and 230 V is 15 A from the declared nominal voltage.
	// Keeping the zero reading would send 23 A.
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "0", "230")})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 11000, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "15")
	requireInputs(t, outcome, []int64{230, 230, 230})
	requireEqual(t, "declared", outcome.Declared, true)
}

func TestPowerLimitConversionVehicleMinimumFloor(t *testing.T) {
	// 5000/(230+231+229) is 7 A. Active-phase minima of 6 A and 10 A, and no
	// connector minimum, take the 0 A set case because one phase requires 10 A.
	phases := threePhases("230", "231", "229")
	phases[0].vehicleMinimum = "6"
	phases[1].vehicleMinimum = "10"
	snapshot := publishEVSE(t, evseSpec{phases: phases})
	ops := &recordingOps{}
	outcome, err := NewRelay().Consumption(context.Background(), ops, measureCapture(snapshot, "1000"), plantEVSE, 5000, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "0")
}

func TestPowerLimitOwnerChangeResends(t *testing.T) {
	relay := NewRelay()
	budget := Budget{Timeout: time.Second}
	first := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229"), generation: "1"})
	ops := &recordingOps{}
	if _, err := relay.Consumption(context.Background(), ops, measureCapture(first, "1000"), plantEVSE, 11000, false, budget); err != nil {
		t.Fatal(err)
	}
	second := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229"), generation: "2"})
	ops = &recordingOps{}
	outcome, err := relay.Consumption(context.Background(), ops, measureCapture(second, "1000"), plantEVSE, 11000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "15")
	requireEqual(t, "generation", string(ops.last().ExpectedDriverGeneration), "2")
	requireEqual(t, "resent", outcome.Reason == reasonUnchanged, false)
}

func TestPowerLimitPeerWriteRestoresAllocatedCurrent(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: time.Second}
	relay := NewRelay()
	ops := &recordingOps{}
	if _, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget); err != nil {
		t.Fatal(err)
	}
	peer, err := relay.PeerWrite(context.Background(), ops, capture, definitionRef(packEVSE, operationAllocatedCurrent), []semreg.TypedField{quantityArgument(argumentAllocatedCurrent, 10, unitAmpere)}, plantConnector, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "peer reply", peer.Reply, ReplyACK)
	requireEqual(t, "peer calls", ops.count(), 2)
	outcome, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "15")
	requireEqual(t, "restored calls", ops.count(), 3)
	requireEqual(t, "restored", outcome.Reason == reasonUnchanged, false)
}

func TestPowerLimitConcurrentSameArgumentDispatchesOnce(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	budget := Budget{Timeout: 5 * time.Second}
	ops := &gatingOps{entered: make(chan struct{}), release: make(chan struct{})}
	relay := NewRelay()
	firstDone := make(chan Outcome, 1)
	go func() {
		outcome, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
		if err != nil {
			t.Error(err)
		}
		firstDone <- outcome
	}()
	<-ops.entered
	secondDone := make(chan Outcome, 1)
	go func() {
		outcome, err := relay.Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, budget)
		if err != nil {
			t.Error(err)
		}
		secondDone <- outcome
	}()
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ops.entries() != 1 {
			t.Fatalf("entries %d", ops.entries())
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(ops.release)
	first := <-firstDone
	second := <-secondDone
	requireEqual(t, "calls", ops.count(), 1)
	requireEqual(t, "first unchanged", first.Reason == reasonUnchanged, false)
	requireEqual(t, "second unchanged", second.Reason, reasonUnchanged)
}

func TestPowerLimitTimeoutOnlyBoundsTheWrite(t *testing.T) {
	snapshot := publishEVSE(t, evseSpec{phases: threePhases("230", "231", "229")})
	capture := measureCapture(snapshot, "1000")
	// Leave time for SemReg request preparation under the race detector.
	timeout := 2 * time.Second
	ops := &recordingOps{}
	started := time.Now()
	if _, err := NewRelay().Consumption(context.Background(), ops, capture, plantEVSE, 11000, false, Budget{Timeout: timeout}); err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "calls", ops.count(), 1)
	deadline, ok := ops.contextAt(0).Deadline()
	if !ok || deadline.Before(started.Add(timeout)) || deadline.After(started.Add(timeout+200*time.Millisecond)) {
		t.Fatalf("deadline %s ok %v", deadline, ok)
	}
	requireEqual(t, "timeout", ops.last().Timeout, timeout)
	blocked := &allowanceOps{}
	_, err := NewRelay().Consumption(context.Background(), blocked, capture, plantEVSE, 11000, false, Budget{Timeout: timeout})
	if !errors.Is(err, context.DeadlineExceeded) || blocked.dispatches() != 0 {
		t.Fatalf("err %v dispatches %d", err, blocked.dispatches())
	}
}

func chargerCapture(t *testing.T, spec evseSpec, amperes ...string) Capture {
	t.Helper()
	spec.phases = threePhases("230", "230", "230")
	for index := range spec.phases {
		spec.phases[index].current = amperes[index]
	}
	return measureCapture(publishEVSE(t, spec), "1000")
}

func requireLimit(t *testing.T, relay *Relay, capture Capture, watts int64, coefficient string) Outcome {
	t.Helper()
	ops := &recordingOps{}
	outcome, err := relay.PeerLimit(context.Background(), ops, capture, plantEVSE, UseCaseConsumption, LimitWrite{Active: true, WireWatts: watts}, time.Now().Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, coefficient)
	return outcome
}

func releaseLimit(t *testing.T, relay *Relay, capture Capture) {
	t.Helper()
	ops := &recordingOps{}
	outcome, err := relay.PeerLimit(context.Background(), ops, capture, plantEVSE, UseCaseConsumption, LimitWrite{}, time.Now().Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "release reply", outcome.Reply, ReplyACK)
	requireRelease(t, ops.last(), argumentAllocatedCurrent)
}

func pausedOnOnePhase(t *testing.T, spec evseSpec) *Relay {
	t.Helper()
	relay := NewRelay()
	requireLimit(t, relay, chargerCapture(t, spec, "8", "0", "0"), 1000, "0")
	return relay
}

func TestPowerLimitPausedSessionResumesOnItsPhases(t *testing.T) {
	for name, spec := range map[string]evseSpec{
		"session and connection": {sessions: []string{"resource:session:01"}, connection: "connected"},
		"session only":           {sessions: []string{"resource:session:01"}},
		"connection only":        {connection: "connected"},
		"neither":                {},
	} {
		t.Run(name, func(t *testing.T) {
			relay := pausedOnOnePhase(t, spec)
			resting := chargerCapture(t, spec, "0", "0", "0")
			requireInputs(t, requireLimit(t, relay, resting, 3000, "13"), []int64{230})
			requireLimit(t, relay, resting, 3500, "15")
			requireLimit(t, relay, resting, 1000, "0")
			requireLimit(t, relay, resting, 3000, "13")
		})
	}

	relay := NewRelay()
	ops := &recordingOps{}
	budget := Budget{Timeout: 5 * time.Second}
	if _, err := relay.Consumption(context.Background(), ops, chargerCapture(t, evseSpec{}, "8", "0", "0"), plantEVSE, 1000, false, budget); err != nil {
		t.Fatal(err)
	}
	outcome, err := relay.Consumption(context.Background(), ops, chargerCapture(t, evseSpec{}, "0", "0", "0"), plantEVSE, 3000, false, budget)
	if err != nil {
		t.Fatal(err)
	}
	requireAmpere(t, outcome, ops, "13")
}

func TestPowerLimitRestingCarKeepsItsCarriedPhases(t *testing.T) {
	relay := NewRelay()
	resting := chargerCapture(t, evseSpec{}, "0", "0", "0")
	requireLimit(t, relay, resting, 1000, "0")
	requireInputs(t, requireLimit(t, relay, resting, 3000, "0"), []int64{230, 230, 230})

	relay = NewRelay()
	requireLimit(t, relay, chargerCapture(t, evseSpec{}, "8", "0", "0"), 3000, "13")
	requireLimit(t, relay, resting, 1000, "0")
	requireInputs(t, requireLimit(t, relay, resting, 3000, "13"), []int64{230})
}

func TestPowerLimitPhaseMemoryKey(t *testing.T) {
	base := evseSpec{sessions: []string{"resource:session:01"}, connection: "connected"}
	otherAsset, otherConnector, otherSession, ended, silent := base, base, base, base, base
	otherAsset.asset = "asset:site:02"
	otherConnector.connectors = []string{"resource:connector:02"}
	otherSession.sessions = []string{"resource:session:02"}
	ended.sessions = nil
	silent.connection = ""
	for name, test := range map[string]struct {
		next evseSpec
		want string
	}{
		"same":            {base, "13"},
		"asset":           {otherAsset, "0"},
		"connector":       {otherConnector, "0"},
		"session":         {otherSession, "0"},
		"session ended":   {ended, "0"},
		"connection lost": {silent, "13"},
	} {
		t.Run(name, func(t *testing.T) {
			relay := pausedOnOnePhase(t, base)
			requireLimit(t, relay, chargerCapture(t, test.next, "0", "0", "0"), 3000, test.want)
		})
	}

	relay := pausedOnOnePhase(t, base)
	requireLimit(t, relay, chargerCapture(t, otherAsset, "0", "0", "0"), 3000, "0")
	requireLimit(t, relay, chargerCapture(t, otherConnector, "0", "0", "0"), 3000, "0")
	requireLimit(t, relay, chargerCapture(t, base, "0", "0", "0"), 3000, "13")
	requireLimit(t, relay, chargerCapture(t, otherSession, "0", "0", "0"), 3000, "0")
	requireLimit(t, relay, chargerCapture(t, base, "0", "0", "0"), 3000, "0")
}

func TestPowerLimitDisconnectedVehicleDropsThePhases(t *testing.T) {
	connected := evseSpec{sessions: []string{"resource:session:01"}, connection: "connected"}
	disconnected := connected
	disconnected.connection = "disconnected"
	relay := pausedOnOnePhase(t, connected)
	requireLimit(t, relay, chargerCapture(t, disconnected, "0", "0", "0"), 3000, "0")
	requireLimit(t, relay, chargerCapture(t, connected, "0", "0", "0"), 3000, "0")

	relay = NewRelay()
	requireLimit(t, relay, chargerCapture(t, connected, "8", "0", "0"), 3000, "13")
	releaseLimit(t, relay, chargerCapture(t, disconnected, "0", "0", "0"))
	requireLimit(t, relay, chargerCapture(t, connected, "0", "8", "0"), 3000, "13")

	relay = NewRelay()
	requireLimit(t, relay, chargerCapture(t, disconnected, "8", "0", "0"), 1000, "0")
	requireLimit(t, relay, chargerCapture(t, connected, "0", "0", "0"), 3000, "0")
	requireLimit(t, relay, chargerCapture(t, disconnected, "8", "0", "0"), 3000, "13")
	requireLimit(t, relay, chargerCapture(t, connected, "0", "8", "0"), 3000, "13")
}

func TestPowerLimitEarlierPhasesCountWhileCurrentFlows(t *testing.T) {
	spec := evseSpec{sessions: []string{"resource:session:01"}, connection: "connected"}
	relay := NewRelay()
	requireLimit(t, relay, chargerCapture(t, spec, "8", "0", "0"), 3000, "13")
	requireInputs(t, requireLimit(t, relay, chargerCapture(t, spec, "0", "8", "0"), 3000, "6"), []int64{230, 230})
	requireLimit(t, relay, chargerCapture(t, spec, "0", "0", "0"), 3000, "6")

	next := spec
	next.sessions = []string{"resource:session:02"}
	relay = NewRelay()
	requireLimit(t, relay, chargerCapture(t, spec, "8", "0", "0"), 3000, "13")
	requireLimit(t, relay, chargerCapture(t, next, "0", "8", "0"), 3000, "13")
}

func TestPowerLimitMorePhasesJoinTheCount(t *testing.T) {
	for name, drawing := range map[string][]string{
		"one more": {"8", "8", "0"},
		"another":  {"0", "8", "0"},
	} {
		t.Run(name, func(t *testing.T) {
			relay := pausedOnOnePhase(t, evseSpec{})
			requireLimit(t, relay, chargerCapture(t, evseSpec{}, drawing...), 3000, "6")
			requireLimit(t, relay, chargerCapture(t, evseSpec{}, "0", "0", "0"), 3000, "6")
		})
	}

	relay := pausedOnOnePhase(t, evseSpec{})
	requireLimit(t, relay, chargerCapture(t, evseSpec{}, "8", "8", "0"), 1000, "0")
	requireInputs(t, requireLimit(t, relay, chargerCapture(t, evseSpec{}, "0", "0", "0"), 3000, "6"), []int64{230, 230})
}

func TestPowerLimitRememberedPhaseWithoutAReading(t *testing.T) {
	relay := NewRelay()
	requireLimit(t, relay, chargerCapture(t, evseSpec{}, "8", "8", "0"), 1000, "0")
	one := measureCapture(publishEVSE(t, evseSpec{phases: []phaseInput{{slot: "a", voltage: "230", current: "0"}}}), "1000")
	outcome := requireLimit(t, relay, one, 3000, "6")
	requireInputs(t, outcome, []int64{230, 230})
	requireEqual(t, "declared", outcome.Declared, true)
}

func TestPowerLimitReleaseAndThePhaseMemory(t *testing.T) {
	session := []string{"resource:session:01"}
	for name, test := range map[string]struct {
		spec    evseSpec
		resting string
		drawing string
	}{
		"connection": {evseSpec{connection: "connected"}, "13", "6"},
		"session":    {evseSpec{sessions: session}, "0", "13"},
		"neither":    {evseSpec{}, "0", "13"},
	} {
		t.Run(name, func(t *testing.T) {
			resting := chargerCapture(t, test.spec, "0", "0", "0")
			relay := pausedOnOnePhase(t, test.spec)
			releaseLimit(t, relay, resting)
			requireLimit(t, relay, resting, 3000, test.resting)

			relay = pausedOnOnePhase(t, test.spec)
			releaseLimit(t, relay, resting)
			requireLimit(t, relay, chargerCapture(t, test.spec, "0", "8", "0"), 3000, test.drawing)
		})
	}

	spec := evseSpec{connection: "connected"}
	relay := NewRelay()
	releaseLimit(t, relay, chargerCapture(t, spec, "8", "0", "0"))
	requireLimit(t, relay, chargerCapture(t, spec, "0", "8", "0"), 3000, "6")
}

func TestPowerLimitPreparedCallsKeepThePhaseMemory(t *testing.T) {
	base := evseSpec{sessions: []string{"resource:session:01"}}
	other := evseSpec{sessions: []string{"resource:session:02"}}
	relay := pausedOnOnePhase(t, base)
	next := chargerCapture(t, other, "8", "8", "8")
	if _, ok := next.PowerLimitOwnerKey(plantEVSE, UseCaseConsumption); !ok {
		t.Fatal("owner key")
	}
	ops := &recordingOps{}
	if _, err := relay.PeerWrite(context.Background(), ops, next, definitionRef(packEVSE, operationAllocatedCurrent), []semreg.TypedField{quantityArgument(argumentAllocatedCurrent, 10, unitAmpere)}, plantConnector, Budget{Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "peer write", ops.count(), 1)
	held, err := relay.Consumption(context.Background(), ops, next, plantEVSE, 3000, false, Budget{})
	if err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "held", held.Held, true)
	requireLimit(t, relay, chargerCapture(t, base, "0", "0", "0"), 3000, "13")
}

type gatingOps struct {
	recordingOps
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	entryMu sync.Mutex
	seen    int
}

func (o *gatingOps) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	o.entryMu.Lock()
	o.seen++
	o.entryMu.Unlock()
	o.once.Do(func() { close(o.entered) })
	<-o.release
	return o.recordingOps.Invoke(ctx, request)
}

func (o *gatingOps) entries() int {
	o.entryMu.Lock()
	defer o.entryMu.Unlock()
	return o.seen
}

type allowanceOps struct {
	mu         sync.Mutex
	dispatched int
}

func (o *allowanceOps) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	if _, ok := ctx.Deadline(); !ok {
		o.mu.Lock()
		o.dispatched++
		o.mu.Unlock()
		return semdriver.OperationResult{Status: semdriver.OperationStatus(RouteResultAccepted)}, nil
	}
	<-ctx.Done()
	return semdriver.OperationResult{}, ctx.Err()
}

func (o *allowanceOps) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return semdriver.OperationResult{}, context.Canceled
}

func (o *allowanceOps) dispatches() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.dispatched
}

func requireConsumptionRequest(t *testing.T, snapshot semreg.Snapshot, spec evseSpec, timeout time.Duration) {
	t.Helper()
	request := oneConsumption(t, snapshot, timeout)
	requireEqual(t, "asset", string(request.AssetID), spec.asset)
	requireEqual(t, "binding", string(request.BindingID), spec.binding)
	requireEqual(t, "capability", string(request.CapabilityInstanceID), spec.capabilityID)
	requireEqual(t, "epoch", string(request.ExpectedSourceEpochID), spec.epoch)
	requireEqual(t, "generation", string(request.ExpectedDriverGeneration), spec.generation)
	requireEqual(t, "semantic", string(request.ExpectedSemanticRevision), string(snapshot.Revisions.Semantic))
	requireEqual(t, "capability revision", string(request.ExpectedCapabilityRevision), string(snapshot.Revisions.Capabilities))
	requireEqual(t, "instance revision", string(request.ExpectedCapabilityInstanceRevision), spec.capabilityRevision)
	requireEqual(t, "timeout", request.Timeout, timeout)
	requireEqual(t, "operation", string(request.Operation.ID), operationAllocatedCurrent)
	if request.Preconditions == nil || len(request.Preconditions) != 0 {
		t.Fatal("preconditions")
	}
	if request.ExpectedCapabilityRevision == request.ExpectedCapabilityInstanceRevision && spec.laterUnqualified {
		t.Fatal("fixture does not separate capability revisions")
	}
	if request.ExpectedSemanticRevision == "2" && spec.semanticBumps > 0 {
		t.Fatal("semantic bump did not change the revision")
	}
}

func oneConsumption(t *testing.T, snapshot semreg.Snapshot, timeout time.Duration) semdriver.OperationRequest {
	t.Helper()
	ops := &recordingOps{}
	marker := &struct{}{}
	ctx := context.WithValue(context.Background(), plantContextKey{}, marker)
	_, err := NewRelay().Consumption(ctx, ops, measureCapture(snapshot, "1000"), plantEVSE, 11000, false, Budget{Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	if ops.contextAt(0).Value(plantContextKey{}) != marker {
		t.Fatal("context was replaced")
	}
	return ops.last()
}

func oneProduction(t *testing.T, snapshot semreg.Snapshot) semdriver.OperationRequest {
	t.Helper()
	ops := &recordingOps{}
	_, err := NewRelay().Production(context.Background(), ops, measureCapture(snapshot, "1000"), plantInverter, -5000, true, false, Budget{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return ops.last()
}

type plantContextKey struct{}

func requireAmpere(t *testing.T, outcome Outcome, ops *recordingOps, coefficient string) {
	t.Helper()
	requireEqual(t, "reply", outcome.Reply, ReplyACK)
	requireEqual(t, "sent", outcome.Sent, true)
	argument := ops.last().Arguments
	if len(argument) != 1 || argument[0].Value.Quantity == nil {
		t.Fatalf("argument %+v", argument)
	}
	requireEqual(t, "id", string(argument[0].ID), argumentAllocatedCurrent)
	requireEqual(t, "coefficient", argument[0].Value.Quantity.Number.Coefficient, coefficient)
	requireEqual(t, "unit", string(argument[0].Value.Quantity.Unit), unitAmpere)
}

func requireWatt(t *testing.T, outcome Outcome, ops *recordingOps, whole int64) {
	t.Helper()
	requireEqual(t, "reply", outcome.Reply, ReplyACK)
	argument := ops.last().Arguments
	if len(argument) != 1 || argument[0].Value.Quantity == nil {
		t.Fatalf("argument %+v", argument)
	}
	requireEqual(t, "id", string(argument[0].ID), argumentProductionLimit)
	requireEqual(t, "unit", string(argument[0].Value.Quantity.Unit), unitWatt)
	number, ok := quantityRat(argument[0].Value, unitWatt)
	if !ok {
		t.Fatalf("watt value %+v", argument[0].Value)
	}
	got, ok := ratInt(number)
	if !ok || got != whole {
		t.Fatalf("watts %v ok %v, want %d", got, ok, whole)
	}
}

func requireRelease(t *testing.T, request semdriver.OperationRequest, id string) {
	t.Helper()
	if len(request.Arguments) != 1 || request.Arguments[0].Value.Boolean == nil || *request.Arguments[0].Value.Boolean {
		t.Fatalf("release %+v", request.Arguments)
	}
	requireEqual(t, "release id", string(request.Arguments[0].ID), id)
	if request.Arguments[0].Value.Quantity != nil {
		t.Fatal("release carries a quantity")
	}
}

func requireInputs(t *testing.T, outcome Outcome, want []int64) {
	t.Helper()
	if len(outcome.inputs) != len(want) {
		t.Fatalf("inputs %v want %v", outcome.inputs, want)
	}
	for i := range want {
		if outcome.inputs[i] != want[i] {
			t.Fatalf("inputs %v want %v", outcome.inputs, want)
		}
	}
}

func mapExpected(status string) string {
	if status == "unknown" {
		return string(RouteResultUnknown)
	}
	return status
}

package eebusfacade

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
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

func TestOutputPowerLimitConfiguredFailsafeApproval(t *testing.T) {
	for _, tc := range []struct {
		entity string
		kind   PowerLimitKind
	}{
		{"EVSE", PowerLimitKindConsumption},
		{"Inverter", PowerLimitKindProduction},
	} {
		t.Run(tc.entity, func(t *testing.T) {
			h, _ := newPowerLimitHarness(t, tc.entity, tc.kind)
			decisions := make(chan PowerLimitAnswer, 1)
			events := make(chan PowerLimitEvent, 4)
			handler := func(event PowerLimitEvent) PowerLimitAnswer {
				events <- event
				return <-decisions
			}
			if err := h.node.ServeConfiguredPowerLimit("a", tc.kind, handler, PowerLimitConfiguration{Watts: 6000, Duration: 2 * time.Hour}); err != nil {
				t.Fatal(err)
			}
			name := powerLimitFailsafeName(tc.kind)
			key := powerLimitKeyID(t, h.entity, name)
			for _, approve := range []bool{false, true} {
				decisions <- PowerLimitAnswer{Answered: true, Approve: approve}
				h.writeConfiguration(t, key, 5000)
				wantCode, wantWatts := spinemodel.ErrorNumberTypeCommandRejected, float64(6000)
				if approve {
					wantCode, wantWatts = spinemodel.ErrorNumberTypeNoError, 5000
				}
				assertPowerLimitResult(t, h.sink, h.counter, wantCode)
				if got := powerLimitStoredNumber(t, h.entity, name); got != wantWatts {
					t.Fatalf("stored watts = %v, want %v", got, wantWatts)
				}
				select {
				case event := <-events:
					if event.Signal != PowerLimitSignalFailsafeLimit || event.Watts != 5000 {
						t.Fatalf("failsafe event %+v", event)
					}
				case <-time.After(time.Second):
					t.Fatal("missing failsafe approval event")
				}
			}
		})
	}
}

func TestOutputPowerLimitConfiguredWriteOrder(t *testing.T) {
	h, _ := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	entered := make(chan float64, 2)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	handler := func(event PowerLimitEvent) PowerLimitAnswer {
		entered <- event.Watts
		if event.Watts == 1000 {
			<-release
		}
		return PowerLimitAnswer{Answered: true, Approve: true}
	}
	if err := h.node.ServeConfiguredPowerLimit("a", PowerLimitKindConsumption, handler, PowerLimitConfiguration{Watts: 6000, Duration: 2 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	h.feature.SetWriteApprovalTimeout(5 * time.Second)
	h.write(t, 1000, true, time.Minute)
	first := h.counter
	select {
	case watts := <-entered:
		if watts != 1000 {
			t.Fatalf("first handler saw %v", watts)
		}
	case <-time.After(time.Second):
		t.Fatal("first handler did not start")
	}
	h.write(t, 2000, true, time.Minute)
	select {
	case watts := <-entered:
		t.Fatalf("handler saw %v before first approval finished", watts)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	assertPowerLimitResult(t, h.sink, first, spinemodel.ErrorNumberTypeNoError)
	assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeNoError)
	select {
	case watts := <-entered:
		if watts != 2000 {
			t.Fatalf("second handler saw %v", watts)
		}
	default:
		t.Fatal("second handler did not run")
	}
	assertPowerLimitValue(t, h, 2000, true)
}

func TestOutputPowerLimitConfiguredFailsafeTransaction(t *testing.T) {
	for _, tc := range []struct {
		entity string
		kind   PowerLimitKind
	}{
		{"EVSE", PowerLimitKindConsumption},
		{"Inverter", PowerLimitKindProduction},
	} {
		t.Run(tc.entity, func(t *testing.T) {
			h, _ := newPowerLimitHarness(t, tc.entity, tc.kind)
			const durationName = spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum
			powerName := powerLimitFailsafeName(tc.kind)
			events := make(chan PowerLimitEvent, 4)
			handler := func(event PowerLimitEvent) PowerLimitAnswer {
				events <- event
				return PowerLimitAnswer{Answered: true, Approve: event.Signal == PowerLimitSignalFailsafeLimit || event.Duration >= 2*time.Hour}
			}
			if err := h.node.ServeConfiguredPowerLimit("a", tc.kind, handler, PowerLimitConfiguration{Watts: 6000, Duration: 2 * time.Hour}); err != nil {
				t.Fatal(err)
			}
			for _, duration := range []time.Duration{time.Hour, 4 * time.Hour} {
				writeFailsafePair(t, h, powerName, 5000, duration)
				wantCode, wantWatts, wantDuration := spinemodel.ErrorNumberTypeCommandRejected, float64(6000), 2*time.Hour
				if duration >= 2*time.Hour {
					wantCode, wantWatts, wantDuration = spinemodel.ErrorNumberTypeNoError, 5000, duration
				}
				assertPowerLimitResult(t, h.sink, h.counter, wantCode)
				if got := len(events); got != 1 {
					t.Fatalf("handler received %d events for one write, want 1", got)
				}
				event := <-events
				if event.Watts != 5000 || event.Duration != duration || !event.Changeable || event.WriteApprovalDeadline.IsZero() {
					t.Fatalf("handler did not receive the whole write: %+v", event)
				}
				if watts, period := powerLimitStoredNumber(t, h.entity, powerName), powerLimitStoredDuration(t, h.entity, durationName); watts != wantWatts || period != wantDuration {
					t.Fatalf("published failsafe = %g W, %v, want %g W, %v", watts, period, wantWatts, wantDuration)
				}
			}
		})
	}
}

func TestOutputPowerLimitConfiguredFailsafeExpiresDuringStorage(t *testing.T) {
	tests := []struct {
		signal PowerLimitSignal
		send   func(*testing.T, *powerLimitHarness, spinemodel.DeviceConfigurationKeyNameType)
		write  func(*operations.Service, time.Time, PowerLimitEvent, func() bool) (operations.Decision, error)
	}{
		{
			PowerLimitSignalFailsafeLimit,
			func(t *testing.T, h *powerLimitHarness, name spinemodel.DeviceConfigurationKeyNameType) {
				h.writeConfiguration(t, powerLimitKeyID(t, h.entity, name), 5000)
			},
			func(owner *operations.Service, at time.Time, event PowerLimitEvent, approvalOpen func() bool) (operations.Decision, error) {
				return owner.WriteFailsafePower(at, int64(event.Watts), approvalOpen)
			},
		},
		{
			PowerLimitSignalFailsafeDuration,
			func(t *testing.T, h *powerLimitHarness, _ spinemodel.DeviceConfigurationKeyNameType) {
				h.writeDuration(t, 4*time.Hour)
			},
			func(owner *operations.Service, at time.Time, event PowerLimitEvent, approvalOpen func() bool) (operations.Decision, error) {
				return owner.WriteFailsafeDuration(at, event.Duration, approvalOpen)
			},
		},
		{
			PowerLimitSignalFailsafePair,
			func(t *testing.T, h *powerLimitHarness, name spinemodel.DeviceConfigurationKeyNameType) {
				writeFailsafePair(t, h, name, 5000, 4*time.Hour)
			},
			func(owner *operations.Service, at time.Time, event PowerLimitEvent, approvalOpen func() bool) (operations.Decision, error) {
				return owner.WriteFailsafePair(at, int64(event.Watts), event.Duration, approvalOpen)
			},
		},
	}
	for _, tt := range tests {
		if !t.Run(string(tt.signal), func(t *testing.T) {
			h, _ := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
			at := time.Now()
			directory := t.TempDir()
			const resource = "resource.synthetic.unit"
			declared := int64(7000)
			source := operations.Source{Declared: &declared}
			owner, err := operations.Open(directory, resource, operations.UseCaseConsumption, source, at)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Heartbeat(at); err != nil {
				t.Fatal(err)
			}
			if decision, err := owner.WriteFailsafePair(at, 6000, 3*time.Hour); err != nil || decision.Reply != operations.ReplyACK {
				t.Fatalf("prime failsafe: decision %+v, error %v", decision, err)
			}
			previous := owner.Failsafe()
			entered := make(chan PowerLimitEvent, 1)
			finished := make(chan PowerLimitAnswer, 1)
			handler := func(event PowerLimitEvent) PowerLimitAnswer {
				entered <- event
				approvalOpen := func() bool { return time.Now().Before(event.WriteApprovalDeadline) }
				decision, err := tt.write(owner, at, event, approvalOpen)
				answer := PowerLimitAnswer{Answered: true, Approve: err == nil && decision.Reply == operations.ReplyACK}
				finished <- answer
				// Exercise a late positive vote independently of the owner's storage decision.
				return PowerLimitAnswer{Answered: true, Approve: true}
			}
			const kind = PowerLimitKindConsumption
			if err := h.node.ServeConfiguredPowerLimit("a", kind, handler, PowerLimitConfiguration{Watts: float64(previous.Watts), Duration: previous.Duration}); err != nil {
				t.Fatal(err)
			}
			state := powerLimitState(h.node)
			state.mu.Lock()
			record := state.records["a"]
			state.mu.Unlock()
			feature := h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
			feature.SetWriteApprovalTimeout(500 * time.Millisecond)
			path := filepath.Join(directory, "power-limit-configuration")
			prior := filepath.Join(directory, "prior")
			payload, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path, prior); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			powerName := powerLimitFailsafeName(kind)
			deadline := time.Now().Add(5 * time.Second)
			if testDeadline, ok := t.Deadline(); ok && testDeadline.Before(deadline) {
				deadline = testDeadline
			}
			bound := time.NewTimer(time.Until(deadline))
			defer bound.Stop()
			tt.send(t, h, powerName)
			var event PowerLimitEvent
			select {
			case event = <-entered:
			case <-bound.C:
				t.Fatal("configured handler did not run")
			}
			if event.Signal != tt.signal || event.WriteApprovalDeadline.IsZero() {
				t.Fatalf("configuration approval event %+v", event)
			}
			// A writer can open the FIFO only once the owner attempts to read it.
			writer := openPowerLimitStorageWriter(t, path, event.WriteApprovalDeadline)
			defer func() {
				if err := writer.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
					t.Errorf("close storage FIFO: %v", err)
				}
			}()
			assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeGeneralError)
			if _, err := writer.Write(payload); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			var answer PowerLimitAnswer
			select {
			case answer = <-finished:
			case <-bound.C:
				t.Fatal("owner did not finish the configuration write")
			}
			voted := make(chan struct{})
			go func() {
				record.failsafeMu.Lock()
				close(voted)
				record.failsafeMu.Unlock()
			}()
			select {
			case <-voted:
			case <-bound.C:
				t.Fatal("facade did not finish the configuration approval")
			}
			h.sink.mu.Lock()
			messages := slices.Clone(h.sink.messages)
			h.sink.mu.Unlock()
			results := 0
			for _, payload := range messages {
				var datagram spinemodel.Datagram
				if err := json.Unmarshal(payload, &datagram); err != nil {
					t.Fatal(err)
				}
				ref := datagram.Datagram.Header.MsgCounterReference
				if ref != nil && *ref == h.counter {
					for _, cmd := range datagram.Datagram.Payload.Cmd {
						if cmd.ResultData != nil {
							results++
						}
					}
				}
			}
			if results != 1 {
				t.Fatalf("expired approval received %d results, want 1", results)
			}
			// The owner replaces the FIFO when it publishes the candidate.
			// Keep the FIFO linked until its reader has finished on all platforms.
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("configuration publication did not replace the storage FIFO: %v, %v", info, err)
			}
			reopened, err := operations.Open(directory, resource, operations.UseCaseConsumption, source, at)
			if err != nil {
				t.Fatal(err)
			}
			if got := reopened.Failsafe(); got != previous || owner.Failsafe() != previous {
				t.Fatalf("expired approval: reopened %+v, live %+v, want %+v", got, owner.Failsafe(), previous)
			}
			if !answer.Answered || answer.Approve {
				t.Fatalf("expired owner result %+v", answer)
			}
			const durationName = spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum
			if watts, duration := powerLimitStoredNumber(t, h.entity, powerName), powerLimitStoredDuration(t, h.entity, durationName); watts != float64(previous.Watts) || duration != previous.Duration {
				t.Fatalf("native failsafe changed to %g W, %v", watts, duration)
			}
		}) {
			return
		}
	}
}

func openPowerLimitStorageWriter(t *testing.T, path string, deadline time.Time) *os.File {
	t.Helper()
	for time.Now().Before(deadline) {
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			return os.NewFile(uintptr(fd), path)
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("owner did not reach storage while approval was open")
	return nil
}

func writeFailsafePair(t *testing.T, h *powerLimitHarness, powerName spinemodel.DeviceConfigurationKeyNameType, watts float64, duration time.Duration) {
	t.Helper()
	feature := h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	const function = spinemodel.FunctionTypeDeviceConfigurationKeyValueListData
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.DeviceConfigurationKeyValueListDataType](feature, function)
	if err != nil {
		t.Fatal(err)
	}
	powerKey := powerLimitKeyID(t, h.entity, powerName)
	durationKey := powerLimitKeyID(t, h.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
	rows := slices.Clone(data.DeviceConfigurationKeyValueData)
	for i := range rows {
		row := &rows[i]
		switch *row.KeyId {
		case powerKey:
			row.Value = &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: spinemodel.NewScaledNumberType(watts)}
		case durationKey:
			row.Value = &spinemodel.DeviceConfigurationKeyValueValueType{Duration: spinemodel.NewDurationType(duration)}
		}
	}
	h.counter++
	remote := spine.NewFeatureRemote(2, h.guard, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeClient)
	msg := &spineapi.Message{
		RequestHeader: &spinemodel.HeaderType{
			AddressSource: remote.Address(), AddressDestination: feature.Address(),
			MsgCounter: spineutil.Ptr(h.counter), AckRequest: spineutil.Ptr(true),
		},
		CmdClassifier: spinemodel.CmdClassifierTypeWrite,
		FeatureRemote: remote,
		DeviceRemote:  h.remote,
		EntityRemote:  h.guard,
		Cmd: spinemodel.CmdType{DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: rows,
		}},
	}
	if err := feature.HandleMessage(msg); err != nil {
		t.Fatal(err)
	}
}

func TestOutputPowerLimitRejectsScaleOnlyActiveValue(t *testing.T) {
	h, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	seedPowerLimit(t, h, 2500, true)
	recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
	h.writeSelected(t, spinemodel.LoadControlLimitDataType{
		Value:         &spinemodel.ScaledNumberType{Scale: spineutil.Ptr(spinemodel.ScaleType(0))},
		IsLimitActive: spineutil.Ptr(true),
	})
	assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeCommandRejected)
	if got := recorder.count(); got != 0 {
		t.Fatalf("malformed active value reached the setting handler %d times", got)
	}
	assertPowerLimitValue(t, h, 2500, true)
}

func TestOutputPowerLimitRejectsMalformedActivePeriod(t *testing.T) {
	for _, tc := range []struct {
		entity string
		kind   PowerLimitKind
		watts  float64
	}{
		{"EVSE", PowerLimitKindConsumption, 2500},
		{"Inverter", PowerLimitKindProduction, -2500},
	} {
		t.Run(tc.entity, func(t *testing.T) {
			h, recorder := newPowerLimitHarness(t, tc.entity, tc.kind)
			recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
			h.write(t, tc.watts, true, time.Minute)
			assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeNoError)
			if event := waitPowerLimitEvent(t, recorder, 1); event.Duration != time.Minute {
				t.Fatalf("valid write duration = %v", event.Duration)
			}
			for _, period := range []*spinemodel.TimePeriodType{
				{},
				{EndTime: spinemodel.NewAbsoluteOrRelativeTimeType("invalid")},
			} {
				h.writeSelected(t, spinemodel.LoadControlLimitDataType{
					Value:         spinemodel.NewScaledNumberType(tc.watts * 2),
					IsLimitActive: spineutil.Ptr(true),
					TimePeriod:    period,
				})
				assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeCommandRejected)
				if got := recorder.count(); got != 1 {
					t.Fatalf("malformed period reached the handler, total calls = %d", got)
				}
				assertPowerLimitValue(t, h, tc.watts, true)
				stored, err := spine.LocalFeatureDataCopyOfType[*spinemodel.LoadControlLimitListDataType](h.feature, spinemodel.FunctionTypeLoadControlLimitListData)
				if err != nil {
					t.Fatal(err)
				}
				index := slices.IndexFunc(stored.LoadControlLimitData, func(item spinemodel.LoadControlLimitDataType) bool {
					return item.LimitId != nil && *item.LimitId == h.id
				})
				if index < 0 || stored.LoadControlLimitData[index].TimePeriod == nil {
					t.Fatal("active limit lost its period")
				}
				if duration, err := stored.LoadControlLimitData[index].TimePeriod.GetDuration(); err != nil || duration != time.Minute {
					t.Fatalf("stored duration = %v, error %v", duration, err)
				}
			}
		})
	}
}

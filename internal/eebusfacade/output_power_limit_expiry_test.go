package eebusfacade

import (
	"slices"
	"testing"
	"time"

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

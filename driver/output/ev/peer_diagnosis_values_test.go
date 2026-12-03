package ev

import (
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestVehiclePeerDiagnosisUsesOnlyExpressibleNativeValues(t *testing.T) {
	relative := model.AbsoluteOrRelativeTimeType("PT1S")
	timeout := model.DurationType("PT5S")
	counter := uint64(0)
	heartbeat := &model.DeviceDiagnosisHeartbeatDataType{
		Timestamp: &relative, HeartbeatCounter: &counter, HeartbeatTimeout: &timeout,
	}
	values, absent := vehiclePeerValues(heartbeat, 4*time.Second, false)
	if !slices.Equal(absent, []string{"timestamp", "timeout"}) || len(values) != 1 || values[0].Field != "counter" || values[0].Value.Quantity.Number.Coefficient != "0" {
		t.Fatalf("unexpressible or out-of-scenario heartbeat fields promoted: %+v, %v", values, absent)
	}
	absolute := model.AbsoluteOrRelativeTimeType("2026-01-02T03:04:05Z")
	heartbeat.Timestamp = &absolute
	values, _ = vehiclePeerValues(heartbeat, 60*time.Second, false)
	if len(values) != 3 || !slices.ContainsFunc(values, func(field peerDiagnosisValue) bool {
		return field.Field == "timeout" && field.Value.Quantity.Number.Coefficient == "5"
	}) {
		t.Fatalf("qualified absolute heartbeat lost fields: %+v", values)
	}
	counter = 100
	values, _ = vehiclePeerValues(heartbeat, 60*time.Second, false)
	if !slices.ContainsFunc(values, func(field peerDiagnosisValue) bool {
		return field.Field == "counter" && field.Value.Quantity.Number.Coefficient == "1" &&
			field.Value.Quantity.Number.Exponent10 == 2
	}) {
		t.Fatalf("heartbeat counter was not canonical: %+v", values)
	}
	incomplete := &model.DeviceDiagnosisHeartbeatDataType{HeartbeatCounter: &counter}
	_, absent = vehiclePeerValues(incomplete, 60*time.Second, false)
	if !slices.Equal(absent, []string{"timestamp", "timeout"}) {
		t.Fatalf("full heartbeat retained omitted fields: %v", absent)
	}
	_, absent = vehiclePeerValues(incomplete, 60*time.Second, true)
	if len(absent) != 0 {
		t.Fatalf("partial heartbeat withdrew omitted fields: %v", absent)
	}
	_, absent = vehiclePeerValues(&model.DeviceDiagnosisStateDataType{}, 0, false)
	if !slices.Equal(absent, []string{"operating_state", "last_error_code"}) {
		t.Fatalf("full diagnosis retained omitted fields: %v", absent)
	}
	state := &model.DeviceDiagnosisStateDataType{OperatingState: ptr(model.DeviceDiagnosisOperatingStateTypeFailure)}
	values, absent = vehiclePeerValues(state, 0, true)
	if len(values) != 1 || len(absent) != 0 {
		t.Fatalf("partial omission erased an error code: %+v, %v", values, absent)
	}
	_, absent = vehiclePeerValues(state, 0, false)
	if !slices.Equal(absent, []string{"last_error_code"}) {
		t.Fatalf("full omission did not withdraw a former error code: %v", absent)
	}
}

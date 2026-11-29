package eebusfacade

import (
	"reflect"
	"testing"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	spineutil "github.com/Project-Helianthus/helianthus-spine-go/util"
)

func TestOutputPowerLimitRejectsUnapprovedReplacement(t *testing.T) {
	for _, scenario := range []string{"changed sibling", "omitted sibling", "duplicate served row"} {
		t.Run(scenario, func(t *testing.T) {
			h, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
			recorder.answer = PowerLimitAnswer{Answered: true, Approve: true}
			first := spinemodel.LoadControlLimitDataType{
				LimitId: spineutil.Ptr(h.id), Value: spinemodel.NewScaledNumberType(2500),
				IsLimitActive: spineutil.Ptr(true), IsLimitChangeable: spineutil.Ptr(true),
			}
			sibling := first
			sibling.LimitId = spineutil.Ptr(h.id + 1)
			sibling.Value = spinemodel.NewScaledNumberType(3600)
			stored := &spinemodel.LoadControlLimitListDataType{
				LoadControlLimitData: []spinemodel.LoadControlLimitDataType{first, sibling},
			}
			if err := h.feature.UpdateData(spinemodel.FunctionTypeLoadControlLimitListData, stored, nil, nil); err != nil {
				t.Fatal(err)
			}
			first.Value = spinemodel.NewScaledNumberType(900)
			written := []spinemodel.LoadControlLimitDataType{first}
			switch scenario {
			case "changed sibling":
				sibling.Value = spinemodel.NewScaledNumberType(100)
				written = append(written, sibling)
			case "duplicate served row":
				first.Value = spinemodel.NewScaledNumberType(200)
				written = append(written, first, sibling)
			}
			sendPowerLimitCommitWrite(t, h, h.feature, h.remoteFeature,
				spinemodel.CmdType{LoadControlLimitListData: &spinemodel.LoadControlLimitListDataType{LoadControlLimitData: written}})
			assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeCommandRejected)
			got, err := spine.LocalFeatureDataCopyOfType[*spinemodel.LoadControlLimitListDataType](h.feature, spinemodel.FunctionTypeLoadControlLimitListData)
			if err != nil || !reflect.DeepEqual(got, stored) {
				t.Fatalf("stored list changed: %+v, %v", got, err)
			}
		})
	}
}

func TestOutputPowerLimitRejectsReadOnlyConfigurationReplacement(t *testing.T) {
	h, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	name := powerLimitFailsafeName(PowerLimitKindConsumption)
	setPowerLimitFailsafe(t, h.entity, name, 80, false)
	setPowerLimitDuration(t, h.entity, 3*time.Hour, true)
	value := powerLimitStoredKey(t, h.entity, name)
	duration := powerLimitStoredKey(t, h.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
	value.Value = &spinemodel.DeviceConfigurationKeyValueValueType{ScaledNumber: spinemodel.NewScaledNumberType(140)}
	duration.Value = &spinemodel.DeviceConfigurationKeyValueValueType{Duration: spinemodel.NewDurationType(4 * time.Hour)}
	feature, remote := powerLimitConfigurationFeatures(h)
	sendPowerLimitCommitWrite(t, h, feature, remote, spinemodel.CmdType{
		DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{value, duration},
		},
	})
	assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeCommandRejected)
	if got := powerLimitStoredNumber(t, h.entity, name); got != 80 {
		t.Fatalf("stored failsafe watts %v", got)
	}
	if got := powerLimitStoredDuration(t, h.entity, spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum); got != 3*time.Hour {
		t.Fatalf("stored failsafe duration %v", got)
	}
	if recorder.count() != 0 {
		t.Fatal("rejected configuration reached the handler")
	}
}

func TestOutputPowerLimitWithdrawDuringConfigurationApproval(t *testing.T) {
	h, _ := newPowerLimitHarness(t, "Inverter", PowerLimitKindProduction)
	name := powerLimitFailsafeName(PowerLimitKindProduction)
	setPowerLimitFailsafe(t, h.entity, name, 80, true)
	key := powerLimitKeyID(t, h.entity, name)
	state := powerLimitState(h.node)
	state.mu.Lock()
	record := state.records["a"]
	state.mu.Unlock()

	record.failsafeMu.Lock()
	h.writeConfiguration(t, key, 140)
	if err := h.node.RemoveEntity("a"); err != nil {
		record.failsafeMu.Unlock()
		t.Fatal(err)
	}
	if err := h.node.AddEntity("Inverter", "a", ""); err != nil {
		record.failsafeMu.Unlock()
		t.Fatal(err)
	}
	record.failsafeMu.Unlock()
	assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeCommandRejected)
	if got := powerLimitStoredNumber(t, h.entity, name); got != 80 {
		t.Fatalf("detached failsafe watts %v", got)
	}
}

func TestOutputPowerLimitPartialConfigurationChangeability(t *testing.T) {
	h, recorder := newPowerLimitHarness(t, "EVSE", PowerLimitKindConsumption)
	name := powerLimitFailsafeName(PowerLimitKindConsumption)
	setPowerLimitFailsafe(t, h.entity, name, 80, true)
	h.writeConfiguration(t, powerLimitKeyID(t, h.entity, name), 140)
	assertPowerLimitResult(t, h.sink, h.counter, spinemodel.ErrorNumberTypeNoError)
	event := waitPowerLimitEvent(t, recorder, 1)
	stored := powerLimitStoredKey(t, h.entity, name)
	if stored.IsValueChangeable == nil || !*stored.IsValueChangeable || event.Changeable != *stored.IsValueChangeable ||
		event.Signal != PowerLimitSignalFailsafeLimit || event.Watts != 140 || stored.Value.ScaledNumber.GetValue() != event.Watts {
		t.Fatalf("callback %+v, stored %+v", event, stored)
	}
}

func TestOutputPowerLimitRegistrationPreservesFailsafeDuration(t *testing.T) {
	node := openPowerLimitNode(t)
	if err := node.AddEntity("Inverter", "a", ""); err != nil {
		t.Fatal(err)
	}
	name := spinemodel.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum
	if err := node.AddServerFeature("a", "device configuration"); err != nil {
		t.Fatal(err)
	}
	key, err := node.AddConfigurationDescription("a", spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
		KeyName: spineutil.Ptr(name), ValueType: spineutil.Ptr(spinemodel.DeviceConfigurationKeyValueTypeTypeDuration),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := node.UpdateConfigurationValue("a", key, spinemodel.DeviceConfigurationKeyValueDataType{
		Value:             &spinemodel.DeviceConfigurationKeyValueValueType{Duration: spinemodel.NewDurationType(3 * time.Hour)},
		IsValueChangeable: spineutil.Ptr(false),
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := node.ServePowerLimit("a", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit); err != nil {
		t.Fatal(err)
	}
	entity := powerLimitEntity(t, node, "a")
	got := powerLimitStoredKey(t, entity, name)
	if duration := powerLimitStoredDuration(t, entity, name); duration != 3*time.Hour ||
		got.KeyId == nil || *got.KeyId != key || got.IsValueChangeable == nil || *got.IsValueChangeable {
		t.Fatalf("duration %v, stored data %+v", duration, got)
	}
}

func TestOutputPowerLimitRegistrationDoesNotAccumulateUseCases(t *testing.T) {
	node := openPowerLimitNode(t)
	service := reflect.ValueOf(node.service.Service).Elem()
	before := service.FieldByName("usecases").Len()
	for range 4 {
		if err := node.AddEntity("Inverter", "a", ""); err != nil {
			t.Fatal(err)
		}
		if err := node.ServePowerLimit("a", PowerLimitKindProduction, (&powerLimitRecorder{}).HandlePowerLimit); err != nil {
			t.Fatal(err)
		}
		assertPowerLimitServed(t, node, "a", PowerLimitKindProduction)
		if err := node.RemoveEntity("a"); err != nil {
			t.Fatal(err)
		}
	}
	if got := service.FieldByName("usecases").Len(); got > before+1 {
		t.Fatalf("retained use cases grew from %d to %d", before, got)
	}
}

func powerLimitConfigurationFeatures(h *powerLimitHarness) (spineapi.FeatureLocalInterface, spineapi.FeatureRemoteInterface) {
	return h.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer),
		spine.NewFeatureRemote(2, h.guard, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeClient)
}

func sendPowerLimitCommitWrite(t *testing.T, h *powerLimitHarness, feature spineapi.FeatureLocalInterface, remote spineapi.FeatureRemoteInterface, cmd spinemodel.CmdType) {
	t.Helper()
	h.counter++
	if err := feature.HandleMessage(&spineapi.Message{
		RequestHeader: &spinemodel.HeaderType{
			AddressSource: remote.Address(), AddressDestination: feature.Address(),
			MsgCounter: spineutil.Ptr(h.counter), AckRequest: spineutil.Ptr(true),
		},
		CmdClassifier: spinemodel.CmdClassifierTypeWrite,
		FeatureRemote: remote, DeviceRemote: h.remote, EntityRemote: h.guard, Cmd: cmd,
	}); err != nil {
		t.Fatal(err)
	}
}

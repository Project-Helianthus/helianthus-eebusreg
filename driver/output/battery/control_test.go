package battery

import (
	"context"
	"go/build"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestControlDoesNotImportSiblingDrivers(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range pkg.Imports {
		if strings.HasPrefix(path, "github.com/Project-Helianthus/helianthus-eebusreg/driver/") {
			t.Errorf("battery production code imports sibling driver %s", path)
		}
	}
}

type scopedFixture struct {
	requests []semdriver.OperationRequest
	result   semdriver.OperationResult
	deadline time.Time
}

func (f *scopedFixture) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	f.requests = append(f.requests, request)
	f.deadline, _ = ctx.Deadline()
	return f.result, nil
}

func (f *scopedFixture) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	panic("peer writes must use the scoped Invoke")
}

func controlRoute(ops *scopedFixture, names ...string) route {
	resource := semreg.ResourceID("resource:storage-interface")
	snapshot := semreg.Snapshot{
		Services: []semreg.ServiceInstance{{
			InstanceID: "service:storage", Resource: &resource,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		}},
	}
	for _, name := range names {
		snapshot.Capabilities = append(snapshot.Capabilities, semreg.CapabilityInstance{
			InstanceID: semreg.CapabilityInstanceID("cap:" + name), AssetID: "asset:storage",
			BindingID: "binding:owner", ServiceInstance: "service:storage",
			Definition: semreg.DefinitionRef{
				Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"},
				ID:   semreg.DefinitionID("storage.capability." + name), Version: "1.1.0",
			},
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		})
	}
	relay := operations.NewRelay()
	return route{
		Snapshot: snapshot,
		Resource: string(resource),
		PeerWrite: func(snapshot semreg.Snapshot, resource string, ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string, deadline time.Time) (bool, string) {
			outcome, err := relay.PeerWrite(context.Background(), ops, operations.Capture{Snapshot: snapshot},
				ref, args, resource, operations.Budget{Absolute: deadline, Timeout: time.Until(deadline)}, actor, scenario)
			return err == nil && outcome.Reply == operations.ReplyACK, outcome.Reason
		},
	}
}

func TestControlNativeWriteApprovalDeadline(t *testing.T) {
	now := time.Now()
	for _, path := range []string{"setpoint", "configuration"} {
		for _, approval := range []struct {
			name     string
			deadline time.Time
			calls    int
		}{
			{"timely", now.Add(time.Minute), 1},
			{"expired", now.Add(-time.Minute), 0},
		} {
			t.Run(path+"/"+approval.name, func(t *testing.T) {
				node := preparedBattery(t, "ElectricalStorage")
				ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
				owner := controlRoute(ops, "set_ac_power", "set_ac_charge_power_limit")
				if _, err := ServeControl(node, "b", nil, true, owner); err != nil {
					t.Fatal(err)
				}
				_, entity := resolveEntity(node, "b")
				control := serverFeature(entity, model.FeatureTypeTypeSetpoint).(*controlFeature)
				peer := remotePeer(control, model.EntityTypeTypeCEM)
				msg := &spineapi.Message{
					EntityRemote: peer.client.Entity(), FeatureRemote: peer.client, DeviceRemote: peer.device,
					WriteApprovalDeadline: approval.deadline,
				}
				value := &model.ScaledNumberType{Number: ptr(model.NumberType(73)), Scale: ptr(model.ScaleType(0))}
				if path == "setpoint" {
					setpoint := localData[model.SetpointDescriptionListDataType](control, model.FunctionTypeSetpointDescriptionListData)
					msg.Cmd.SetpointListData = &model.SetpointListDataType{SetpointData: []model.SetpointDataType{{
						SetpointId: setpoint.SetpointDescriptionData[0].SetpointId, IsSetpointActive: ptr(true), Value: value,
					}}}
					control.onSetpoint(msg)
				} else {
					peer := remotePeer(control.config, model.EntityTypeTypeCEM)
					msg.EntityRemote, msg.FeatureRemote, msg.DeviceRemote = peer.client.Entity(), peer.client, peer.device
					keys := localData[model.DeviceConfigurationKeyValueDescriptionListDataType](control.config, model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData)
					id, ok := configurationID(keys, "maxAcChargePower")
					if !ok {
						t.Fatal("charge limit key unavailable")
					}
					msg.Cmd.DeviceConfigurationKeyValueListData = &model.DeviceConfigurationKeyValueListDataType{
						DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{
							KeyId: &id, Value: &model.DeviceConfigurationKeyValueValueType{ScaledNumber: value},
						}},
					}
					result, owned := control.ApproveBatteryConfiguration(msg)
					want := model.ErrorNumberTypeNoError
					if approval.calls == 0 {
						want = model.ErrorNumberTypeCommandRejected
					}
					if !owned || result.ErrorNumber != want {
						t.Fatalf("configuration approval owned=%t result=%v", owned, result)
					}
				}
				if len(ops.requests) != approval.calls {
					t.Fatalf("got %d owner calls, want %d", len(ops.requests), approval.calls)
				}
				if approval.calls == 1 && !ops.deadline.Equal(approval.deadline) {
					t.Fatalf("owner deadline differs from the native deadline by %v", ops.deadline.Sub(approval.deadline))
				}
			})
		}
	}
}

func TestControlSetpointPeerWritesPreserveFieldIDsAndValidity(t *testing.T) {
	for _, tc := range []struct {
		operation, parent string
		scope             model.ScopeTypeType
		field             semreg.DefinitionID
		watts             model.NumberType
	}{
		{"set_ac_power", "ElectricalStorage", "batteryAcPower", "storage.setpoint.ac_power", -148},
		{"set_dc_power", "PVESHybrid", "batteryDcPower", "storage.setpoint.dc_power", -149},
		{"set_pcc_power", "PVESHybrid", "pccPower", "storage.setpoint.pcc_power", -151},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			node := preparedBattery(t, tc.parent)
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			owner := controlRoute(ops, tc.operation)
			if losses, err := ServeControl(node, "b", nil, true, owner); err != nil || !slices.Equal(losses, []string{string(tc.field)}) {
				t.Fatalf("control losses %v error %v", losses, err)
			}
			_, entity := resolveEntity(node, "b")
			peer := remotePeer(serverFeature(entity, "Setpoint"), "CEM")
			peer.read(t, model.CmdType{SetpointDescriptionListData: &model.SetpointDescriptionListDataType{}})
			rows := peer.reply.SetpointDescriptionListData.SetpointDescriptionData
			if len(rows) != 1 || rows[0].ScopeType == nil || *rows[0].ScopeType != tc.scope || rows[0].Unit == nil || *rows[0].Unit != "W" {
				t.Fatalf("setpoint descriptions %+v, want only %s in W", rows, tc.scope)
			}
			peer.bind(t)
			// This fixture passes model values directly to ProcessCmd, without JSON decoding.
			relativeEnd := func(duration time.Duration) *model.TimePeriodType {
				return &model.TimePeriodType{EndTime: model.NewAbsoluteOrRelativeTimeTypeFromDuration(duration)}
			}
			variants := []struct {
				name     string
				active   bool
				time     *model.TimePeriodType
				duration *semreg.Value
			}{
				{name: "omitted", active: true},
				{"inactive_with_duration", false, relativeEnd(47 * time.Second), ptr(quantity("47", 0, "unit.second"))},
				{"zero_deactivation", true, relativeEnd(0), ptr(quantity("0", 0, "unit.second"))},
			}
			for _, variation := range variants {
				t.Run(variation.name, func(t *testing.T) {
					ops.requests = nil
					result := peer.write(t, model.CmdType{SetpointListData: &model.SetpointListDataType{SetpointData: []model.SetpointDataType{{
						SetpointId: rows[0].SetpointId, Value: &model.ScaledNumberType{Number: &tc.watts, Scale: ptr(model.ScaleType(0))},
						IsSetpointActive: &variation.active, TimePeriod: variation.time,
					}}}})
					if result.ErrorNumber != 0 {
						t.Fatal(result.String())
					}
					args := []semreg.TypedField{
						{ID: tc.field, Value: quantity(strconv.FormatInt(int64(tc.watts), 10), 0, "unit.watt")},
						{ID: "storage.setpoint.active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &variation.active}},
					}
					if variation.duration != nil {
						args = append(args, semreg.TypedField{ID: "storage.setpoint.duration", Value: *variation.duration})
					}
					slices.SortFunc(args, func(a, b semreg.TypedField) int { return strings.Compare(string(a.ID), string(b.ID)) })
					requireRequest(t, ops, tc.operation, args)
				})
			}
			requireScenarios(t, entity, "Inverter", "controlOfBattery", []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5})
			if !entity.HeartbeatManager().IsHeartbeatRunning() || node.HasUseCaseSupport("c", "Inverter", "controlOfBattery") {
				t.Fatal("expected a heartbeat and Control of Battery at the inverter")
			}
		})
	}
}

func requireRequest(t *testing.T, ops *scopedFixture, name string, args []semreg.TypedField) {
	t.Helper()
	if len(ops.requests) != 1 {
		t.Fatalf("owner requests %d, want one", len(ops.requests))
	}
	got := ops.requests[0]
	want := semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"},
		ID:   semreg.DefinitionID("storage.operation." + name), Version: "1.1.0",
	}
	if got.Operation != want || got.CapabilityInstanceID != semreg.CapabilityInstanceID("cap:"+name) ||
		got.AssetID != "asset:storage" || got.BindingID != "binding:owner" || !reflect.DeepEqual(got.Arguments, args) {
		t.Fatalf("request %+v, expected %v and ordered arguments %+v", got, want, args)
	}
}

func TestControlConfigurationPeerAccess(t *testing.T) {
	type setting struct {
		key                              model.DeviceConfigurationKeyNameType
		operation, element, parent, unit string
		readOnly                         bool
	}
	settings := []setting{
		{"maxAcChargePower", "set_ac_charge_power_limit", "storage.limit.ac_charge_power", "ElectricalStorage", watt, false},
		{"maxAcDischargePower", "set_ac_discharge_power_limit", "storage.limit.ac_discharge_power", "ElectricalStorage", watt, false},
		{"maxDcChargePower", "set_dc_charge_power_limit", "storage.limit.dc_charge_power", "PVESHybrid", watt, false},
		{"maxDcDischargePower", "set_dc_discharge_power_limit", "storage.limit.dc_discharge_power", "PVESHybrid", watt, false},
		{"defaultAcPower", "set_default_ac_power", "storage.configuration.default_ac_power", "ElectricalStorage", watt, true},
		{"defaultDcPower", "set_default_dc_power", "storage.configuration.default_dc_power", "PVESHybrid", watt, true},
		{"defaultPccPower", "set_default_pcc_power", "storage.configuration.default_pcc_power", "PVESHybrid", watt, true},
		{"failsafeAcPowerSetpoint", "set_failsafe_ac_power", "storage.configuration.failsafe_ac_power", "ElectricalStorage", watt, false},
		{"failsafeDcPowerSetpoint", "set_failsafe_dc_power", "storage.configuration.failsafe_dc_power", "PVESHybrid", watt, false},
		{"failsafePccPowerSetpoint", "set_failsafe_pcc_power", "storage.configuration.failsafe_pcc_power", "PVESHybrid", watt, false},
		{"failsafeDurationMinimum", "set_failsafe_duration_minimum", "storage.configuration.failsafe_duration_minimum", "PVESHybrid", second, false},
		{"batteryActiveControlMode", "set_control_mode", "storage.configuration.control_mode", "PVESHybrid", "", false},
	}
	for _, tc := range settings {
		t.Run(string(tc.key), func(t *testing.T) {
			node := preparedBattery(t, tc.parent)
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			owner := controlRoute(ops, tc.operation)
			readValue := quantity("31", 0, watt)
			want := quantity("73", 0, watt)
			wire := &model.DeviceConfigurationKeyValueValueType{ScaledNumber: &model.ScaledNumberType{Number: ptr(model.NumberType(73)), Scale: ptr(model.ScaleType(0))}}
			if tc.unit == second {
				readValue, want = quantity("72", 2, second), quantity("7201", 0, second)
				wire = &model.DeviceConfigurationKeyValueValueType{Duration: ptr(model.DurationType("PT2H1S"))}
			}
			if tc.unit == "" {
				readValue, want = semanticSymbol(tc.element, "auto"), semanticSymbol(tc.element, "pcc")
				wire = &model.DeviceConfigurationKeyValueValueType{String: ptr(model.DeviceConfigurationKeyValueStringType("pcc"))}
			}
			if losses, err := ServeControl(node, "b", []fact{{Element: tc.element, Value: readValue}}, true, owner); err != nil || len(losses) != 0 {
				t.Fatalf("control losses %v, error %v", losses, err)
			}
			_, entity := resolveEntity(node, "b")
			peer := remotePeer(serverFeature(entity, "DeviceConfiguration"), "CEM")
			peer.read(t, model.CmdType{DeviceConfigurationKeyValueDescriptionListData: &model.DeviceConfigurationKeyValueDescriptionListDataType{}})
			key, found := configurationID(peer.reply.DeviceConfigurationKeyValueDescriptionListData, tc.key)
			if !found {
				t.Fatalf("key %s unavailable in peer read", tc.key)
			}
			peer.read(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}})
			values := peer.reply.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData
			if len(values) != 1 || values[0].IsValueChangeable == nil || *values[0].IsValueChangeable == tc.readOnly {
				t.Fatalf("read key data %+v, read-only %t", values, tc.readOnly)
			}
			if tc.readOnly && (values[0].Value == nil || values[0].Value.ScaledNumber.GetValue() != 31) {
				t.Fatal("qualified default missing on read path")
			}
			peer.bind(t)
			write := func(value *model.DeviceConfigurationKeyValueValueType) model.ErrorType {
				return peer.write(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{
					DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{KeyId: &key, Value: value}},
				}})
			}
			result := write(wire)
			if tc.readOnly {
				if result.ErrorNumber != model.ErrorNumberTypeCommandRejected || len(ops.requests) != 0 {
					t.Fatalf("default write %v, owner requests %d", result, len(ops.requests))
				}
				return
			}
			if result.ErrorNumber != 0 {
				t.Fatal(result.String())
			}
			requireRequest(t, ops, tc.operation, []semreg.TypedField{{ID: semreg.DefinitionID(tc.element), Value: want}})
			peer.read(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}})
			updated := peer.reply.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData
			if len(updated) != 1 || !reflect.DeepEqual(updated[0].KeyId, &key) || !reflect.DeepEqual(updated[0].Value, wire) {
				t.Fatalf("approved key %d did not contain the written value: %+v", key, updated)
			}
			if tc.unit != "" {
				return
			}
			ops.requests = nil
			if result := write(&model.DeviceConfigurationKeyValueValueType{String: ptr(model.DeviceConfigurationKeyValueStringType("auto"))}); result.ErrorNumber != 7 {
				t.Fatal("CEM Auto must be rejected")
			}
			if _, err := ServeControl(node, "b", nil, false, owner); err != nil {
				t.Fatal(err)
			}
			if result := write(wire); result.ErrorNumber != 7 || len(ops.requests) != 0 {
				t.Fatalf("mode changeability not enforced, result %+v, requests %d", result, len(ops.requests))
			}
		})
	}
}

func TestControlSeparatesLocalUnknownFromScopedRefusal(t *testing.T) {
	node := preparedBattery(t, "PVESHybrid")
	ops := &scopedFixture{}
	owner := controlRoute(ops)
	facts := []fact{{Element: "storage.setpoint.pcc_power"}}
	if _, err := ServeControl(node, "b", facts, true, owner); err != nil {
		t.Fatal(err)
	}
	_, entity := resolveEntity(node, "b")
	peer := remotePeer(serverFeature(entity, "Setpoint"), "CEM")
	peer.bind(t)
	peer.read(t, model.CmdType{SetpointDescriptionListData: &model.SetpointDescriptionListDataType{}})
	key := peer.reply.SetpointDescriptionListData.SetpointDescriptionData[0].SetpointId
	command := model.CmdType{SetpointListData: &model.SetpointListDataType{SetpointData: []model.SetpointDataType{{
		SetpointId: key, IsSetpointActive: ptr(true),
		Value: &model.ScaledNumberType{Number: ptr(model.NumberType(-41)), Scale: ptr(model.ScaleType(0))},
	}}}}
	if got := peer.write(t, command); got.ErrorNumber != 7 || !strings.Contains(got.String(), "storage.operation.set_pcc_power: capability instance") ||
		len(ops.requests) != 0 {
		t.Fatalf("no capability result %+v, scoped requests %d", got, len(ops.requests))
	}
	owner = controlRoute(ops, "set_pcc_power")
	for _, test := range []struct {
		status semdriver.OperationStatus
		reason string
	}{
		{"rejected", "current route missing"},
		{"failed", "executor missing"},
	} {
		ops.requests = nil
		ops.result = semdriver.OperationResult{Status: test.status, Delivery: operation.DeliveryNotSent, Reason: test.reason}
		if _, err := ServeControl(node, "b", nil, true, owner); err != nil {
			t.Fatal(err)
		}
		if got := peer.write(t, command); got.ErrorNumber != 7 || !strings.Contains(got.String(), test.reason) || len(ops.requests) != 1 {
			t.Fatalf("scoped refusal result %+v, scoped requests %d", got, len(ops.requests))
		}
	}
	owner.Resource = "resource:other"
	ops.requests = nil
	if _, err := ServeControl(node, "b", nil, true, owner); err != nil {
		t.Fatal(err)
	}
	if got := peer.write(t, command); got.ErrorNumber != 7 || !strings.Contains(got.String(), "capability instance") || len(ops.requests) != 0 {
		t.Fatalf("wrong resource result %+v, scoped requests %d", got, len(ops.requests))
	}
}

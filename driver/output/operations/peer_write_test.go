package operations

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestPeerWritePreservesOmittedAndZeroDCDuration(t *testing.T) {
	ref := peerDefinition(packStorage, "storage.operation.set_dc_power")
	dc := quantityArgument("storage.setpoint.dc_power", -146, unitWatt)
	inactive := booleanArgument("storage.setpoint.active", false)
	zero := quantityArgument("storage.setpoint.duration", 0, "unit.second")
	const actor, scenario = "CEM", "COB-012"
	t.Run("omitted", func(t *testing.T) {
		requirePeerACK(t, ref, []semreg.TypedField{dc, inactive}, []semreg.TypedField{inactive, dc}, actor, scenario)
	})
	t.Run("explicit_zero", func(t *testing.T) {
		requirePeerACK(t, ref, []semreg.TypedField{zero, dc, inactive}, []semreg.TypedField{inactive, dc, zero}, actor, scenario)
	})
}

func TestPeerWriteReplyFollowsOwnerOutcome(t *testing.T) {
	writers := []struct {
		ref             semreg.DefinitionRef
		actor, scenario string
		arguments       []semreg.TypedField
	}{
		{
			peerDefinition(packStorage, "storage.operation.set_dc_power"), "CEM", "COB-012",
			[]semreg.TypedField{
				quantityArgument("storage.setpoint.dc_power", -146, unitWatt),
				booleanArgument("storage.setpoint.active", true),
				quantityArgument("storage.setpoint.duration", 30, "unit.second"),
			},
		},
		{
			peerDefinition(packStorage, "storage.operation.set_charge_limit"), "CEM", "COB-022",
			[]semreg.TypedField{quantityArgument("storage.limit.charge_power", 151, unitWatt)},
		},
		{
			definitionRef(packThermal, "thermal.room.operation_set_temperature"), "HVACController", "CRHT-sc1",
			[]semreg.TypedField{quantityArgument("thermal.room.setpoint_temperature_setpoint", 294, "unit.kelvin")},
		},
	}
	cases := []struct {
		result RouteResult
		reply  Reply
		report Report
	}{
		{RouteResultAccepted, ReplyACK, ReportAccepted},
		{RouteResultProtocolAck, ReplyACK, ReportAccepted},
		{RouteResultReadbackConfirmed, ReplyACK, ReportApplied},
		{RouteResultFailed, ReplyNACK, ReportRejected},
		{RouteResultUnknown, ReplyNACK, ReportUnknown},
	}
	for _, writer := range writers {
		for _, tc := range cases {
			t.Run(string(writer.ref.ID)+"/"+string(tc.result), func(t *testing.T) {
				fixture := newPeerRoute(writer.ref)
				fixture.ops.status = string(tc.result)
				outcome, err := fixture.invoke(writer.ref, writer.arguments, writer.actor, writer.scenario)
				if err != nil || outcome.Result != tc.result || outcome.Report != tc.report || outcome.Reply != tc.reply {
					t.Fatalf("outcome %+v, error %v", outcome, err)
				}
				if calls := fixture.ops.count(); calls != 1 {
					t.Fatalf("owner calls %d, want 1", calls)
				}
			})
		}
	}
}

func TestPeerWriteGeneralLimitScenarios(t *testing.T) {
	for _, limit := range []struct {
		operation, element string
		scenarios          []string
	}{
		{"set_charge_limit", "storage.limit.charge_power", []string{"COB-022", "COB-024"}},
		{"set_discharge_limit", "storage.limit.discharge_power", []string{"COB-023", "COB-025"}},
	} {
		ref := peerDefinition(packStorage, "storage.operation."+limit.operation)
		args := []semreg.TypedField{quantityArgument(limit.element, 151, unitWatt)}
		for _, scenario := range []string{"COB-021", "COB-022", "COB-023", "COB-024", "COB-025", ""} {
			t.Run(limit.operation+"/"+scenario, func(t *testing.T) {
				if slices.Contains(limit.scenarios, scenario) {
					requirePeerACK(t, ref, args, args, "CEM", scenario)
					return
				}
				fixture := newPeerRoute(ref)
				outcome, err := fixture.invoke(ref, args, "CEM", scenario)
				if err != nil || outcome.Result != RouteResultUnknown || outcome.Reason != reasonPeerScenario || outcome.Reply != ReplyNACK {
					t.Fatalf("outcome %+v, error %v", outcome, err)
				}
				fixture.requireNoOwner(t)
			})
		}
	}
}

func TestPeerWriteHeatPumpLimit(t *testing.T) {
	ref := definitionRef("helianthus.pack.energy_management", "energy.operation.set_consumption_limit")
	power := quantityArgument("energy.limit.consumption_active_power", 3219, unitWatt)
	active := booleanArgument("energy.limit.consumption_active", false)
	zero := quantityArgument("energy.limit.consumption_duration", 0, "unit.second")
	args := []semreg.TypedField{zero, power, active}
	requirePeerACK(t, ref, args, []semreg.TypedField{active, power, zero}, "EnergyGuard", "LPC-sc1")

	for _, tc := range []struct {
		name   string
		change func(*semreg.DefinitionRef)
	}{
		{"operation ID", func(ref *semreg.DefinitionRef) { ref.ID = "energy.operation.set_consumption_failsafe" }},
		{"operation version", func(ref *semreg.DefinitionRef) { ref.Version = "2.0.0" }},
		{"pack ID", func(ref *semreg.DefinitionRef) { ref.Pack.ID = "helianthus.pack.evse" }},
		{"pack version", func(ref *semreg.DefinitionRef) { ref.Pack.Version = "2.0.0" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requested := ref
			tc.change(&requested)
			fixture := newPeerRoute(ref)
			outcome, err := fixture.invoke(requested, args, "EnergyGuard", "LPC-sc1")
			if err != nil || outcome.Result != RouteResultUnknown || outcome.Reason != reasonCapability || outcome.Reply != ReplyNACK {
				t.Fatalf("outcome %+v, error %v", outcome, err)
			}
			fixture.requireNoOwner(t)
		})
	}

	for _, tc := range []struct {
		name, actor, scenario, reason string
	}{
		{"actor", "CEM", "LPC-sc1", reasonPeerActor},
		{"scenario", "EnergyGuard", "LPC-sc2", reasonPeerScenario},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPeerRoute(ref)
			outcome, err := fixture.invoke(ref, args, tc.actor, tc.scenario)
			if err != nil || outcome.Result != RouteResultUnknown || outcome.Reason != tc.reason || outcome.Reply != ReplyNACK {
				t.Fatalf("outcome %+v, error %v", outcome, err)
			}
			fixture.requireNoOwner(t)
		})
	}
}

func requirePeerACK(t *testing.T, ref semreg.DefinitionRef, args, want []semreg.TypedField, actor, scenario string) {
	t.Helper()
	fixture := newPeerRoute(ref)
	outcome, err := fixture.invoke(ref, args, actor, scenario)
	if err != nil || outcome.Result != RouteResultAccepted || outcome.Report != ReportAccepted || outcome.Reply != ReplyACK {
		t.Fatalf("outcome %+v, error %v", outcome, err)
	}
	if fixture.ops.count() != 1 {
		t.Fatalf("Invoke calls %d, want 1", fixture.ops.count())
	}
	got := fixture.ops.last()
	if got.Operation != ref || !reflect.DeepEqual(got.Arguments, want) {
		t.Fatalf("request %+v, want operation %+v and arguments %+v", got, ref, want)
	}
}

func peerSymbol(field, symbol string) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(field), Value: semreg.Value{
		Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(field), Token: symbol, Known: true},
	}}
}

func TestPeerWriteRefusesCEMDefaultsAndAutoBeforeOwner(t *testing.T) {
	tests := []struct {
		scenario, operation string
		argument            semreg.TypedField
	}{
		{"COB-032", "set_default_ac_power", quantityArgument("storage.configuration.default_ac_power", -145, unitWatt)},
		{"COB-033", "set_default_dc_power", quantityArgument("storage.configuration.default_dc_power", -146, unitWatt)},
		{"COB-034", "set_default_pcc_power", quantityArgument("storage.configuration.default_pcc_power", -147, unitWatt)},
		{"COB-031", "set_control_mode", peerSymbol("storage.configuration.control_mode", "auto")},
	}
	for _, tt := range tests {
		t.Run(tt.scenario, func(t *testing.T) {
			ref := peerDefinition(packStorage, "storage.operation."+tt.operation)
			fixture := newPeerRoute(ref)
			outcome, err := fixture.invoke(ref, []semreg.TypedField{tt.argument}, "CEM", tt.scenario)
			if err != nil || outcome.Result != RouteResultRefused || outcome.Reason != reasonPeerAccess || outcome.Reply != ReplyNACK {
				t.Fatalf("outcome %+v, error %v", outcome, err)
			}
			fixture.requireNoOwner(t)
		})
	}
}

func TestPeerWriteRejectsMismatchedResourceOrCapability(t *testing.T) {
	ref := definitionRef(packThermal, "thermal.room.operation_set_temperature")
	argument := quantityArgument("thermal.room.setpoint_temperature_setpoint", 294, "unit.kelvin")
	tests := []struct {
		name   string
		change func(*peerRouteFixture)
	}{
		{"different_resource", func(f *peerRouteFixture) { f.resource = "resource:different-room" }},
		{"no_resource", func(f *peerRouteFixture) { f.capture.Snapshot.Services[0].Resource = nil }},
		{"missing_capability", func(f *peerRouteFixture) { f.capture.Snapshot.Capabilities = nil }},
		{"wrong_capability_id", func(f *peerRouteFixture) {
			f.capture.Snapshot.Capabilities[0].Definition.ID = "thermal.capability.set_temperature"
		}},
		{"wrong_capability_pack", func(f *peerRouteFixture) { f.capture.Snapshot.Capabilities[0].Definition.Pack.ID = packStorage }},
		{"wrong_capability_pack_version", func(f *peerRouteFixture) { f.capture.Snapshot.Capabilities[0].Definition.Pack.Version = "2.0.0" }},
		{"wrong_capability_version", func(f *peerRouteFixture) { f.capture.Snapshot.Capabilities[0].Definition.Version = "2.0.0" }},
		{"wrong_service_instance", func(f *peerRouteFixture) {
			f.capture.Snapshot.Capabilities[0].ServiceInstance = "service:different-room"
		}},
		{"unqualified_capability", func(f *peerRouteFixture) { f.capture.Snapshot.Capabilities[0].Qualification = "" }},
		{"unavailable_capability", func(f *peerRouteFixture) { f.capture.Snapshot.Capabilities[0].Availability = "" }},
		{"unqualified_service", func(f *peerRouteFixture) { f.capture.Snapshot.Services[0].Qualification = "" }},
		{"unavailable_service", func(f *peerRouteFixture) { f.capture.Snapshot.Services[0].Availability = "" }},
		{"ambiguous_capability", func(f *peerRouteFixture) {
			second := f.capture.Snapshot.Capabilities[0]
			second.InstanceID = "cap:another-peer"
			f.capture.Snapshot.Capabilities = append(f.capture.Snapshot.Capabilities, second)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newPeerRoute(ref)
			tt.change(&fixture)
			outcome, err := fixture.invoke(ref, []semreg.TypedField{argument}, "HVACController", "CRHT-sc1")
			if err != nil || outcome.Result != RouteResultUnknown || outcome.Reason != reasonCapability || outcome.Reply != ReplyNACK {
				t.Fatalf("outcome %+v, error %v", outcome, err)
			}
			fixture.requireNoOwner(t)
		})
	}
}

func TestPeerWriteRejectsMismatchedOperation(t *testing.T) {
	ref := definitionRef(packThermal, "thermal.room.operation_set_temperature")
	argument := quantityArgument("thermal.room.setpoint_temperature_setpoint", 294, "unit.kelvin")
	for _, requested := range []semreg.DefinitionRef{
		definitionRef(packThermal, "thermal.operation.set_temperature"),
		definitionRef(packStorage, string(ref.ID)),
		{ID: ref.ID, Version: ref.Version, Pack: semreg.PackRef{ID: ref.Pack.ID, Version: "2.0.0"}},
		{ID: ref.ID, Version: "2.0.0", Pack: ref.Pack},
	} {
		fixture := newPeerRoute(ref)
		outcome, err := fixture.invoke(requested, []semreg.TypedField{argument}, "HVACController", "CRHT-sc1")
		if err != nil || outcome.Result != RouteResultUnknown || outcome.Reason != reasonCapability || outcome.Reply != ReplyNACK {
			t.Fatalf("operation %+v, outcome %+v, error %v", requested, outcome, err)
		}
		fixture.requireNoOwner(t)
	}
}

func (f peerRouteFixture) requireNoOwner(t *testing.T) {
	t.Helper()
	if f.ops.count() != 0 {
		t.Fatalf("Invoke calls %d, want 0", f.ops.count())
	}
}

func TestPeerWriteRejectsUnadmittedCOBOriginAndArguments(t *testing.T) {
	ref := peerDefinition(packStorage, "storage.operation.set_dc_power")
	dc := quantityArgument("storage.setpoint.dc_power", -146, unitWatt)
	active := booleanArgument("storage.setpoint.active", true)
	tests := []struct {
		name, reason, actor, scenario string
		args                          []semreg.TypedField
		result                        RouteResult
	}{
		{"actor", reasonPeerActor, "Inverter", "COB-012", []semreg.TypedField{dc, active}, RouteResultUnknown},
		{"scenario", reasonPeerScenario, "CEM", "COB-011", []semreg.TypedField{dc, active}, RouteResultUnknown},
		{"missing_active", reasonArguments, "CEM", "COB-012", []semreg.TypedField{dc}, RouteResultRefused},
		{"duplicate_active", reasonArguments, "CEM", "COB-012", []semreg.TypedField{dc, active, booleanArgument("storage.setpoint.active", false)}, RouteResultRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newPeerRoute(ref)
			outcome, err := fixture.invoke(ref, tt.args, tt.actor, tt.scenario)
			if err != nil || outcome.Result != tt.result || outcome.Reason != tt.reason || outcome.Reply != ReplyNACK {
				t.Fatalf("outcome %+v, error %v", outcome, err)
			}
			fixture.requireNoOwner(t)
		})
	}
}

type peerRouteFixture struct {
	capture  Capture
	ops      *recordingOps
	resource semreg.ResourceID
}

func newPeerRoute(ref semreg.DefinitionRef) peerRouteFixture {
	resource := semreg.ResourceID("resource:peer")
	var capability semreg.DefinitionID
	switch ref.ID {
	case "storage.operation.set_dc_power":
		capability = "storage.capability.set_dc_power"
	case "storage.operation.set_charge_limit":
		capability = "storage.capability.set_charge_limit"
	case "storage.operation.set_discharge_limit":
		capability = "storage.capability.set_discharge_limit"
	case "storage.operation.set_default_ac_power":
		capability = "storage.capability.set_default_ac_power"
	case "storage.operation.set_default_dc_power":
		capability = "storage.capability.set_default_dc_power"
	case "storage.operation.set_default_pcc_power":
		capability = "storage.capability.set_default_pcc_power"
	case "storage.operation.set_control_mode":
		capability = "storage.capability.set_control_mode"
	case "thermal.room.operation_set_temperature":
		capability = "thermal.room.capability_set_temperature"
	case "energy.operation.set_consumption_limit":
		capability = "energy.capability.set_consumption_limit"
	}

	snapshot := semreg.Snapshot{
		Services: []semreg.ServiceInstance{{
			InstanceID: "service:peer", Resource: &resource,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		}},
		Capabilities: []semreg.CapabilityInstance{{
			InstanceID: "cap:peer", AssetID: "asset:peer", BindingID: "binding:peer", ServiceInstance: "service:peer",
			Definition:    semreg.DefinitionRef{Pack: ref.Pack, Version: ref.Version, ID: capability},
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		}},
	}
	return peerRouteFixture{capture: measureCapture(snapshot, "1000"), ops: &recordingOps{}, resource: resource}
}

func (f peerRouteFixture) invoke(ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string) (Outcome, error) {
	return NewRelay().PeerWrite(context.Background(), f.ops, f.capture, ref, args, string(f.resource), Budget{Timeout: 2 * time.Second}, actor, scenario)
}

func TestEVPeerWriteKeepsActorAndScenarioSeparate(t *testing.T) {
	for _, row := range []struct {
		operation, actor, scenario, wrongActor string
	}{
		{"set_allocated_current_phase", "EnergyGuard", "OPEV-003", "EnergyBroker"},
		{"set_recommended_current_phase", "CEM", "OSCEV-003", "EnergyGuard"},
		{"change_vehicle_power_curve", "EnergyGuard", "CEVC-sc2", "EnergyBroker"},
		{"change_vehicle_tariff_description", "EnergyBroker", "CEVC-sc3", "EnergyGuard"},
		{"change_vehicle_incentives", "EnergyBroker", "CEVC-sc3", "EnergyGuard"},
	} {
		ref := peerDefinition(packEVSE, "evse.operation."+row.operation)
		if capability, _, stop := peerCapability(ref, nil, []string{row.actor, row.scenario}); stop ||
			capability != "evse.capability."+row.operation {
			t.Errorf("%s did not select its setting capability: %q", row.operation, capability)
		}
		for _, refused := range []struct{ actor, scenario, reason string }{
			{row.wrongActor, row.scenario, reasonPeerActor}, {row.actor, "unknown", reasonPeerScenario},
		} {
			fixture := newPeerRoute(ref)
			fixture.capture.Snapshot.Capabilities[0].Definition.ID = semreg.DefinitionID("evse.capability." + row.operation)
			outcome, err := fixture.invoke(ref, []semreg.TypedField{}, refused.actor, refused.scenario)
			if err != nil || outcome.Reason != refused.reason || outcome.Reply != ReplyNACK {
				t.Errorf("%s refusal %+v %v, want %s", row.operation, outcome, err, refused.reason)
			}
			fixture.requireNoOwner(t)
		}
	}
}

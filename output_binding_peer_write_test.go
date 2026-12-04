package eebusruntime

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type peerOwner struct {
	call.IntentOwner
	drafts []call.Draft
	caller call.Caller
}

func (o *peerOwner) Complete(ctx context.Context, draft call.Draft) (operation.Intent, error) {
	o.drafts = append(o.drafts, draft)
	o.caller, _ = call.CallerFrom(ctx)
	return o.IntentOwner.Complete(ctx, draft)
}

type peerRouterFixture struct {
	capture  operations.Capture
	ops      *call.Scoped
	owner    *peerOwner
	exec     *routerExec
	resource semreg.ResourceID
}

func newPeerRouter(t *testing.T, ref semreg.DefinitionRef, primary semreg.TypedField, register bool) peerRouterFixture {
	t.Helper()
	op, field, validator := peerMetadata(t, ref)
	if op.Argument.ID != primary.ID {
		t.Fatalf("operation %s primary field %s, expected %s", ref.ID, op.Argument.ID, primary.ID)
	}
	const (
		asset      = "asset:peer"
		binding    = "binding:peer"
		source     = "source:peer"
		epoch      = "epoch:peer"
		generation = "4"
		serviceID  = "service:peer"
		capID      = "cap:peer"
	)
	resource := semreg.ResourceID("resource:peer")
	catalog := routerCatalog(t)
	kind, ok := catalog.ServiceSubjectKind(op.Service)
	if !ok {
		t.Fatalf("service %s has no resource kind", op.Service.ID)
	}
	class, ok := catalog.ResourceKindClass(kind)
	if !ok {
		t.Fatalf("resource kind %s has no anchor class", kind)
	}
	equipment := class != semreg.AnchorComponent && class != semreg.AnchorEpisode
	record := routerResource(string(resource), string(kind), "peer", "resource:peer-parent", equipment)
	record.Anchor.Class = class
	batch := routerBatch(asset, source, epoch, generation, "1", "0")
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(source, epoch)}
	batch.BindingUpserts = []semreg.NativeBinding{routerBinding(asset, binding, source, epoch, generation)}
	batch.ResourceUpserts = []semreg.Resource{record}
	batch.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: asset, BindingID: binding, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{routerEvidence("peer-link")}, Revision: "1", Resource: &resource,
	}}
	batch.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: serviceID, AssetID: asset, Definition: op.Service, BindingID: binding, SourceEpochID: epoch,
		DriverGeneration: generation, Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &resource,
	}}
	batch.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: capID, AssetID: asset, Definition: op.Capability, ServiceInstance: serviceID, BindingID: binding, SourceEpochID: epoch,
		DriverGeneration: generation, Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Revision: "1", Constraints: []semreg.TypedField{primary}, ActivationEvidence: []semreg.EvidenceRef{routerEvidence("peer-activation")},
	}}
	switch primary.ID {
	case "thermal.room.mode_zone", "thermal.room.mode_zone_cooling", "thermal.mode.dhw":
		choices := primary.ID + "_supported"
		token := strings.TrimPrefix(primary.Value.Symbol.Token, string(primary.ID)+".")
		selected := semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{{Namespace: choices, Token: token, Known: true}}}
		batch.CapabilityUpserts[0].Constraints = []semreg.TypedField{{ID: choices, Value: selected}}
		observed := routerMeasuredFact("candidate:peer-mode-choices", string(choices), string(field.Dimension.ID), string(resource),
			"1", "unit.watt", binding, source, epoch, generation)
		observed.Key.PackID = ref.Pack.ID
		observed.Value = &selected
		batch.FactUpserts = []semreg.FactCandidate{observed}
	}
	publication, err := semreg.NewGraphPublicationKernel(asset, catalog, validator)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := routerApply(t, publication, batch)
	node := semdriver.NodeRef{Bridge: "bridge:peer", ID: resource}
	resourceText := string(resource)
	element := semdriver.Element{Subject: node, Key: semreg.FactKey{
		PackID: ref.Pack.ID, PackVersion: ref.Pack.Version, FactID: primary.ID,
		Dimensions: []semreg.Dimension{{ID: field.Dimension.ID, Value: semreg.Value{Kind: semreg.ValueText, Text: &resourceText}}},
	}}
	route := semdriver.SettingRoute{
		For: element, Operation: ref, Owner: semdriver.SourceRef{For: element, Producer: node, PathKey: "peer-setting"},
		Route: operation.Route{CapabilityInstance: capID, ServiceInstance: serviceID, BindingID: binding, SourceID: source, SourceEpochID: epoch, DriverGeneration: generation},
	}
	if ref.ID == "thermal.room.operation_set_temperature" {
		route.Limits = &semdriver.ValueLimits{
			Min:      &semreg.Quantity{Number: routerDecimal("288"), Unit: "unit.kelvin"},
			Max:      &semreg.Quantity{Number: routerDecimal("303"), Unit: "unit.kelvin"},
			Origin:   semdriver.LimitDeviceQuery,
			Evidence: []semreg.EvidenceRef{routerEvidence("peer-room-setting-limits")},
		}
	}
	owner := &peerOwner{IntentOwner: call.NewIntentOwner("runtime:peer")}
	cut := semdriver.SemanticCut{Ref: graph.CutRef{CutID: routerEvidence("peer-cut").Digest}, Snapshots: []semreg.Snapshot{snapshot}, SettingRoutes: []semdriver.SettingRoute{route}}
	router, err := call.NewRouter(call.Config{Capture: &routerCapture{cuts: map[string]semdriver.SemanticCut{asset: cut}}, Owner: owner, Now: func() time.Time { return time.Unix(1_700_000_001, 0).UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	scoped := router.ScopeOf(call.Scope{Instance: "session:peer", Generation: 4, Producer: node})
	exec := &routerExec{}
	if register {
		unregister, err := scoped.RegisterExecutor(route, exec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(unregister)
	}
	return peerRouterFixture{capture: routerMeasure(snapshot), ops: scoped, owner: owner, exec: exec, resource: resource}
}

func peerMetadata(t *testing.T, ref semreg.DefinitionRef) (semreg.OperationMetadata, semreg.FieldMetadata, semreg.PackValidator) {
	t.Helper()
	for _, pack := range graph.AcceptedPackMetadata() {
		if pack.Metadata.Pack != ref.Pack {
			continue
		}
		for _, op := range pack.Metadata.Operations {
			if op.Ref != ref {
				continue
			}
			for _, field := range pack.Metadata.Fields {
				if field.Ref == op.Argument {
					return op, field, pack.Validator
				}
			}
		}
	}
	t.Fatalf("missing operation metadata for %+v", ref)
	return semreg.OperationMetadata{}, semreg.FieldMetadata{}, nil
}

func (f peerRouterFixture) invoke(ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string) (operations.Outcome, error) {
	ctx := call.WithCaller(context.Background(), call.Caller{Output: &call.OutputIdentity{DriverID: "eebus.output"}})
	return operations.NewRelay().PeerWrite(ctx, f.ops, f.capture, ref, args, string(f.resource), operations.Budget{Timeout: 2 * time.Second}, actor, scenario)
}

func (f peerRouterFixture) requireDispatch(t *testing.T, ref semreg.DefinitionRef, arguments []semreg.TypedField) {
	t.Helper()
	if f.exec.count() != 1 || len(f.owner.drafts) != 1 {
		t.Fatalf("dispatches %d, owner calls %d", f.exec.count(), len(f.owner.drafts))
	}
	capability := f.capture.Snapshot.Capabilities[0]
	want := semdriver.OperationRequest{
		AssetID: capability.AssetID, BindingID: capability.BindingID, CapabilityInstanceID: capability.InstanceID,
		Operation: ref, Arguments: arguments, ExpectedSemanticRevision: f.capture.Snapshot.Revisions.Semantic,
		ExpectedCapabilityRevision: f.capture.Snapshot.Revisions.Capabilities, ExpectedCapabilityInstanceRevision: capability.Revision,
		ExpectedSourceEpochID: capability.SourceEpochID, ExpectedDriverGeneration: capability.DriverGeneration,
		Preconditions: []operation.Precondition{}, Timeout: 2 * time.Second,
	}
	draft := f.owner.drafts[0]
	if draft.Resource != f.resource || draft.CallBound || !reflect.DeepEqual(draft.Request, want) {
		t.Fatalf("owner draft %+v, expected %s and request %+v", draft, f.resource, want)
	}
	if got := f.exec.last().Request; !reflect.DeepEqual(got, want) {
		t.Fatalf("dispatch request %+v, expected %+v", got, want)
	}
	if f.owner.caller.Output == nil || f.owner.caller.Output.DriverID != "eebus.output" {
		t.Fatalf("caller %+v", f.owner.caller)
	}
}

func TestPeerWriteDispatchesAdmittedCOBOperations(t *testing.T) {
	active := routerBoolean("storage.setpoint.active", true)
	duration := routerQuantity("storage.setpoint.duration", "47", "unit.second")
	ac := routerQuantity("storage.setpoint.ac_power", "-145", "unit.watt")
	dc := routerQuantity("storage.setpoint.dc_power", "-146", "unit.watt")
	pcc := routerQuantity("storage.setpoint.pcc_power", "-147", "unit.watt")
	power := peerSymbol("storage.configuration.control_mode", "power")
	pccMode := peerSymbol("storage.configuration.control_mode", "pcc")
	tests := []struct {
		scenario, operation string
		primary             semreg.TypedField
		ordered             []semreg.TypedField
	}{
		{"COB-011", "set_ac_power", ac, []semreg.TypedField{ac, active, duration}},
		{"COB-012", "set_dc_power", dc, []semreg.TypedField{active, dc, duration}},
		{"COB-021", "set_pcc_power", pcc, []semreg.TypedField{active, duration, pcc}},
		{"COB-022", "set_ac_charge_power_limit", routerQuantity("storage.limit.ac_charge_power", "145", "unit.watt"), nil},
		{"COB-023", "set_ac_discharge_power_limit", routerQuantity("storage.limit.ac_discharge_power", "146", "unit.watt"), nil},
		{"COB-024", "set_dc_charge_power_limit", routerQuantity("storage.limit.dc_charge_power", "147", "unit.watt"), nil},
		{"COB-025", "set_dc_discharge_power_limit", routerQuantity("storage.limit.dc_discharge_power", "148", "unit.watt"), nil},
		{"COB-031", "set_control_mode", power, nil},
		{"COB-031", "set_control_mode", pccMode, nil},
		{"COB-041", "set_failsafe_ac_power", routerQuantity("storage.configuration.failsafe_ac_power", "-145", "unit.watt"), nil},
		{"COB-042", "set_failsafe_dc_power", routerQuantity("storage.configuration.failsafe_dc_power", "-146", "unit.watt"), nil},
		{"COB-043", "set_failsafe_pcc_power", routerQuantity("storage.configuration.failsafe_pcc_power", "-147", "unit.watt"), nil},
		{"COB-044", "set_failsafe_duration_minimum", routerQuantity("storage.configuration.failsafe_duration_minimum", "7201", "unit.second"), nil},
		{"COB-022", "set_charge_limit", routerQuantity("storage.limit.charge_power", "151", "unit.watt"), nil},
		{"COB-023", "set_discharge_limit", routerQuantity("storage.limit.discharge_power", "152", "unit.watt"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.scenario+"/"+tt.operation, func(t *testing.T) {
			ref := storagePeerRef("storage.operation." + tt.operation)
			want := tt.ordered
			if want == nil {
				want = []semreg.TypedField{tt.primary}
			}
			args := append([]semreg.TypedField(nil), want...)
			slices.Reverse(args)
			requirePeerACK(t, ref, tt.primary, args, want, "CEM", tt.scenario)
		})
	}
}

func TestPeerWriteDispatchesExactHVACWriters(t *testing.T) {
	tests := []struct {
		scenario, operation string
		argument            semreg.TypedField
	}{
		{"CRHT-sc1", "thermal.room.operation_set_temperature", routerQuantity("thermal.room.setpoint_temperature_setpoint", "294", "unit.kelvin")},
		{"CRCT-sc1", "thermal.room.operation_set_occupied_cooling", routerQuantity("thermal.room.setpoint_occupied_cooling", "298", "unit.kelvin")},
		{"CRHSF-sc1", "thermal.room.operation_set_zone_mode", peerSymbol("thermal.room.mode_zone", "thermal.room.mode_zone.eco")},
		{"CRCSF-sc1", "thermal.room.operation_set_zone_cooling_mode", peerSymbol("thermal.room.mode_zone_cooling", "thermal.room.mode_zone_cooling.off")},
		{"CDT-sc1", "thermal.operation.set_dhw_temperature", routerQuantity("thermal.setpoint.dhw_temperature_setpoint", "323", "unit.kelvin")},
		{"CDSF-sc1", "thermal.operation.set_dhw_mode", peerSymbol("thermal.mode.dhw", "thermal.mode.dhw.auto")},
	}
	for _, tt := range tests {
		t.Run(tt.scenario+"/"+tt.operation, func(t *testing.T) {
			args := []semreg.TypedField{tt.argument}
			requirePeerACK(t, routerRef("helianthus.pack.thermal", tt.operation), tt.argument, args, args, "HVACController", tt.scenario)
		})
	}
}

func TestPeerWriteMissingExecutorReturnsNotSent(t *testing.T) {
	ref := storagePeerRef("storage.operation.set_charge_limit")
	argument := routerQuantity("storage.limit.charge_power", "151", "unit.watt")
	fixture := newPeerRouter(t, ref, argument, false)
	outcome, err := fixture.invoke(ref, []semreg.TypedField{argument}, "CEM", "COB-022")
	if err != nil || outcome.Result != operations.RouteResultFailed || outcome.Report != operations.ReportRejected || outcome.KernelOutcome != operation.OutcomeRejected ||
		outcome.Delivery != operation.DeliveryNotSent || outcome.Sent || outcome.Reply != operations.ReplyNACK || outcome.Reason != "semantic.operation.reason.executor_missing" {
		t.Fatalf("outcome %+v, error %v", outcome, err)
	}
	if len(fixture.owner.drafts) != 1 || fixture.exec.count() != 0 {
		t.Fatalf("owner calls %d, dispatches %d", len(fixture.owner.drafts), fixture.exec.count())
	}
}

func requirePeerACK(t *testing.T, ref semreg.DefinitionRef, primary semreg.TypedField, args, want []semreg.TypedField, actor, scenario string) {
	t.Helper()
	fixture := newPeerRouter(t, ref, primary, true)
	outcome, err := fixture.invoke(ref, args, actor, scenario)
	if err != nil || outcome.Result != operations.RouteResultProtocolAck || outcome.Report != operations.ReportAccepted || outcome.Reply != operations.ReplyACK || outcome.Delivery != operation.DeliverySent {
		t.Fatalf("outcome %+v, error %v", outcome, err)
	}
	fixture.requireDispatch(t, ref, want)
}

func peerSymbol(field, symbol string) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(field), Value: semreg.Value{
		Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(field), Token: symbol, Known: true},
	}}
}

func storagePeerRef(id string) semreg.DefinitionRef {
	const version = "1.1.0"
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: version},
		ID:   semreg.DefinitionID(id), Version: version,
	}
}

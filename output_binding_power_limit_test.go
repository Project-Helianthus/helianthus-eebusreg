package eebusruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
)

type routerPlant struct {
	snapshot   semreg.Snapshot
	asset      string
	binding    string
	source     string
	epoch      string
	generation string
	service    string
	capability string
	resource   string
	pack       string
	operation  string
	argument   string
	dimension  string
}

func TestOutputBindingPowerLimitRouter(t *testing.T) {
	evsePlant := publishRouterEVSE(t, "1")
	sun := publishRouterPV(t, "asset:site:sun", "binding:sun:01", "source-epoch:sun:01", "1")
	dongle := publishRouterPV(t, "asset:site:dongle", "binding:dongle:01", "source-epoch:dongle:01", "1")
	capture := &routerCapture{cuts: map[string]semdriver.SemanticCut{
		evsePlant.asset: routerCut(evsePlant),
		sun.asset:       routerCut(sun),
		dongle.asset:    routerCut(dongle),
	}}
	router, err := call.NewRouter(call.Config{Capture: capture, Owner: call.NewIntentOwner("runtime:power-limit"), Now: func() time.Time {
		return time.Unix(1_700_000_000, 0).UTC()
	}})
	if err != nil {
		t.Fatal(err)
	}
	evseExec := &routerExec{}
	sunExec := &routerExec{}
	dongleExec := &routerExec{}
	scope := call.Scope{Instance: "session:power-limit", Generation: 1, Producer: routerNode(evsePlant.resource)}
	removeEVSE, err := router.ScopeOf(scope).RegisterExecutor(routerRoute(evsePlant), evseExec)
	if err != nil {
		t.Fatal(err)
	}
	sunScope := scope
	sunScope.Producer = routerNode(sun.resource)
	if _, err := router.ScopeOf(sunScope).RegisterExecutor(routerRoute(sun), sunExec); err != nil {
		t.Fatal(err)
	}
	dongleScope := scope
	dongleScope.Producer = routerNode(dongle.resource)
	if _, err := router.ScopeOf(dongleScope).RegisterExecutor(routerRoute(dongle), dongleExec); err != nil {
		t.Fatal(err)
	}
	ops := router.ScopeOf(scope)
	outcome, err := operations.NewRelay().Consumption(context.Background(), ops, routerMeasure(evsePlant.snapshot), "resource:evse:01", 11000, false, operations.Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Result != operations.RouteResultProtocolAck || outcome.Report != operations.ReportAccepted || !outcome.Sent {
		t.Fatalf("consumption outcome %+v", outcome)
	}
	if evseExec.count() != 1 || !routerAmperes(evseExec.last(), "15") {
		t.Fatalf("evse dispatch %+v calls %d", evseExec.last().Request.Arguments, evseExec.count())
	}
	released, err := operations.NewRelay().Consumption(context.Background(), ops, routerMeasure(evsePlant.snapshot), "resource:evse:01", 0, true, operations.Budget{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if released.Result != operations.RouteResultProtocolAck || released.Report == operations.ReportApplied || !routerRelease(evseExec.last(), "evse.limit.allocated_current") {
		t.Fatalf("release %+v dispatch %+v", released, evseExec.last().Request.Arguments)
	}
	for _, plant := range []routerPlant{sun, dongle} {
		before := sunExec.count() + dongleExec.count()
		produced, err := operations.NewRelay().Production(context.Background(), router.ScopeOf(call.Scope{Instance: "session:power-limit", Generation: 1, Producer: routerNode(plant.resource)}), routerMeasure(plant.snapshot), plant.resource, -5000, true, false, operations.Budget{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if produced.Result != operations.RouteResultProtocolAck || produced.Report != operations.ReportAccepted {
			t.Fatalf("production %+v", produced)
		}
		exec := sunExec
		if plant.asset == dongle.asset {
			exec = dongleExec
		}
		if exec.count() != 1 || !routerWatts(exec.last(), 5000) {
			t.Fatalf("%s watts %+v", plant.asset, exec.last().Request.Arguments)
		}
		if sunExec.count()+dongleExec.count() != before+1 {
			t.Fatal("production reached both executors")
		}
		limitRelease, err := operations.NewRelay().Production(context.Background(), router.ScopeOf(call.Scope{Instance: "session:power-limit", Generation: 1, Producer: routerNode(plant.resource)}), routerMeasure(plant.snapshot), plant.resource, 0, false, true, operations.Budget{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if limitRelease.Result != operations.RouteResultProtocolAck || limitRelease.Report == operations.ReportApplied || !routerRelease(exec.last(), "pv.limit.active_power") {
			t.Fatalf("production release %+v %+v", limitRelease, exec.last().Request.Arguments)
		}
	}
	positive, err := operations.NewRelay().Production(context.Background(), ops, routerMeasure(sun.snapshot), sun.resource, 1, true, false, operations.Budget{})
	if err != nil || positive.Reason != "wire-sign" || sunExec.count() != 2 {
		t.Fatalf("positive %+v calls %d err %v", positive, sunExec.count(), err)
	}
	request := evseExec.last().Request
	request.Arguments = []semreg.TypedField{routerBoolean("evse.limit.allocated_current", true)}
	refused, err := ops.Invoke(context.Background(), request)
	if err != nil || refused.Reason != call.ReasonReleaseTrue || evseExec.count() != 2 {
		t.Fatalf("true %+v calls %d", refused, evseExec.count())
	}
	request.Arguments = []semreg.TypedField{
		routerBoolean("evse.limit.allocated_current", false),
		{ID: "evse.limit.other", Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "1"}, Unit: "unit.ampere"}}},
	}
	mixed, err := ops.Invoke(context.Background(), request)
	if err != nil || mixed.Reason != call.ReasonMixedRelease || evseExec.count() != 2 {
		t.Fatalf("mixed %+v calls %d", mixed, evseExec.count())
	}
	missing := evseExec.last().Request
	missing.BindingID = "binding:missing:01"
	absent, err := ops.Invoke(context.Background(), missing)
	if err != nil || absent.Reason != call.ReasonNoRoute || evseExec.count() != 2 {
		t.Fatalf("missing %+v calls %d err %v", absent, evseExec.count(), err)
	}
	later := publishRouterEVSE(t, "2")
	capture.cuts[later.asset] = routerCut(later)
	if _, err := router.ScopeOf(scope).RegisterExecutor(routerRoute(later), evseExec); err == nil {
		t.Fatal("generation 2 reused the generation 1 registration")
	}
	old := publishRouterEVSE(t, "1")
	stale, err := operations.NewRelay().Consumption(context.Background(), ops, routerMeasure(old.snapshot), "resource:evse:01", 11000, false, operations.Budget{Timeout: 5 * time.Second})
	if err != nil || stale.Result == operations.RouteResultProtocolAck || stale.Result == operations.RouteResultAccepted || stale.Result == operations.RouteResultReadbackConfirmed || evseExec.count() != 2 {
		t.Fatalf("stale generation %+v calls %d err %v", stale, evseExec.count(), err)
	}
	removeEVSE()
	if _, err := router.ScopeOf(scope).RegisterExecutor(routerRoute(later), evseExec); err != nil {
		t.Fatal(err)
	}
	next, err := operations.NewRelay().Consumption(context.Background(), ops, routerMeasure(later.snapshot), "resource:evse:01", 11000, false, operations.Budget{Timeout: 5 * time.Second})
	if err != nil || next.Result != operations.RouteResultProtocolAck || evseExec.count() != 3 {
		t.Fatalf("new generation %+v calls %d err %v", next, evseExec.count(), err)
	}
	if evseExec.last().Request.ExpectedDriverGeneration != "2" {
		t.Fatalf("generation %s", evseExec.last().Request.ExpectedDriverGeneration)
	}
}

type routerCapture struct {
	mu   sync.Mutex
	cuts map[string]semdriver.SemanticCut
}

// routedCut is one committed cut. The exported method signature names this alias.
type routedCut = semdriver.SemanticCut

func (c *routerCapture) Capture(_ context.Context, filter semdriver.Filter) (routedCut, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(filter.Assets) != 1 {
		return semdriver.SemanticCut{}, context.Canceled
	}
	cut, ok := c.cuts[string(filter.Assets[0])]
	if !ok {
		return semdriver.SemanticCut{}, context.Canceled
	}
	return cut, nil
}

type routerExec struct {
	mu    sync.Mutex
	calls int
	seen  semdriver.Dispatch
}

func (e *routerExec) Execute(_ context.Context, dispatch semdriver.Dispatch) (semdriver.Completion, error) {
	e.mu.Lock()
	e.calls++
	e.seen = dispatch
	e.mu.Unlock()
	at := semreg.TimePoint{UnixNanoseconds: "1700000001000000000", ClockID: "clock.utc", UncertaintyNS: "0"}
	return semdriver.Completion{
		Outcome: operation.OutcomeAcknowledgedUnverified,
		Dispatch: &operation.DispatchEvidence{
			AttemptID: "attempt:power-limit",
			Started:   semreg.EvaluationContext{EvaluatedAt: at, EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:exec", Nanoseconds: "2"}},
			Completed: &semreg.EvaluationContext{EvaluatedAt: at, EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:exec", Nanoseconds: "3"}},
			Delivery:  operation.DeliverySent, PossibleSideEffect: true, Evidence: []semreg.EvidenceRef{routerEvidence("dispatch")},
		},
		Acknowledgement: &operation.Acknowledgement{State: operation.AckAccepted, At: at, Evidence: []semreg.EvidenceRef{routerEvidence("ack")}},
		OutcomeEvidence: []semreg.EvidenceRef{routerEvidence("outcome")},
	}, nil
}

func (e *routerExec) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func (e *routerExec) last() semdriver.Dispatch {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seen
}

func routerEvidence(label string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte("power-limit-router:" + label))
	return semreg.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + hex.EncodeToString(sum[:])), Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone}
}

func routerDecimal(coefficient string) semreg.Decimal {
	exponent := int32(0)
	for len(coefficient) > 1 && coefficient[len(coefficient)-1] == '0' {
		coefficient = coefficient[:len(coefficient)-1]
		exponent++
	}
	return semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}
}

func routerBoolean(id string, value bool) semreg.TypedField {
	bit := value
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &bit}}
}

func routerMeasure(snapshot semreg.Snapshot) operations.Capture {
	return operations.Capture{Snapshot: snapshot, Context: semreg.EvaluationContext{
		EvaluatedAt:       semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"},
		EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"},
	}}
}

func routerNode(resource string) semdriver.NodeRef {
	return semdriver.NodeRef{Bridge: "bridge:test", ID: semreg.ResourceID(resource)}
}

func routerCut(plant routerPlant) semdriver.SemanticCut {
	sum := sha256.Sum256([]byte("power-limit-cut:" + plant.asset + ":" + plant.generation))
	return semdriver.SemanticCut{
		Ref:           graph.CutRef{CutID: semreg.Digest("sha256:" + hex.EncodeToString(sum[:]))},
		Snapshots:     []semreg.Snapshot{plant.snapshot},
		SettingRoutes: []semdriver.SettingRoute{routerRoute(plant)},
	}
}

func routerRoute(plant routerPlant) semdriver.SettingRoute {
	text := plant.resource
	key := semreg.FactKey{PackID: semreg.DefinitionID(plant.pack), PackVersion: "1.0.0", FactID: semreg.DefinitionID(plant.argument), Dimensions: []semreg.Dimension{{
		ID: semreg.DefinitionID(plant.dimension), Value: semreg.Value{Kind: semreg.ValueText, Text: &text},
	}}}
	element := semdriver.Element{Subject: routerNode(plant.resource), Key: key}
	return semdriver.SettingRoute{
		For: element, Operation: semreg.DefinitionRef{Pack: semreg.PackRef{ID: semreg.DefinitionID(plant.pack), Version: "1.0.0"}, ID: semreg.DefinitionID(plant.operation), Version: "1.0.0"},
		Owner: semdriver.SourceRef{For: element, Producer: routerNode(plant.resource), PathKey: "configuration"},
		Route: operation.Route{CapabilityInstance: semreg.CapabilityInstanceID(plant.capability), ServiceInstance: semreg.ServiceInstanceID(plant.service), BindingID: semreg.NativeBindingID(plant.binding), SourceID: semreg.SourceID(plant.source), SourceEpochID: semreg.SourceEpochID(plant.epoch), DriverGeneration: semreg.Uint64(plant.generation)},
	}
}

func routerAmperes(dispatch semdriver.Dispatch, coefficient string) bool {
	argument := dispatch.Request.Arguments
	return len(argument) == 1 && argument[0].Value.Quantity != nil && argument[0].Value.Quantity.Number.Coefficient == coefficient && argument[0].Value.Quantity.Number.Exponent10 == 0
}

func routerWatts(dispatch semdriver.Dispatch, whole int64) bool {
	argument := dispatch.Request.Arguments
	if len(argument) != 1 || argument[0].Value.Quantity == nil {
		return false
	}
	number := argument[0].Value.Quantity.Number
	if whole == 5000 {
		return number.Coefficient == "5" && number.Exponent10 == 3
	}
	return false
}

func routerRelease(dispatch semdriver.Dispatch, id string) bool {
	argument := dispatch.Request.Arguments
	return len(argument) == 1 && string(argument[0].ID) == id && argument[0].Value.Boolean != nil && !*argument[0].Value.Boolean && argument[0].Value.Quantity == nil
}

func publishRouterEVSE(t *testing.T, generation string) routerPlant {
	t.Helper()
	const (
		asset        = "asset:site:01"
		evseID       = "resource:evse:01"
		connector    = "resource:connector:01"
		binding      = "binding:driver:01"
		driverSource = "source:driver:01"
		driverEpoch  = "source-epoch:driver:01"
		configSource = "source:configuration:01"
		configEpoch  = "source-epoch:configuration:01"
		serviceID    = "service:connector:01"
		capabilityID = "cap:connector:01"
		packID       = "helianthus.pack.evse"
	)
	kernel, err := semreg.NewGraphPublicationKernel(asset, routerCatalog(t), evse.New())
	if err != nil {
		t.Fatal(err)
	}
	config := routerBatch(asset, configSource, configEpoch, "1", "1", "0")
	config.SourceUpserts = []semreg.SourceDescriptor{routerSource(configSource, configEpoch)}
	config.ResourceUpserts = routerEVSEResources(asset, evseID, connector)
	config.RelationUpserts = []semreg.RelationInstance{routerConnectorRelation(evseID, connector)}
	snapshot := routerApply(t, kernel, config)
	driver := routerBatch(asset, driverSource, driverEpoch, generation, "1", string(snapshot.Revisions.Semantic))
	driver.SourceUpserts = []semreg.SourceDescriptor{routerSource(driverSource, driverEpoch)}
	driver.BindingUpserts = []semreg.NativeBinding{routerBinding(asset, binding, driverSource, driverEpoch, generation)}
	linked := semreg.ResourceID(evseID)
	driver.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: asset, BindingID: binding, State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{routerEvidence("link-" + binding)}, Revision: "1", Resource: &linked,
	}}
	driver.FactUpserts = routerPhaseFacts(binding, driverSource, driverEpoch, generation)
	driver.RelationUpserts = routerPhaseRelations(connector, binding, driverSource, driverEpoch)
	subject := semreg.ResourceID(connector)
	driver.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: serviceID, AssetID: asset, Definition: routerRef(packID, "evse.service.connector"),
		BindingID: binding, SourceEpochID: driverEpoch, DriverGeneration: semreg.Uint64(generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &subject,
	}}
	driver.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: capabilityID, AssetID: asset, ServiceInstance: serviceID,
		Definition: routerRef(packID, "evse.capability.set_allocated_current"), BindingID: binding,
		SourceEpochID: driverEpoch, DriverGeneration: semreg.Uint64(generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints:        []semreg.TypedField{routerQuantity("evse.limit.allocated_current", "15", "unit.ampere")},
		ActivationEvidence: []semreg.EvidenceRef{routerEvidence("activation-" + capabilityID)}, Revision: "1",
	}}
	snapshot = routerApply(t, kernel, driver)
	return routerPlant{
		snapshot: snapshot, asset: asset, binding: binding, source: driverSource, epoch: driverEpoch, generation: generation,
		service: serviceID, capability: capabilityID, resource: connector, pack: packID,
		operation: "evse.operation.set_allocated_current", argument: "evse.limit.allocated_current", dimension: "evse.dimension.connector",
	}
}

func publishRouterPV(t *testing.T, asset, binding, epoch, generation string) routerPlant {
	t.Helper()
	source := strings.Replace(epoch, "source-epoch:", "source:", 1)
	slug := strings.TrimSuffix(strings.TrimPrefix(binding, "binding:"), ":01")
	resource := "resource:inverter:" + slug
	serviceID := "service:inverter:" + slug
	capabilityID := "cap:inverter:" + slug
	const packID = "helianthus.pack.pv"
	kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(asset), routerCatalog(t), pv.New())
	if err != nil {
		t.Fatal(err)
	}
	batch := routerBatch(asset, source, epoch, generation, "1", "0")
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(source, epoch)}
	batch.ResourceUpserts = []semreg.Resource{routerResource(resource, "resource.inverter", "inverter-"+slug, "", true)}
	batch.BindingUpserts = []semreg.NativeBinding{routerBinding(asset, binding, source, epoch, generation)}
	linked := semreg.ResourceID(resource)
	batch.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: semreg.AssetID(asset), BindingID: semreg.NativeBindingID(binding), State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{routerEvidence("link-" + binding)}, Revision: "1", Resource: &linked,
	}}
	subject := semreg.ResourceID(resource)
	batch.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: semreg.ServiceInstanceID(serviceID), AssetID: semreg.AssetID(asset), Definition: routerRef(packID, "pv.service.inverter"),
		BindingID: semreg.NativeBindingID(binding), SourceEpochID: semreg.SourceEpochID(epoch), DriverGeneration: semreg.Uint64(generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &subject,
	}}
	batch.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: semreg.CapabilityInstanceID(capabilityID), AssetID: semreg.AssetID(asset), ServiceInstance: semreg.ServiceInstanceID(serviceID),
		Definition: routerRef(packID, "pv.capability.set_active_power_limit"), BindingID: semreg.NativeBindingID(binding),
		SourceEpochID: semreg.SourceEpochID(epoch), DriverGeneration: semreg.Uint64(generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints:        []semreg.TypedField{routerQuantity("pv.limit.active_power", "5000", "unit.watt")},
		ActivationEvidence: []semreg.EvidenceRef{routerEvidence("activation-" + capabilityID)}, Revision: "1",
	}}
	return routerPlant{
		snapshot: routerApply(t, kernel, batch), asset: asset, binding: binding, source: source, epoch: epoch, generation: generation,
		service: serviceID, capability: capabilityID, resource: resource, pack: packID,
		operation: "pv.operation.set_active_power_limit", argument: "pv.limit.active_power", dimension: "pv.dimension.inverter",
	}
}

func routerCatalog(t *testing.T) *graph.Catalog {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func routerApply(t *testing.T, kernel *semreg.PublicationKernel, batch semreg.PublicationBatch) semreg.Snapshot {
	t.Helper()
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	snapshot, _, err := kernel.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func routerBatch(asset, source, epoch, generation, sequence, expected string) semreg.PublicationBatch {
	return semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1, BatchID: semreg.BatchID("batch:" + source + ":" + generation + ":" + sequence),
		AssetID: semreg.AssetID(asset), SourceID: semreg.SourceID(source), SourceEpochID: semreg.SourceEpochID(epoch),
		DriverGeneration: semreg.Uint64(generation), Sequence: semreg.Uint64(sequence), ExpectedSemanticRevision: semreg.Uint64(expected),
		ObservedAt:    semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"},
		SourceUpserts: []semreg.SourceDescriptor{}, SourceRetirements: []semreg.SourceEpochID{},
		BindingUpserts: []semreg.NativeBinding{}, IdentityLinkUpserts: []semreg.IdentityLink{},
		FactUpserts: []semreg.FactCandidate{}, FactWithdrawals: []semreg.CandidateID{},
		ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{},
		GenerationFences: []semreg.GenerationFence{},
	}
}

func routerSource(source, epoch string) semreg.SourceDescriptor {
	return semreg.SourceDescriptor{
		SourceID: semreg.SourceID(source), SourceEpochID: semreg.SourceEpochID(epoch),
		ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
		RegistryEvidence: routerEvidence("registry-" + source),
		StartedAt:        semreg.TimePoint{UnixNanoseconds: "1600000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"},
		State:            semreg.SourceCurrent, Revision: "1",
	}
}

func routerBinding(asset, binding, source, epoch, generation string) semreg.NativeBinding {
	return semreg.NativeBinding{
		BindingID: semreg.NativeBindingID(binding), AssetID: semreg.AssetID(asset), SourceID: semreg.SourceID(source), SourceEpochID: semreg.SourceEpochID(epoch),
		DriverGeneration: semreg.Uint64(generation), NativeResource: routerEvidence("native-" + binding), State: semreg.BindingCurrent, Revision: "1",
	}
}

func routerRef(pack, id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: semreg.DefinitionID(pack), Version: "1.0.0"}, ID: semreg.DefinitionID(id), Version: "1.0.0"}
}

func routerQuantity(id, coefficient, unit string) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: routerDecimal(coefficient), Unit: semreg.DefinitionID(unit)}}}
}

func routerEVSEResources(asset, evseID, connector string) []semreg.Resource {
	resources := []semreg.Resource{
		routerResource("resource:station:01", "resource.charging_station", "station-"+asset, "", true),
		routerResource(evseID, "resource.evse", "evse-"+evseID, "resource:station:01", false),
		routerResource(connector, "resource.connector", "connector-"+connector, evseID, false),
		routerResource("resource:phase:a", "resource.phase", "phase-a", evseID, false),
		routerResource("resource:phase:b", "resource.phase", "phase-b", evseID, false),
		routerResource("resource:phase:c", "resource.phase", "phase-c", evseID, false),
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].ResourceID < resources[j].ResourceID })
	return resources
}

func routerResource(id, kind, slot, parent string, equipment bool) semreg.Resource {
	class := semreg.AnchorComponent
	var parentID *semreg.ResourceID
	if equipment {
		class = semreg.AnchorEquipment
	} else {
		value := semreg.ResourceID(parent)
		parentID = &value
	}
	slotValue := slot
	return semreg.Resource{
		ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind),
		Anchor:   semreg.ResourceAnchor{Class: class, Basis: semreg.AnchorOperatorSlot, Parent: parentID, Slot: &slotValue, Evidence: []semreg.EvidenceRef{routerEvidence("anchor-" + slot)}},
		State:    semreg.ResourceCurrent,
		Origin:   semreg.OriginRef{OriginID: semreg.OriginID("origin:operator:" + slot), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{routerEvidence("origin-" + slot)}},
		Revision: "1",
	}
}

func routerConnectorRelation(evseID, connector string) semreg.RelationInstance {
	return semreg.RelationInstance{
		Definition: routerRef("helianthus.pack.evse", "evse.relation.evse_connector"), From: semreg.ResourceID(evseID), To: semreg.ResourceID(connector),
		State: semreg.LinkQualified, BasisClass: semreg.RelationConfiguration, Basis: []semreg.EvidenceRef{routerEvidence("relation-" + connector)},
		Origin:   semreg.OriginRef{OriginID: semreg.OriginID("origin:operator:relation-" + connector), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{routerEvidence("origin-relation-" + connector)}},
		Revision: "1",
	}
}

func routerPhaseRelations(connector, binding, source, epoch string) []semreg.RelationInstance {
	slots := []string{"a", "b", "c"}
	relations := make([]semreg.RelationInstance, 0, len(slots))
	sourceID := semreg.SourceID(source)
	epochID := semreg.SourceEpochID(epoch)
	bindingID := semreg.NativeBindingID(binding)
	for _, slot := range slots {
		phase := "resource:phase:" + slot
		proof := routerEvidence("phase-" + connector + "-" + phase)
		relations = append(relations, semreg.RelationInstance{
			Definition: routerRef("helianthus.pack.evse", "evse.relation.connector_phase"),
			From:       semreg.ResourceID(connector), To: semreg.ResourceID(phase),
			State: semreg.LinkQualified, BasisClass: semreg.RelationGateRule, Basis: []semreg.EvidenceRef{proof},
			Origin: semreg.OriginRef{
				OriginID: semreg.OriginID("origin:phase:" + connector + ":" + phase), Kind: semreg.OriginNativeObservation,
				SourceID: &sourceID, SourceEpochID: &epochID, BindingID: &bindingID, Evidence: []semreg.EvidenceRef{proof},
			},
			Revision: "1",
		})
	}
	return relations
}

func routerPhaseFacts(binding, source, epoch, generation string) []semreg.FactCandidate {
	voltages := []struct{ slot, coefficient string }{{"a", "230"}, {"b", "231"}, {"c", "229"}}
	facts := make([]semreg.FactCandidate, 0, len(voltages)*2)
	for _, phase := range voltages {
		text := "resource:phase:" + phase.slot
		facts = append(facts, routerMeasuredFact("candidate:voltage:"+phase.slot, "evse.ac.voltage", "evse.dimension.phase", text, phase.coefficient, "unit.volt", binding, source, epoch, generation))
		facts = append(facts, routerMeasuredFact("candidate:current:"+phase.slot, "evse.ac.current", "evse.dimension.phase", text, "10", "unit.ampere", binding, source, epoch, generation))
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].CandidateID < facts[j].CandidateID })
	return facts
}

func routerMeasuredFact(id, fact, dimension, text, coefficient, unit, binding, source, epoch, generation string) semreg.FactCandidate {
	bindingID := semreg.NativeBindingID(binding)
	epochID := semreg.SourceEpochID(epoch)
	generationID := semreg.Uint64(generation)
	sourceID := semreg.SourceID(source)
	textValue := text
	return semreg.FactCandidate{
		CandidateID: semreg.CandidateID(id),
		Key: semreg.FactKey{PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: semreg.DefinitionID(fact), Dimensions: []semreg.Dimension{{
			ID: semreg.DefinitionID(dimension), Value: semreg.Value{Kind: semreg.ValueText, Text: &textValue},
		}}},
		Value:   &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: routerDecimal(coefficient), Unit: semreg.DefinitionID(unit)}},
		Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted, Validity: semreg.ValidityGood, Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessFresh, Reasons: []semreg.DefinitionID{}},
		Times: semreg.Times{
			ReceivedAt: semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"}, ReceiptMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"},
			EvaluatedAt: semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"}, EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"},
		},
		FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000000000", RetainForNS: "100000000000", MaxWallUncertaintyNS: "0"},
		BindingID:       &bindingID, SourceEpochID: &epochID, DriverGeneration: &generationID,
		Origin:   semreg.OriginRef{OriginID: semreg.OriginID("origin:" + id), Kind: semreg.OriginNativeObservation, SourceID: &sourceID, SourceEpochID: &epochID, BindingID: &bindingID, Evidence: []semreg.EvidenceRef{routerEvidence("origin-" + id)}},
		Evidence: []semreg.EvidenceRef{routerEvidence("fact-" + id)},
		Revision: "1",
	}
}

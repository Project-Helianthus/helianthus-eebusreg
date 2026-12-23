package eebusruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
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

func publishRouterEVSE(t *testing.T, generation string, replacement ...[]semreg.FactCandidate) routerPlant {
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
	kernel, err := semreg.NewGraphPublicationKernel(asset, routerCatalog(t), evse.New(), energymanagement.New())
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
	if len(replacement) != 0 {
		driver.FactUpserts = replacement[0]
	}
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

func publishRouterPV(t *testing.T, asset, binding, epoch, generation string, facts ...semreg.FactCandidate) routerPlant {
	t.Helper()
	source := strings.Replace(epoch, "source-epoch:", "source:", 1)
	slug := strings.TrimSuffix(strings.TrimPrefix(binding, "binding:"), ":01")
	resource := "resource:inverter:" + slug
	serviceID := "service:inverter:" + slug
	capabilityID := "cap:inverter:" + slug
	const packID = "helianthus.pack.pv"
	kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(asset), routerCatalog(t), pv.New(), energymanagement.New())
	if err != nil {
		t.Fatal(err)
	}
	batch := routerBatch(asset, source, epoch, generation, "1", "0")
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(source, epoch)}
	batch.FactUpserts = append(batch.FactUpserts, facts...)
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
		Definition: semreg.PackElement(routerRef("helianthus.pack.evse", "evse.relation.evse_connector")), From: semreg.ResourceID(evseID), To: semreg.ResourceID(connector),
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
			Definition: semreg.PackElement(routerRef("helianthus.pack.evse", "evse.relation.connector_phase")),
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

type expiryFeed struct {
	ctx      context.Context
	captures map[string]operations.Capture
	port     *expiryPort
	relay    *operations.Relay
}

func (f *expiryFeed) SettingFor(string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
	return f.port, operations.Capture{}, nil
}

func (f *expiryFeed) PowerLimitFor(resource string, use operations.UseCase) (operations.Capture, powerLimitWrite) {
	capture, ok := f.captures[resource]
	if !ok {
		return operations.Capture{}, nil
	}
	ctx := f.ctx
	return capture, func(write operations.LimitWrite, deadline time.Time) (operations.Outcome, error) {
		outcome, err := f.relay.PeerLimit(ctx, f.port, capture, resource, use, write, deadline)
		f.port.outcomes <- outcome
		return outcome, err
	}
}

type expiryPort struct {
	semdriver.ScopedOperations
	status    operations.RouteResult
	calls     chan expiryCall
	callBound chan expiryCall
	outcomes  chan operations.Outcome
}

type expiryCall struct {
	deadline  time.Time
	remaining time.Duration
	request   semdriver.OperationRequest
}

func (p *expiryPort) Invoke(ctx context.Context, r semdriver.OperationRequest) (semdriver.OperationResult, error) {
	deadline, _ := ctx.Deadline()
	p.calls <- expiryCall{deadline: deadline, remaining: time.Until(deadline), request: r}
	delivery := operation.DeliverySent
	if p.status == operations.RouteResultRefused {
		delivery = operation.DeliveryNotSent
	}
	return semdriver.OperationResult{Status: semdriver.OperationStatus(p.status), Delivery: delivery}, nil
}

func TestOutputBindingPowerLimitSession(t *testing.T) {
	evse := publishRouterEVSE(t, "1")
	pv := publishRouterPV(t, "asset:site:solar", "binding:solar:01", "source-epoch:solar:01", "2")
	service := newConfiguredOutputService(t, 4711, "0123456789abcdef0123456789abcdef")
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := NewOutputBinding(&monitoringNodeRuntime{node: node}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	port := &expiryPort{calls: make(chan expiryCall, 1), outcomes: make(chan operations.Outcome, 1)}
	feed := &expiryFeed{
		ctx: context.Background(), relay: operations.NewRelay(), port: port,
		captures: map[string]operations.Capture{"resource:evse:01": routerMeasure(evse.snapshot), pv.resource: routerMeasure(pv.snapshot)},
	}
	binding.RetainSession(feed, []OutputPowerLimitFallback{
		{Resource: "resource:evse:01", Direction: PowerLimitDirectionConsumption, Power: semreg.Quantity{Number: routerDecimal("12000"), Unit: "unit.watt"}},
		{Resource: semreg.ResourceID(pv.resource), Direction: PowerLimitDirectionProduction, Power: semreg.Quantity{Number: routerDecimal("6000"), Unit: "unit.watt"}},
	})
	if binding.RetainedOperations() != port {
		t.Fatal("binding did not retain the session port")
	}
	var addresses []string
	for _, tc := range []struct {
		family, resource string
		plant            routerPlant
		kind             eebusfacade.PowerLimitKind
		name             string
		watts            float64
	}{
		{"charger", "resource:evse:01", evse, eebusfacade.PowerLimitKindConsumption, "limitationOfPowerConsumption", 11000},
		{"inverter", pv.resource, pv, eebusfacade.PowerLimitKindProduction, "limitationOfPowerProduction", -5000},
	} {
		t.Run(tc.family, func(t *testing.T) {
			result := LensResult{Family: tc.family, ResourceID: tc.resource, LensAdmitted: true, RuntimeEnabled: true}
			if loss := binding.Apply(result); len(loss) != 0 {
				t.Fatalf("apply loss %v", loss)
			}
			address := binding.EntityAddress(tc.resource)
			addresses = append(addresses, address)
			if address == "" || !powerLimitAnnounced(node, address, tc.kind) {
				t.Fatalf("missing %s announcement", tc.name)
			}
			limit := binding.byResource[tc.resource].powerLimit.(*boundPowerLimit)
			h := limit.handle
			h(eebusfacade.PowerLimitEvent{Address: address, Kind: tc.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
			if len(port.calls) != 0 || limit.service.State() != operations.StateInit {
				t.Fatal("startup or heartbeat invoked the owner")
			}
			wrongAddress := expiryEvent(address+"-other", tc.kind, tc.watts, true, time.Now().Add(10*time.Second))
			if answer := h(wrongAddress); answer.Answered || len(port.calls) != 0 {
				t.Fatalf("another address reached this route: %+v", answer)
			}
			otherKind := eebusfacade.PowerLimitKindProduction
			if tc.kind == otherKind {
				otherKind = eebusfacade.PowerLimitKindConsumption
			}
			wrongKind := expiryEvent(address, otherKind, tc.watts, true, time.Now().Add(10*time.Second))
			if answer := h(wrongKind); answer.Answered || len(port.calls) != 0 {
				t.Fatalf("another limit direction reached this route: %+v", answer)
			}
			for _, vector := range []struct {
				status operations.RouteResult
				report operations.Report
				ack    bool
			}{
				{operations.RouteResultAccepted, operations.ReportAccepted, true},
				{operations.RouteResultProtocolAck, operations.ReportAccepted, true},
				{operations.RouteResultReadbackConfirmed, operations.ReportApplied, true},
				{operations.RouteResultFailed, operations.ReportRejected, false},
				{operations.RouteResultRefused, operations.ReportRejected, false},
				{operations.RouteResultUnknown, operations.ReportUnknown, false},
			} {
				port.status = vector.status
				before := limit.service.Limit()
				event := expiryEvent(address, tc.kind, tc.watts, true, time.Now().Add(10*time.Second))
				if reply := h(event); !reply.Answered || reply.Approve != vector.ack {
					t.Fatalf("%s reply = %+v", vector.status, reply)
				}
				got := expiryReceive(t, port.calls)
				checkExpiryCall(t, got, event.WriteApprovalDeadline, tc.plant)
				outcome := expiryReceive(t, port.outcomes)
				sent := vector.status != operations.RouteResultRefused
				if outcome.Report != vector.report || outcome.Result != vector.status || outcome.Sent != sent ||
					limit.service.State() != operations.StateLimited || (!vector.ack && limit.service.Limit() != before) {
					t.Fatalf("%s outcome %+v, stored limit %+v", vector.status, outcome, limit.service.Limit())
				}
			}

			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(4*time.Second))
			defer cancel()
			feed.ctx = ctx
			binding.Apply(result)
			port.status = operations.RouteResultProtocolAck
			updated := binding.byResource[tc.resource].powerLimit.(*boundPowerLimit)
			if updated.powerLimitMachine != limit.powerLimitMachine {
				t.Fatal("reapply replaced the limit state machine")
			}
			h = updated.handle
			if reply := h(expiryEvent(address, tc.kind, tc.watts, false, time.Now().Add(10*time.Second))); !reply.Answered || !reply.Approve {
				t.Fatal("typed release was refused")
			}
			got := expiryReceive(t, port.calls)
			deadline, _ := ctx.Deadline()
			checkExpiryCall(t, got, deadline, tc.plant)
			if !routerRelease(semdriver.Dispatch{Request: got.request}, tc.plant.argument) {
				t.Fatalf("release arguments %+v", got.request.Arguments)
			}
			_ = expiryReceive(t, port.outcomes)
			feed.ctx = context.Background()
			expired := expiryEvent(address, tc.kind, tc.watts, true, time.Now().Add(-time.Second))
			answer := h(expired)
			if !answer.Answered || answer.Approve || len(port.calls) != 0 || limit.service.Limit().Active {
				t.Fatalf("expired approval changed state or dispatched: %+v", answer)
			}
			if tc.family == "inverter" {
				loss := binding.MonitoringLoss(tc.resource)
				if !slices.Contains(loss, "device classification") {
					t.Fatalf("unrelated loss disappeared: %v", loss)
				}
				for _, served := range inverterServedPowerLimitLosses() {
					if slices.Contains(loss, served) {
						t.Fatalf("served feature still missing: %v", loss)
					}
				}
			}
		})
	}
	if len(addresses) != 2 || addresses[0] == addresses[1] {
		t.Fatalf("addresses %v", addresses)
	}
}

func TestOutputBindingPowerLimitMissingCapture(t *testing.T) {
	binding, fallbacks, _, _ := NewPowerLimitHostFixture(t)
	binding.RetainSession(&expiryFeed{}, fallbacks)
	const resource = "resource:inverter:plant"
	binding.Apply(LensResult{Family: "inverter", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true})
	node := binding.node.(*eebusfacade.OutputNode)
	address := binding.EntityAddress(resource)
	if address == "" || powerLimitAnnounced(node, address, eebusfacade.PowerLimitKindProduction) {
		t.Fatal("inverter must remain visible without announcing an unbound limit service")
	}
	loss := binding.MonitoringLoss(resource)
	for _, missing := range append(inverterServedPowerLimitLosses(), "power limit operation unavailable") {
		if !slices.Contains(loss, missing) {
			t.Errorf("missing loss %q in %v", missing, loss)
		}
	}
}

func TestOutputBindingPowerLimitWithdrawsMissingCapture(t *testing.T) {
	binding, fallbacks, cuts, _ := NewPowerLimitHostFixture(t)
	const resource = "resource:inverter:plant"
	feed := &expiryFeed{captures: map[string]operations.Capture{resource: routerMeasure(cuts[0].Snapshots[0])}}
	binding.RetainSession(feed, fallbacks)
	result := LensResult{Family: "inverter", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true}
	binding.Apply(result)
	node := binding.node.(*eebusfacade.OutputNode)
	address := binding.EntityAddress(resource)
	if address == "" || !powerLimitAnnounced(node, address, eebusfacade.PowerLimitKindProduction) {
		t.Fatal("initial cut did not serve the inverter limit")
	}
	delete(feed.captures, resource)
	binding.Apply(result)
	if binding.EntityAddress(resource) != address || powerLimitAnnounced(node, address, eebusfacade.PowerLimitKindProduction) ||
		binding.byResource[resource].powerLimit != nil {
		t.Fatal("missing capture did not withdraw the limit service while preserving the inverter")
	}
}

func TestOutputBindingPowerLimitQualifiedNominal(t *testing.T) {
	binding, _, _, _ := NewPowerLimitHostFixture(t)
	const resource = "resource:inverter:plant"
	const fact = "pv.nameplate.production_nominal_maximum"
	candidate := routerMeasuredFact("candidate:nominal", fact, "pv.dimension.inverter", resource,
		"6500", "unit.watt", "binding:plant:01", "source:plant:01", "source-epoch:plant:01", "1")
	candidate.Key.PackID = "helianthus.pack.pv"
	plant := publishRouterPV(t, "asset:site:plant", "binding:plant:01", "source-epoch:plant:01", "1", candidate)
	capture := routerMeasure(plant.snapshot)
	feed := &expiryFeed{captures: map[string]operations.Capture{resource: capture}}
	binding.RetainSession(feed, nil)
	binding.Apply(LensResult{Family: "inverter", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true})
	address := binding.EntityAddress(resource)
	node := binding.node.(*eebusfacade.OutputNode)
	if !powerLimitAnnounced(node, address, eebusfacade.PowerLimitKindProduction) {
		t.Fatalf("qualified nominal did not start LPP: %v", binding.MonitoringLoss(resource))
	}
	limit := binding.byResource[resource].powerLimit.(*boundPowerLimit)
	if failsafe := limit.service.Failsafe(); failsafe.Watts != 6500 || failsafe.PowerOrigin != operations.OriginNominal {
		t.Fatalf("failsafe = %+v", failsafe)
	}
}

func TestOutputBindingPowerLimitFailsafeDecision(t *testing.T) {
	binding, fallbacks, cuts, _ := NewPowerLimitHostFixture(t)
	const resource = "resource:inverter:plant"
	feed := &expiryFeed{captures: map[string]operations.Capture{resource: routerMeasure(cuts[0].Snapshots[0])}}
	binding.RetainSession(feed, fallbacks)
	binding.Apply(LensResult{Family: "inverter", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true})
	limit := binding.byResource[resource].powerLimit.(*boundPowerLimit)
	initial := limit.service.Failsafe()
	power := eebusfacade.PowerLimitEvent{
		Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalFailsafeLimit,
		Watts: 5500, Changeable: true, WriteApprovalDeadline: time.Now().Add(10 * time.Second),
	}
	duration := power
	duration.Signal = eebusfacade.PowerLimitSignalFailsafeDuration
	duration.Duration = 4 * time.Hour
	pair := power
	pair.Signal = eebusfacade.PowerLimitSignalFailsafePair
	pair.Watts, pair.Duration = 5000, 5*time.Hour
	for _, event := range []eebusfacade.PowerLimitEvent{power, duration, pair} {
		if answer := limit.handle(event); !answer.Answered || answer.Approve {
			t.Fatalf("before heartbeat, %s answered %+v", event.Signal, answer)
		}
	}
	limit.handle(eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	capture := feed.captures[resource]
	source, _ := capture.PowerLimitSource(resource, operations.UseCaseProduction, &fallbacks[1].Power)
	checkFailsafe := func(t *testing.T, want operations.Failsafe) {
		t.Helper()
		reopened, err := operations.Open(binding.directory, resource, operations.UseCaseProduction, source, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got, persisted := limit.service.Failsafe(), reopened.Failsafe(); got != want || persisted != want {
			t.Fatalf("current failsafe %+v, persisted failsafe %+v, want %+v", got, persisted, want)
		}
	}
	for _, event := range []eebusfacade.PowerLimitEvent{power, duration, pair} {
		t.Run(string(event.Signal)+" expired", func(t *testing.T) {
			before := limit.service.Failsafe()
			event.WriteApprovalDeadline = time.Now().Add(-time.Second)
			if answer := limit.handle(event); !answer.Answered || answer.Approve {
				t.Errorf("expired %s answered %+v", event.Signal, answer)
			}
			// Exercise the service handoff independently of the handler's entry check.
			limit.mu.Lock()
			answer := limit.writeFailsafe(time.Now(), event, limit.service.Obligation())
			limit.mu.Unlock()
			if !answer.Answered || answer.Approve {
				t.Errorf("expired %s reached storage without its approval deadline: %+v", event.Signal, answer)
			}
			checkFailsafe(t, before)
		})
	}
	if t.Failed() {
		return
	}

	configPath := filepath.Join(binding.directory, "power-limit-configuration")
	if err := os.Mkdir(configPath, 0700); err != nil {
		t.Fatal(err)
	}
	for _, event := range []eebusfacade.PowerLimitEvent{power, duration, pair} {
		if answer := limit.handle(event); !answer.Answered || answer.Approve {
			t.Fatalf("with a persistence error, %s answered %+v", event.Signal, answer)
		}
	}
	if got := limit.service.Failsafe(); got != initial {
		t.Fatalf("rejected writes changed the failsafe to %+v", got)
	}
	if err := os.Rename(configPath, filepath.Join(binding.directory, "blocked-configuration")); err != nil {
		t.Fatal(err)
	}
	for _, event := range []eebusfacade.PowerLimitEvent{power, duration} {
		if answer := limit.handle(event); !answer.Answered || !answer.Approve {
			t.Fatalf("with a fresh heartbeat and writable storage, %s answered %+v", event.Signal, answer)
		}
	}
	accepted := operations.Failsafe{
		Watts: 5500, Duration: 4 * time.Hour,
		PowerOrigin: operations.OriginEnergyGuard, DurationOrigin: operations.OriginEnergyGuard,
	}
	checkFailsafe(t, accepted)

	short, fractional := pair, pair
	short.Duration = time.Hour
	fractional.Watts = 5000.5
	for _, invalid := range []eebusfacade.PowerLimitEvent{short, fractional} {
		if answer := limit.handle(invalid); answer.Approve {
			t.Fatalf("invalid pair %+v answered %+v", invalid, answer)
		}
		checkFailsafe(t, accepted)
	}
	if answer := limit.handle(pair); !answer.Answered || !answer.Approve {
		t.Fatalf("valid pair answered %+v", answer)
	}
	accepted.Watts, accepted.Duration = int64(pair.Watts), pair.Duration
	checkFailsafe(t, accepted)
}

type deadlineOwnerFeed struct {
	*expiryFeed
}

func (f deadlineOwnerFeed) PowerLimitOwnerFor(resource string, use operations.UseCase) (context.Context, string, powerLimitOwnerWrite) {
	capture := f.captures[resource]
	owner, ok := capture.PowerLimitOwnerKey(resource, use)
	if !ok {
		return nil, "", nil
	}
	return f.ctx, owner, func(ctx context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		return f.relay.CallBoundLimit(ctx, f.port, capture, resource, use, write)
	}
}

func (p *expiryPort) InvokeCallBound(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	deadline, _ := ctx.Deadline()
	p.callBound <- expiryCall{deadline: deadline, request: request}
	return semdriver.OperationResult{Status: semdriver.OperationStatus(operations.RouteResultProtocolAck), Delivery: operation.DeliverySent}, nil
}

func TestOutputBindingPowerLimitAutomaticDispatchWithHostDeadline(t *testing.T) {
	binding, fallbacks, cuts, _ := NewPowerLimitHostFixture(t)
	const resource = "resource:inverter:plant"
	parent, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	port := &expiryPort{callBound: make(chan expiryCall, 4), calls: make(chan expiryCall, 4)}
	binding.RetainSession(deadlineOwnerFeed{&expiryFeed{
		ctx: parent, port: port, relay: operations.NewRelay(),
		captures: map[string]operations.Capture{resource: routerMeasure(cuts[0].Snapshots[0])},
	}}, fallbacks)
	binding.Apply(LensResult{Family: "inverter", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true})
	limit := binding.byResource[resource].powerLimit.(*boundPowerLimit)
	t.Cleanup(limit.retire)
	assertCall := func(transition string, active bool) {
		t.Helper()
		select {
		case got := <-port.callBound:
			request := got.request
			if !got.deadline.IsZero() || request.Timeout != 0 || request.Operation.ID != operationProductionLimit {
				t.Fatalf("%s used a deadline, timeout or wrong operation: %+v", transition, got)
			}
			dispatch := semdriver.Dispatch{Request: request}
			if active {
				if len(request.Arguments) != 1 || request.Arguments[0].Value.Quantity == nil || request.Arguments[0].Value.Quantity.Number != routerDecimal("6000") {
					t.Fatalf("%s did not dispatch the configured failsafe: %+v", transition, request.Arguments)
				}
			} else if !routerRelease(dispatch, "pv.limit.active_power") {
				t.Fatalf("%s did not dispatch the typed release: %+v", transition, request.Arguments)
			}
		case unexpected := <-port.calls:
			t.Fatalf("%s used finite Invoke: %+v", transition, unexpected)
		case <-time.After(time.Second):
			t.Fatalf("%s did not reach InvokeCallBound", transition)
		}
	}
	assertCall("initial failsafe", true)
	settledBy := time.Now().Add(time.Second)
	for {
		limit.mu.Lock()
		if limit.inFlight == nil {
			limit.stopTimerLocked()
			limit.mu.Unlock()
			break
		}
		limit.mu.Unlock()
		if time.Now().After(settledBy) {
			t.Fatal("initial failsafe did not settle")
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	acceptTimerTestLimit(t, limit.service, start, time.Minute)
	reconcileTimerTest(limit, start.Add(time.Minute))
	assertCall("active-period expiry", false)
	lost := start.Add(120 * time.Second)
	reconcileTimerTest(limit, lost)
	assertCall("heartbeat loss entering failsafe", true)
	reconcileTimerTest(limit, lost.Add(2*time.Hour))
	assertCall("failsafe expiry", false)
	cancel()
	select {
	case <-limit.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("host cancellation did not stop the owner lifetime")
	}
}

func checkExpiryCall(t *testing.T, call expiryCall, deadline time.Time, plant routerPlant) {
	t.Helper()
	r := call.request
	if !call.deadline.Equal(deadline) || r.Timeout <= 0 || r.Timeout-call.remaining > 50*time.Millisecond {
		t.Fatalf("invoke deadline %v, want %v, timeout %v, remaining %v", call.deadline, deadline, r.Timeout, call.remaining)
	}
	if string(r.AssetID) != plant.asset || string(r.BindingID) != plant.binding || string(r.CapabilityInstanceID) != plant.capability ||
		string(r.Operation.ID) != plant.operation || string(r.ExpectedDriverGeneration) != plant.generation ||
		string(r.ExpectedSourceEpochID) != plant.epoch || r.ExpectedSemanticRevision != plant.snapshot.Revisions.Semantic ||
		r.ExpectedCapabilityRevision != plant.snapshot.Revisions.Capabilities || r.ExpectedCapabilityInstanceRevision != plant.snapshot.Capabilities[0].Revision ||
		r.Preconditions == nil || len(r.Preconditions) != 0 {
		t.Fatalf("request lost the addressed setting target: %+v", r)
	}
	if r.Operation.Pack.ID != semreg.DefinitionID(plant.pack) || r.Operation.Pack.Version != "1.0.0" || r.Operation.Version != "1.0.0" || len(r.Arguments) != 1 {
		t.Fatalf("unexpected operation or arguments: %+v", r)
	}
	if r.Arguments[0].Value.Kind != semreg.ValueBoolean {
		dispatch := semdriver.Dispatch{Request: r}
		if (plant.pack == "helianthus.pack.evse" && !routerAmperes(dispatch, "15")) ||
			(plant.pack == "helianthus.pack.pv" && !routerWatts(dispatch, 5000)) {
			t.Fatalf("set arguments %+v", r.Arguments)
		}
	}
}

func powerLimitAnnounced(node *eebusfacade.OutputNode, address string, kind eebusfacade.PowerLimitKind) bool {
	if kind == eebusfacade.PowerLimitKindProduction {
		return node.HasUseCaseSupport(address, "ControllableSystem", "limitationOfPowerProduction")
	}
	return node.HasUseCaseSupport(address, "ControllableSystem", "limitationOfPowerConsumption")
}

func expiryEvent(address string, kind eebusfacade.PowerLimitKind, watts float64, active bool, deadline time.Time) eebusfacade.PowerLimitEvent {
	return eebusfacade.PowerLimitEvent{
		Address: address, Kind: kind, Signal: eebusfacade.PowerLimitSignalLimit, Active: active,
		ActivePresent: true, Watts: watts, WriteApprovalDeadline: deadline,
	}
}

func expiryReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the session call or route outcome")
		var zero T
		return zero
	}
}

func NewPowerLimitHostFixture(t *testing.T) (*OutputBinding, []OutputPowerLimitFallback, [2]routedCut, func(string) func() bool) {
	t.Helper()
	evse := publishRouterEVSE(t, "1")
	pv := publishRouterPV(t, "asset:site:plant", "binding:plant:01", "source-epoch:plant:01", "1")
	later := publishRouterPV(t, pv.asset, pv.binding, "source-epoch:plant:02", "2")
	pv.snapshot.Revisions.Semantic, pv.snapshot.Revisions.Capabilities = "13", "17"
	pv.snapshot.Capabilities[0].Revision = "19"
	later.snapshot.Revisions.Semantic, later.snapshot.Revisions.Capabilities = "23", "29"
	later.snapshot.Capabilities[0].Revision = "31"
	var cuts [2]semdriver.SemanticCut
	for index, plant := range []routerPlant{pv, later} {
		cut := routerCut(plant)
		cut.Ref.Completeness = graph.CutComplete
		cut.Snapshots = append(cut.Snapshots, evse.snapshot)
		cuts[index] = cut
	}
	service := newConfiguredOutputService(t, 4711, "0123456789abcdef0123456789abcdef")
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := NewOutputBinding(&monitoringNodeRuntime{node: node}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(resource string) func() bool {
		t.Helper()
		kind, watts := eebusfacade.PowerLimitKindProduction, float64(-5000)
		if resource == "resource:evse:01" {
			kind, watts = eebusfacade.PowerLimitKindConsumption, 11000
		}
		address := binding.EntityAddress(resource)
		limit, _ := binding.byResource[resource].powerLimit.(*boundPowerLimit)
		if limit == nil || address == "" {
			t.Fatalf("resource %s has no bound limit", resource)
		}
		handler := limit.handle
		handler(eebusfacade.PowerLimitEvent{
			Address: address, Kind: kind, Signal: eebusfacade.PowerLimitSignalHeartbeat,
		})
		return func() bool {
			reply := handler(expiryEvent(address, kind, watts, true, time.Now().Add(10*time.Second)))
			return reply.Answered && reply.Approve
		}
	}
	fallbacks := []OutputPowerLimitFallback{
		{Resource: "resource:evse:01", Direction: PowerLimitDirectionConsumption, Power: semreg.Quantity{Number: routerDecimal("12000"), Unit: "unit.watt"}},
		{Resource: semreg.ResourceID(pv.resource), Direction: PowerLimitDirectionProduction, Power: semreg.Quantity{Number: routerDecimal("6000"), Unit: "unit.watt"}},
	}
	return binding, fallbacks, cuts, write
}

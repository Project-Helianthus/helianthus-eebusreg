package inbound

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type executorOperations struct {
	t       *testing.T
	session *host
	route   driver.SettingRoute
}

func (o executorOperations) Invoke(ctx context.Context, request driver.OperationRequest) (driver.OperationResult, error) {
	o.t.Helper()
	if request.Operation.ID != o.route.Operation.ID {
		o.t.Fatalf("relay addressed %s, route serves %s", request.Operation.ID, o.route.Operation.ID)
	}
	dispatch := dispatchFor(o.route, semreg.Value{})
	dispatch.Request = request
	completion, err := executorFor(o.t, o.session, o.route).Execute(ctx, dispatch)
	if err != nil {
		return driver.OperationResult{}, err
	}
	return driver.OperationResult{Status: driver.OperationStatus(operations.RouteResultAccepted), Delivery: completion.Dispatch.Delivery}, nil
}

func (o executorOperations) InvokeCallBound(ctx context.Context, request driver.OperationRequest) (driver.OperationResult, error) {
	return o.Invoke(ctx, request)
}

func publishedCapture(t *testing.T, session *host) operations.Capture {
	t.Helper()
	batch := session.batches[len(session.batches)-1]
	return operations.Capture{Snapshot: semreg.Snapshot{Services: batch.ServiceUpserts, Capabilities: batch.CapabilityUpserts}}
}

func routeCapture(route driver.SettingRoute, capability semreg.DefinitionID) operations.Capture {
	resource := route.For.Subject.ID
	return operations.Capture{Snapshot: semreg.Snapshot{
		Services: []semreg.ServiceInstance{{
			InstanceID: route.Route.ServiceInstance, Resource: &resource,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		}},
		Capabilities: []semreg.CapabilityInstance{{
			InstanceID: route.Route.CapabilityInstance, ServiceInstance: route.Route.ServiceInstance, BindingID: route.Route.BindingID,
			Definition:    semreg.DefinitionRef{Pack: route.Operation.Pack, ID: capability, Version: route.Operation.Version},
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		}},
	}}
}

func relayBudget() operations.Budget { return operations.Budget{Timeout: time.Second} }

func requireSent(t *testing.T, outcome operations.Outcome, err error, sent []string, want string) {
	t.Helper()
	if err != nil || !outcome.Sent || outcome.Delivery != operation.DeliverySent {
		t.Fatalf("relay outcome %+v, error %v", outcome, err)
	}
	if !slices.Equal(sent, []string{want}) {
		t.Fatalf("native command received %q, want %q", sent, want)
	}
}

func TestRelayAllocatedCurrentReachesTheNativeCommandWhole(t *testing.T) {
	var sent []string
	remote := chargerRemote(true, "normalOperation", "normalOperation")
	remote.Command = func(_, _, _, _, value string) error {
		sent = append(sent, value)
		return nil
	}
	publisher, err := New(electricalScope("instance.charger"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	if _, err := publisher.Apply(context.Background(), session, []Remote{remote}); err != nil {
		t.Fatal(err)
	}
	result, err := publisher.publish(context.Background(), session, func(next *world) error {
		connector, ok := next.oneKind(remote.Device, "resource.connector")
		if !ok {
			t.Fatal("charger published no connector")
		}
		next.addCommand(remote, "overload_protection", "evse.operation.set_allocated_current", "LoadControl", connector)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	route := onlyRoute(t, result, "evse.operation.set_allocated_current")
	capture := threePhaseCapture(t, route)
	ops := executorOperations{t: t, session: session, route: route}
	outcome, err := operations.NewRelay().Consumption(context.Background(), ops, capture, relayEVSE, 6900, false, relayBudget())
	requireSent(t, outcome, err, sent, "10")
}

func TestRelayRecommendedCurrentReachesTheNativeCommandWhole(t *testing.T) {
	var sent []string
	remote := chargerRemote(true, "normalOperation", "normalOperation")
	remote.Commands = []string{"self_consumption"}
	remote.Command = func(_, _, _, _, value string) error {
		sent = append(sent, value)
		return nil
	}
	result, session := publish(t, electricalScope("instance.charger"), remote)
	var route driver.SettingRoute
	for _, candidate := range result.Routes {
		if string(candidate.Operation.ID) == phaseRecommendation {
			route = candidate
			break
		}
	}
	ops := executorOperations{t: t, session: session, route: route}
	ref := semreg.DefinitionRef{Pack: route.Operation.Pack, ID: route.Operation.ID, Version: route.Operation.Version}
	arguments := []semreg.TypedField{{ID: "evse.limit.recommended_current_phase", Value: quantityValue("1", 1, "unit.ampere")}}
	outcome, err := operations.NewRelay().PeerWrite(context.Background(), ops, routeCapture(route, "evse.capability.set_recommended_current_phase"), ref, arguments,
		string(route.For.Subject.ID), relayBudget(), "CEM", "OSCEV-003")
	requireSent(t, outcome, err, sent, "10")
}

func TestRelayRoomTemperatureReachesTheNativeCommandWhole(t *testing.T) {
	for _, tc := range []struct {
		coefficient string
		exponent    int32
		want        string
	}{{"29465", -2, "294.65"}, {"294", 0, "294"}, {"2941", -1, "294.1"}, {"3", 2, "300"}} {
		t.Run(tc.want, func(t *testing.T) {
			var sent []string
			remote := writableRoom(6, "feature.room.setpoint", 4)
			remote.Command = func(_, _, _, _, value string) error {
				sent = append(sent, value)
				return nil
			}
			result, session := publish(t, heatingScope("instance.heating"), remote)
			route := onlyRoute(t, result, roomSetpointOperation)
			ops := executorOperations{t: t, session: session, route: route}
			ref := semreg.DefinitionRef{Pack: route.Operation.Pack, ID: route.Operation.ID, Version: route.Operation.Version}
			arguments := []semreg.TypedField{{ID: route.For.Key.FactID, Value: quantityValue(tc.coefficient, tc.exponent, "unit.kelvin")}}
			outcome, err := operations.NewRelay().PeerWrite(context.Background(), ops, publishedCapture(t, session), ref, arguments,
				string(route.For.Subject.ID), relayBudget(), "CEM", "CRHT-sc1")
			requireSent(t, outcome, err, sent, tc.want)
			found := false
			for _, candidate := range session.batches[len(session.batches)-1].FactUpserts {
				if candidate.Key.FactID == route.For.Key.FactID && candidate.Value != nil && candidate.Value.Quantity != nil {
					found = candidate.Value.Quantity.Number == semreg.Decimal{Coefficient: tc.coefficient, Exponent10: tc.exponent}
				}
			}
			if !found {
				t.Fatalf("readback does not hold {%s %d}", tc.coefficient, tc.exponent)
			}
		})
	}
}

func TestScopedPowerSlotReachesTheExecutorTyped(t *testing.T) {
	remote := chargerRemote(true, "normalOperation", "normalOperation")
	connector := remote.Entities[0].Address
	var received []semreg.TypedField
	slot := uint64(3)
	commands := []eebusfacade.QualifiedInboundCommand{{
		Device: remote.Device, Operation: modifySeriesSlot, Feature: "TimeSeries/5/7/3", Entity: connector, Connector: connector, Slot: &slot,
		Execute: func(_ context.Context, arguments []semreg.TypedField) (bool, *uint) {
			received = arguments
			return true, nil
		},
	}}
	publisher, err := New(electricalScope("instance.charger"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	result, err := publisher.Apply(eebusfacade.WithInboundCommands(context.Background(), remote.SKI, remote.Generation, commands), session, []Remote{remote})
	if err != nil {
		t.Fatal(err)
	}
	route := onlyRoute(t, result, modifySeriesSlot)
	arguments := []semreg.TypedField{{ID: route.For.Key.FactID, Value: quantityValue("69", 2, "unit.watt")}}
	dispatch := dispatchFor(route, arguments[0].Value)
	dispatch.Request.Operation = semreg.DefinitionRef{Pack: route.Operation.Pack, ID: route.Operation.ID, Version: route.Operation.Version}
	dispatch.ExpectedEffect = operation.ExpectedEffect{Rule: thermalRef("energy.effect.modify_series_slot"), Fact: route.For.Key}
	completion, err := executorFor(t, session, route).Execute(context.Background(), dispatch)
	if err != nil || completion.Dispatch.Delivery != operation.DeliverySent {
		t.Fatalf("completion %+v, error %v", completion, err)
	}
	if len(received) != 1 || *received[0].Value.Quantity != *arguments[0].Value.Quantity {
		t.Fatalf("scoped executor received %+v", received)
	}
}

func TestCommandedQuantityTextStatesTheWholeValue(t *testing.T) {
	for _, tc := range []struct {
		coefficient string
		exponent    int32
		unit, want  string
	}{
		{"0", 0, "unit.ampere", "0"},
		{"15", 0, "unit.ampere", "15"},
		{"1", 1, "unit.ampere", "10"},
		{"69", 2, "unit.watt", "6900"},
		{"-5", 3, "unit.watt", "-5000"},
		{"29415", -2, "unit.kelvin", "294.15"},
		{"-5", -2, "unit.kelvin", "-0.05"},
		{"5", -1, "unit.ratio", "0.5"},
		{"25", -8, "unit.currency_per_joule", "0.00000025"},
		{"1", 18, "unit.watt", "1000000000000000000"},
	} {
		value := quantityValue(tc.coefficient, tc.exponent, tc.unit)
		var fact placedFact
		applyValue(&fact, value)
		if got := commandedText(value); got != tc.want || fact.native != tc.want {
			t.Errorf("{%s %d %s} commanded %q, retained %q, want %q", tc.coefficient, tc.exponent, tc.unit, got, fact.native, tc.want)
		}
	}
}

const relayEVSE = "resource:evse:synthetic"

type relayPack struct{ index semreg.DefinitionIndex }

func (p relayPack) Pack() semreg.PackRef                           { return p.index.Pack }
func (p relayPack) Definitions() semreg.DefinitionIndex            { return p.index }
func (relayPack) ValidateFact(semreg.FactKey, *semreg.Value) error { return nil }
func (relayPack) ValidateService(semreg.ServiceInstance) error     { return nil }
func (relayPack) ValidateCapability(semreg.CapabilityInstance) error {
	return nil
}
func (relayPack) ValidateField(semreg.DefinitionRef, semreg.TypedField) error { return nil }
func (relayPack) MatchConstraints(semreg.CapabilityInstance, []semreg.TypedField) error {
	return nil
}
func (relayPack) EvaluatePredicate(semreg.FactCandidate, semreg.PredicateOp, semreg.Value) (bool, error) {
	return false, nil
}

func relayEvidence(label string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte("relay-fixture:" + label))
	return semreg.EvidenceRef{
		Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
}

func threePhaseCapture(t *testing.T, route driver.SettingRoute) operations.Capture {
	t.Helper()
	const (
		asset   = "asset:site:synthetic"
		source  = "source:driver:synthetic"
		epoch   = "source-epoch:driver:synthetic"
		station = "resource:station:synthetic"
	)
	connector, binding := route.For.Subject.ID, route.Route.BindingID
	pack := semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	index := semreg.DefinitionIndex{
		Pack: pack, Fields: []semreg.DefinitionRef{}, Services: []semreg.DefinitionRef{}, Capabilities: []semreg.DefinitionRef{},
		Operations: []semreg.DefinitionRef{}, EffectRules: []semreg.DefinitionRef{}, Events: []semreg.DefinitionRef{},
	}
	lists := map[graph.ElementKind]*[]semreg.DefinitionRef{
		graph.KindFact: &index.Fields, graph.KindService: &index.Services, graph.KindCapability: &index.Capabilities,
		graph.KindOperation: &index.Operations, graph.KindEffectRule: &index.EffectRules, graph.KindEvent: &index.Events,
	}
	for _, element := range catalog.Elements() {
		list := lists[element.ElementKind]
		if list == nil || element.Ref.Owner.Kind != graph.OwnerPack || element.Ref.Owner.Pack != pack {
			continue
		}
		if ref, ok := element.Ref.DefinitionRef(); ok {
			*list = append(*list, ref)
		}
	}
	for _, list := range lists {
		slices.SortFunc(*list, func(a, b semreg.DefinitionRef) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return 0
		})
	}
	kernel, err := semreg.NewGraphPublicationKernel(asset, catalog, relayPack{index: index})
	if err != nil {
		t.Fatal(err)
	}
	at := semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"}
	mono := semreg.MonotonicPoint{ClockEpochID: "clock-epoch:synthetic", Nanoseconds: "1000"}
	resource := func(id semreg.ResourceID, kind string, parent semreg.ResourceID) semreg.Resource {
		slot := "slot-" + string(id)
		anchor := semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{relayEvidence(slot)}}
		if parent != "" {
			anchor.Class, anchor.Parent = semreg.AnchorComponent, &parent
		}
		return semreg.Resource{
			ResourceID: id, Kind: semreg.DefinitionID(kind), Anchor: anchor, State: semreg.ResourceCurrent, Revision: "1",
			Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + slot), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{relayEvidence(slot)}},
		}
	}
	batch := func(source semreg.SourceID, epoch semreg.SourceEpochID, expected semreg.Uint64) semreg.PublicationBatch {
		return semreg.PublicationBatch{
			Contract: semreg.ContractKernelV1, BatchID: semreg.BatchID("batch:" + string(source)), AssetID: asset, SourceID: source,
			SourceEpochID: epoch, DriverGeneration: "1", Sequence: "1", ExpectedSemanticRevision: expected, ObservedAt: at,
			SourceUpserts: []semreg.SourceDescriptor{{
				SourceID: source, SourceEpochID: epoch, ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
				RegistryEvidence: relayEvidence(string(source)), StartedAt: at, State: semreg.SourceCurrent, Revision: "1",
			}},
			SourceRetirements: []semreg.SourceEpochID{}, BindingUpserts: []semreg.NativeBinding{}, IdentityLinkUpserts: []semreg.IdentityLink{},
			FactUpserts: []semreg.FactCandidate{}, FactWithdrawals: []semreg.CandidateID{}, ServiceUpserts: []semreg.ServiceInstance{},
			ServiceWithdrawals: []semreg.ServiceInstanceID{}, CapabilityUpserts: []semreg.CapabilityInstance{},
			CapabilityWithdrawals: []semreg.CapabilityInstanceID{}, GenerationFences: []semreg.GenerationFence{},
		}
	}
	apply := func(next semreg.PublicationBatch) semreg.Snapshot {
		digest, err := next.ComputedDigest()
		if err != nil {
			t.Fatal(err)
		}
		next.BatchDigest = digest
		snapshot, _, err := kernel.Apply(next, mono)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	relation := func(id string, from, to semreg.ResourceID) semreg.RelationInstance {
		return semreg.RelationInstance{
			Definition: semreg.PackElement(semreg.DefinitionRef{Pack: pack, ID: semreg.DefinitionID(id), Version: "1.0.0"}),
			From:       from, To: to, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{relayEvidence(string(to))}, Revision: "1",
		}
	}
	config := batch("source:configuration:synthetic", "source-epoch:configuration:synthetic", "0")
	config.ResourceUpserts = []semreg.Resource{resource(station, "resource.charging_station", ""), resource(relayEVSE, "resource.evse", station),
		resource(connector, "resource.connector", relayEVSE)}
	supply := relation("evse.relation.evse_connector", relayEVSE, connector)
	supply.BasisClass = semreg.RelationConfiguration
	supply.Origin = semreg.OriginRef{OriginID: "origin:relation:supply", Kind: semreg.OriginOperator, Evidence: supply.Basis}
	config.RelationUpserts = []semreg.RelationInstance{supply}
	observed := batch(source, epoch, "0")
	sourceID, epochID, bindingID, generation := semreg.SourceID(source), semreg.SourceEpochID(epoch), binding, semreg.Uint64("1")
	evse := semreg.ResourceID(relayEVSE)
	observed.BindingUpserts = []semreg.NativeBinding{{
		BindingID: bindingID, AssetID: asset, SourceID: sourceID, SourceEpochID: epochID, DriverGeneration: generation,
		NativeResource: relayEvidence("binding"), State: semreg.BindingCurrent, Revision: "1",
	}}
	observed.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: asset, BindingID: bindingID, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{relayEvidence("link")}, Revision: "1", Resource: &evse,
	}}
	for _, name := range []string{"a", "b", "c"} {
		phase := semreg.ResourceID("resource:phase:" + name)
		config.ResourceUpserts = append(config.ResourceUpserts, resource(phase, "resource.phase", relayEVSE))
		wired := relation("evse.relation.connector_phase", connector, phase)
		wired.BasisClass = semreg.RelationGateRule
		wired.Origin = semreg.OriginRef{
			OriginID: semreg.OriginID("origin:relation:" + name), Kind: semreg.OriginNativeObservation,
			SourceID: &sourceID, SourceEpochID: &epochID, BindingID: &bindingID, Evidence: wired.Basis,
		}
		observed.RelationUpserts = append(observed.RelationUpserts, wired)
		text := string(phase)
		observed.FactUpserts = append(observed.FactUpserts, semreg.FactCandidate{
			CandidateID: semreg.CandidateID("candidate:voltage:" + name),
			Key: semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: "evse.ac.voltage", Dimensions: []semreg.Dimension{{
				ID: "evse.dimension.phase", Value: semreg.Value{Kind: semreg.ValueText, Text: &text},
			}}},
			Value: &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "23", Exponent10: 1}, Unit: "unit.volt"}},
			Quality: semreg.Quality{
				Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted,
				Validity: semreg.ValidityGood, Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessFresh, Reasons: []semreg.DefinitionID{},
			},
			Times:           semreg.Times{ReceivedAt: at, ReceiptMonotonic: mono, EvaluatedAt: at, EvaluateMonotonic: mono},
			FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000000000", RetainForNS: "100000000000", MaxWallUncertaintyNS: "0"},
			BindingID:       &bindingID, SourceEpochID: &epochID, DriverGeneration: &generation,
			Origin: semreg.OriginRef{
				OriginID: semreg.OriginID("origin:voltage:" + name), Kind: semreg.OriginNativeObservation,
				SourceID: &sourceID, SourceEpochID: &epochID, BindingID: &bindingID, Evidence: []semreg.EvidenceRef{relayEvidence("origin-" + name)},
			},
			Evidence: []semreg.EvidenceRef{relayEvidence("voltage-" + name)}, Revision: "1",
		})
	}
	observed.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: route.Route.ServiceInstance, AssetID: asset, Definition: semreg.DefinitionRef{Pack: pack, ID: "evse.service.connector", Version: "1.0.0"},
		BindingID: bindingID, SourceEpochID: epochID, DriverGeneration: generation,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &connector,
	}}
	observed.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: route.Route.CapabilityInstance, AssetID: asset, ServiceInstance: route.Route.ServiceInstance,
		Definition: semreg.DefinitionRef{Pack: pack, ID: "evse.capability.set_allocated_current", Version: "1.0.0"},
		BindingID:  bindingID, SourceEpochID: epochID, DriverGeneration: generation,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints: []semreg.TypedField{}, ActivationEvidence: []semreg.EvidenceRef{relayEvidence("activation")}, Revision: "1",
	}}
	slices.SortFunc(config.ResourceUpserts, func(a, b semreg.Resource) int {
		if a.ResourceID < b.ResourceID {
			return -1
		}
		if a.ResourceID > b.ResourceID {
			return 1
		}
		return 0
	})
	observed.ExpectedSemanticRevision = apply(config).Revisions.Semantic
	return operations.Capture{Snapshot: apply(observed), Context: semreg.EvaluationContext{EvaluatedAt: at, EvaluateMonotonic: mono}}
}

package eebusservicebridge_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

const (
	replayInstallation = "installation.replay"
	replayBridge       = "bridge.replay"
	replayOwnerKind    = "replay.owner"
	replayInverter     = semreg.ResourceID("resource:replay:inverter")
	replayFrequency    = semreg.DefinitionID("pv.ac.frequency")
)

type twoHostRecording struct {
	InboundDescription model.CmdType `json:"inbound_description"`
	InboundValue       model.CmdType `json:"inbound_value"`
	LimitWrite         model.CmdType `json:"limit_write"`
	Expected           struct {
		InboundFact        semreg.DefinitionID `json:"inbound_fact"`
		InboundCoefficient string              `json:"inbound_coefficient"`
		InboundExponent    int32               `json:"inbound_exponent"`
		InboundUnit        semreg.DefinitionID `json:"inbound_unit"`
		OutputHz           int64               `json:"output_hz"`
		UpdatedHz          int64               `json:"updated_hz"`
		ReleasedHz         int64               `json:"released_hz"`
		Operation          semreg.DefinitionID `json:"operation"`
		Argument           semreg.DefinitionID `json:"argument"`
		OwnerCoefficient   string              `json:"owner_coefficient"`
		OwnerExponent      int32               `json:"owner_exponent"`
	} `json:"expected"`
}

func readTwoHostRecording(t *testing.T) twoHostRecording {
	t.Helper()
	data, err := os.ReadFile("../../driver/replay/testdata/two_host.json")
	requireReplay(t, err)
	var recording twoHostRecording
	requireReplay(t, json.Unmarshal(data, &recording))
	return recording
}

type replayOwnerFactory struct {
	frequency int64
	ready     chan *replayOwner
	shadow    chan *replayOwner
	calls     chan semdriver.Dispatch
	failures  chan error
}

func (*replayOwnerFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{replayOwnerKind}}
}

func (*replayOwnerFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: replayOwnerKind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}

func (factory *replayOwnerFactory) Construct(_ context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	return &replayOwner{factory: factory, resource: replayInverter, instance: plan.Instance}, nil
}

type replayOwner struct {
	factory     *replayOwnerFactory
	resource    semreg.ResourceID
	instance    semdriver.InstanceKey
	session     semdriver.Session
	measurement semreg.CandidateID
	unregister  func()
}

func replayEvidence(label string) semreg.EvidenceRef {
	digest := sha256.Sum256([]byte("replay/" + label))
	return semreg.EvidenceRef{
		Owner: "owner.replay", Kind: "evidence.synthetic", Contract: "replay/v1",
		Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
		Digest: semreg.Digest(fmt.Sprintf("sha256:%x", digest)),
	}
}

func replayPV(id semreg.DefinitionID) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.pv", Version: "1.0.0"}, ID: id, Version: "1.0.0"}
}

func (owner *replayOwner) resourceRecord(state semreg.ResourceState, revision semreg.Uint64) semreg.Resource {
	slot := string(owner.resource)
	evidence := []semreg.EvidenceRef{replayEvidence(slot)}
	return semreg.Resource{
		ResourceID: owner.resource, Kind: "resource.inverter", State: state, Revision: revision,
		Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
		Origin: semreg.OriginRef{Kind: semreg.OriginOperator, OriginID: "origin:replay:configuration", Evidence: evidence},
	}
}

func replayWatts(watts int64) semreg.Value {
	coefficient, exponent := watts, int32(0)
	for coefficient != 0 && coefficient%10 == 0 {
		coefficient /= 10
		exponent++
	}
	return semreg.Value{
		Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: strconv.FormatInt(coefficient, 10), Exponent10: exponent},
			Unit:   "unit.watt",
		},
	}
}

func (owner *replayOwner) point() semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(time.Now().UnixNano(), 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
}

const replayBinding = semreg.NativeBindingID("binding:replay:inverter")

func (owner *replayOwner) fact(id semreg.DefinitionID, amount int64, revision semreg.Uint64) semreg.FactCandidate {
	binding, epoch, source, generation := replayBinding, semreg.SourceEpochID("epoch:replay"), semreg.SourceID("source:replay"), semreg.Uint64("1")
	label := string(id)
	value := replayWatts(amount)
	if id == replayFrequency {
		value.Quantity.Unit = "unit.hertz"
	}
	evidence := []semreg.EvidenceRef{replayEvidence(label)}
	now := owner.point()
	return semreg.FactCandidate{
		CandidateID: semreg.CandidateID("candidate:replay:" + label),
		Key: semreg.FactKey{PackID: replayPV(id).Pack.ID, PackVersion: "1.0.0", FactID: id, Dimensions: []semreg.Dimension{{
			ID: "pv.dimension.inverter", Value: semreg.Value{Kind: semreg.ValueText, Text: util.Ptr(string(owner.resource))},
		}}},
		Value: &value, Revision: revision,
		Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified,
			Promotion: semreg.PromotionPromoted, Validity: semreg.ValidityGood, Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessFresh,
			Reasons: []semreg.DefinitionID{}},
		Times:           semreg.Times{ReceivedAt: now, EvaluatedAt: now},
		FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy:replay", Version: "1.0.0", FreshForNS: "300000000000", RetainForNS: "600000000000", MaxWallUncertaintyNS: "0"},
		BindingID:       &binding, SourceEpochID: &epoch, DriverGeneration: &generation, Evidence: evidence,
		Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:replay:" + label), Kind: semreg.OriginNativeObservation,
			SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: evidence},
	}
}

func (owner *replayOwner) Start(ctx context.Context, session semdriver.Session) (err error) {
	defer func() {
		if err != nil {
			owner.factory.failures <- fmt.Errorf("%s: %w", owner.instance, err)
		}
	}()
	owner.session = session
	if owner.instance == "shadow" {
		if err := owner.commit(ctx, semreg.PublicationBatch{ObservedAt: owner.point(), SourceUpserts: []semreg.SourceDescriptor{owner.sourceRecord()}}, nil); err != nil {
			return err
		}
		owner.factory.shadow <- owner
		return nil
	}
	producer := session.Native().Root()
	resource := owner.resource
	limit := owner.fact("pv.limit.active_power", 5000, "1")
	frequency := owner.fact(replayFrequency, owner.factory.frequency, "1")
	owner.measurement = frequency.CandidateID
	element := semdriver.Element{Subject: semdriver.NodeRef{Bridge: producer.Bridge, ID: resource}, Key: limit.Key}
	source := semdriver.Source{For: element, Producer: producer, PathKey: "active_power_limit", Priority: 10}
	route := semdriver.SettingRoute{
		For: element, Operation: replayPV("pv.operation.set_active_power_limit"),
		Owner: semdriver.SourceRef{For: element, Producer: producer, PathKey: source.PathKey},
		Route: operation.Route{CapabilityInstance: "cap:replay:limit", ServiceInstance: "service:replay:inverter", BindingID: replayBinding},
	}
	unregister, err := session.RegisterExecutor(route, owner)
	if err != nil {
		return err
	}
	owner.unregister = unregister
	evidence := []semreg.EvidenceRef{replayEvidence("inverter")}
	batch := semreg.PublicationBatch{
		ObservedAt:          owner.point(),
		SourceUpserts:       []semreg.SourceDescriptor{owner.sourceRecord()},
		ResourceUpserts:     []semreg.Resource{owner.resourceRecord(semreg.ResourceCurrent, "1")},
		BindingUpserts:      []semreg.NativeBinding{{BindingID: replayBinding, NativeResource: evidence[0], State: semreg.BindingCurrent, Revision: "1"}},
		IdentityLinkUpserts: []semreg.IdentityLink{{BindingID: replayBinding, Resource: &resource, State: semreg.LinkQualified, Basis: evidence, Revision: "1"}},
		FactUpserts: []semreg.FactCandidate{limit, frequency,
			owner.fact("pv.nameplate.production_nominal_maximum", 5000, "1")},
		ServiceUpserts: []semreg.ServiceInstance{{
			InstanceID: route.Route.ServiceInstance, Definition: replayPV("pv.service.inverter"), BindingID: replayBinding,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &resource,
		}},
		CapabilityUpserts: []semreg.CapabilityInstance{{
			InstanceID: route.Route.CapabilityInstance, ServiceInstance: route.Route.ServiceInstance, Definition: replayPV("pv.capability.set_active_power_limit"),
			BindingID: replayBinding, Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			Constraints: []semreg.TypedField{{ID: limit.Key.FactID, Value: replayWatts(2400)}}, ActivationEvidence: evidence, Revision: "1",
		}},
	}
	if err := owner.commit(ctx, batch, func(tx semdriver.PublicationTransaction) error {
		if err := tx.DeclareSource(source); err != nil {
			return err
		}
		return tx.DeclareSettingRoute(route)
	}); err != nil {
		unregister()
		return err
	}
	owner.factory.ready <- owner
	return nil
}

func (owner *replayOwner) FenceWithdrawal() {}

func (owner *replayOwner) Stop(context.Context) semdriver.CloseReport {
	if owner.unregister != nil {
		owner.unregister()
	}
	return semdriver.CloseReport{Confirmed: true}
}

func (owner *replayOwner) commit(ctx context.Context, batch semreg.PublicationBatch, declarations func(semdriver.PublicationTransaction) error) (err error) {
	tx, err := owner.session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Abort(ctx))
		}
	}()
	if err := tx.Stage(batch); err != nil {
		return err
	}
	if declarations != nil {
		if err := declarations(tx); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (owner *replayOwner) update(ctx context.Context, amount int64, revision semreg.Uint64) error {
	fact := owner.fact(replayFrequency, amount, "1")
	fact.CandidateID += "." + semreg.CandidateID(revision)
	if err := owner.commit(ctx, semreg.PublicationBatch{ObservedAt: owner.point(), FactUpserts: []semreg.FactCandidate{fact},
		FactWithdrawals: []semreg.CandidateID{owner.measurement},
	}, nil); err != nil {
		return err
	}
	owner.measurement = fact.CandidateID
	return nil
}

func (owner *replayOwner) Execute(ctx context.Context, dispatch semdriver.Dispatch) (semdriver.Completion, error) {
	select {
	case owner.factory.calls <- dispatch:
	case <-ctx.Done():
		return semdriver.Completion{}, ctx.Err()
	}
	evidence := []semreg.EvidenceRef{replayEvidence("owner acknowledgement")}
	received := owner.point()
	return semdriver.Completion{
		Outcome: operation.OutcomeAcknowledgedUnverified,
		Dispatch: &operation.DispatchEvidence{AttemptID: "attempt:replay",
			Started:  semreg.EvaluationContext{EvaluatedAt: dispatch.AdmittedAt, EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock:replay", Nanoseconds: "1"}},
			Delivery: operation.DeliverySent, PossibleSideEffect: true, Evidence: evidence},
		Acknowledgement: &operation.Acknowledgement{State: operation.AckAccepted, At: received, Evidence: evidence},
		OutcomeEvidence: evidence,
	}, nil
}

func newReplayOwner(frequency int64) *replayOwnerFactory {
	return &replayOwnerFactory{frequency: frequency, ready: make(chan *replayOwner, 1), shadow: make(chan *replayOwner, 1), calls: make(chan semdriver.Dispatch, 16), failures: make(chan error, 2)}
}

func (owner *replayOwner) sourceRecord() semreg.SourceDescriptor {
	return semreg.SourceDescriptor{
		ProtocolID: "protocol.replay", ProfileID: "profile.replay", ProfileVersion: "1", RegistryEvidence: replayEvidence("source"),
		StartedAt: owner.point(), State: semreg.SourceCurrent, Revision: "1",
	}
}

func (owner *replayOwner) setResource(ctx context.Context, state semreg.ResourceState, revision semreg.Uint64) error {
	batch := semreg.PublicationBatch{ObservedAt: owner.point(), ResourceUpserts: []semreg.Resource{
		owner.resourceRecord(state, revision),
	}}
	if state == semreg.ResourceWithdrawn && owner.instance != "shadow" {
		batch.ServiceWithdrawals = []semreg.ServiceInstanceID{"service:replay:inverter"}
		batch.CapabilityWithdrawals = []semreg.CapabilityInstanceID{"cap:replay:limit"}
		batch.FactWithdrawals = []semreg.CandidateID{
			owner.measurement,
			owner.fact("pv.limit.active_power", 5000, "1").CandidateID,
			owner.fact("pv.nameplate.production_nominal_maximum", 5000, "1").CandidateID,
		}
		resource := owner.resource
		batch.IdentityLinkUpserts = []semreg.IdentityLink{{
			BindingID: replayBinding, Resource: &resource, State: semreg.LinkWithdrawn, Basis: []semreg.EvidenceRef{replayEvidence("inverter")}, Revision: "2",
		}}
	}
	return owner.commit(ctx, batch, nil)
}

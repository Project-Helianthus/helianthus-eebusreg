// Package outputpeer publishes admitted vehicle peer observations through scoped SemReg grants.
package outputpeer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	vehicleRoleDimension = "evse.dimension.coordination_peer_role"
	vehiclePeerElement   = "evse.coordination.peer."
)

// Observation carries the addressed peer's native diagnosis payload and field changes.
type Observation = struct {
	Role       string
	Connection any
	Route      string
	Payload    []byte
	Values     []Value
	Absent     []string
	Partial    bool
	Ended      bool
}

// Value is one canonical field decoded from a native observation.
type Value = struct {
	Field string
	Value semreg.Value
}

// Publisher preserves the live peer source and published fields for each vehicle and role.
type Publisher struct {
	mu      sync.Mutex
	session semdriver.ObservationSession
	sources map[peerPublicationSource]bool
	peers   map[vehiclePeerRole]vehiclePeerSource
}

type vehiclePeerRole struct {
	vehicle semreg.ResourceID
	role    string
}

type peerPublicationSource struct {
	asset  semreg.AssetID
	source semreg.SourceID
	epoch  semreg.SourceEpochID
}

type vehiclePeerSource struct {
	owner peerPublicationSource
	known map[string]uint64
	bound bool
	last  Observation
}

// NewPublisher creates the publisher for one managed observer session.
func NewPublisher(session semdriver.ObservationSession) *Publisher {
	return &Publisher{
		session: session, sources: map[peerPublicationSource]bool{}, peers: map[vehiclePeerRole]vehiclePeerSource{},
	}
}

// Observe applies a diagnosis received on the selected native connection.
func (p *Publisher) Observe(resource semreg.ResourceID, event Observation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.publish(context.Background(), resource, event)
}

// Current reports whether all requested fields belong to the selected live route.
func (p *Publisher) Current(resource semreg.ResourceID, role string, connection any, route string, fields ...string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	known := p.peers[vehiclePeerRole{vehicle: resource, role: role}]
	return !known.last.Ended && known.last.Connection == connection && known.last.Route == route &&
		!slices.ContainsFunc(fields, func(field string) bool { return known.known[field] == 0 })
}

func (p *Publisher) publish(ctx context.Context, resource semreg.ResourceID, event Observation) error {
	role := vehiclePeerRole{vehicle: resource, role: event.Role}
	previous := p.peers[role]
	if event.Ended && previous.last.Connection != event.Connection {
		return nil
	}
	values, absent := event.Values, slices.Clone(event.Absent)
	publication, err := p.session.OpenObservation(resource)
	if err != nil {
		return err
	}
	batch, err := publication.Prepare(nil)
	if err != nil {
		return err
	}

	owner := peerPublicationSource{asset: batch.AssetID, source: batch.SourceID, epoch: batch.SourceEpochID}
	if previous.owner != owner {
		previous = vehiclePeerSource{owner: owner, known: map[string]uint64{}}
	}
	next := previous
	next.known = maps.Clone(previous.known)
	if event.Ended {
		event.Route = previous.last.Route
	}
	routeChanged := previous.last.Route != event.Route
	if routeChanged {
		next.known = make(map[string]uint64)
		next.bound = false
	}
	next.last = event
	replaced := previous.last.Connection != nil && previous.last.Connection != event.Connection
	if replaced || routeChanged || event.Ended {
		for field := range previous.known {
			if !slices.ContainsFunc(values, func(value Value) bool { return value.Field == field }) {
				absent = append(absent, field)
			}
		}
	}
	if len(values)+len(absent) == 0 {
		p.peers[role] = next
		return nil
	}

	bindingProof, err := peerDiagnosisEvidence([]string{string(owner.source), string(role.vehicle), role.role, event.Route})
	if err != nil {
		return err
	}
	binding := semreg.NativeBindingID("binding:vehicle-peer:" + string(bindingProof.Digest))
	if len(values) > 0 && !next.bound {
		next.bound = true
		batch.BindingUpserts = []semreg.NativeBinding{{BindingID: binding, NativeResource: bindingProof, State: semreg.BindingCurrent, Revision: "1"}}
		batch.IdentityLinkUpserts = []semreg.IdentityLink{{BindingID: binding, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{bindingProof}, Revision: "1", Resource: &resource}}
	}
	if !p.sources[owner] {
		sourceProof, err := peerDiagnosisEvidence("eebus vehicle peer diagnosis")
		if err != nil {
			return err
		}
		batch.SourceUpserts = []semreg.SourceDescriptor{{
			ProtocolID: "protocol.eebus", ProfileID: "profile.eebus.vehicle_peer", ProfileVersion: "1.0.1",
			RegistryEvidence: sourceProof, StartedAt: batch.ObservedAt, State: semreg.SourceCurrent, Revision: "1",
		}}
	}
	evidence, err := peerDiagnosisEvidence(struct {
		Route   string
		Partial bool
		Data    json.RawMessage
	}{event.Route, event.Partial, event.Payload})
	if err != nil {
		return err
	}

	var sources []semdriver.Source
	root := p.session.Native().Root()
	for _, field := range values {
		revision := next.known[field.Field] + 1
		fact := peerDiagnosisFact(batch, resource, role.role, binding, field, evidence, publication.FreshnessPolicy(), revision)
		batch.FactUpserts = append(batch.FactUpserts, fact)
		sources = append(sources, semdriver.Source{
			For:      semdriver.Element{Subject: semdriver.NodeRef{Bridge: root.Bridge, ID: resource}, Key: fact.Key},
			Producer: root, PathKey: string(fact.CandidateID), Priority: publication.Priority(),
			Via: []semdriver.NodeRef{},
		})
		next.known[field.Field] = revision
	}
	priorBinding := binding
	if previous.bound && routeChanged {
		proof, err := peerDiagnosisEvidence([]string{string(owner.source), string(role.vehicle), role.role, previous.last.Route})
		if err != nil {
			return err
		}
		priorBinding = semreg.NativeBindingID("binding:vehicle-peer:" + string(proof.Digest))
		for field := range previous.known {
			batch.FactWithdrawals = append(batch.FactWithdrawals, diagnosisCandidateID(priorBinding, field))
		}
	} else {
		seenAbsent := make(map[string]bool, len(absent))
		for _, field := range absent {
			if previous.known[field] > 0 && !seenAbsent[field] {
				batch.FactWithdrawals = append(batch.FactWithdrawals, diagnosisCandidateID(priorBinding, field))
				delete(next.known, field)
				seenAbsent[field] = true
			}
		}
	}
	if len(batch.FactUpserts)+len(batch.FactWithdrawals) == 0 {
		p.peers[role] = next
		return nil
	}
	if err := stagePeerDiagnosis(ctx, publication, batch, sources); err != nil {
		return err
	}
	p.sources[owner] = true
	p.peers[role] = next
	return nil
}

func stagePeerDiagnosis(ctx context.Context, publication semdriver.ObservationPublication, batch semreg.PublicationBatch, sources []semdriver.Source) error {
	tx, err := publication.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Abort(ctx) }()
	if err := tx.Stage(batch); err != nil {
		return err
	}
	for i, source := range sources {
		if err := tx.DeclareSource(source); err != nil {
			return err
		}
		if err := tx.StageSample(semdriver.Sample{From: source, Candidate: batch.FactUpserts[i]}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func peerDiagnosisEvidence(raw any) (semreg.EvidenceRef, error) {
	bytes, err := json.Marshal(raw)
	if err != nil {
		return semreg.EvidenceRef{}, err
	}
	digest := semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256(bytes)))
	return semreg.EvidenceRef{Owner: "eebus.output", Kind: "native.observation", Digest: digest,
		Contract: "eebus.output/v1", Access: semreg.EvidenceAccessAuthorized, Redaction: semreg.RedactionNone}, nil
}

func diagnosisCandidateID(binding semreg.NativeBindingID, field string) semreg.CandidateID {
	return semreg.CandidateID(string(binding) + ":" + field)
}

func peerDiagnosisFact(batch semreg.PublicationBatch, resource semreg.ResourceID, role string, binding semreg.NativeBindingID,
	field Value, proof semreg.EvidenceRef, policy semreg.FreshnessPolicy, revision uint64) semreg.FactCandidate {
	subject := string(resource)
	id := diagnosisCandidateID(binding, field.Field)
	return semreg.FactCandidate{
		CandidateID: id,
		Key: semreg.FactKey{PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: semreg.DefinitionID(vehiclePeerElement + field.Field),
			Dimensions: []semreg.Dimension{
				{ID: vehicleRoleDimension, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: vehicleRoleDimension, Token: role, Known: true}}},
				{ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}},
			}},
		Value: &field.Value,
		Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified,
			Promotion: semreg.PromotionPromoted, Validity: semreg.ValidityGood, Availability: semreg.AvailabilityAvailable,
			Freshness: semreg.FreshnessFresh, Reasons: []semreg.DefinitionID{}},
		Times: semreg.Times{ReceivedAt: batch.ObservedAt, EvaluatedAt: batch.ObservedAt}, FreshnessPolicy: policy,
		BindingID: &binding, SourceEpochID: &batch.SourceEpochID, DriverGeneration: &batch.DriverGeneration,
		Origin: semreg.OriginRef{OriginID: semreg.OriginID(fmt.Sprintf("origin:%s", id)), Kind: semreg.OriginNativeObservation,
			SourceID: &batch.SourceID, SourceEpochID: &batch.SourceEpochID, BindingID: &binding, Evidence: []semreg.EvidenceRef{proof}},
		Evidence: []semreg.EvidenceRef{proof}, Revision: semreg.Uint64(strconv.FormatUint(revision, 10)),
	}
}

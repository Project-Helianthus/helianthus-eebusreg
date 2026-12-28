package eebusfacade

import (
	"context"
	"sync"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// observationCommits keeps the publishers of an instance from committing one
// source at the same time: its session holds one transaction and one sequence.
var observationCommits sync.Mutex

// observationSource describes the source through which this driver observes a
// granted resource. The host gives an observer one source and epoch for each
// resource and the profile of an epoch cannot change, so every publisher of the
// instance declares this descriptor and keeps its provenance in its own
// bindings and evidence.
var observationSource = semreg.SourceDescriptor{
	ProtocolID: "protocol.eebus", ProfileID: "profile.eebus-inbound", ProfileVersion: "1",
	RegistryEvidence: semreg.EvidenceRef{
		Owner: "eebus.inbound", Kind: "native.observation",
		Digest:   "sha256:c272dd201c92991e8380cabe0db6a46fc189ec7fbc49e25abdb9ebd62a27b1c0",
		Contract: "eebus.inbound/v1", Access: semreg.EvidenceAccessAuthorized, Redaction: semreg.RedactionNone,
	},
	StartedAt: semreg.TimePoint{UnixNanoseconds: "0", ClockID: "clock.utc", UncertaintyNS: "0"},
	State:     semreg.SourceCurrent, Revision: "1",
}

// CommitObservation commits an observation batch of a granted resource. Each
// fact of the batch is a sample produced by the observer's root with the priority
// of the grant. A non-nil binding is declared with an identity link that names
// the resource. A batch with facts declares the observation source. The batch is
// stamped again, because another publisher of the source can have committed
// since it was prepared.
func CommitObservation(ctx context.Context, publication semdriver.ObservationPublication, root semdriver.NodeRef,
	resource semreg.ResourceID, batch semreg.PublicationBatch, declare *semreg.NativeBinding,
) error {
	if declare != nil {
		binding := *declare
		binding.State, binding.Revision = semreg.BindingCurrent, "1"
		batch.BindingUpserts = []semreg.NativeBinding{binding}
		batch.IdentityLinkUpserts = []semreg.IdentityLink{{
			BindingID: binding.BindingID, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{binding.NativeResource},
			Revision: "1", Resource: &resource,
		}}
	}
	observationCommits.Lock()
	defer observationCommits.Unlock()
	records := batch
	batch, err := publication.Prepare(nil)
	if err != nil {
		return err
	}
	// The host stamps the identities of the records when it accepts them.
	batch.BindingUpserts, batch.IdentityLinkUpserts = records.BindingUpserts, records.IdentityLinkUpserts
	batch.FactUpserts, batch.FactWithdrawals = records.FactUpserts, records.FactWithdrawals
	if len(batch.FactUpserts) > 0 {
		source := observationSource
		source.SourceID, source.SourceEpochID = batch.SourceID, batch.SourceEpochID
		batch.SourceUpserts = []semreg.SourceDescriptor{source}
	}
	tx, err := publication.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Abort(ctx) }()
	if err := tx.Stage(batch); err != nil {
		return err
	}
	for _, fact := range batch.FactUpserts {
		source := semdriver.Source{
			For:      semdriver.Element{Subject: semdriver.NodeRef{Bridge: root.Bridge, ID: resource}, Key: fact.Key},
			Producer: root, PathKey: string(fact.CandidateID), Priority: publication.Priority(),
			Via: []semdriver.NodeRef{},
		}
		if err := tx.DeclareSource(source); err != nil {
			return err
		}
		if err := tx.StageSample(semdriver.Sample{From: source, Candidate: fact}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

package eebusfacade

import (
	"context"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// CommitObservation commits an observation batch of a granted resource. Each
// fact of the batch is a sample produced by the observer's root with the priority
// of the grant. A non-nil binding is declared with an identity link that names
// the resource.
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

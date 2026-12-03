package inbound

import (
	"context"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestRevocationWithdrawsPublishedCandidatesOnce(t *testing.T) {
	ctx := context.Background()
	publisher, err := New(electricalScope("instance.grid"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	remote := gridRemote()
	if _, err := publisher.Apply(ctx, session, []Remote{remote}); err != nil {
		t.Fatal(err)
	}
	var expected []semreg.CandidateID
	for _, fact := range session.batches[0].FactUpserts {
		expected = append(expected, fact.CandidateID)
	}
	if len(expected) == 0 {
		t.Fatal("the remote did not publish facts")
	}
	if _, err := publisher.Revoke(ctx, session, remote.SKI); err != nil {
		t.Fatal(err)
	}
	withdrawn := session.batches[1]
	if len(withdrawn.FactUpserts) != 0 || !slices.Equal(withdrawn.FactWithdrawals, expected) {
		t.Fatalf("revocation published %d upserts and %d withdrawals, want zero upserts and %d exact withdrawals",
			len(withdrawn.FactUpserts), len(withdrawn.FactWithdrawals), len(expected))
	}
	if _, err := publisher.Revoke(ctx, session, remote.SKI); err != nil {
		t.Fatal(err)
	}
	repeated := session.batches[2]
	if len(repeated.FactWithdrawals) != 0 || len(repeated.FactUpserts) != 0 {
		t.Fatal("repeated revocation changed the same facts again")
	}
}

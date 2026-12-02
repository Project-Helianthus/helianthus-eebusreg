package base

import (
	"context"
	"errors"
	"testing"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestOutputResumesFromNewCaptureAfterExpiredHistory(t *testing.T) {
	ref := graph.CutRef{CutID: "sha256:d51a287db0fd8a4708e90c0079b74e4a0f4e3e1f9802f1e1495c67b3a24bbbaf", Completeness: graph.CutComplete}
	base := newFeedScript(ref)
	base.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref})
	base.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	input := &resynchronizedFeed{feedScript: base}
	err := New(nil, true, nil).StartOutput(context.Background(), input, nil)
	if !errors.Is(err, errResumeBaselineObserved) || input.resumeCalls != 2 {
		t.Fatalf("output did not resume from the new capture baseline: calls %d, error %v", input.resumeCalls, err)
	}
}

var errResumeBaselineObserved = errors.New("observed resume baseline")

type resynchronizedFeed struct {
	*feedScript
	resumeCalls int
}

func (feed *resynchronizedFeed) Resume(_ context.Context, cursor semdriver.Cursor, _ semdriver.Filter) (semdriver.Changes, error) {
	feed.resumeCalls++
	if cursor != (semdriver.Cursor{}) {
		return semdriver.Changes{}, errors.New("used expired cursor after recapture")
	}
	if feed.resumeCalls == 1 {
		return semdriver.Changes{Cursor: semdriver.Cursor{Incarnation: "offline", Position: "1"}, Resync: true}, nil
	}
	return semdriver.Changes{}, errResumeBaselineObserved
}

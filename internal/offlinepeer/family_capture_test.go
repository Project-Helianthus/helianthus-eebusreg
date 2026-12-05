package offlinepeer

import (
	"context"
	"testing"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestCaptureFamilySessionWithoutMarker(t *testing.T) {
	ready, settled := make(chan struct{}), make(chan struct{})
	close(ready)
	session := CaptureFamilySession(ready, settled, nil)(familyMarkerTestSession{})
	input := session.SemanticInput()
	if _, err := input.Capture(context.Background(), semdriver.Filter{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-settled:
		t.Fatal("startup signaled before Resume")
	default:
	}
	if _, err := input.Resume(context.Background(), semdriver.Cursor{}, semdriver.Filter{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-settled:
	default:
		t.Fatal("first Resume did not signal startup")
	}
}

type familyMarkerTestSession struct{ fixtureHostSession }

func (familyMarkerTestSession) SemanticInput() semdriver.SemanticInput {
	return familyMarkerTestInput{}
}

type familyMarkerTestInput struct{ semdriver.SemanticInput }

func (familyMarkerTestInput) Capture(context.Context, semdriver.Filter) (semdriver.SemanticCut, error) {
	return semdriver.SemanticCut{}, nil
}

func (familyMarkerTestInput) Resume(context.Context, semdriver.Cursor, semdriver.Filter) (semdriver.Changes, error) {
	return semdriver.Changes{}, nil
}

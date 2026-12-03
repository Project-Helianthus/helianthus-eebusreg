package offlinepeer

import (
	"context"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// WaitForInitialPublication delays a fixture's semantic capture until the host's
// initial owner publications have settled, without replacing the input port.
func WaitForInitialPublication(ready <-chan struct{}) func(semdriver.Session) semdriver.Session {
	return func(session semdriver.Session) semdriver.Session {
		return initialCutSession{fixtureHostSession: session.(fixtureHostSession), ready: ready}
	}
}

// fixtureHostSession preserves the host's additional publication ports.
type fixtureHostSession interface {
	semdriver.ResourceIdentitySession
	semdriver.ObservationSession
}

type initialCutSession struct {
	fixtureHostSession
	ready <-chan struct{}
}

func (s initialCutSession) SemanticInput() semdriver.SemanticInput {
	return settledInput{SemanticInput: s.fixtureHostSession.SemanticInput(), ready: s.ready}
}

type settledInput struct {
	semdriver.SemanticInput
	ready <-chan struct{}
}

func (in settledInput) Capture(ctx context.Context, filter semdriver.Filter) (semdriver.SemanticCut, error) {
	// The fixture tests dispatch after its owners have published. Let the
	// real capture establish its resume cursor at the settled startup cut.
	select {
	case <-in.ready:
		return in.SemanticInput.Capture(ctx, filter)
	case <-ctx.Done():
		return semdriver.SemanticCut{}, ctx.Err()
	}
}

package offlinepeer

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

// FamilyThermalValidator supplies the pinned pack for scalar capability checks.
func FamilyThermalValidator() semreg.PackValidator {
	return thermal.New()
}

// CaptureFamilySession waits for the fixture's owners, signals the first resume
// after startup capture, and records the real scoped operation results.
func CaptureFamilySession(ready <-chan struct{}, settled chan<- struct{}, mark func(string)) func(semdriver.Session) semdriver.Session {
	return func(session semdriver.Session) semdriver.Session {
		return &familySession{
			initialCutSession: initialCutSession{fixtureHostSession: session.(fixtureHostSession), ready: ready},
			settled:           settled,
			mark:              mark,
		}
	}
}

type familySession struct {
	initialCutSession
	settled chan<- struct{}
	mark    func(string)
	capture atomic.Bool
	once    sync.Once
	mu      sync.Mutex
	results []semdriver.OperationResult
}

// FamilyScopedResults returns the scoped invocation snapshot function for a
// Session wrapped by CaptureFamilySession.
func FamilyScopedResults(session semdriver.Session) func() []semdriver.OperationResult {
	fixture := session.(*familySession)
	return func() []semdriver.OperationResult {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return slices.Clone(fixture.results)
	}
}

func (s *familySession) ScopedOperations() semdriver.ScopedOperations {
	return familyOperations{ScopedOperations: s.initialCutSession.ScopedOperations(), fixture: s}
}

type familyOperations struct {
	semdriver.ScopedOperations
	fixture *familySession
}

func (ops familyOperations) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	result, err := ops.ScopedOperations.Invoke(ctx, request)
	ops.fixture.mu.Lock()
	defer ops.fixture.mu.Unlock()
	ops.fixture.results = append(ops.fixture.results, result)
	return result, err
}

func (s *familySession) SemanticInput() semdriver.SemanticInput {
	return familyInput{SemanticInput: s.initialCutSession.SemanticInput(), fixture: s}
}

type familyInput struct {
	semdriver.SemanticInput
	fixture *familySession
}

func (input familyInput) Capture(ctx context.Context, filter semdriver.Filter) (semdriver.SemanticCut, error) {
	first := input.fixture.capture.CompareAndSwap(false, true)
	if first {
		input.fixture.mark("capture entered")
	}
	cut, err := input.SemanticInput.Capture(ctx, filter)
	if first {
		if err == nil {
			input.fixture.mark("capture returned")
		} else {
			input.fixture.mark("capture failed")
		}
	}
	return cut, err
}

func (input familyInput) Resume(ctx context.Context, cursor semdriver.Cursor, filter semdriver.Filter) (semdriver.Changes, error) {
	input.fixture.once.Do(func() {
		input.fixture.mark("resume entered")
		close(input.fixture.settled)
	})
	return input.SemanticInput.Resume(ctx, cursor, filter)
}

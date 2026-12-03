package eebusruntime

import (
	"context"
	"sync"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

type facadeRuntimeBackend struct {
	backend     eebusfacade.Backend
	mu          sync.Mutex
	closing     bool
	terminal    SnapshotV1
	hasTerminal bool
}

// startWorkerLocked consumes the caller's runtime lock. The production facade
// publishes its first native snapshot before managed callers may read it.
func (runtime *runtimeImplementation) startWorkerLocked(ctx context.Context, attempt *runtimeStartAttempt, backend runtimeBackend) error {
	runCtx, runCancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	runtime.backend = backend
	runtime.cancel = runCancel
	runtime.done = done
	if runtime.adminBackend != nil {
		if adminBackend, ok := backend.(operatorAdminV1Backend); ok {
			runtime.adminBackend.attach(adminBackend)
		}
	}
	runtime.started = true
	publish := runtime.publishSnapshot
	var initial chan struct{}
	if _, native := backend.(*facadeRuntimeBackend); native {
		initial = make(chan struct{})
		var first sync.Once
		publish = func(snapshot SnapshotV1) {
			runtime.publishSnapshot(snapshot)
			first.Do(func() { close(initial) })
		}
	}
	go runtime.runBackend(runCtx, backend, done, publish)
	var startErr error
	if initial != nil {
		runtime.mu.Unlock()
		select {
		case <-initial:
		case <-done:
		case <-ctx.Done():
		}
		runtime.mu.Lock()
		startErr = runtime.initialSnapshotResultLocked(ctx)
		if startErr != nil && runtime.workerErr == nil && !runtime.shutdown {
			runtime.retainWorkerErrorLocked(startErr)
		}
	}
	runtime.finishStartAttemptLocked(attempt, startErr)
	runtime.mu.Unlock()
	if startErr != nil && startErr != ErrRuntimeShutdown {
		_ = runtime.Shutdown()
	}
	return startErr
}

func (runtime *runtimeImplementation) initialSnapshotResultLocked(ctx context.Context) error {
	switch {
	case runtime.shutdown:
		return ErrRuntimeShutdown
	case runtime.workerErr != nil:
		return runtime.workerErr
	case ctx.Err() != nil:
		return ctx.Err()
	case !runtime.hasSnapshot:
		return errRuntimeSnapshotUnavailable
	default:
		return nil
	}
}

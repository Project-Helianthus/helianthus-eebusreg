package eebusruntime

import (
	"context"
	"errors"
	"testing"
)

func TestNativeStartupCancellationClosesBackendBeforeFirstSnapshot(t *testing.T) {
	backend := &pendingSnapshotBackend{running: make(chan struct{}), closed: make(chan struct{})}
	instance, err := newRuntime(validRuntimeConfig(t.TempDir()), func(context.Context, Config) (runtimeBackend, error) {
		return &facadeRuntimeBackend{backend: backend}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan error, 1)
	go func() { started <- instance.Start(ctx) }()
	<-backend.running
	cancel()
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("Start error = %v, want cancellation", err)
	}
	select {
	case <-backend.closed:
	default:
		t.Fatal("canceled startup left the native backend open")
	}
}

func TestNativeShutdownJoinsStartupWaitingForSnapshot(t *testing.T) {
	backend := &pendingSnapshotBackend{running: make(chan struct{}), closed: make(chan struct{})}
	instance, err := newRuntime(validRuntimeConfig(t.TempDir()), func(context.Context, Config) (runtimeBackend, error) {
		return &facadeRuntimeBackend{backend: backend}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { started <- instance.Start(context.Background()) }()
	<-backend.running
	if err := instance.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := <-started; !errors.Is(err, ErrRuntimeShutdown) {
		t.Fatalf("Start error = %v, want shutdown", err)
	}
	select {
	case <-backend.closed:
	default:
		t.Fatal("shutdown left the native backend open")
	}
}

type pendingSnapshotBackend struct {
	running, closed chan struct{}
}

func (backend *pendingSnapshotBackend) Run(ctx context.Context, _ func([]byte)) error {
	close(backend.running)
	<-ctx.Done()
	return nil
}

func (backend *pendingSnapshotBackend) Close() error {
	close(backend.closed)
	return nil
}

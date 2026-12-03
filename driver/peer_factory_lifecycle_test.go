package driver

import (
	"context"
	"testing"
)

func TestPeerFactoryReleasesNativeNodeWhenPairingSetupFails(t *testing.T) {
	runtime := &startupPeerRuntime{}
	instance := &peerInstance{runtime: runtime}
	if err := instance.Start(context.Background(), &pairingSession{}); err == nil || err.Error() != "native registry is unavailable" {
		t.Fatalf("Start error = %v, want missing native registry", err)
	}
	if runtime.starts != 1 || runtime.stops != 1 || instance.started || instance.session != nil {
		t.Fatalf("failed startup left ownership active: starts=%d stops=%d started=%t session=%v",
			runtime.starts, runtime.stops, instance.started, instance.session)
	}
}

func TestPeerFactoryRejectsStartDuringPairingRollback(t *testing.T) {
	runtime := &startupPeerRuntime{stopping: make(chan struct{}), release: make(chan struct{})}
	instance := &peerInstance{runtime: runtime}
	first := make(chan error, 1)
	go func() { first <- instance.Start(context.Background(), &pairingSession{}) }()
	<-runtime.stopping
	second := instance.Start(context.Background(), nil)
	close(runtime.release)
	if err := <-first; err == nil {
		t.Fatal("paired setup failure succeeded")
	}
	if second == nil || runtime.starts != 1 || instance.started || instance.session != nil {
		t.Fatalf("concurrent start entered rollback: second=%v starts=%d started=%t session=%v",
			second, runtime.starts, instance.started, instance.session)
	}
}

type startupPeerRuntime struct {
	pairingRuntime
	starts, stops     int
	stopping, release chan struct{}
}

func (runtime *startupPeerRuntime) Start(ctx context.Context) error {
	runtime.starts++
	return runtime.pairingRuntime.Start(ctx)
}

func (runtime *startupPeerRuntime) Shutdown() error {
	runtime.stops++
	if runtime.stopping != nil {
		close(runtime.stopping)
		<-runtime.release
	}
	return nil
}

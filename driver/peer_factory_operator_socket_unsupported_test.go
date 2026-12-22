//go:build !linux

package driver

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
)

func TestOperatorSocketNeedsLinux(t *testing.T) {
	directory := shortTempDir(t)
	explicit, _ := planFixture(t, filepath.Join(directory, "state"), filepath.Join(directory, "operator"))
	if stop, err := explicit.ServeOperator(PrimaryInstance, http.NotFoundHandler()); err == nil || stop != nil {
		t.Fatalf("explicit directory served without a peer credential: %v", err)
	}
	factory, plan := planFixture(t, filepath.Join(directory, "state"), "")
	instance, err := factory.Construct(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	peer := instance.(*peerInstance)
	peer.started = true
	for range 2 {
		stop, err := factory.ServeOperator(PrimaryInstance, http.NotFoundHandler())
		if err != nil {
			t.Fatal(err)
		}
		if got := peer.readiness(); got != (operatorReadiness{processReady, readinessDegraded, degradedAdminBoundaryUnavailable}) {
			t.Fatalf("readiness = %+v", got)
		}
		if err := stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

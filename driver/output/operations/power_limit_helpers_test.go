package operations

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func baseTime() time.Time {
	return time.Date(2000, 1, 2, 3, 4, 5, 0, time.UTC)
}

func later(at time.Time, delay time.Duration) time.Time {
	return at.Add(delay)
}

func pointer(v int64) *int64 {
	return &v
}

func openDeclared(t *testing.T, directory, resource string, use UseCase, watts int64, family string, at time.Time) *Service {
	t.Helper()
	service, err := Open(directory, resource, use, Source{
		Family:   family,
		Declared: pointer(watts),
	}, at)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !service.Started() {
		t.Fatalf("service did not start: %s", service.Loss())
	}
	return service
}

func routeResult(result RouteResult, calls *int) Route {
	return func() RouteResult {
		if calls != nil {
			*calls++
		}
		return result
	}
}

func activeWire(use UseCase) int64 {
	if use == UseCaseProduction {
		return -1000
	}
	return 1000
}

func acceptActive(t *testing.T, service *Service, at time.Time, watts int64, duration time.Duration) Decision {
	t.Helper()
	var calls int
	decision, err := service.WriteLimit(at, LimitWrite{
		Active:    true,
		WireWatts: watts,
		Duration:  duration,
		Route:     routeResult(RouteResultReadbackConfirmed, &calls),
	})
	if err != nil {
		t.Fatalf("write limit: %v", err)
	}
	if calls != 1 {
		t.Fatalf("route calls = %d, want 1", calls)
	}
	if decision.Reply != ReplyACK || !decision.Applied || decision.State != StateLimited {
		t.Fatalf("accepted limit = %+v", decision)
	}
	return decision
}

func sendHeartbeat(t *testing.T, service *Service, at time.Time) {
	t.Helper()
	if _, err := service.Heartbeat(at); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
}

func enterLimited(t *testing.T, service *Service, at time.Time, watts int64, duration time.Duration) time.Time {
	t.Helper()
	sendHeartbeat(t, service, at)
	acceptActive(t, service, later(at, time.Second), watts, duration)
	return later(at, time.Second)
}

func enterControlled(t *testing.T, service *Service, at time.Time) time.Time {
	t.Helper()
	sendHeartbeat(t, service, at)
	decision, err := service.WriteLimit(later(at, time.Second), LimitWrite{
		Active: false,
		Route:  routeResult(RouteResultAccepted, nil),
	})
	if err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if decision.State != StateUnlimitedControlled || !decision.Release {
		t.Fatalf("controlled entry = %+v", decision)
	}
	return later(at, time.Second)
}

func requireEqual[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func writeSentinel(t *testing.T, directory, name, payload string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func sentinelUnchanged(t *testing.T, path, payload string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("sentinel %s changed to %q", path, got)
	}
}

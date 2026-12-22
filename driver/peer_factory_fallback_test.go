package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type startRuntime struct {
	*pairingRuntime
	name        string
	events      *[]string
	startErr    error
	shutdownErr error
	onShutdown  func()
}

func (runtime *startRuntime) Start(ctx context.Context) error {
	*runtime.events = append(*runtime.events, runtime.name+" start")
	if runtime.startErr != nil {
		return runtime.startErr
	}
	return runtime.pairingRuntime.Start(ctx)
}

func (runtime *startRuntime) Shutdown() error {
	*runtime.events = append(*runtime.events, runtime.name+" close")
	if runtime.onShutdown != nil {
		runtime.onShutdown()
	}
	return runtime.shutdownErr
}

type startWorld struct {
	*consoleWorld
	operator *startRuntime
	readOnly *startRuntime
	events   []string
}

func newStartWorld(t *testing.T) *startWorld {
	t.Helper()
	created, err := New("heating.east", eebusruntime.Config{
		Enabled: true, StateRoot: filepath.Join(t.TempDir(), "state"), Interface: "test-interface",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4711"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	session := &pairingSession{
		root:    semdriver.NodeRef{Bridge: "bridge.eebus", ID: semreg.ResourceID("installations/lab/instances/eebusreg/heating.east")},
		methods: map[string]semdriver.NativeMethod{},
	}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	clock := &consoleClock{now: rawFixtureTime()}
	instance := created.(*peerInstance)
	world := &startWorld{consoleWorld: &consoleWorld{
		pairingWorld: &pairingWorld{instance: instance, session: session},
		admin:        &consoleAdmin{snapshot: consoleSnapshot(clock.read())}, clock: clock, audit: &auditLog{},
	}}
	snapshot := topologySnapshot(t, clock.read())
	world.operator = &startRuntime{pairingRuntime: &pairingRuntime{snapshot: snapshot}, name: "operator", events: &world.events, startErr: errors.New("listener: address already in use 192.0.2.10")}
	world.readOnly = &startRuntime{pairingRuntime: &pairingRuntime{snapshot: snapshot}, name: "read-only", events: &world.events}
	instance.runtime, instance.admin, instance.readOnly = world.operator, world.admin, world.readOnly
	return world
}

func (world *startWorld) readiness(t *testing.T) operatorReadiness {
	t.Helper()
	status := operatorStatus{}
	if err := json.Unmarshal(world.consoleWorld.operator(t, "status", `{}`).Data, &status); err != nil {
		t.Fatal(err)
	}
	return status.Readiness
}

func assertEvents(t *testing.T, world *startWorld, want ...string) {
	t.Helper()
	if !slices.Equal(world.events, want) {
		t.Fatalf("runtime events = %q; want %q", world.events, want)
	}
}

func TestOperatorStartFailureServesReadOnly(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)
	world := newStartWorld(t)
	if err := world.instance.Start(context.Background(), world.session); err != nil {
		t.Fatal(err)
	}
	assertEvents(t, world, "operator start", "operator close", "read-only start")
	if got := world.readiness(t); got != (operatorReadiness{processReady, readinessDegraded, degradedListenerUnavailable}) {
		t.Fatalf("readiness = %+v", got)
	}
	for _, method := range []string{"runtime_status_get", "services_list", "sessions_list", "topology_get", "pairing_status_get", "snapshot_capture"} {
		if reply := world.nativeRead(context.Background(), t, method, ``); reply.Error != nil || string(reply.Data) == "null" {
			t.Fatalf("%s = %s", method, reply.body)
		}
	}
	if rows := []pairingRemote(nil); json.Unmarshal(world.read(t, "remotes"), &rows) != nil || len(rows) != 1 || rows[0].SKI != fixtureSKI {
		t.Fatalf("remotes = %+v", rows)
	}
	if world.readOnly.sourceNotice == nil {
		t.Fatal("the read-only runtime has no source notice")
	}
	if body, err := world.invoke(context.Background(), "open_pairing_window", []byte(`{"duration_ns":1}`)); err == nil || err.Error() != "admin_boundary_unavailable" {
		t.Fatalf("open_pairing_window = %s, %v", body, err)
	}
	if _, err := world.session.reader("pairing_status")(context.Background()); err == nil {
		t.Fatal("the pairing status was read without an administration runtime")
	}
	if len(world.admin.views) != 0 {
		t.Fatalf("the closed administration runtime was called: %v", world.admin.views)
	}
	if !strings.Contains(logged.String(), string(degradedListenerUnavailable)) || strings.Contains(logged.String(), "192.0.2.10") || strings.Contains(logged.String(), "already in use") {
		t.Fatalf("log = %s", logged.String())
	}
	if report := world.instance.Stop(context.Background()); !report.Confirmed || report.Err != nil {
		t.Fatalf("stop = %+v", report)
	}
	assertEvents(t, world, "operator start", "operator close", "read-only start", "read-only close")
}

func TestOperatorStartNeedsNoFallback(t *testing.T) {
	world := newStartWorld(t)
	world.operator.startErr = nil
	if err := world.instance.Start(context.Background(), world.session); err != nil {
		t.Fatal(err)
	}
	if got := world.readiness(t); got.EEBus != readinessReady {
		t.Fatalf("readiness = %+v", got)
	}
	world.instance.Stop(context.Background())
	assertEvents(t, world, "operator start", "operator close")
}

func TestReadOnlyRuntimeStartsOnlyAfterAProvenClose(t *testing.T) {
	closeErr := errors.New("close failed")
	for _, test := range []struct {
		name    string
		prepare func(*startWorld, context.CancelFunc)
		reason  degradedReason
		want    []string
	}{
		{"close failed", func(world *startWorld, _ context.CancelFunc) { world.operator.shutdownErr = closeErr }, degradedListenerUnavailable, []string{"operator start", "operator close"}},
		{"withdrawn during the close", func(world *startWorld, _ context.CancelFunc) {
			world.operator.onShutdown = world.instance.FenceWithdrawal
		}, degradedListenerUnavailable, []string{"operator start", "operator close"}},
		{"cancelled during the close", func(world *startWorld, cancel context.CancelFunc) { world.operator.onShutdown = cancel }, degradedListenerUnavailable, []string{"operator start", "operator close"}},
		{"read-only start failed", func(world *startWorld, _ context.CancelFunc) {
			world.readOnly.startErr = errors.New("protected credentials are unavailable")
		}, degradedLocalIdentityUnavailable, []string{"operator start", "operator close", "read-only start", "read-only close"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newStartWorld(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			test.prepare(world, cancel)
			err := world.instance.Start(ctx, world.session)
			if !errors.Is(err, world.operator.startErr) || world.operator.shutdownErr != nil && !errors.Is(err, closeErr) {
				t.Fatalf("start = %v", err)
			}
			assertEvents(t, world, test.want...)
			if got := world.instance.readiness(); got != (operatorReadiness{processReady, readinessDegraded, test.reason}) {
				t.Fatalf("readiness = %+v", got)
			}
			if len(world.session.methods) != 0 {
				t.Fatal("a failed start registered methods")
			}
		})
	}
}

func TestStartFailureClassification(t *testing.T) {
	for message, want := range map[string]degradedReason{
		"listener refused": degradedListenerUnavailable, "bind failed": degradedListenerUnavailable,
		"listen tcp 192.0.2.4:4712": degradedListenerUnavailable, "Address already in use": degradedListenerUnavailable,
		"eebus runtime protected credentials are unavailable": degradedLocalIdentityUnavailable,
		"certificate expired":       degradedLocalIdentityUnavailable,
		"local identity is missing": degradedLocalIdentityUnavailable, "private key rejected": degradedLocalIdentityUnavailable,
		"SKI mismatch": degradedLocalIdentityUnavailable, "native backend refused": degradedRuntimeFactoryUnavailable,
	} {
		if got := classifyStartFailure(errors.New(message)); got != want {
			t.Fatalf("%q = %s; want %s", message, got, want)
		}
	}
}

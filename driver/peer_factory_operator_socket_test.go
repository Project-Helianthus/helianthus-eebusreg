package driver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	created, err := os.MkdirTemp("/tmp", "eebus-op-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	resolved, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func listenFixture(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func staleSocket(t *testing.T, path string) {
	t.Helper()
	if err := listenFixture(t, path).Close(); err != nil {
		t.Fatal(err)
	}
}

func requestSocket(path, target string) (string, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get("http://operator" + target)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return string(body), err
}

func methodHandler(world *consoleWorld) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := world.invoke(request.Context(), strings.TrimPrefix(request.URL.Path, "/"), nil)
		_, _ = writer.Write(body)
	})
}

func TestOperatorSocketRequestsReadRawValues(t *testing.T) {
	world := newReadWorld(t)
	path := filepath.Join(shortTempDir(t), "socket")
	stop := serveOperatorSocket(listenFixture(t, path), func(net.Conn) (int, error) { return os.Geteuid(), nil }, methodHandler(world))
	body, err := requestSocket(path, "/topology_get")
	if err != nil || !strings.Contains(body, `"mask_tier":"raw"`) || !strings.Contains(body, fixtureSKI) {
		t.Fatalf("operator reply = %s, %v", body, err)
	}
	ordinary, err := world.invoke(context.Background(), "topology_get", nil)
	if err != nil || strings.Contains(string(ordinary), fixtureSKI) {
		t.Fatalf("ordinary reply = %s, %v", ordinary, err)
	}
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := stop(context.Background()); err != nil {
		t.Fatalf("second stop = %v", err)
	}
	if _, err := requestSocket(path, "/topology_get"); err == nil {
		t.Fatal("a stopped socket answered")
	}
}

func TestOperatorSocketStopClosesTheSocketAndReleasesTheEndpoint(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "socket")
	endpoint := newOperatorEndpoint()
	if !endpoint.claim() {
		t.Fatal("a new endpoint was already served")
	}
	resolve := func(net.Conn) (int, error) { return os.Geteuid(), nil }
	stop := endpoint.releaseAfter(serveOperatorSocket(listenFixture(t, path), resolve, http.NotFoundHandler()))
	if endpoint.claim() {
		t.Fatal("a served endpoint was claimed again")
	}
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := requestSocket(path, "/"); err == nil {
		t.Fatal("a stopped socket answered")
	}
	if !endpoint.claim() {
		t.Fatal("a stopped endpoint could not be served again")
	}
	if err := stop(context.Background()); err != nil {
		t.Fatalf("second stop = %v", err)
	}
	if endpoint.claim() {
		t.Fatal("a second stop released the endpoint of a later server")
	}
}

func TestOperatorSocketRefusesAnotherUser(t *testing.T) {
	for name, resolve := range map[string]peerUserResolver{
		"another user id": func(net.Conn) (int, error) { return os.Geteuid() + 1, nil },
		"no credential":   func(net.Conn) (int, error) { return os.Geteuid(), errors.New("no credential") },
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(shortTempDir(t), "socket")
			calls := 0
			stop := serveOperatorSocket(listenFixture(t, path), resolve, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
			if body, err := requestSocket(path, "/"); err == nil {
				t.Fatalf("refused caller received %q", body)
			}
			if err := stop(context.Background()); err != nil || calls != 0 {
				t.Fatalf("stop = %v after %d calls", err, calls)
			}
		})
	}
}

func TestOperatorSocketNeedsAPlannedEnabledInstance(t *testing.T) {
	factory, _ := planFixture(t, privateStateRoot(t), "")
	handler := http.NotFoundHandler()
	if _, err := factory.ServeOperator(PrimaryInstance, nil); err == nil {
		t.Fatal("a nil handler was served")
	}
	if _, err := factory.ServeOperator("eebus.other", handler); err == nil {
		t.Fatal("an unplanned instance was served")
	}
	planned := factory.planned[PrimaryInstance]
	planned.config.Enabled = false
	factory.planned[PrimaryInstance] = planned
	if _, err := factory.ServeOperator(PrimaryInstance, handler); err == nil {
		t.Fatal("a disabled instance was served")
	}
}

func TestOperatorSocketStaleFileInTheStateRootIsRemovedBeforeStart(t *testing.T) {
	root := shortTempDir(t)
	world := newStartWorld(t)
	world.operator.startErr = nil
	world.instance.config.StateRoot = root
	path := filepath.Join(root, operatorSocketName)
	staleSocket(t, path)
	if err := world.instance.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stale socket is still present: %v", err)
	}
	world.instance.Stop(context.Background())
}

func TestOperatorSocketCleanupTouchesOnlyAStaleOwnedSocket(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, string, string)
		want    staleSocketOutcome
		kept    os.FileMode
		line    string
	}{
		{"absent", func(*testing.T, string, string) {}, staleSocketAbsent, 0, ""},
		{"stale", func(t *testing.T, path, _ string) { staleSocket(t, path) }, staleSocketRemoved, 0, "removed a stale operator socket"},
		{"active", func(t *testing.T, path, _ string) { listenFixture(t, path) }, staleSocketActive, os.ModeSocket, "active_listener"},
		{"directory", func(t *testing.T, path, _ string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, staleSocketNotOwnedSocket, os.ModeDir, "not_owned_socket"},
		{"link to a stale socket", func(t *testing.T, path, other string) {
			staleSocket(t, other)
			if err := os.Symlink(other, path); err != nil {
				t.Fatal(err)
			}
		}, staleSocketNotOwnedSocket, os.ModeSymlink, "not_owned_socket"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			defer slog.SetDefault(previous)
			root := shortTempDir(t)
			path, near := filepath.Join(root, operatorSocketName), filepath.Join(root, operatorSocketName+".old")
			staleSocket(t, near)
			test.prepare(t, path, filepath.Join(root, "other.sock"))
			if got := clearStaleOperatorSocket(root); got != test.want {
				t.Fatalf("outcome = %s; want %s", got, test.want)
			}
			info, err := os.Lstat(path)
			if test.kept == 0 && !errors.Is(err, os.ErrNotExist) || test.kept != 0 && (err != nil || info.Mode().Type() != test.kept) {
				t.Fatalf("path afterwards = %v, %v", info, err)
			}
			if _, err := os.Lstat(near); err != nil {
				t.Fatalf("a file with another name changed: %v", err)
			}
			if (test.line == "") != (logged.Len() == 0) || !strings.Contains(logged.String(), test.line) || strings.Contains(logged.String(), root) {
				t.Fatalf("log = %s", logged.String())
			}
		})
	}
	if got := clearStaleOperatorSocket("relative"); got != staleSocketAbsent {
		t.Fatalf("relative state root = %s", got)
	}
}

func TestOperatorSocketCauseCarriesNoPath(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{&os.PathError{Op: "remove", Path: "/private/operator", Err: syscall.EACCES}, syscall.EACCES.Error()},
		{&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EINVAL)}, syscall.EINVAL.Error()},
		{errStaleSocketChanged, errStaleSocketChanged.Error()},
		{errors.New("/private/operator: opaque"), "unavailable"},
	} {
		if got := operatorSocketCause(test.err); got != test.want {
			t.Fatalf("cause of %v = %q; want %q", test.err, got, test.want)
		}
	}
}

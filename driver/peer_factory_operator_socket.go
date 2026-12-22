package driver

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	operatorSocketName      = "operator-mcp.sock"
	staleSocketProbeTimeout = 100 * time.Millisecond
)

type peerUserResolver func(net.Conn) (int, error)

type operatorEndpoint struct {
	gate    chan struct{}
	serving bool
	down    bool
}

func newOperatorEndpoint() *operatorEndpoint {
	return &operatorEndpoint{gate: make(chan struct{}, 1)}
}

func (endpoint *operatorEndpoint) unavailable() bool {
	if endpoint == nil {
		return false
	}
	endpoint.gate <- struct{}{}
	defer func() { <-endpoint.gate }()
	return endpoint.down
}

func (endpoint *operatorEndpoint) claim() bool {
	endpoint.gate <- struct{}{}
	defer func() { <-endpoint.gate }()
	if endpoint.serving {
		return false
	}
	endpoint.serving = true
	return true
}

func (endpoint *operatorEndpoint) update(serving, down bool) {
	endpoint.gate <- struct{}{}
	defer func() { <-endpoint.gate }()
	endpoint.serving, endpoint.down = serving, down
}

// releaseAfter returns a stop function that closes the socket and lets the instance be served
// again. Only its first call releases the endpoint.
func (endpoint *operatorEndpoint) releaseAfter(closeSocket func(context.Context) error) func(context.Context) error {
	var released sync.Once
	return func(ctx context.Context) error {
		defer released.Do(func() { endpoint.update(false, false) })
		return closeSocket(ctx)
	}
}

// ServeOperator serves handler on the owner-only operator socket of one planned, enabled
// instance. A request that arrives on that socket reads raw values and may call the raw feature
// and mutation methods. The factory owns the socket, so an instance restart leaves it in place.
// A configured directory that cannot be used is an error; when the default location cannot be
// used, the instance reports DEGRADED and the returned stop function does nothing.
func (f *Factory) ServeOperator(key semdriver.InstanceKey, handler http.Handler) (stop func(context.Context) error, err error) {
	if handler == nil {
		return nil, errors.New("operator handler is nil")
	}
	f.lock()
	planned, ok := f.planned[key]
	f.unlock()
	if !ok || !planned.config.Enabled {
		return nil, errors.New("instance is not planned and enabled by this factory")
	}
	endpoint := planned.endpoint
	if !endpoint.claim() {
		return nil, errors.New("operator socket is already served")
	}
	closeSocket, err := openOperatorSocket(planned, handler)
	if err == nil {
		endpoint.update(true, false)
		return endpoint.releaseAfter(closeSocket), nil
	}
	if planned.socketDir != "" {
		endpoint.update(false, false)
		return nil, err
	}
	endpoint.update(false, true)
	slog.Warn("eeBUS operator socket unavailable; continuing without it", "cause", operatorSocketCause(err))
	return func(context.Context) error { return nil }, nil
}

func openOperatorSocket(planned plannedPeer, handler http.Handler) (func(context.Context) error, error) {
	location, err := resolveOperatorSocket(planned.config.StateRoot, planned.socketDir, os.TempDir())
	if err != nil {
		return nil, err
	}
	if location.fallback != "" {
		slog.Warn("eeBUS operator socket default location is unusable; using the temporary directory", "reason", string(location.fallback))
	}
	resolve := platformPeerUser()
	if resolve == nil {
		return nil, errors.New("operator peer credential proof is unsupported")
	}
	listener, err := listenOperatorSocket(location.path)
	if err != nil {
		return nil, err
	}
	return serveOperatorSocket(listener, resolve, handler), nil
}

func serveOperatorSocket(listener net.Listener, resolve peerUserResolver, handler http.Handler) func(context.Context) error {
	guarded := &ownerListener{Listener: listener, resolve: resolve, owner: os.Geteuid()}
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		handler.ServeHTTP(writer, request.WithContext(withOperatorCaller(request.Context())))
	})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(guarded)
		_ = guarded.Close()
	}()
	var once sync.Once
	var closeErr error
	return func(ctx context.Context) error {
		once.Do(func() { closeErr = errors.Join(server.Close(), guarded.Close()) })
		select {
		case <-done:
			return closeErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type ownerListener struct {
	net.Listener
	resolve  peerUserResolver
	owner    int
	once     sync.Once
	closeErr error
}

func (listener *ownerListener) Accept() (net.Conn, error) {
	for {
		connection, err := listener.Listener.Accept()
		if err != nil {
			return nil, err
		}
		user, err := listener.resolve(connection)
		if err == nil && user == listener.owner {
			return connection, nil
		}
		_ = connection.Close()
	}
}

func (listener *ownerListener) Close() error {
	listener.once.Do(func() { listener.closeErr = listener.Listener.Close() })
	return listener.closeErr
}

type staleSocketOutcome string

const (
	staleSocketAbsent         staleSocketOutcome = "absent"
	staleSocketRemoved        staleSocketOutcome = "removed"
	staleSocketNotOwnedSocket staleSocketOutcome = "not_owned_socket"
	staleSocketActive         staleSocketOutcome = "active_listener"
	staleSocketUnproven       staleSocketOutcome = "unproven"
)

var errStaleSocketChanged = errors.New("socket changed during the stale proof")

func clearStaleOperatorSocket(stateRoot string) staleSocketOutcome {
	if !filepath.IsAbs(stateRoot) {
		return staleSocketAbsent
	}
	outcome, cause := removeStaleSocket(filepath.Join(stateRoot, operatorSocketName))
	switch outcome {
	case staleSocketAbsent:
	case staleSocketRemoved:
		slog.Info("eeBUS state root: removed a stale operator socket")
	case staleSocketUnproven:
		slog.Warn("eeBUS state root: operator socket left in place", "reason", string(outcome), "cause", operatorSocketCause(cause))
	default:
		slog.Warn("eeBUS state root: operator socket left in place", "reason", string(outcome))
	}
	return outcome
}

func removeStaleSocket(path string) (staleSocketOutcome, error) {
	before, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return staleSocketAbsent, nil
	}
	if err != nil {
		return staleSocketUnproven, err
	}
	if !ownedSocket(before) {
		return staleSocketNotOwnedSocket, nil
	}
	connection, err := net.DialTimeout("unix", path, staleSocketProbeTimeout)
	if err == nil {
		_ = connection.Close()
		return staleSocketActive, nil
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return staleSocketUnproven, err
	}
	after, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return staleSocketAbsent, nil
	}
	if err != nil {
		return staleSocketUnproven, err
	}
	if !os.SameFile(before, after) || after.Mode() != before.Mode() || !after.ModTime().Equal(before.ModTime()) {
		return staleSocketUnproven, errStaleSocketChanged
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return staleSocketUnproven, err
	}
	return staleSocketRemoved, nil
}

func ownedSocket(info os.FileInfo) bool {
	if info.Mode().Type() != os.ModeSocket {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func operatorSocketCause(err error) string {
	var number syscall.Errno
	if errors.As(err, &number) {
		return number.Error()
	}
	if errors.Is(err, errStaleSocketChanged) {
		return err.Error()
	}
	return "unavailable"
}

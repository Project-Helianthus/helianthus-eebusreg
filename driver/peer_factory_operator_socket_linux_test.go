package driver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func assertServed(t *testing.T, path string) {
	t.Helper()
	directory, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	socket, err := os.Lstat(path)
	if err != nil || directory.Mode().Perm() != 0o700 || socket.Mode().Perm() != 0o600 || socket.Mode().Type() != os.ModeSocket {
		t.Fatalf("directory %v socket %v, %v", directory.Mode(), socket, err)
	}
	if body, err := requestSocket(path, "/topology_get"); err != nil || !strings.Contains(body, `"mask_tier":"raw"`) || !strings.Contains(body, fixtureSKI) {
		t.Fatalf("operator reply = %s, %v", body, err)
	}
}

func TestOperatorSocketIsServedAtEachLocation(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, string) (string, string, string)
	}{
		{"explicit directory", func(_ *testing.T, base string) (string, string, string) {
			return base + "/state", base + "/explicit", base + "/explicit/" + operatorSocketName
		}},
		{"default location", func(_ *testing.T, base string) (string, string, string) {
			return base + "/state", "", base + "/state-operator/" + operatorSocketName
		}},
		{"fallback location", func(t *testing.T, base string) (string, string, string) {
			temporary := filepath.Join(base, "temporary")
			for _, directory := range []string{temporary, filepath.Join(base, "actual")} {
				if err := os.Mkdir(directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(filepath.Join(base, "actual"), filepath.Join(base, "link")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", temporary)
			root := filepath.Join(base, "link", "state")
			return root, "", fallbackOperatorSocket(root+"-operator/"+operatorSocketName, root, temporary)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newReadWorld(t)
			root, explicit, path := test.prepare(t, shortTempDir(t))
			factory, _ := planFixture(t, root, explicit)
			for range 2 {
				stop, err := factory.ServeOperator(PrimaryInstance, methodHandler(world))
				if err != nil {
					t.Fatal(err)
				}
				assertServed(t, path)
				if _, err := factory.ServeOperator(PrimaryInstance, methodHandler(world)); err == nil {
					t.Fatal("one instance was served twice")
				}
				if factory.planned[PrimaryInstance].endpoint.unavailable() {
					t.Fatal("a served socket was reported unavailable")
				}
				if err := stop(context.Background()); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("socket after stop: %v", err)
				}
			}
		})
	}
}

func TestOperatorSocketStaysWhenTheInstanceRestarts(t *testing.T) {
	world := newReadWorld(t)
	base := shortTempDir(t)
	factory, plan := planFixture(t, filepath.Join(base, "state"), "")
	stop, err := factory.ServeOperator(PrimaryInstance, methodHandler(world))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stop(context.Background()) }()
	for range 2 {
		instance, err := factory.Construct(context.Background(), plan)
		if err != nil {
			t.Fatal(err)
		}
		instance.Stop(context.Background())
		assertServed(t, filepath.Join(base, "state-operator", operatorSocketName))
	}
}

func TestOperatorSocketUnusableExplicitDirectoryIsAnError(t *testing.T) {
	base := shortTempDir(t)
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{file, filepath.Join(link, "nested"), filepath.Join(base, "state", "operator")} {
		factory, _ := planFixture(t, filepath.Join(base, "state"), directory)
		if stop, err := factory.ServeOperator(PrimaryInstance, http.NotFoundHandler()); err == nil || stop != nil {
			t.Fatalf("directory %s was served", directory)
		}
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("linked directory = %v, %v", entries, err)
	}
}

func TestOperatorSocketReplacesOnlyAStaleSocket(t *testing.T) {
	base := shortTempDir(t)
	path := filepath.Join(base, operatorSocketName)
	factory, _ := planFixture(t, filepath.Join(base, "state"), base)
	active := listenFixture(t, path)
	if _, err := factory.ServeOperator(PrimaryInstance, http.NotFoundHandler()); err == nil {
		t.Fatal("an active socket was replaced")
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	stop, err := factory.ServeOperator(PrimaryInstance, methodHandler(newReadWorld(t)))
	if err != nil {
		t.Fatal(err)
	}
	assertServed(t, path)
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorSocketCleanupStaysInThePinnedDirectory(t *testing.T) {
	base := shortTempDir(t)
	directory, moved := filepath.Join(base, "operator"), filepath.Join(base, "moved")
	listener, err := listenOperatorSocket(filepath.Join(directory, "socket"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(directory, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, filepath.Join(directory, "socket"))
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(moved, "socket")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the served socket remains: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(directory, "socket")); err != nil {
		t.Fatalf("a socket in the new directory was removed: %v", err)
	}
	path := filepath.Join(base, "replaced", "socket")
	if listener, err = listenOperatorSocket(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, path)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("a replacement socket was removed: %v", err)
	}
}

func TestOperatorSocketStaleProof(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "operator", "socket")
	parent, err := openPinnedParent(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(parent.fd) }()
	staleSocket(t, parent.anchoredPath())
	before, err := parent.statChild()
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{context.DeadlineExceeded, syscall.EAGAIN, syscall.EINTR} {
		if err := parent.removeStale(func(string, time.Duration) (net.Conn, error) { return nil, failure }); err == nil {
			t.Fatalf("%v proved a stale socket", failure)
		}
		if after, err := parent.statChild(); err != nil || after != before {
			t.Fatalf("socket after %v = %+v, %v", failure, after, err)
		}
	}
	replace := func(string, time.Duration) (net.Conn, error) {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		staleSocket(t, path)
		if err := os.Chmod(path, 0o640); err != nil {
			return nil, err
		}
		return nil, syscall.ECONNREFUSED
	}
	if err := parent.removeStale(replace); err == nil {
		t.Fatal("a replaced socket was removed")
	}
	refused := func(string, time.Duration) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}
	}
	if err := parent.removeStale(refused); err != nil {
		t.Fatal(err)
	}
	if _, err := parent.statChild(); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("stale socket after its proof: %v", err)
	}
}

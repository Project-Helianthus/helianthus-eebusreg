package driver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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

func openDescriptorsOf(t *testing.T, identity socketIdentity) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		descriptor, err := strconv.Atoi(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		var stat unix.Stat_t
		if unix.Fstat(descriptor, &stat) == nil && uint64(stat.Dev) == identity.device && stat.Ino == identity.inode {
			count++
		}
	}
	return count
}

func staleOwnerSocket(t *testing.T, path string) {
	t.Helper()
	staleSocket(t, path)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func staleParent(t *testing.T) (*pinnedParent, string, unix.Stat_t) {
	t.Helper()
	path := filepath.Join(shortTempDir(t), "operator", "socket")
	parent, err := openPinnedParent(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(parent.fd) })
	staleOwnerSocket(t, path)
	var original unix.Stat_t
	if err := unix.Lstat(path, &original); err != nil {
		t.Fatal(err)
	}
	return parent, path, original
}

func TestOperatorSocketStaleProofHoldsTheSocketUntilItsRemoval(t *testing.T) {
	parent, _, stat := staleParent(t)
	original := identityOfSocket(stat)
	var atDial, atRemoval, afterRemoval int
	parent.unlink = func(directory int, name string, flags int) error {
		atRemoval = openDescriptorsOf(t, original)
		err := unix.Unlinkat(directory, name, flags)
		afterRemoval = openDescriptorsOf(t, original)
		return err
	}
	if err := parent.removeStale(func(string, time.Duration) (net.Conn, error) {
		atDial = openDescriptorsOf(t, original)
		return nil, syscall.ECONNREFUSED
	}); err != nil {
		t.Fatal(err)
	}
	if atDial != 1 || atRemoval != 1 || afterRemoval != 1 {
		t.Fatalf("held descriptors at the dial %d, before the removal %d, after it %d", atDial, atRemoval, afterRemoval)
	}
	if left := openDescriptorsOf(t, original); left != 0 {
		t.Fatalf("descriptors left open = %d", left)
	}
	if _, err := parent.statChild(); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("stale socket after its proof: %v", err)
	}
}

func TestOperatorSocketReplacementCannotTakeTheInodeNumber(t *testing.T) {
	parent, path, stat := staleParent(t)
	original := identityOfSocket(stat)
	var replacement socketIdentity
	err := parent.removeStale(func(string, time.Duration) (net.Conn, error) {
		for range 16 {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			staleOwnerSocket(t, path)
			current, err := parent.statChild()
			if err != nil {
				t.Fatal(err)
			}
			replacement = current
			if replacement.device == original.device && replacement.inode == original.inode {
				t.Fatal("a new socket took the inode number of the checked one")
			}
		}
		return nil, syscall.ECONNREFUSED
	})
	if err == nil {
		t.Fatal("a replaced socket was removed")
	}
	if replacement.mode != original.mode || replacement.uid != original.uid {
		t.Fatalf("replacement = %+v, original %+v", replacement, original)
	}
	if current, err := parent.statChild(); err != nil || current != replacement {
		t.Fatalf("replacement socket = %+v, %v", current, err)
	}
}

func TestOperatorSocketStaleProofComparesEveryField(t *testing.T) {
	for _, test := range []struct {
		name    string
		removed bool
		report  func(original, replacement unix.Stat_t) unix.Stat_t
	}{
		{"nothing", true, func(original, _ unix.Stat_t) unix.Stat_t { return original }},
		{"device", false, func(original, _ unix.Stat_t) unix.Stat_t { original.Dev++; return original }},
		{"inode", false, func(original, _ unix.Stat_t) unix.Stat_t { original.Ino++; return original }},
		{"mode", false, func(original, _ unix.Stat_t) unix.Stat_t { original.Mode ^= 0o040; return original }},
		{"owner", false, func(original, _ unix.Stat_t) unix.Stat_t { original.Uid++; return original }},
		{"change time seconds", false, func(original, _ unix.Stat_t) unix.Stat_t { original.Ctim.Sec++; return original }},
		{"change time nanoseconds", false, func(original, _ unix.Stat_t) unix.Stat_t { original.Ctim.Nsec++; return original }},
		{"replacement with the same inode number, mode and owner", false, func(original, replacement unix.Stat_t) unix.Stat_t {
			replacement.Ino = original.Ino
			return replacement
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent, path, original := staleParent(t)
			var replacement unix.Stat_t
			parent.stat = func(_ int, _ string, stat *unix.Stat_t, _ int) error {
				*stat = test.report(original, replacement)
				return nil
			}
			err := parent.removeStale(func(string, time.Duration) (net.Conn, error) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				staleOwnerSocket(t, path)
				for attempt := 0; attempt < 1000; attempt++ {
					if err := unix.Lstat(path, &replacement); err != nil {
						t.Fatal(err)
					}
					if replacement.Ctim != original.Ctim {
						return nil, syscall.ECONNREFUSED
					}
					time.Sleep(time.Millisecond)
					if err := os.Chmod(path, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				t.Fatal("the change time of the replacement did not move")
				return nil, nil
			})
			if (err == nil) != test.removed {
				t.Fatalf("stale proof = %v", err)
			}
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) != test.removed {
				t.Fatalf("replacement socket: %v", err)
			}
		})
	}
}

func TestOperatorSocketListenerHoldsItsSocketUntilItsRemoval(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "operator", "socket")
	listener, err := listenOperatorSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	anchored := listener.(*anchoredListener)
	identity := anchored.identity
	var atRemoval int
	anchored.parent.unlink = func(directory int, name string, flags int) error {
		atRemoval = openDescriptorsOf(t, identity)
		return unix.Unlinkat(directory, name, flags)
	}
	if held := openDescriptorsOf(t, identity); held != 1 {
		t.Fatalf("held descriptors while serving = %d", held)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if atRemoval != 1 || openDescriptorsOf(t, identity) != 0 {
		t.Fatalf("held descriptors at the removal %d, after the close %d", atRemoval, openDescriptorsOf(t, identity))
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket after the close: %v", err)
	}
}

package eebusadmin

import (
	"context"
	"errors"
	network "net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openAdminDescriptorsOf(t *testing.T, socket unix.Stat_t) int {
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
		if unix.Fstat(descriptor, &stat) == nil && stat.Dev == socket.Dev && stat.Ino == socket.Ino {
			count++
		}
	}
	return count
}

func TestAdminStaleProofHoldsTheSocketUntilItsRemoval(t *testing.T) {
	directory, path, original := staleAdminDirectory(t)
	var atDial, atRemoval, afterRemoval int
	directory.dial = func(string, string, time.Duration) (network.Conn, error) {
		atDial = openAdminDescriptorsOf(t, original)
		return nil, syscall.ECONNREFUSED
	}
	directory.unlink = func(parent int, name string, flags int) error {
		atRemoval = openAdminDescriptorsOf(t, original)
		err := unix.Unlinkat(parent, name, flags)
		afterRemoval = openAdminDescriptorsOf(t, original)
		return err
	}
	if err := prepareAdminSocket(directory, path, os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	if atDial != 1 || atRemoval != 1 || afterRemoval != 1 {
		t.Fatalf("held descriptors at the dial %d, before the removal %d, after it %d", atDial, atRemoval, afterRemoval)
	}
	if left := openAdminDescriptorsOf(t, original); left != 0 {
		t.Fatalf("descriptors left open = %d", left)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket after its proof: %v", err)
	}
}

func TestAdminReplacementCannotTakeTheInodeNumber(t *testing.T) {
	directory, path, original := staleAdminDirectory(t)
	directory.dial = func(string, string, time.Duration) (network.Conn, error) {
		for range 16 {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			staleAdminSocket(t, path)
			var replacement unix.Stat_t
			if err := unix.Lstat(path, &replacement); err != nil {
				t.Fatal(err)
			}
			if replacement.Dev == original.Dev && replacement.Ino == original.Ino {
				t.Fatal("a new socket took the inode number of the checked one")
			}
		}
		return nil, syscall.ECONNREFUSED
	}
	if err := prepareAdminSocket(directory, path, os.Geteuid()); !errors.Is(err, errAdminLifecycle) {
		t.Fatalf("replaced socket = %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("replacement socket: %v", err)
	}
}

func TestAdminStaleProofComparesEveryField(t *testing.T) {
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
			directory, path, original := staleAdminDirectory(t)
			var replacement unix.Stat_t
			directory.stat = func(_ int, _ string, stat *unix.Stat_t, _ int) error {
				*stat = test.report(original, replacement)
				return nil
			}
			directory.dial = func(string, string, time.Duration) (network.Conn, error) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				staleAdminSocket(t, path)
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
			}
			err := prepareAdminSocket(directory, path, os.Geteuid())
			if test.removed && err != nil || !test.removed && !errors.Is(err, errAdminLifecycle) {
				t.Fatalf("stale proof = %v", err)
			}
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) != test.removed {
				t.Fatalf("replacement socket: %v", err)
			}
		})
	}
}

func TestAdminTransportHoldsItsSocketUntilItsRemoval(t *testing.T) {
	transport, err := startAdminTransport(context.Background(), msp04bCanonicalRuntimeDir(t), os.Geteuid(), nativeAdminPeerUID, msp04bAdminEcho)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.close() })
	var socket unix.Stat_t
	if err := unix.Lstat(transport.address(), &socket); err != nil {
		t.Fatal(err)
	}
	var atRemoval int
	transport.directory.unlink = func(parent int, name string, flags int) error {
		atRemoval = openAdminDescriptorsOf(t, socket)
		return unix.Unlinkat(parent, name, flags)
	}
	if held := openAdminDescriptorsOf(t, socket); held != 1 {
		t.Fatalf("held descriptors while serving = %d", held)
	}
	if err := transport.close(); err != nil {
		t.Fatal(err)
	}
	if atRemoval != 1 || openAdminDescriptorsOf(t, socket) != 0 {
		t.Fatalf("held descriptors at the removal %d, after the close %d", atRemoval, openAdminDescriptorsOf(t, socket))
	}
	if _, err := os.Lstat(filepath.Clean(transport.address())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket after the close: %v", err)
	}
}

func TestAdminUnclaimedCleanupKeepsAReplacement(t *testing.T) {
	directory, path, _ := staleAdminDirectory(t)
	hold, err := holdAdminSocket(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.release() }()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	staleAdminSocket(t, path)
	if err := removeUnclaimedAdminSocket(directory, os.Geteuid(), hold); !errors.Is(err, errAdminLifecycle) {
		t.Fatalf("cleanup of a replaced socket = %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("replacement socket: %v", err)
	}
}

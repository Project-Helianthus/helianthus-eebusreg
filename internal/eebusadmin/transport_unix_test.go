//go:build linux || darwin

package eebusadmin

import (
	"errors"
	network "net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func staleAdminSocket(t *testing.T, path string) {
	t.Helper()
	listener, err := network.ListenUnix("unix", &network.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func staleAdminDirectory(t *testing.T) (*adminDirectory, string, unix.Stat_t) {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "eebus-adm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := openAdminDirectory(filepath.Join(base, "admin"), os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(directory.fd) })
	path := filepath.Join(directory.path, adminSocketName)
	staleAdminSocket(t, path)
	var original unix.Stat_t
	if err := unix.Lstat(path, &original); err != nil {
		t.Fatal(err)
	}
	return directory, path, original
}

func TestAdminStaleSocketReplacedAfterTheConnectionAttemptStays(t *testing.T) {
	directory, path, original := staleAdminDirectory(t)
	var replacement unix.Stat_t
	directory.dial = func(string, string, time.Duration) (network.Conn, error) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		staleAdminSocket(t, path)
		if err := unix.Lstat(path, &replacement); err != nil {
			t.Fatal(err)
		}
		return nil, syscall.ECONNREFUSED
	}
	if err := prepareAdminSocket(directory, path, os.Geteuid()); !errors.Is(err, errAdminLifecycle) {
		t.Fatalf("replaced socket = %v", err)
	}
	if replacement.Mode != original.Mode || replacement.Uid != original.Uid {
		t.Fatalf("replacement mode %o owner %d, original %o %d", replacement.Mode, replacement.Uid, original.Mode, original.Uid)
	}
	var current unix.Stat_t
	if err := unix.Lstat(path, &current); err != nil || !adminIdentity(current).equal(adminIdentity(replacement)) {
		t.Fatalf("replacement socket was not kept: %v", err)
	}
}

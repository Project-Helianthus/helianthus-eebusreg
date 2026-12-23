//go:build linux

package driver

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type pinnedParent struct {
	fd     int
	child  string
	stat   func(int, string, *unix.Stat_t, int) error
	unlink func(int, string, int) error
}

type socketIdentity struct {
	device uint64
	inode  uint64
	mode   uint32
	uid    uint32
	ctimeS int64
	ctimeN int64
}

type anchoredListener struct {
	*net.UnixListener
	once     sync.Once
	parent   *pinnedParent
	identity socketIdentity
	held     int
}

func (listener *anchoredListener) Close() error {
	var result error
	listener.once.Do(func() {
		result = listener.UnixListener.Close()
		if removeErr := listener.parent.removeIfSame(listener.identity); result == nil {
			result = removeErr
		}
		if closeErr := unix.Close(listener.held); result == nil {
			result = closeErr
		}
		if closeErr := unix.Close(listener.parent.fd); result == nil {
			result = closeErr
		}
	})
	return result
}

func listenOperatorSocket(socketPath string) (net.Listener, error) {
	parent, err := openPinnedParent(socketPath)
	if err != nil {
		return nil, err
	}
	keepParent := false
	defer func() {
		if !keepParent {
			_ = unix.Close(parent.fd)
		}
	}()
	if err := parent.removeStale(func(address string, timeout time.Duration) (net.Conn, error) {
		return net.DialTimeout("unix", address, timeout)
	}); err != nil {
		return nil, err
	}

	address := &net.UnixAddr{Name: parent.anchoredPath(), Net: "unix"}
	base, err := net.ListenUnix("unix", address)
	if err != nil {
		return nil, err
	}
	base.SetUnlinkOnClose(false)
	keepListener := false
	held := -1
	var cleanupIdentity *socketIdentity
	defer func() {
		if !keepListener {
			_ = base.Close()
			if cleanupIdentity != nil {
				_ = parent.removeIfSame(*cleanupIdentity)
				_ = unix.Close(held)
			}
		}
	}()

	held, before, err := parent.holdChild()
	if err != nil {
		return nil, err
	}
	cleanupIdentity = &before
	if err := unix.Fchmodat(parent.fd, parent.child, 0o600, 0); err != nil {
		return nil, err
	}
	after, err := parent.statChild()
	if err != nil || !before.sameObject(after) || !after.isOwnedSocket(0o600) {
		return nil, errors.New("eeBUS operator socket permission and identity proof failed")
	}
	keepParent = true
	keepListener = true
	return &anchoredListener{UnixListener: base, parent: parent, identity: after, held: held}, nil
}

func openPinnedParent(socketPath string) (*pinnedParent, error) {
	if socketPath == "" || !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath {
		return nil, errors.New("eeBUS operator socket path must be a clean absolute path")
	}
	parentPath, child := filepath.Split(socketPath)
	parentPath = strings.TrimSuffix(parentPath, string(filepath.Separator))
	if parentPath == "" || parentPath == "/" || child == "" || child == "." || child == ".." ||
		strings.ContainsRune(child, filepath.Separator) {
		return nil, errors.New("eeBUS operator socket path has an invalid parent or child")
	}

	current, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	components := strings.Split(strings.TrimPrefix(parentPath, "/"), "/")
	for _, component := range components {
		if component == "" || component == "." || component == ".." {
			_ = unix.Close(current)
			return nil, errors.New("eeBUS operator socket parent contains an invalid component")
		}
		next, openErr := unix.Openat(current, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if errors.Is(openErr, unix.ENOENT) {
			if mkdirErr := unix.Mkdirat(current, component, 0o700); mkdirErr != nil && !errors.Is(mkdirErr, unix.EEXIST) {
				_ = unix.Close(current)
				return nil, mkdirErr
			}
			next, openErr = unix.Openat(current, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		}
		_ = unix.Close(current)
		if openErr != nil {
			return nil, fmt.Errorf("open eeBUS operator parent component %q without following links: %w", component, openErr)
		}
		current = next
	}

	var stat unix.Stat_t
	if err := unix.Fstat(current, &stat); err != nil {
		_ = unix.Close(current)
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(current)
		return nil, errors.New("eeBUS operator socket parent ownership proof failed")
	}
	if err := unix.Fchmod(current, 0o700); err != nil {
		_ = unix.Close(current)
		return nil, err
	}
	if err := unix.Fstat(current, &stat); err != nil ||
		stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0o777 != 0o700 || stat.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(current)
		return nil, errors.New("eeBUS operator socket parent permission proof failed")
	}
	return &pinnedParent{fd: current, child: child, stat: unix.Fstatat, unlink: unix.Unlinkat}, nil
}

func (parent *pinnedParent) anchoredPath() string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", parent.fd, parent.child)
}

func (parent *pinnedParent) statChild() (socketIdentity, error) {
	var stat unix.Stat_t
	if err := parent.stat(parent.fd, parent.child, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return socketIdentity{}, err
	}
	return identityOfSocket(stat), nil
}

func (parent *pinnedParent) holdChild() (int, socketIdentity, error) {
	held, err := unix.Openat(parent.fd, parent.child, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, socketIdentity{}, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(held, &stat); err != nil {
		_ = unix.Close(held)
		return -1, socketIdentity{}, err
	}
	return held, identityOfSocket(stat), nil
}

func identityOfSocket(stat unix.Stat_t) socketIdentity {
	return socketIdentity{
		device: uint64(stat.Dev), inode: stat.Ino, mode: stat.Mode, uid: stat.Uid,
		ctimeS: int64(stat.Ctim.Sec), ctimeN: int64(stat.Ctim.Nsec),
	}
}

func (identity socketIdentity) sameObject(other socketIdentity) bool {
	return identity.device == other.device &&
		identity.inode == other.inode &&
		identity.mode&unix.S_IFMT == other.mode&unix.S_IFMT &&
		identity.uid == other.uid
}

func (identity socketIdentity) isOwnedSocket(permissions uint32) bool {
	return identity.mode&unix.S_IFMT == unix.S_IFSOCK &&
		identity.mode&0o777 == permissions &&
		identity.uid == uint32(os.Geteuid())
}

func (parent *pinnedParent) removeStale(dial func(string, time.Duration) (net.Conn, error)) error {
	held, initial, err := parent.holdChild()
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(held) }()
	if !initial.isOwnedSocket(initial.mode & 0o777) {
		return errors.New("eeBUS operator socket path is not an owned socket")
	}
	connection, dialErr := dial(parent.anchoredPath(), staleSocketProbeTimeout)
	if dialErr == nil {
		_ = connection.Close()
		return errors.New("eeBUS operator socket already has an active listener")
	}
	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return fmt.Errorf("eeBUS operator stale-socket proof was inconclusive: %w", dialErr)
	}
	current, err := parent.statChild()
	if err != nil {
		return err
	}
	if current != initial {
		return errors.New("eeBUS operator socket identity changed during stale proof")
	}
	return parent.unlink(parent.fd, parent.child, 0)
}

func (parent *pinnedParent) removeIfSame(expected socketIdentity) error {
	current, err := parent.statChild()
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	if current != expected {
		return nil
	}
	return parent.unlink(parent.fd, parent.child, 0)
}

func platformPeerUser() peerUserResolver {
	return func(connection net.Conn) (int, error) {
		unixConnection, ok := connection.(*net.UnixConn)
		if !ok {
			return 0, errors.New("operator connection is not AF_UNIX")
		}
		raw, err := unixConnection.SyscallConn()
		if err != nil {
			return 0, err
		}
		var (
			credential *unix.Ucred
			socketErr  error
		)
		if err := raw.Control(func(fd uintptr) {
			credential, socketErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		}); err != nil {
			return 0, err
		}
		if socketErr != nil {
			return 0, socketErr
		}
		if credential == nil {
			return 0, errors.New("operator peer credentials are unavailable")
		}
		return int(credential.Uid), nil
	}
}

//go:build linux

package driver

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const maximumMutationLabBytes = 65536

type mutationLabIdentity struct {
	device       uint64
	inode        uint64
	mode         uint32
	uid          uint32
	linkCount    uint64
	size         int64
	changeSec    int64
	changeNsec   int64
	modifiedSec  int64
	modifiedNsec int64
}

func readMutationLabProfile(stateRoot string) ([]byte, bool, error) {
	rootFD, present, err := openMutationLabStateRoot(stateRoot)
	if err != nil || !present {
		return nil, false, err
	}
	defer func() { _ = unix.Close(rootFD) }()

	if err := rejectRootLevelMutationLab(rootFD); err != nil {
		return nil, false, err
	}
	directoryFD, present, err := openMutationLabDirectory(rootFD)
	if err != nil || !present {
		return nil, false, err
	}
	defer func() { _ = unix.Close(directoryFD) }()
	if err := requirePrivateStateRoot(rootFD); err != nil {
		return nil, false, err
	}

	fd, err := unix.Openat(
		directoryFD,
		mutationLabBasename,
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK,
		0,
	)
	if errors.Is(err, unix.ENOENT) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, errMutationLabProfile
	}
	file := os.NewFile(uintptr(fd), mutationLabBasename)
	if file == nil {
		_ = unix.Close(fd)
		return nil, false, errMutationLabProfile
	}

	var before unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil ||
		!mutationLabFileMetadataValid(
			before.Mode,
			before.Uid,
			uint64(before.Nlink),
			before.Size,
			uint32(os.Geteuid()),
		) {
		_ = file.Close()
		return nil, false, errMutationLabProfile
	}
	beforeIdentity := mutationLabFileIdentity(before)

	raw, readErr := io.ReadAll(io.LimitReader(file, maximumMutationLabBytes+1))
	var after unix.Stat_t
	statErr := unix.Fstat(fd, &after)
	closeErr := file.Close()
	if readErr != nil || statErr != nil || closeErr != nil ||
		len(raw) == 0 || len(raw) > maximumMutationLabBytes ||
		int64(len(raw)) != before.Size ||
		beforeIdentity != mutationLabFileIdentity(after) {
		clear(raw)
		return nil, false, errMutationLabProfile
	}
	return raw, true, nil
}

func rejectRootLevelMutationLab(rootFD int) error {
	var stat unix.Stat_t
	err := unix.Fstatat(
		rootFD,
		mutationLabBasename,
		&stat,
		unix.AT_SYMLINK_NOFOLLOW,
	)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return errMutationLabProfile
}

func openMutationLabDirectory(rootFD int) (int, bool, error) {
	fd, err := unix.Openat(
		rootFD,
		mutationLabDirectory,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0,
	)
	if errors.Is(err, unix.ENOENT) {
		return -1, false, nil
	}
	if err != nil {
		return -1, false, errMutationLabProfile
	}

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil ||
		!mutationLabRootMetadataValid(stat.Mode, stat.Uid, uint32(os.Geteuid())) {
		_ = unix.Close(fd)
		return -1, false, errMutationLabProfile
	}
	return fd, true, nil
}

func openMutationLabStateRoot(stateRoot string) (int, bool, error) {
	if stateRoot == "" || !filepath.IsAbs(stateRoot) ||
		filepath.Clean(stateRoot) != stateRoot ||
		stateRoot == string(filepath.Separator) {
		return -1, false, errMutationLabProfile
	}

	current, err := unix.Open(
		string(filepath.Separator),
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0,
	)
	if err != nil {
		return -1, false, errMutationLabProfile
	}
	components := strings.Split(
		strings.TrimPrefix(stateRoot, string(filepath.Separator)),
		string(filepath.Separator),
	)
	for _, component := range components {
		if component == "" || component == "." || component == ".." {
			_ = unix.Close(current)
			return -1, false, errMutationLabProfile
		}
		next, openErr := unix.Openat(
			current,
			component,
			unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW,
			0,
		)
		_ = unix.Close(current)
		if errors.Is(openErr, unix.ENOENT) {
			return -1, false, nil
		}
		if openErr != nil {
			return -1, false, errMutationLabProfile
		}
		current = next
	}
	return current, true, nil
}

// requirePrivateStateRoot applies only when the profile directory exists. Without one there is
// nothing to load, and the runtime checks its own state root when it starts.
func requirePrivateStateRoot(rootFD int) error {
	var stat unix.Stat_t
	if err := unix.Fstat(rootFD, &stat); err != nil ||
		!mutationLabRootMetadataValid(stat.Mode, stat.Uid, uint32(os.Geteuid())) {
		return errMutationLabProfile
	}
	return nil
}

func mutationLabRootMetadataValid(mode, uid, euid uint32) bool {
	return mode&unix.S_IFMT == unix.S_IFDIR &&
		mode&0o7777 == 0o700 &&
		uid == euid
}

func mutationLabFileMetadataValid(
	mode uint32,
	uid uint32,
	linkCount uint64,
	size int64,
	euid uint32,
) bool {
	return mode&unix.S_IFMT == unix.S_IFREG &&
		mode&0o7777 == 0o600 &&
		uid == euid &&
		linkCount == 1 &&
		size >= 1 &&
		size <= maximumMutationLabBytes
}

func mutationLabFileIdentity(stat unix.Stat_t) mutationLabIdentity {
	return mutationLabIdentity{
		device:       uint64(stat.Dev),
		inode:        stat.Ino,
		mode:         stat.Mode,
		uid:          stat.Uid,
		linkCount:    uint64(stat.Nlink),
		size:         stat.Size,
		changeSec:    int64(stat.Ctim.Sec),
		changeNsec:   int64(stat.Ctim.Nsec),
		modifiedSec:  int64(stat.Mtim.Sec),
		modifiedNsec: int64(stat.Mtim.Nsec),
	}
}

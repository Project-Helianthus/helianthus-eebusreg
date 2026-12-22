package driver

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	operatorSocketPathLimit = len(syscall.RawSockaddrUnix{}.Path) - 1
	operatorSocketDirOption = "eebus-operator-socket-dir"
)

type socketFallbackReason string

const (
	socketPathTooLong       socketFallbackReason = "path_too_long"
	socketParentNotWritable socketFallbackReason = "parent_not_writable"
)

type operatorSocketLocation struct {
	path     string
	fallback socketFallbackReason
}

func validateOperatorSocketPath(path string) error {
	if length := len(path); length > operatorSocketPathLimit {
		return fmt.Errorf("eeBUS operator socket path is %d bytes; the AF_UNIX limit is %d", length, operatorSocketPathLimit)
	}
	return nil
}

func validateOperatorSocketDir(value string) (string, error) {
	input := strings.TrimSpace(value)
	if input == "" {
		return "", nil
	}
	if strings.ContainsRune(input, '\x00') {
		return "", fmt.Errorf("invalid %s: path contains NUL", operatorSocketDirOption)
	}
	for _, segment := range strings.Split(input, string(filepath.Separator)) {
		if segment == ".." {
			return "", fmt.Errorf("invalid %s: path must not contain traversal", operatorSocketDirOption)
		}
	}
	dir := filepath.Clean(input)
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("invalid %s: path must be absolute", operatorSocketDirOption)
	}
	if dir == filepath.Dir(dir) {
		return "", fmt.Errorf("invalid %s: path must not be the filesystem root", operatorSocketDirOption)
	}
	if err := validateOperatorSocketPath(filepath.Join(dir, operatorSocketName)); err != nil {
		return "", fmt.Errorf("invalid %s: %w", operatorSocketDirOption, err)
	}
	return dir, nil
}

func resolveOperatorSocket(stateRoot, explicitDir, temporary string) (operatorSocketLocation, error) {
	stateRoot, err := validateEEBusStateRoot(stateRoot)
	if err != nil {
		return operatorSocketLocation{}, err
	}
	if explicitDir != "" {
		dir, err := validateOperatorSocketDir(explicitDir)
		if err != nil {
			return operatorSocketLocation{}, err
		}
		if pathWithin(dir, stateRoot) {
			return operatorSocketLocation{}, fmt.Errorf("invalid %s: the directory must be outside the eeBUS state root", operatorSocketDirOption)
		}
		return operatorSocketLocation{path: filepath.Join(dir, operatorSocketName)}, nil
	}
	derived := filepath.Join(stateRoot+"-operator", operatorSocketName)
	var reason socketFallbackReason
	switch {
	case validateOperatorSocketPath(derived) != nil:
		reason = socketPathTooLong
	case pathWithin(derived, stateRoot) || !directoryCreatable(filepath.Dir(derived)):
		reason = socketParentNotWritable
	default:
		return operatorSocketLocation{path: derived}, nil
	}
	fallback := fallbackOperatorSocket(derived, stateRoot, temporary)
	if pathWithin(fallback, stateRoot) {
		return operatorSocketLocation{}, errors.New("no operator socket location outside the eeBUS state root")
	}
	return operatorSocketLocation{path: fallback, fallback: reason}, nil
}

func fallbackOperatorSocket(derived, stateRoot, temporary string) string {
	digest := sha256.Sum256([]byte(derived))
	name := fmt.Sprintf("helianthus-eebus-op-%d-%s", os.Geteuid(), hex.EncodeToString(digest[:4]))
	path := filepath.Join(temporary, name, operatorSocketName)
	if !filepath.IsAbs(path) || validateOperatorSocketPath(path) != nil || pathWithin(path, stateRoot) {
		path = filepath.Join("/tmp", name, operatorSocketName)
	}
	return path
}

func pathWithin(path, root string) bool {
	resolvedRoot, err := resolveExistingAncestor(root)
	if err != nil {
		return true
	}
	resolvedPath, err := resolveExistingAncestor(path)
	if err != nil {
		return true
	}
	return resolvedPath == resolvedRoot || strings.HasPrefix(resolvedPath, resolvedRoot+string(filepath.Separator))
}

func resolveExistingAncestor(path string) (string, error) {
	current := filepath.Clean(path)
	suffix := ""
	for {
		_, err := os.Lstat(current)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			return filepath.Join(resolved, suffix), nil
		}
		parent := filepath.Dir(current)
		if !errors.Is(err, fs.ErrNotExist) || parent == current {
			return "", err
		}
		suffix = filepath.Join(filepath.Base(current), suffix)
		current = parent
	}
}

func directoryCreatable(dir string) bool {
	dir = filepath.Clean(dir)
	found := false
	for current := dir; ; {
		info, err := os.Lstat(current)
		switch {
		case err == nil:
			if !info.IsDir() {
				return false
			}
			if !found && !directoryUsable(current, info, current == dir) {
				return false
			}
			found = true
		case found || !errors.Is(err, fs.ErrNotExist):
			return false
		}
		parent := filepath.Dir(current)
		if parent == current {
			return found
		}
		current = parent
	}
}

func directoryUsable(path string, info os.FileInfo, final bool) bool {
	if !final {
		return unix.Access(path, unix.W_OK|unix.X_OK) == nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && unix.Access(path, unix.R_OK|unix.W_OK|unix.X_OK) == nil
}

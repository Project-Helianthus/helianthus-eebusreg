//go:build !linux

package driver

import (
	"errors"
	"os"
	"path/filepath"
)

func readMutationLabProfile(stateRoot string) ([]byte, bool, error) {
	root, err := os.Lstat(stateRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil || root.Mode()&os.ModeSymlink != 0 || !root.IsDir() {
		return nil, false, errMutationLabProfile
	}

	_, err = os.Lstat(filepath.Join(stateRoot, mutationLabBasename))
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return nil, false, errMutationLabProfile
	}

	directory, err := os.Lstat(filepath.Join(stateRoot, mutationLabDirectory))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil || directory.Mode()&os.ModeSymlink != 0 || !directory.IsDir() {
		return nil, false, errMutationLabProfile
	}

	_, err = os.Lstat(filepath.Join(
		stateRoot,
		mutationLabDirectory,
		mutationLabBasename,
	))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, errMutationLabProfile
}

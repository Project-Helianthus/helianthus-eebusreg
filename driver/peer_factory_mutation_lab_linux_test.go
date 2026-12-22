package driver

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMutationLabValidProfileReachesTheRuntimeConfiguration(t *testing.T) {
	for name, padding := range map[string]int{"plain": 0, "largest file": maximumMutationLabBytes} {
		t.Run(name, func(t *testing.T) {
			root, profile := privateStateRoot(t), labProfile(t)
			raw := encodeJSON(t, profile)
			raw = append(raw, strings.Repeat(" ", max(0, padding-len(raw)))...)
			path := writeLabProfile(t, root, raw)
			factory, plan := planFixture(t, root, "")
			instance, err := factory.Construct(context.Background(), plan)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("replaced"), 0o600); err != nil {
				t.Fatal(err)
			}
			if profiles := instance.(*peerInstance).config.MutationLabProfiles; len(profiles) != 1 || !reflect.DeepEqual(profiles[0], profile) {
				t.Fatalf("profiles = %+v", profiles)
			}
		})
	}
}

func TestMutationLabInvalidProfileStopsConstruct(t *testing.T) {
	valid := encodeJSON(t, labProfile(t))
	run := func(name string, prepare func(*testing.T, string) string) {
		t.Run(name, func(t *testing.T) { assertProfileStopsConstruct(t, prepare(t, privateStateRoot(t))) })
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	run("content", func(t *testing.T, root string) string { writeLabProfile(t, root, []byte("{}")); return root })
	run("empty file", func(t *testing.T, root string) string { writeLabProfile(t, root, nil); return root })
	run("file above the bound", func(t *testing.T, root string) string {
		writeLabProfile(t, root, append(append([]byte(nil), valid...), strings.Repeat(" ", maximumMutationLabBytes+1-len(valid))...))
		return root
	})
	run("root mode", func(t *testing.T, root string) string {
		writeLabProfile(t, root, valid)
		check(t, os.Chmod(root, 0o750))
		return root
	})
	run("linked root", func(t *testing.T, root string) string {
		actual := filepath.Join(root, "actual")
		check(t, os.Mkdir(actual, 0o700))
		writeLabProfile(t, actual, valid)
		check(t, os.Symlink(actual, filepath.Join(root, "link")))
		return filepath.Join(root, "link")
	})
	run("linked ancestor", func(t *testing.T, root string) string {
		check(t, os.MkdirAll(filepath.Join(root, "actual", "state"), 0o700))
		writeLabProfile(t, filepath.Join(root, "actual", "state"), valid)
		check(t, os.Symlink(filepath.Join(root, "actual"), filepath.Join(root, "link")))
		return filepath.Join(root, "link", "state")
	})
	run("linked directory", func(t *testing.T, root string) string {
		other := privateStateRoot(t)
		writeLabProfile(t, other, valid)
		check(t, os.Symlink(filepath.Join(other, mutationLabDirectory), filepath.Join(root, mutationLabDirectory)))
		return root
	})
	run("file in place of the directory", func(t *testing.T, root string) string {
		check(t, os.WriteFile(filepath.Join(root, mutationLabDirectory), valid, 0o600))
		return root
	})
	run("directory mode", func(t *testing.T, root string) string {
		writeLabProfile(t, root, valid)
		check(t, os.Chmod(filepath.Join(root, mutationLabDirectory), 0o750))
		return root
	})
	run("linked file", func(t *testing.T, root string) string {
		path := writeLabProfile(t, root, valid)
		check(t, os.Rename(path, filepath.Join(root, "moved.json")))
		check(t, os.Symlink(filepath.Join(root, "moved.json"), path))
		return root
	})
	run("directory in place of the file", func(t *testing.T, root string) string {
		check(t, os.MkdirAll(filepath.Join(root, mutationLabDirectory, mutationLabBasename), 0o700))
		return root
	})
	run("file mode", func(t *testing.T, root string) string {
		check(t, os.Chmod(writeLabProfile(t, root, valid), 0o640))
		return root
	})
	run("second hard link", func(t *testing.T, root string) string {
		path := writeLabProfile(t, root, valid)
		check(t, os.Link(path, filepath.Join(root, "second.json")))
		return root
	})
}

func TestMutationLabMetadataChecksEveryField(t *testing.T) {
	user := uint32(os.Geteuid())
	directory, file := uint32(unix.S_IFDIR), uint32(unix.S_IFREG)
	if !mutationLabRootMetadataValid(directory|0o700, user, user) || !mutationLabFileMetadataValid(file|0o600, user, 1, 1, user) {
		t.Fatal("valid metadata refused")
	}
	if mutationLabRootMetadataValid(directory|0o700, user+1, user) || mutationLabRootMetadataValid(file|0o700, user, user) || mutationLabRootMetadataValid(directory|0o750, user, user) {
		t.Fatal("unsafe directory metadata accepted")
	}
	if mutationLabFileMetadataValid(file|0o600, user+1, 1, 1, user) || mutationLabFileMetadataValid(directory|0o600, user, 1, 1, user) ||
		mutationLabFileMetadataValid(file|0o640, user, 1, 1, user) || mutationLabFileMetadataValid(file|0o600, user, 2, 1, user) ||
		mutationLabFileMetadataValid(file|0o600, user, 1, 0, user) || mutationLabFileMetadataValid(file|0o600, user, 1, maximumMutationLabBytes+1, user) {
		t.Fatal("unsafe file metadata accepted")
	}
}

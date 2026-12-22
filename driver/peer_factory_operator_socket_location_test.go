package driver

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperatorSocketLocation(t *testing.T) {
	base := shortTempDir(t)
	root, temporary := filepath.Join(base, "state"), filepath.Join(base, "temporary")
	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	atLimit := base + "/" + strings.Repeat("s", operatorSocketPathLimit-len(base+"/-operator/"+operatorSocketName))
	for _, test := range []struct {
		name, root, explicit, temporary, want string
		fallback                              socketFallbackReason
	}{
		{"default", root, "", temporary, root + "-operator/" + operatorSocketName, ""},
		{"default at the limit", atLimit, "", temporary, atLimit + "-operator/" + operatorSocketName, ""},
		{"explicit directory", root, base + "/explicit", temporary, base + "/explicit/" + operatorSocketName, ""},
		{"explicit directory beside the state root", root, root + "-operator", temporary, root + "-operator/" + operatorSocketName, ""},
		{"path above the limit", atLimit + "x", "", temporary, temporary + "/*/" + operatorSocketName, socketPathTooLong},
		{"parent below a link", link + "/state", "", temporary, temporary + "/*/" + operatorSocketName, socketParentNotWritable},
		{"temporary directory above the limit", link + "/state", "", "/" + strings.Repeat("t", 100), "/tmp/*/" + operatorSocketName, socketParentNotWritable},
		{"relative temporary directory", link + "/state", "", "relative", "/tmp/*/" + operatorSocketName, socketParentNotWritable},
		{"temporary directory inside the state root", link + "/state", "", root, "/tmp/*/" + operatorSocketName, socketParentNotWritable},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveOperatorSocket(test.root, test.explicit, test.temporary)
			if err != nil || got.fallback != test.fallback {
				t.Fatalf("location = %+v, %v", got, err)
			}
			if matched, err := filepath.Match(test.want, got.path); err != nil || !matched || len(got.path) > operatorSocketPathLimit {
				t.Fatalf("path = %q; want %q", got.path, test.want)
			}
			again, _ := resolveOperatorSocket(test.root, test.explicit, test.temporary)
			if again != got {
				t.Fatalf("location changed from %+v to %+v", got, again)
			}
		})
	}
	first := fallbackOperatorSocket(root+"-operator/"+operatorSocketName, root, temporary)
	if second := fallbackOperatorSocket(root+"2-operator/"+operatorSocketName, root+"2", temporary); first == second {
		t.Fatalf("two state roots share the fallback %q", first)
	}
}

func TestOperatorSocketNeverResolvesInsideTheStateRoot(t *testing.T) {
	base := shortTempDir(t)
	root := filepath.Join(base, "store-operator")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	alias, parentAlias, dangling := filepath.Join(base, "store"), filepath.Join(base, "parent"), filepath.Join(base, "dangling")
	for link, target := range map[string]string{alias: root, parentAlias: base, dangling: filepath.Join(base, "missing")} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, stateRoot := range []string{root, alias, filepath.Join(parentAlias, "store-operator")} {
		for _, directory := range []string{root, filepath.Join(root, "operator"), filepath.Join(alias, "operator")} {
			if got, err := resolveOperatorSocket(stateRoot, directory, base); err == nil || !strings.Contains(err.Error(), "outside the eeBUS state root") {
				t.Fatalf("resolve(%q, %q) = %+v, %v", stateRoot, directory, got, err)
			}
		}
	}
	if got, err := resolveOperatorSocket(alias, "", filepath.Join(base, "temporary")); err != nil || got.fallback == "" || pathWithin(got.path, root) {
		t.Fatalf("default that points into the state root = %+v, %v", got, err)
	}
	if got, err := resolveOperatorSocket(dangling, filepath.Join(base, "operator"), base); err == nil {
		t.Fatalf("unresolvable state root = %+v", got)
	}
	if got, err := resolveOperatorSocket("relative", "", base); err == nil {
		t.Fatalf("relative state root = %+v", got)
	}
}

func TestOperatorSocketDirectoryProbe(t *testing.T) {
	base := shortTempDir(t)
	if err := os.MkdirAll(filepath.Join(base, "existing", "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "existing"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"readonly": 0o500, "closed": 0o000} {
		if err := os.Mkdir(filepath.Join(base, name), mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(base, name), 0o700) })
	}
	administrator := os.Geteuid() == 0
	for path, want := range map[string]bool{
		"existing": true, "existing/inner": true, "missing": true, "a/b/c": true, "file": false, "file/child": false,
		"link": false, "link/child": false, "link/inner": false, "link/inner/missing": false,
		"readonly": administrator, "readonly/child": administrator, "closed": administrator, "closed/child": administrator,
	} {
		if got := directoryCreatable(filepath.Join(base, path)); got != want {
			t.Fatalf("%s creatable = %t; want %t", path, got, want)
		}
	}
}

func TestOperatorSocketDirectoryFlag(t *testing.T) {
	parse := func(values ...string) (string, error) {
		flags := flag.NewFlagSet("fixture", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		bound := NewFactory().BindFlags(flags)
		var arguments []string
		for _, value := range values {
			arguments = append(arguments, "-eebus-operator-socket-dir", value)
		}
		err := flags.Parse(arguments)
		return parsedPeerFlags(t, bound).OperatorSocketDir, err
	}
	atLimit := "/" + strings.Repeat("e", operatorSocketPathLimit-len("//"+operatorSocketName))
	for _, test := range []struct {
		values []string
		want   string
	}{
		{nil, ""}, {[]string{" /run/helianthus/op "}, "/run/helianthus/op"}, {[]string{"/run//helianthus/./op/"}, "/run/helianthus/op"},
		{[]string{atLimit}, atLimit}, {[]string{"/run/a", "/run/b"}, "/run/b"}, {[]string{"/run/a", " "}, ""},
	} {
		if got, err := parse(test.values...); err != nil || got != test.want {
			t.Fatalf("flags %q = %q, %v; want %q", test.values, got, err, test.want)
		}
	}
	for value, want := range map[string]string{
		atLimit + "x": "AF_UNIX limit", "/" + strings.Repeat("d", 400): "AF_UNIX limit", "run/op": "must be absolute",
		"/run/../op": "traversal", "/run/op\x00": "NUL", "/": "filesystem root",
	} {
		got, err := parse("/run/keep", value)
		if err == nil || !strings.Contains(err.Error(), want) || got != "/run/keep" {
			t.Fatalf("flag %.20q = %q, %v; want %q", value, got, err, want)
		}
	}
}

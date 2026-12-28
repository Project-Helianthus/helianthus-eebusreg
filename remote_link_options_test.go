package eebusruntime

import (
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRemoteLinksConfiguration(t *testing.T) {
	upper := strings.Repeat("AB", 20)
	link := RemoteLink{Resource: "resource:charger:one", RemoteSKI: " " + upper + " ", RemoteEntity: []uint{1, 1}, Phase: "a"}
	valid := Config{Enabled: true, StateRoot: filepath.Join(t.TempDir(), "state"), PairingPolicy: PairingPolicyClosed, Interface: "en0", ListenAddress: netip.MustParseAddrPort("192.0.2.10:4711"), RemoteLinks: []RemoteLink{link}}
	got, err := normalizeRuntimeConfig(valid)
	if err != nil {
		t.Fatal(err)
	}
	want := []RemoteLink{{Resource: link.Resource, RemoteSKI: strings.ToLower(upper), RemoteEntity: []uint{1, 1}, Phase: "a"}}
	if !reflect.DeepEqual(got.RemoteLinks, want) {
		t.Fatalf("remote links = %+v, want %+v", got.RemoteLinks, want)
	}
	cloned := cloneRuntimeConfig(got)
	cloned.RemoteLinks[0].RemoteEntity[0] = 9
	if got.RemoteLinks[0].RemoteEntity[0] != 1 || link.RemoteSKI == got.RemoteLinks[0].RemoteSKI {
		t.Fatal("a remote link shares its entity address")
	}

	for name, change := range map[string]func(*RemoteLink){
		"resource": func(link *RemoteLink) { link.Resource = "" },
		"ski":      func(link *RemoteLink) { link.RemoteSKI = "abc" },
		"entity":   func(link *RemoteLink) { link.RemoteEntity = nil },
		"phase":    func(link *RemoteLink) { link.Phase = "d" },
	} {
		broken := link
		change(&broken)
		config := valid
		config.RemoteLinks = []RemoteLink{broken}
		if _, err := normalizeRuntimeConfig(config); err == nil || !strings.Contains(err.Error(), "remote link 0") {
			t.Fatalf("invalid %s error = %v", name, err)
		}
	}
	twice := valid
	other := link
	other.RemoteEntity = []uint{2}
	twice.RemoteLinks = []RemoteLink{link, other}
	if _, err := normalizeRuntimeConfig(twice); err == nil || !strings.Contains(err.Error(), "already linked") {
		t.Fatalf("one resource linked twice: %v", err)
	}
}

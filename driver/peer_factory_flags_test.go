package driver

import (
	"flag"
	"io"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestBindFlagsNormalizesExplicitValues(t *testing.T) {
	fs := flag.NewFlagSet("gateway-test", flag.ContinueOnError)
	read := NewFactory().BindFlags(fs)
	err := fs.Parse([]string{
		"-eebus-enabled",
		"-eebus-listen-port", "4712",
		"-eebus-interfaces", " en0, en1,en0 ,,en2 ",
		"-eebus-subnets", "2001:db8::42/64,192.0.2.17/24,192.0.2.0/24",
		"-eebus-state-root", " /data/eebus/runtime ",
		"-eebus-discovery-enabled",
		"-eebus-certificate-path", " /data/eebus/cert.pem ",
		"-eebus-private-key-path", " /data/eebus/key.pem ",
		"-eebus-trust-store-path", " /data/eebus/trust.json ",
		"-eebus-remote-ski-allowlist", strings.Repeat("B", 40) + "," + strings.Repeat("a", 40) + "," + strings.Repeat("b", 40),
		"-eebus-pairing-window-mode", " CLOSED ",
	})
	if err != nil {
		t.Fatalf("parse eeBUS flags: %v", err)
	}

	got := parsedPeerFlags(t, read)
	if !got.Enabled || *got.ListenPort != 4712 {
		t.Fatalf("Enabled/ListenPort = %v/%d; want true/4712", got.Enabled, *got.ListenPort)
	}
	if want := []string{"en0", "en1", "en2"}; !reflect.DeepEqual(*got.Interfaces, want) {
		t.Fatalf("Interfaces = %v; want %v", *got.Interfaces, want)
	}
	if want := []string{"192.0.2.0/24", "2001:db8::/64"}; !reflect.DeepEqual(*got.Subnets, want) {
		t.Fatalf("Subnets = %v; want %v", *got.Subnets, want)
	}
	if got.StateRoot != "/data/eebus/runtime" || !got.DiscoveryEnabled {
		t.Fatalf("StateRoot/DiscoveryEnabled = %q/%v; want /data/eebus/runtime/true", got.StateRoot, got.DiscoveryEnabled)
	}
	if got.CertificatePath != "/data/eebus/cert.pem" ||
		got.PrivateKeyPath != "/data/eebus/key.pem" ||
		got.TrustStorePath != "/data/eebus/trust.json" {
		t.Fatalf("paths not trimmed: %+v", got)
	}
	if want := []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}; !reflect.DeepEqual(*got.RemoteSKIAllowlist, want) {
		t.Fatalf("RemoteSKIAllowlist = %v; want %v", *got.RemoteSKIAllowlist, want)
	}
	if got.PairingPolicy != eebusruntime.PairingPolicyClosed {
		t.Fatalf("PairingWindowMode = %q; want closed", got.PairingPolicy)
	}
}

func TestBindFlagsListFlagsLastOccurrenceWins(t *testing.T) {
	fs := flag.NewFlagSet("gateway-test", flag.ContinueOnError)
	read := NewFactory().BindFlags(fs)
	err := fs.Parse([]string{
		"-eebus-interfaces", "en0,en1",
		"-eebus-interfaces", "eth0",
		"-eebus-subnets", "192.0.2.0/24",
		"-eebus-subnets", "2001:db8::/64",
	})
	if err != nil {
		t.Fatalf("parse repeated eeBUS list flags: %v", err)
	}
	got := parsedPeerFlags(t, read)
	if want := []string{"eth0"}; !reflect.DeepEqual(*got.Interfaces, want) {
		t.Fatalf("Interfaces = %v; want %v", *got.Interfaces, want)
	}
	if want := []string{"2001:db8::/64"}; !reflect.DeepEqual(*got.Subnets, want) {
		t.Fatalf("Subnets = %v; want %v", *got.Subnets, want)
	}
}

func TestBindFlagsRejectsInvalidValuesWithoutMutation(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "negative port", args: []string{"-eebus-listen-port", "-1"}},
		{name: "overflow port", args: []string{"-eebus-listen-port", "65536"}},
		{name: "non-decimal port", args: []string{"-eebus-listen-port", "0x1268"}},
		{name: "invalid subnet", args: []string{"-eebus-subnets", "not-a-prefix"}},
		{name: "short ski", args: []string{"-eebus-remote-ski-allowlist", "abcd"}},
		{name: "non-hex ski", args: []string{"-eebus-remote-ski-allowlist", strings.Repeat("z", 40)}},
		{name: "future pairing mode", args: []string{"-eebus-pairing-window-mode", "manual"}},
		{name: "state root NUL", args: []string{"-eebus-state-root", "state\x00root"}},
		{name: "certificate path NUL", args: []string{"-eebus-certificate-path", "cert\x00.pem"}},
		{name: "private key path NUL", args: []string{"-eebus-private-key-path", "key\x00.pem"}},
		{name: "trust store path NUL", args: []string{"-eebus-trust-store-path", "trust\x00.json"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fs := flag.NewFlagSet("gateway-test", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			read := NewFactory().BindFlags(fs)
			before := parsedPeerFlags(t, read)
			if err := fs.Parse(test.args); err == nil {
				t.Fatalf("Parse(%q) error = nil; want deterministic rejection", test.args)
			}
			got := parsedPeerFlags(t, read)
			if !reflect.DeepEqual(got, before) {
				t.Fatalf("invalid input mutated config: before=%+v after=%+v", before, got)
			}
		})
	}
}

func TestBindFlagsEmptyListsRemainExplicitlyEmpty(t *testing.T) {
	fs := flag.NewFlagSet("gateway-test", flag.ContinueOnError)
	read := NewFactory().BindFlags(fs)
	if err := fs.Parse([]string{
		"-eebus-interfaces", " , , ",
		"-eebus-subnets", " , ",
		"-eebus-remote-ski-allowlist", " , ",
	}); err != nil {
		t.Fatalf("parse explicit empty lists: %v", err)
	}
	got := parsedPeerFlags(t, read)
	if len(*got.Interfaces) != 0 || len(*got.Subnets) != 0 || len(*got.RemoteSKIAllowlist) != 0 {
		t.Fatalf("empty list flags widened config: %+v", got)
	}
}

func parsedPeerFlags(t *testing.T, read func() (bool, semdriver.Config)) peerRuntimeOptions {
	t.Helper()
	enabled, config := read()
	got, err := decodeRuntimeConfig(config.Options)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled != enabled || config.Enabled != enabled {
		t.Fatal("enabled flag disagrees with opaque instance options")
	}
	return got
}

func TestBindFlagsPlansExactNativeAddress(t *testing.T) {
	for _, test := range []struct {
		name, subnet, address, want string
	}{
		{"mapped IPv4", "192.0.2.0/31", "::ffff:192.0.2.1", "192.0.2.1:4712"},
		{"link-local IPv6", "fe80::/64", "fe80::42", "[fe80::42%fixture0]:4712"},
	} {
		t.Run(test.name, func(t *testing.T) {
			factory := NewFactory()
			fs := flag.NewFlagSet("native-fixture", flag.ContinueOnError)
			bound := factory.BindFlags(fs)
			if err := fs.Parse([]string{
				"-eebus-enabled", "-eebus-interfaces", "fixture0",
				"-eebus-subnets", test.subnet, "-eebus-listen-port", "4712",
				"-eebus-state-root", t.TempDir(), "-eebus-remote-ski-allowlist", "",
			}); err != nil {
				t.Fatal(err)
			}
			enabled, cfg := bound()
			cfg.Instance = "fixture"
			calls := 0
			plans, err := factory.plan(cfg, func(name string) ([]netip.Addr, error) {
				calls++
				if name != "fixture0" {
					t.Fatalf("selected interface %q", name)
				}
				return convertEEBusInterfaceAddresses(name, []net.Addr{&net.IPAddr{IP: net.ParseIP(test.address), Zone: "ignored"}})
			})
			if err != nil || len(plans) != 1 || !enabled || calls != 1 {
				t.Fatalf("plan=%v error=%v enabled=%t resolver calls=%d", plans, err, enabled, calls)
			}
			planned := factory.planned["fixture"]
			if planned.ListenAddress.String() != test.want || planned.Interface != "fixture0" || planned.Remotes == nil || len(planned.Remotes) != 0 {
				t.Fatalf("planned address %s, interface %q, remotes %#v", planned.ListenAddress, planned.Interface, planned.Remotes)
			}
		})
	}
}

func TestBindFlagsDisabledPlansWithoutResolving(t *testing.T) {
	factory := NewFactory()
	bound := factory.BindFlags(flag.NewFlagSet("disabled-fixture", flag.ContinueOnError))
	enabled, cfg := bound()
	cfg.Instance = "disabled-fixture"
	var calls int
	plans, err := factory.plan(cfg, func(string) ([]netip.Addr, error) {
		calls++
		return nil, nil
	})
	if err != nil || len(plans) != 1 || enabled || calls != 0 {
		t.Fatalf("plan=%v error=%v enabled=%t resolver calls=%d", plans, err, enabled, calls)
	}
	if got := factory.planned["disabled-fixture"]; !reflect.DeepEqual(got, eebusruntime.Config{}) {
		t.Fatalf("disabled configuration planned active fields: %+v", got)
	}
}

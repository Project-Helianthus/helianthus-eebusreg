package driver

import (
	"errors"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

const testEEBusStateRoot = "/var/lib/helianthus/eebus"

type eebusResolverProbe struct {
	addresses []netip.Addr
	err       error
	calls     []string
}

func (probe *eebusResolverProbe) resolve(interfaceName string) ([]netip.Addr, error) {
	probe.calls = append(probe.calls, interfaceName)
	return probe.addresses, probe.err
}

func validPeerBindConfig() peerBindConfig {
	return peerBindConfig{
		Enabled:            true,
		ListenPort:         4712,
		Interfaces:         []string{"en0"},
		Subnets:            []string{"192.0.2.0/24"},
		StateRoot:          testEEBusStateRoot,
		RemoteSKIAllowlist: []string{},
		PairingWindowMode:  eebusruntime.PairingPolicyClosed,
	}
}

func TestMapEEBusRuntimeConfig_DisabledProductsAreInert(t *testing.T) {
	tests := []struct {
		name string
		cfg  peerBindConfig
	}{
		{name: "exact zero product", cfg: peerBindConfig{}},
		{name: "gateway inert default", cfg: peerBindConfig{PairingWindowMode: eebusruntime.PairingPolicyClosed}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			probe := &eebusResolverProbe{
				addresses: []netip.Addr{netip.MustParseAddr("192.0.2.42")},
			}
			resolve := eebusInterfaceAddressResolver(probe.resolve)

			got, err := mapEEBusRuntimeConfig(test.cfg, resolve)
			if err != nil {
				t.Fatalf("map disabled config: %v", err)
			}
			if len(probe.calls) != 0 {
				t.Fatalf("resolver calls = %v; want none", probe.calls)
			}
			if want := (eebusruntime.Config{}); !reflect.DeepEqual(got, want) {
				t.Fatalf("runtime config = %+v; want zero value", got)
			}
		})
	}
}

func TestMapEEBusRuntimeConfig_DisabledRejectsActiveInputBeforeResolver(t *testing.T) {
	remoteSKI := strings.Repeat("a", 40)
	tests := []struct {
		name   string
		mutate func(*peerBindConfig)
	}{
		{name: "listen port", mutate: func(cfg *peerBindConfig) { cfg.ListenPort = 4712 }},
		{name: "interface", mutate: func(cfg *peerBindConfig) { cfg.Interfaces = []string{"en0"} }},
		{name: "subnet", mutate: func(cfg *peerBindConfig) { cfg.Subnets = []string{"192.0.2.0/24"} }},
		{name: "state root", mutate: func(cfg *peerBindConfig) { cfg.StateRoot = testEEBusStateRoot }},
		{name: "discovery", mutate: func(cfg *peerBindConfig) { cfg.DiscoveryEnabled = true }},
		{name: "certificate path", mutate: func(cfg *peerBindConfig) { cfg.CertificatePath = "/tmp/cert.pem" }},
		{name: "private key path", mutate: func(cfg *peerBindConfig) { cfg.PrivateKeyPath = "/tmp/key.pem" }},
		{name: "trust store path", mutate: func(cfg *peerBindConfig) { cfg.TrustStorePath = "/tmp/trust.json" }},
		{name: "remote allowlist", mutate: func(cfg *peerBindConfig) { cfg.RemoteSKIAllowlist = []string{remoteSKI} }},
		{name: "non-closed pairing", mutate: func(cfg *peerBindConfig) {
			cfg.PairingWindowMode = eebusruntime.PairingPolicy("open")
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := peerBindConfig{}
			test.mutate(&cfg)
			probe := &eebusResolverProbe{
				addresses: []netip.Addr{netip.MustParseAddr("192.0.2.42")},
			}

			got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
			if err == nil {
				t.Fatal("map disabled active config error = nil; want rejection")
			}
			if len(probe.calls) != 0 {
				t.Fatalf("resolver calls = %v; want none", probe.calls)
			}
			if want := (eebusruntime.Config{}); !reflect.DeepEqual(got, want) {
				t.Fatalf("runtime config on error = %+v; want zero value", got)
			}
		})
	}
}

func TestMapEEBusRuntimeConfig_NormalizesAndSortsRemotes(t *testing.T) {
	firstSKI := strings.Repeat("B", 40)
	secondSKI := strings.Repeat("a", 40)
	cfg := validPeerBindConfig()
	cfg.DiscoveryEnabled = true
	cfg.RemoteSKIAllowlist = []string{firstSKI, secondSKI}
	address := netip.MustParseAddr("192.0.2.42")
	probe := &eebusResolverProbe{addresses: []netip.Addr{address}}

	got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
	if err != nil {
		t.Fatalf("map enabled config: %v", err)
	}
	want := eebusruntime.Config{
		Enabled:          true,
		StateRoot:        testEEBusStateRoot,
		Interface:        "en0",
		ListenAddress:    netip.AddrPortFrom(address, 4712),
		DiscoveryEnabled: true,
		Remotes: []eebusruntime.Remote{
			{SKI: secondSKI},
			{SKI: strings.ToLower(firstSKI)},
		},
		PairingPolicy: eebusruntime.PairingPolicyClosed,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime config = %+v; want %+v", got, want)
	}
	if wantCalls := []string{"en0"}; !reflect.DeepEqual(probe.calls, wantCalls) {
		t.Fatalf("resolver calls = %v; want %v", probe.calls, wantCalls)
	}
}

func TestMapEEBusRuntimeConfig_ExplicitEmptyAllowlistStaysNonNil(t *testing.T) {
	cfg := validPeerBindConfig()
	cfg.RemoteSKIAllowlist = make([]string, 0)
	probe := &eebusResolverProbe{
		addresses: []netip.Addr{netip.MustParseAddr("192.0.2.42")},
	}

	got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
	if err != nil {
		t.Fatalf("map enabled config: %v", err)
	}
	if got.Remotes == nil {
		t.Fatal("runtime Remotes = nil; want explicit non-nil empty slice")
	}
	if len(got.Remotes) != 0 {
		t.Fatalf("runtime Remotes = %v; want empty", got.Remotes)
	}
}

func TestMapEEBusRuntimeConfig_RejectsIncompleteEnabledProductBeforeResolver(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*peerBindConfig)
	}{
		{name: "missing state root", mutate: func(cfg *peerBindConfig) { cfg.StateRoot = "" }},
		{name: "relative state root", mutate: func(cfg *peerBindConfig) { cfg.StateRoot = "var/lib/eebus" }},
		{name: "state root traversal", mutate: func(cfg *peerBindConfig) { cfg.StateRoot = "/var/lib/helianthus/../eebus" }},
		{name: "filesystem root", mutate: func(cfg *peerBindConfig) { cfg.StateRoot = "/" }},
		{name: "zero port", mutate: func(cfg *peerBindConfig) { cfg.ListenPort = 0 }},
		{name: "missing interface", mutate: func(cfg *peerBindConfig) { cfg.Interfaces = nil }},
		{name: "blank interface", mutate: func(cfg *peerBindConfig) { cfg.Interfaces = []string{""} }},
		{name: "wildcard interface", mutate: func(cfg *peerBindConfig) { cfg.Interfaces = []string{"*"} }},
		{name: "multiple interfaces", mutate: func(cfg *peerBindConfig) { cfg.Interfaces = []string{"en0", "en1"} }},
		{name: "missing subnets", mutate: func(cfg *peerBindConfig) { cfg.Subnets = nil }},
		{name: "invalid subnet", mutate: func(cfg *peerBindConfig) { cfg.Subnets = []string{"not-a-prefix"} }},
		{name: "pairing policy missing", mutate: func(cfg *peerBindConfig) { cfg.PairingWindowMode = "" }},
		{name: "pairing policy open", mutate: func(cfg *peerBindConfig) {
			cfg.PairingWindowMode = eebusruntime.PairingPolicy("open")
		}},
		{name: "legacy certificate path", mutate: func(cfg *peerBindConfig) { cfg.CertificatePath = "/tmp/cert.pem" }},
		{name: "legacy private key path", mutate: func(cfg *peerBindConfig) { cfg.PrivateKeyPath = "/tmp/key.pem" }},
		{name: "legacy trust store path", mutate: func(cfg *peerBindConfig) { cfg.TrustStorePath = "/tmp/trust.json" }},
		{name: "invalid remote SKI", mutate: func(cfg *peerBindConfig) { cfg.RemoteSKIAllowlist = []string{"abcd"} }},
		{name: "duplicate remote SKI", mutate: func(cfg *peerBindConfig) {
			remoteSKI := strings.Repeat("a", 40)
			cfg.RemoteSKIAllowlist = []string{remoteSKI, strings.ToUpper(remoteSKI)}
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validPeerBindConfig()
			test.mutate(&cfg)
			resolverErr := errors.New("resolver must not run")
			probe := &eebusResolverProbe{err: resolverErr}

			got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
			if err == nil {
				t.Fatal("map incomplete enabled config error = nil; want rejection")
			}
			if errors.Is(err, resolverErr) {
				t.Fatalf("mapping error %q was masked by resolver", err)
			}
			if len(probe.calls) != 0 {
				t.Fatalf("resolver calls = %v; want none", probe.calls)
			}
			if want := (eebusruntime.Config{}); !reflect.DeepEqual(got, want) {
				t.Fatalf("runtime config on error = %+v; want zero value", got)
			}
		})
	}
}

func TestMapEEBusRuntimeConfig_ResolvesOneUniqueAddressInsideSubnetUnion(t *testing.T) {
	tests := []struct {
		name          string
		interfaceName string
		subnets       []string
		addresses     []net.Addr
		want          netip.Addr
	}{
		{
			name:          "portable IPv4",
			interfaceName: "en0",
			subnets:       []string{"192.0.2.0/24"},
			addresses: []net.Addr{
				&net.IPNet{IP: net.ParseIP("198.51.100.10"), Mask: net.CIDRMask(24, 32)},
				&net.IPAddr{IP: net.ParseIP("::ffff:192.0.2.42"), Zone: "stale0"},
			},
			want: netip.MustParseAddr("192.0.2.42"),
		},
		{
			name:          "deduplicated address and overlapping prefixes",
			interfaceName: "en0",
			subnets:       []string{"192.0.2.0/24", "192.0.2.0/25", "192.0.2.0/24"},
			addresses: []net.Addr{
				&net.IPNet{IP: net.IPv4(192, 0, 2, 42).To4(), Mask: net.CIDRMask(24, 32)},
				&net.IPAddr{IP: net.ParseIP("::ffff:192.0.2.42")},
			},
			want: netip.MustParseAddr("192.0.2.42"),
		},
		{
			name:          "IPv4 /31 endpoint remains a host",
			interfaceName: "en0",
			subnets:       []string{"192.0.2.0/31"},
			addresses:     []net.Addr{&net.IPAddr{IP: net.ParseIP("192.0.2.0")}},
			want:          netip.MustParseAddr("192.0.2.0"),
		},
		{
			name:          "IPv4 /31 host survives an earlier overlapping network classification",
			interfaceName: "en0",
			subnets:       []string{"192.0.2.0/24", "192.0.2.0/31"},
			addresses:     []net.Addr{&net.IPAddr{IP: net.ParseIP("192.0.2.0")}},
			want:          netip.MustParseAddr("192.0.2.0"),
		},
		{
			name:          "IPv4 /31 host survives a later overlapping network classification",
			interfaceName: "en0",
			subnets:       []string{"192.0.2.0/31", "192.0.2.0/24"},
			addresses:     []net.Addr{&net.IPAddr{IP: net.ParseIP("192.0.2.0")}},
			want:          netip.MustParseAddr("192.0.2.0"),
		},
		{
			name:          "IPv4 /32 endpoint remains a host",
			interfaceName: "en0",
			subnets:       []string{"192.0.2.42/32"},
			addresses:     []net.Addr{&net.IPAddr{IP: net.ParseIP("192.0.2.42")}},
			want:          netip.MustParseAddr("192.0.2.42"),
		},
		{
			name:          "IPv6 link-local zone is preserved",
			interfaceName: "en0",
			subnets:       []string{"fe80::/64"},
			addresses:     []net.Addr{&net.IPAddr{IP: net.ParseIP("fe80::1234"), Zone: "stale0"}},
			want:          netip.MustParseAddr("fe80::1234%en0"),
		},
		{
			name:          "global IPv6 loses a spurious zone",
			interfaceName: "en1",
			subnets:       []string{"2001:db8::/64"},
			addresses:     []net.Addr{&net.IPAddr{IP: net.ParseIP("2001:db8::42"), Zone: "stale0"}},
			want:          netip.MustParseAddr("2001:db8::42"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validPeerBindConfig()
			cfg.Interfaces = []string{test.interfaceName}
			cfg.Subnets = test.subnets
			var calls []string
			got, err := mapEEBusRuntimeConfig(cfg, func(name string) ([]netip.Addr, error) {
				calls = append(calls, name)
				return convertEEBusInterfaceAddresses(name, test.addresses)
			})
			if err != nil {
				t.Fatalf("map enabled config: %v", err)
			}
			if want := netip.AddrPortFrom(test.want, cfg.ListenPort); got.ListenAddress != want {
				t.Fatalf("ListenAddress = %v; want %v", got.ListenAddress, want)
			}
			if wantCalls := []string{test.interfaceName}; !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("resolver calls = %v; want %v", calls, wantCalls)
			}
		})
	}
}

func TestMapEEBusRuntimeConfig_RejectsInvalidOrAmbiguousResolvedAddress(t *testing.T) {
	tests := []struct {
		name      string
		subnets   []string
		addresses []netip.Addr
	}{
		{name: "zero matches", subnets: []string{"192.0.2.0/24"}, addresses: []netip.Addr{netip.MustParseAddr("198.51.100.10")}},
		{name: "multiple unique matches", subnets: []string{"192.0.2.0/24"}, addresses: []netip.Addr{
			netip.MustParseAddr("192.0.2.42"),
			netip.MustParseAddr("192.0.2.43"),
		}},
		{name: "invalid zero address", subnets: []string{"0.0.0.0/0"}, addresses: []netip.Addr{{}}},
		{name: "unspecified IPv4", subnets: []string{"0.0.0.0/0"}, addresses: []netip.Addr{netip.MustParseAddr("0.0.0.0")}},
		{name: "unspecified IPv6", subnets: []string{"::/0"}, addresses: []netip.Addr{netip.MustParseAddr("::")}},
		{name: "multicast IPv4", subnets: []string{"0.0.0.0/0"}, addresses: []netip.Addr{netip.MustParseAddr("224.0.0.1")}},
		{name: "multicast IPv6", subnets: []string{"::/0"}, addresses: []netip.Addr{netip.MustParseAddr("ff02::1")}},
		{name: "IPv4-mapped IPv6", subnets: []string{"::/0"}, addresses: []netip.Addr{netip.MustParseAddr("::ffff:192.0.2.42")}},
		{name: "global IPv4 broadcast", subnets: []string{"0.0.0.0/0"}, addresses: []netip.Addr{netip.MustParseAddr("255.255.255.255")}},
		{name: "IPv4 subnet network address", subnets: []string{"192.0.2.0/24"}, addresses: []netip.Addr{netip.MustParseAddr("192.0.2.0")}},
		{name: "IPv4 directed broadcast address", subnets: []string{"192.0.2.0/24"}, addresses: []netip.Addr{netip.MustParseAddr("192.0.2.255")}},
		{name: "IPv6 link-local missing zone", subnets: []string{"fe80::/64"}, addresses: []netip.Addr{netip.MustParseAddr("fe80::1234")}},
		{name: "IPv6 link-local mismatched zone", subnets: []string{"fe80::/64"}, addresses: []netip.Addr{netip.MustParseAddr("fe80::1234%en1")}},
		{name: "IPv6 global address with zone", subnets: []string{"2001:db8::/64"}, addresses: []netip.Addr{netip.MustParseAddr("2001:db8::1234%en0")}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validPeerBindConfig()
			cfg.Subnets = test.subnets
			probe := &eebusResolverProbe{addresses: test.addresses}

			got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
			if err == nil {
				t.Fatal("map resolved address error = nil; want rejection")
			}
			if wantCalls := []string{"en0"}; !reflect.DeepEqual(probe.calls, wantCalls) {
				t.Fatalf("resolver calls = %v; want %v", probe.calls, wantCalls)
			}
			if want := (eebusruntime.Config{}); !reflect.DeepEqual(got, want) {
				t.Fatalf("runtime config on error = %+v; want zero value", got)
			}
		})
	}
}

func TestMapEEBusRuntimeConfig_RejectsRawAddressesWithoutOneHost(t *testing.T) {
	tests := []struct {
		name string
		ips  []string
		want string
	}{
		{"empty interface", nil, "eeBUS interface resolved 0 unique valid addresses in configured subnets; want exactly one"},
		{"outside subnet", []string{"198.51.100.10"}, "eeBUS interface resolved 0 unique valid addresses in configured subnets; want exactly one"},
		{"network and directed broadcast", []string{"192.0.2.0", "192.0.2.255"}, "eeBUS interface resolved 0 unique valid addresses in configured subnets; want exactly one"},
		{"two distinct hosts", []string{"192.0.2.42", "192.0.2.43"}, "eeBUS interface resolved 2 unique valid addresses in configured subnets; want exactly one"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validPeerBindConfig()
			var raw []net.Addr
			for _, ip := range test.ips {
				raw = append(raw, &net.IPAddr{IP: net.ParseIP(ip)})
			}
			got, err := mapEEBusRuntimeConfig(cfg, func(name string) ([]netip.Addr, error) {
				return convertEEBusInterfaceAddresses(name, raw)
			})
			if err == nil || err.Error() != test.want {
				t.Fatalf("mapping error = %v; want %q", err, test.want)
			}
			if !reflect.DeepEqual(got, eebusruntime.Config{}) {
				t.Fatalf("runtime config on error = %+v; want zero value", got)
			}
		})
	}
}

func TestMapEEBusRuntimeConfig_PreservesResolverError(t *testing.T) {
	cfg := validPeerBindConfig()
	wantErr := errors.New("interface address lookup failed")
	probe := &eebusResolverProbe{err: wantErr}

	got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
	if !errors.Is(err, wantErr) {
		t.Fatalf("mapping error = %v; want resolver error %v", err, wantErr)
	}
	if wantCalls := []string{"en0"}; !reflect.DeepEqual(probe.calls, wantCalls) {
		t.Fatalf("resolver calls = %v; want %v", probe.calls, wantCalls)
	}
	if want := (eebusruntime.Config{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime config on error = %+v; want zero value", got)
	}
}

func TestMapEEBusRuntimeConfig_ValidationPrecedenceIsDeterministic(t *testing.T) {
	cfg := validPeerBindConfig()
	cfg.StateRoot = ""
	cfg.ListenPort = 0
	cfg.Interfaces = nil
	cfg.Subnets = nil
	cfg.PairingWindowMode = ""
	cfg.CertificatePath = "/tmp/unsupported.pem"
	cfg.RemoteSKIAllowlist = []string{"abcd"}
	resolverErr := errors.New("later resolver error")
	probe := &eebusResolverProbe{err: resolverErr}

	steps := []struct {
		want string
		fix  func()
	}{
		{"enabled eeBUS configuration requires a state root", func() { cfg.StateRoot = testEEBusStateRoot }},
		{"enabled eeBUS configuration requires a non-zero listen port", func() { cfg.ListenPort = 4712 }},
		{"enabled eeBUS configuration requires exactly one interface", func() { cfg.Interfaces = []string{"en0"} }},
		{"enabled eeBUS configuration requires at least one subnet", func() { cfg.Subnets = []string{"192.0.2.0/24"} }},
		{"enabled eeBUS configuration requires closed pairing", func() { cfg.PairingWindowMode = eebusruntime.PairingPolicyClosed }},
		{"enabled eeBUS configuration does not accept legacy credential paths", func() { cfg.CertificatePath = "" }},
		{"invalid eeBUS remote configuration index=0 reason=ski_invalid", func() { cfg.RemoteSKIAllowlist = nil }},
	}
	for _, step := range steps {
		got, err := mapEEBusRuntimeConfig(cfg, eebusInterfaceAddressResolver(probe.resolve))
		if err == nil || err.Error() != step.want {
			t.Fatalf("mapping error = %v; want %q", err, step.want)
		}
		if want := (eebusruntime.Config{}); !reflect.DeepEqual(got, want) {
			t.Fatalf("runtime config on error = %+v; want zero value", got)
		}
		step.fix()
	}
	if len(probe.calls) != 0 {
		t.Fatalf("resolver calls = %v; want none", probe.calls)
	}
	_, err := mapEEBusRuntimeConfig(cfg, probe.resolve)
	if !errors.Is(err, resolverErr) || !reflect.DeepEqual(probe.calls, []string{"en0"}) {
		t.Fatalf("after correcting configuration: resolver calls = %v, error = %v; want [en0] and %v",
			probe.calls, err, resolverErr)
	}
}

func TestConvertEEBusInterfaceAddresses(t *testing.T) {
	interfaceName := "fixture0"
	tests := []struct {
		name string
		addr net.Addr
		want netip.Addr
	}{
		{
			name: "IPNet IPv4 is unmapped and unzoned",
			addr: &net.IPNet{IP: net.ParseIP("192.0.2.42"), Mask: net.CIDRMask(24, 32)},
			want: netip.MustParseAddr("192.0.2.42"),
		},
		{
			name: "IPAddr IPv4 discards an inapplicable zone",
			addr: &net.IPAddr{IP: net.ParseIP("192.0.2.43"), Zone: "stale0"},
			want: netip.MustParseAddr("192.0.2.43"),
		},
		{
			name: "IPNet link local IPv6 gains the selected interface zone",
			addr: &net.IPNet{IP: net.ParseIP("fe80::1234"), Mask: net.CIDRMask(64, 128)},
			want: netip.MustParseAddr("fe80::1234%fixture0"),
		},
		{
			name: "IPAddr link local IPv6 replaces the reported zone",
			addr: &net.IPAddr{IP: net.ParseIP("fe80::5678"), Zone: "stale0"},
			want: netip.MustParseAddr("fe80::5678%fixture0"),
		},
		{
			name: "global IPv6 remains unzoned",
			addr: &net.IPAddr{IP: net.ParseIP("2001:db8::42"), Zone: "stale0"},
			want: netip.MustParseAddr("2001:db8::42"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := convertEEBusInterfaceAddresses(interfaceName, []net.Addr{test.addr})
			if err != nil {
				t.Fatalf("convert address: %v", err)
			}
			if len(got) != 1 || got[0] != test.want {
				t.Fatalf("converted addresses = %v; want [%v]", got, test.want)
			}
		})
	}
}

func TestConvertEEBusInterfaceAddressesReturnsFirstErrorWithoutPartialResult(t *testing.T) {
	tests := []struct {
		name string
		bad  net.Addr
		next net.Addr
		want string
	}{
		{"nil IPNet", (*net.IPNet)(nil), unknownPeerAddress{}, "eeBUS interface address 1 is a nil *net.IPNet"},
		{"nil IPAddr", (*net.IPAddr)(nil), (*net.IPNet)(nil), "eeBUS interface address 1 is a nil *net.IPAddr"},
		{"unknown type", unknownPeerAddress{}, &net.IPAddr{}, "eeBUS interface address 1 has unsupported type driver.unknownPeerAddress"},
		{"malformed IPAddr", &net.IPAddr{IP: net.IP{1, 2, 3}}, (*net.IPAddr)(nil), "eeBUS interface address 1 has invalid IP bytes"},
		{"malformed IPNet", &net.IPNet{IP: net.IP{1, 2, 3}}, (*net.IPAddr)(nil), "eeBUS interface address 1 has invalid IP bytes"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := convertEEBusInterfaceAddresses("fixture0", []net.Addr{
				&net.IPAddr{IP: net.ParseIP("192.0.2.42")}, test.bad, test.next,
			})
			if err == nil || err.Error() != test.want {
				t.Fatalf("conversion error = %v; want %q", err, test.want)
			}
			if got != nil {
				t.Fatalf("addresses after conversion error = %v; want nil fail-closed result", got)
			}
		})
	}
}

type unknownPeerAddress struct{}

func (unknownPeerAddress) Network() string { return "fixture" }
func (unknownPeerAddress) String() string  { return "unsupported" }

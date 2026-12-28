package driver

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestBindFlagsRegistersHelpAndKeepsInvocationsIndependent(t *testing.T) {
	factory := NewFactory()
	first := flag.NewFlagSet("first", flag.ContinueOnError)
	second := flag.NewFlagSet("second", flag.ContinueOnError)
	var help bytes.Buffer
	first.SetOutput(&help)
	readFirst, readSecond := factory.BindFlags(first), factory.BindFlags(second)
	if err := first.Parse([]string{"-help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help error = %v; want flag.ErrHelp", err)
	}
	want := []string{
		"eebus-certificate-path", "eebus-discovery-enabled", "eebus-enabled", "eebus-interfaces",
		"eebus-listen-port", "eebus-operator-socket-dir", "eebus-pairing-window-mode", "eebus-power-limit-fallbacks", "eebus-private-key-path",
		"eebus-remote-links",
		"eebus-remote-ski-allowlist", "eebus-state-root", "eebus-subnets", "eebus-trust-store-path",
	}
	var names []string
	first.VisitAll(func(item *flag.Flag) { names = append(names, item.Name) })
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("registered flag names = %v; want %v", names, want)
	}
	var helpNames []string
	for _, line := range strings.Split(help.String(), "\n") {
		if strings.HasPrefix(line, "  -") {
			helpNames = append(helpNames, strings.TrimPrefix(strings.Fields(line)[0], "-"))
		}
	}
	if !reflect.DeepEqual(helpNames, want) {
		t.Fatalf("help flag names = %v; want %v", helpNames, want)
	}

	defaults := parsedPeerFlags(t, readSecond)
	if !reflect.DeepEqual(parsedPeerFlags(t, readFirst), defaults) {
		t.Fatal("flag registrations disagree on defaults")
	}
	if err := first.Parse([]string{"-eebus-enabled", "-eebus-listen-port", "4712", "-eebus-interfaces", "fixture0"}); err != nil {
		t.Fatal(err)
	}
	if got := parsedPeerFlags(t, readFirst); !got.Enabled || *got.ListenPort != 4712 || !reflect.DeepEqual(*got.Interfaces, []string{"fixture0"}) {
		t.Fatalf("first FlagSet did not retain its parsed values: %+v", got)
	}
	if got := parsedPeerFlags(t, readSecond); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("parsing first FlagSet changed second FlagSet: before=%+v after=%+v", defaults, got)
	}
}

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
			wantError := "invalid " + strings.TrimPrefix(test.args[0], "-")
			if err := fs.Parse(test.args); err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("Parse(%q) error = %v; want %q", test.args, err, wantError)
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
		name, intf, subnet, port, address, want string
	}{
		{"mapped IPv4", "fixture0", "192.0.2.0/31", "4712", "::ffff:192.0.2.1", "192.0.2.1:4712"},
		{"link-local IPv6", "fixture1", "fe80::/64", "4713", "fe80::42", "[fe80::42%fixture1]:4713"},
	} {
		t.Run(test.name, func(t *testing.T) {
			factory := NewFactory()
			fs := flag.NewFlagSet("native-fixture", flag.ContinueOnError)
			bound := factory.BindFlags(fs)
			if err := fs.Parse([]string{
				"-eebus-enabled", "-eebus-interfaces", test.intf,
				"-eebus-subnets", test.subnet, "-eebus-listen-port", test.port,
				"-eebus-state-root", privateStateRoot(t), "-eebus-remote-ski-allowlist", "",
			}); err != nil {
				t.Fatal(err)
			}
			enabled, cfg := bound()
			cfg.Instance = "fixture"
			calls := 0
			plans, err := factory.plan(cfg, func(name string) ([]netip.Addr, error) {
				calls++
				if name != test.intf {
					t.Fatalf("selected interface %q; want %q", name, test.intf)
				}
				return convertEEBusInterfaceAddresses(name, []net.Addr{&net.IPAddr{IP: net.ParseIP(test.address), Zone: "ignored"}})
			})
			if err != nil || len(plans) != 1 || !enabled || calls != 1 {
				t.Fatalf("plan=%v error=%v enabled=%t resolver calls=%d", plans, err, enabled, calls)
			}
			instance, err := factory.Construct(context.Background(), plans[0])
			if err != nil {
				t.Fatal(err)
			}
			planned := instance.(*peerInstance).config
			if planned.ListenAddress != netip.MustParseAddrPort(test.want) || planned.Interface != test.intf || planned.Remotes == nil || len(planned.Remotes) != 0 {
				t.Fatalf("planned address %s, interface %q, remotes %#v", planned.ListenAddress, planned.Interface, planned.Remotes)
			}
		})
	}
}

func TestBindFlagsDisabledPlansWithoutResolving(t *testing.T) {
	factory := NewFactory()
	fs := flag.NewFlagSet("disabled-fixture", flag.ContinueOnError)
	bound := factory.BindFlags(fs)
	defaults := parsedPeerFlags(t, bound)
	if defaults.ListenPort == nil || *defaults.ListenPort != 0 || defaults.PairingPolicy != eebusruntime.PairingPolicyClosed ||
		defaults.Interfaces == nil || *defaults.Interfaces == nil || len(*defaults.Interfaces) != 0 ||
		defaults.Subnets == nil || *defaults.Subnets == nil || len(*defaults.Subnets) != 0 ||
		defaults.RemoteSKIAllowlist == nil || *defaults.RemoteSKIAllowlist == nil || len(*defaults.RemoteSKIAllowlist) != 0 {
		t.Fatalf("unexpected disabled flag defaults: %+v", defaults)
	}
	if err := fs.Parse([]string{
		"-eebus-enabled=false", "-eebus-listen-port=0", "-eebus-state-root=", "-eebus-discovery-enabled=false",
		"-eebus-interfaces=", "-eebus-subnets=", "-eebus-remote-ski-allowlist=",
		"-eebus-certificate-path=", "-eebus-private-key-path=", "-eebus-trust-store-path=",
		"-eebus-pairing-window-mode=closed",
	}); err != nil {
		t.Fatal(err)
	}
	if got := parsedPeerFlags(t, bound); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("explicit inert flags = %+v; want defaults %+v", got, defaults)
	}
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
	if got := factory.planned["disabled-fixture"]; !reflect.DeepEqual(got.config, eebusruntime.Config{}) || got.socketDir != "" {
		t.Fatalf("disabled configuration planned active fields: %+v", got)
	}
	instance, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Start(context.Background(), nil); err != nil {
		t.Fatalf("start disabled instance: %v", err)
	}
	if report := instance.Stop(context.Background()); !report.Confirmed || report.Err != nil {
		t.Fatalf("stop disabled instance: %+v", report)
	}
}

func TestBindFlagsRejectsActiveInvalidConfigBeforeOpening(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"disabled with active discovery", []string{"-eebus-discovery-enabled"}, "disabled eeBUS configuration contains active fields"},
		{"enabled with relative state root and zero port", []string{"-eebus-enabled", "-eebus-state-root=state"}, "eeBUS state root must be absolute"},
		{"enabled with legacy credential path", []string{
			"-eebus-enabled", "-eebus-state-root=" + testEEBusStateRoot, "-eebus-listen-port=4712",
			"-eebus-interfaces=fixture0", "-eebus-subnets=192.0.2.0/24", "-eebus-certificate-path=/tmp/fixture.pem",
		}, "enabled eeBUS configuration does not accept legacy credential paths"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			factory := NewFactory()
			fs := flag.NewFlagSet("invalid-fixture", flag.ContinueOnError)
			read := factory.BindFlags(fs)
			if err := fs.Parse(test.args); err != nil {
				t.Fatalf("expected rejection at planning, got parse error %v", err)
			}
			_, cfg := read()
			cfg.Instance = "invalid-fixture"
			plans, err := factory.plan(cfg, func(name string) ([]netip.Addr, error) {
				t.Fatalf("invalid configuration reached interface resolver for %q", name)
				return nil, nil
			})
			if err == nil || err.Error() != test.want || len(plans) != 0 {
				t.Fatalf("plan = %v, error = %v; want no plan and %q", plans, err, test.want)
			}
			if instance, err := factory.Construct(context.Background(), semdriver.InstancePlan{Driver: Kind, Instance: "invalid-fixture"}); err == nil || instance != nil {
				t.Fatalf("invalid configuration constructed %v, error = %v", instance, err)
			}
		})
	}
}

func TestBindFlagsPowerLimitFallbacksSetTheConfigValue(t *testing.T) {
	fs := flag.NewFlagSet("fallback-fixture", flag.ContinueOnError)
	read := NewFactory().BindFlags(fs)
	if got := parsedPeerFlags(t, read).OutputPowerLimitFallbacks; got != nil {
		t.Fatalf("default fallbacks = %+v", got)
	}
	if err := fs.Parse([]string{"-eebus-power-limit-fallbacks",
		" consumption:11000:resource:evse:01 , production:0:resource:evse:01,production:6543:resource.inverter.b,"}); err != nil {
		t.Fatal(err)
	}
	entry := func(resource semreg.ResourceID, direction eebusruntime.PowerLimitDirection, coefficient string, exponent int32) eebusruntime.OutputPowerLimitFallback {
		return eebusruntime.OutputPowerLimitFallback{Resource: resource, Direction: direction,
			Power: semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: "unit.watt"}}
	}
	want := []eebusruntime.OutputPowerLimitFallback{
		entry("resource:evse:01", eebusruntime.PowerLimitDirectionConsumption, "11", 3),
		entry("resource:evse:01", eebusruntime.PowerLimitDirectionProduction, "0", 0),
		entry("resource.inverter.b", eebusruntime.PowerLimitDirectionProduction, "6543", 0),
	}
	if got := parsedPeerFlags(t, read).OutputPowerLimitFallbacks; !reflect.DeepEqual(got, want) {
		t.Fatalf("fallbacks = %+v; want %+v", got, want)
	}
	config := runtimeConfig(t.TempDir(), "fixture0", "192.0.2.1:4712", want)
	if _, err := eebusruntime.New(config); err != nil {
		t.Fatalf("configuration refused the parsed entries: %v", err)
	}
}

func TestBindFlagsRefusesAWrongPowerLimitFallback(t *testing.T) {
	const good = "consumption:11000:resource:evse:01"
	for _, test := range []struct{ value, entry, reason string }{
		{"consumption:11000", "consumption:11000", "want direction:watts:resource"},
		{":11000:resource:evse:01", ":11000:resource:evse:01", "direction is empty"},
		{"export:11000:resource:evse:01", "export:11000:resource:evse:01", "direction is invalid"},
		{"consumption::resource:evse:01", "consumption::resource:evse:01", "power is invalid"},
		{"consumption:11.5:resource:evse:01", "consumption:11.5:resource:evse:01", "power is invalid"},
		{"consumption:-1:resource:evse:01", "consumption:-1:resource:evse:01", "power is negative"},
		{"consumption:11000:", "consumption:11000:", "resource is empty"},
		{"consumption:11000: resource:evse:01", "consumption:11000: resource:evse:01", "resource is invalid"},
		{good + ",consumption:12000:resource:evse:01", "consumption:12000:resource:evse:01", "duplicates resource and direction"},
	} {
		t.Run(test.reason+" "+test.value, func(t *testing.T) {
			fs := flag.NewFlagSet("fallback-fixture", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			NewFactory().BindFlags(fs)
			err := fs.Parse([]string{"-eebus-power-limit-fallbacks", test.value})
			want := "invalid eebus-power-limit-fallbacks entry " + strconv.Quote(test.entry) + ": " + test.reason
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v; want %q", err, want)
			}
		})
	}
}

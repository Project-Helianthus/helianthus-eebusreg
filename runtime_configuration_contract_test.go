package eebusruntime

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

var (
	_ PairingPolicy                 = PairingPolicyClosed
	_ func(Config) (Runtime, error) = New
)

func TestRuntimeConfigurationPublicShapeIsExact(t *testing.T) {
	assertMSP05PStructFields(t, reflect.TypeOf(Config{}), []msp05pField{
		{name: "Enabled", typ: reflect.TypeOf(false)},
		{name: "StateRoot", typ: reflect.TypeOf("")},
		{name: "Interface", typ: reflect.TypeOf("")},
		{name: "ListenAddress", typ: reflect.TypeOf(netip.AddrPort{})},
		{name: "DiscoveryEnabled", typ: reflect.TypeOf(false)},
		{name: "Remotes", typ: reflect.TypeOf([]Remote(nil))},
		{name: "PairingPolicy", typ: reflect.TypeOf(PairingPolicy(""))},
		{name: "MutationLabProfiles", typ: reflect.TypeOf([]eebusraw.MutationLabProfileV1(nil))},
		{name: "OutputPowerLimitFallbacks", typ: reflect.TypeOf([]OutputPowerLimitFallback(nil))},
		{name: "OutputVehiclePeers", typ: reflect.TypeOf([]OutputVehiclePeer(nil))},
		{name: "RemoteLinks", typ: reflect.TypeOf([]RemoteLink(nil))},
	})
	assertMSP05PStructFields(t, reflect.TypeOf(OutputPowerLimitFallback{}), []msp05pField{
		{name: "Resource", typ: reflect.TypeOf(semreg.ResourceID(""))},
		{name: "Direction", typ: reflect.TypeOf(PowerLimitDirection(""))},
		{name: "Power", typ: reflect.TypeOf(semreg.Quantity{})},
	})
	direction := reflect.TypeOf(PowerLimitDirection(""))
	if direction.Kind() != reflect.String || direction.Name() != "PowerLimitDirection" || direction.PkgPath() == "" {
		t.Fatalf("PowerLimitDirection type = %s/%s/%s", direction.Kind(), direction.PkgPath(), direction.Name())
	}
	if PowerLimitDirectionConsumption != "consumption" || PowerLimitDirectionProduction != "production" {
		t.Fatalf("power limit directions = %q %q", PowerLimitDirectionConsumption, PowerLimitDirectionProduction)
	}

	policyType := reflect.TypeOf(PairingPolicy(""))
	if policyType.Kind() != reflect.String || policyType.Name() != "PairingPolicy" || policyType.PkgPath() == "" {
		t.Fatalf("PairingPolicy type = %s/%s/%s, want a package-defined string", policyType.Kind(), policyType.PkgPath(), policyType.Name())
	}
	if PairingPolicyClosed != PairingPolicy("closed") {
		t.Fatalf("PairingPolicyClosed = %q, want closed", PairingPolicyClosed)
	}

	assertMSP05PStructFields(t, reflect.TypeOf(Remote{}), []msp05pField{
		{name: "SKI", typ: reflect.TypeOf("")},
	})

	runtimeType := reflect.TypeOf((*Runtime)(nil)).Elem()
	if runtimeType.NumMethod() != 6 {
		t.Fatalf("Runtime method count = %d, want candidate-free additive raw READ count 6", runtimeType.NumMethod())
	}
}

func TestRuntimeConfigurationEnabledValidationIsPureAndExact(t *testing.T) {
	sandbox := t.TempDir()
	stateRoot := filepath.Join(sandbox, "runtime-state")
	valid := validCleanupRuntimeConfig(stateRoot, false, nil)

	invalid := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "missing state root", mutate: func(config *Config) { config.StateRoot = "" }},
		{name: "relative state root", mutate: func(config *Config) { config.StateRoot = "relative/state" }},
		{name: "filesystem root", mutate: func(config *Config) { config.StateRoot = string(filepath.Separator) }},
		{name: "missing interface", mutate: func(config *Config) { config.Interface = "" }},
		{name: "whitespace interface", mutate: func(config *Config) { config.Interface = "  " }},
		{name: "star interface", mutate: func(config *Config) { config.Interface = "*" }},
		{name: "ipv4 wildcard interface", mutate: func(config *Config) { config.Interface = "0.0.0.0" }},
		{name: "ipv6 wildcard interface", mutate: func(config *Config) { config.Interface = "::" }},
		{name: "bracketed ipv6 wildcard interface", mutate: func(config *Config) { config.Interface = "[::]" }},
		{name: "zero endpoint", mutate: func(config *Config) { config.ListenAddress = netip.AddrPort{} }},
		{name: "invalid address", mutate: func(config *Config) { config.ListenAddress = netip.AddrPortFrom(netip.Addr{}, 4711) }},
		{name: "zero port", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("192.0.2.10:0") }},
		{name: "unspecified ipv4", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("0.0.0.0:4711") }},
		{name: "unspecified ipv6", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("[::]:4711") }},
		{name: "ipv4 multicast", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("224.0.0.1:4711") }},
		{name: "ipv6 multicast", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("[ff02::1]:4711") }},
		{name: "ipv4 zero network", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("0.1.2.3:4711") }},
		{name: "limited broadcast", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("255.255.255.255:4711") }},
		{name: "ipv4 mapped ipv6", mutate: func(config *Config) { config.ListenAddress = netip.MustParseAddrPort("[::ffff:192.0.2.10]:4711") }},
		{name: "missing pairing policy", mutate: func(config *Config) { config.PairingPolicy = "" }},
		{name: "open pairing policy", mutate: func(config *Config) { config.PairingPolicy = PairingPolicy("open") }},
		{name: "noncanonical closed policy", mutate: func(config *Config) { config.PairingPolicy = PairingPolicy(" closed ") }},
	}

	for _, test := range invalid {
		t.Run("reject "+test.name, func(t *testing.T) {
			config := valid
			test.mutate(&config)
			assertMSP05PInitialV1RejectedWithoutConstruction(t, config)
			assertRuntimePathAbsent(t, stateRoot)
		})
	}

	validEndpoints := []netip.AddrPort{
		netip.MustParseAddrPort("192.0.2.10:4711"),
		netip.MustParseAddrPort("[2001:db8::10]:4711"),
	}
	for _, endpoint := range validEndpoints {
		for _, discovery := range []bool{false, true} {
			t.Run(endpoint.String()+"/discovery="+strconv.FormatBool(discovery), func(t *testing.T) {
				config := validCleanupRuntimeConfig(stateRoot, discovery, nil)
				config.ListenAddress = endpoint
				var acquisitions atomic.Int32
				instance, err := newRuntime(config, runtimeBackendFactory(func(context.Context, Config) (runtimeBackend, error) {
					acquisitions.Add(1)
					return newFakeRuntimeBackend(), nil
				}))
				if err != nil {
					t.Fatalf("newRuntime(valid) error = %v", err)
				}
				if got := acquisitions.Load(); got != 0 {
					t.Fatalf("constructor acquired backend %d times, want 0", got)
				}
				if err := instance.Shutdown(); err != nil {
					t.Fatal(err)
				}

				public, err := New(config)
				if err != nil {
					t.Fatalf("New(valid) error = %v", err)
				}
				if err := public.Shutdown(); err != nil {
					t.Fatal(err)
				}
				assertRuntimePathAbsent(t, stateRoot)
			})
		}
	}
	assertRuntimeDirectoryEmpty(t, sandbox)
}

func TestRuntimeConfigurationRemotesNormalizeRejectAndRemainDefensivelyCopied(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), "runtime-state")
	valid := validCleanupRuntimeConfig(stateRoot, true, nil)
	invalid := []struct {
		name    string
		remotes []Remote
	}{
		{name: "missing SKI", remotes: []Remote{{}}},
		{name: "short SKI", remotes: []Remote{{SKI: strings.Repeat("a", 39)}}},
		{name: "non hexadecimal SKI", remotes: []Remote{{SKI: strings.Repeat("z", 40)}}},
		{name: "normalized duplicate", remotes: []Remote{
			{SKI: " AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA "},
			{SKI: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		}},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			config := valid
			config.Remotes = test.remotes
			assertMSP05PInitialV1RejectedWithoutConstruction(t, config)
		})
	}

	input := []Remote{
		{SKI: " AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA "},
		{SKI: "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"},
	}
	config := validCleanupRuntimeConfig(stateRoot, true, input)
	want := config
	want.Remotes = []Remote{
		{SKI: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{SKI: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	}

	firstAttempt := errors.New("fixture first acquisition failed")
	backend := newFakeRuntimeBackend()
	received := make(chan Config, 2)
	var attempts atomic.Int32
	factory := runtimeBackendFactory(func(_ context.Context, got Config) (runtimeBackend, error) {
		captured := got
		captured.Remotes = append([]Remote(nil), got.Remotes...)
		received <- captured
		if attempts.Add(1) == 1 {
			got.Remotes[0].SKI = strings.Repeat("f", 40)
			return nil, firstAttempt
		}
		return backend, nil
	})
	instance, err := newRuntime(config, factory)
	if err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != 0 {
		t.Fatalf("newRuntime acquired backend %d times, want 0", got)
	}
	input[0].SKI = strings.Repeat("0", 40)
	config.Remotes[1].SKI = strings.Repeat("1", 40)

	if err := instance.Start(context.Background()); !errors.Is(err, firstAttempt) {
		t.Fatalf("first Start() error = %v, want fixture failure", err)
	}
	assertMSP05PConfigEqual(t, <-received, want)
	if err := instance.Start(context.Background()); err != nil {
		t.Fatalf("second Start() error = %v", err)
	}
	assertMSP05PConfigEqual(t, <-received, want)
	waitRuntimeSignal(t, backend.runStarted, "v1 backend Run")
	if err := instance.Shutdown(); err != nil {
		t.Fatal(err)
	}

	for _, discovery := range []bool{false, true} {
		t.Run("empty remotes/discovery="+strconv.FormatBool(discovery), func(t *testing.T) {
			backend := newFakeRuntimeBackend()
			captured := make(chan Config, 1)
			config := validCleanupRuntimeConfig(filepath.Join(t.TempDir(), "state"), discovery, []Remote{})
			instance, err := newRuntime(config, runtimeBackendFactory(func(_ context.Context, got Config) (runtimeBackend, error) {
				captured <- got
				return backend, nil
			}))
			if err != nil {
				t.Fatalf("empty remotes rejected: %v", err)
			}
			if err := instance.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := <-captured
			if len(got.Remotes) != 0 || got.DiscoveryEnabled != discovery {
				t.Fatalf("empty remote/discovery carry = %d/%t, want 0/%t", len(got.Remotes), got.DiscoveryEnabled, discovery)
			}
			waitRuntimeSignal(t, backend.runStarted, "empty-allowlist backend Run")
			if err := instance.Shutdown(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRuntimeConfigurationDisabledModeIsStrictlyInert(t *testing.T) {
	sandbox := t.TempDir()
	t.Setenv("HOME", sandbox)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(sandbox, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(sandbox, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(sandbox, "state"))

	var acquisitions atomic.Int32
	instance, err := newRuntime(Config{}, runtimeBackendFactory(func(context.Context, Config) (runtimeBackend, error) {
		acquisitions.Add(1)
		return newFakeRuntimeBackend(), nil
	}))
	if err != nil {
		t.Fatalf("newRuntime(zero) error = %v", err)
	}
	assertMSP05PDisabledRuntime(t, instance)
	if got := acquisitions.Load(); got != 0 {
		t.Fatalf("disabled v1 acquired backend %d times, want 0", got)
	}

	public, err := New(Config{})
	if err != nil {
		t.Fatalf("New(zero) error = %v", err)
	}
	assertMSP05PDisabledRuntime(t, public)
	assertRuntimeDirectoryEmpty(t, sandbox)

	mixed := []struct {
		name   string
		config Config
	}{
		{name: "state root", config: Config{StateRoot: filepath.Join(sandbox, "runtime-state")}},
		{name: "interface", config: Config{Interface: "en0"}},
		{name: "listen address", config: Config{ListenAddress: netip.MustParseAddrPort("192.0.2.10:4711")}},
		{name: "discovery", config: Config{DiscoveryEnabled: true}},
		{name: "remotes", config: Config{Remotes: []Remote{{SKI: strings.Repeat("a", 40)}}}},
		{name: "pairing policy", config: Config{PairingPolicy: PairingPolicyClosed}},
		{name: "power limit fallbacks", config: Config{OutputPowerLimitFallbacks: []OutputPowerLimitFallback{}}},
		{name: "vehicle peers", config: Config{OutputVehiclePeers: []OutputVehiclePeer{}}},
		{name: "remote links", config: Config{RemoteLinks: []RemoteLink{}}},
	}
	for _, test := range mixed {
		t.Run(test.name, func(t *testing.T) {
			assertMSP05PInitialV1RejectedWithoutConstruction(t, test.config)
		})
	}
	assertRuntimeDirectoryEmpty(t, sandbox)
}

type msp05pField struct {
	name string
	typ  reflect.Type
}

func assertMSP05PStructFields(t *testing.T, typ reflect.Type, want []msp05pField) {
	t.Helper()
	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s kind = %s, want struct", typ, typ.Kind())
	}
	if typ.NumField() != len(want) {
		t.Fatalf("%s field count = %d, want %d", typ, typ.NumField(), len(want))
	}
	for index, expected := range want {
		field := typ.Field(index)
		if field.Name != expected.name || field.Type != expected.typ || field.Anonymous || field.PkgPath != "" || field.Tag != "" {
			t.Fatalf("%s field %d = %#v, want exported %s %s without tags", typ, index, field, expected.name, expected.typ)
		}
	}
}

func TestOutputPowerLimitFallbacksAreCopiedBeforeStartup(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), "runtime-state")
	config := validCleanupRuntimeConfig(stateRoot, false, nil)
	config.OutputPowerLimitFallbacks = []OutputPowerLimitFallback{{
		Resource:  "resource.east.heater",
		Direction: PowerLimitDirectionConsumption,
		Power: semreg.Quantity{
			Number: semreg.Decimal{Coefficient: "15", Exponent10: 2},
			Unit:   "unit.watt",
		},
	}}
	runtime, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	config.OutputPowerLimitFallbacks[0].Power.Number.Coefficient = "1"
	config.OutputPowerLimitFallbacks[0].Resource = "resource.replaced"
	implementation := runtime.(*runtimeImplementation)
	stored := implementation.config.OutputPowerLimitFallbacks
	if len(stored) != 1 || stored[0].Resource != "resource.east.heater" || stored[0].Power.Number.Coefficient != "15" || stored[0].Power.Number.Exponent10 != 2 {
		t.Fatalf("runtime kept the caller slice: %+v", stored)
	}
	cloned := cloneRuntimeConfig(implementation.config)
	implementation.config.OutputPowerLimitFallbacks[0].Power.Number.Coefficient = "2"
	if cloned.OutputPowerLimitFallbacks[0].Power.Number.Coefficient != "15" {
		t.Fatal("startup clone shares the runtime fallback slice")
	}
	if _, err := os.Lstat(stateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("constructor touched the state root: %v", err)
	}
}

func TestOutputVehiclePeerAssociationsAreScopedAndCopied(t *testing.T) {
	config := validCleanupRuntimeConfig(filepath.Join(t.TempDir(), "runtime-state"), false, nil)
	sharedSKI := " " + strings.Repeat("A", 40) + " "
	config.OutputVehiclePeers = []OutputVehiclePeer{
		{Vehicle: "resource.first.ev", Role: "energy_guard", RemoteSKI: sharedSKI, RemoteEntity: []uint{1, 2}},
		{Vehicle: "resource.first.ev", Role: "energy_broker", RemoteSKI: sharedSKI, RemoteEntity: []uint{1, 2}},
		{Vehicle: "resource.second.ev", Role: "energy_guard", RemoteSKI: sharedSKI, RemoteEntity: []uint{1, 2}},
	}
	instance, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	stored := instance.(*runtimeImplementation).config
	snapshot := cloneRuntimeConfig(stored)
	config.OutputVehiclePeers[0].RemoteEntity[0] = 9
	if snapshot.OutputVehiclePeers[0].RemoteSKI != strings.Repeat("a", 40) ||
		!reflect.DeepEqual(stored.OutputVehiclePeers[0].RemoteEntity, []uint{1, 2}) {
		t.Fatalf("association was not normalized or copied: %+v", stored.OutputVehiclePeers[0])
	}
	stored.OutputVehiclePeers[0].RemoteEntity[1] = 8
	if !reflect.DeepEqual(snapshot.OutputVehiclePeers[0].RemoteEntity, []uint{1, 2}) {
		t.Fatal("startup clone shares the peer entity path")
	}
	config.OutputVehiclePeers[1].Role = "energy_guard"
	assertMSP05PInitialV1RejectedWithoutConstruction(t, config)
}

func validCleanupRuntimeConfig(stateRoot string, discovery bool, remotes []Remote) Config {
	return Config{
		Enabled:          true,
		StateRoot:        stateRoot,
		Interface:        "test-interface",
		ListenAddress:    netip.MustParseAddrPort("192.0.2.10:4711"),
		DiscoveryEnabled: discovery,
		Remotes:          remotes,
		PairingPolicy:    PairingPolicyClosed,
	}
}

func assertMSP05PInitialV1RejectedWithoutConstruction(t *testing.T, config Config) {
	t.Helper()
	var acquisitions atomic.Int32
	factory := runtimeBackendFactory(func(context.Context, Config) (runtimeBackend, error) {
		acquisitions.Add(1)
		return newFakeRuntimeBackend(), nil
	})
	if instance, err := newRuntime(config, factory); err == nil || instance != nil {
		t.Fatalf("newRuntime accepted invalid configuration: runtime=%T error=%v", instance, err)
	}
	if got := acquisitions.Load(); got != 0 {
		t.Fatalf("invalid newRuntime acquired backend %d times, want 0", got)
	}
	if instance, err := New(config); err == nil || instance != nil {
		t.Fatalf("New accepted invalid configuration: runtime=%T error=%v", instance, err)
	}
}

func assertMSP05PConfigEqual(t *testing.T, got, want Config) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("backend Config = %#v, want %#v", got, want)
	}
}

func assertMSP05PDisabledRuntime(t *testing.T, instance Runtime) {
	t.Helper()
	if instance == nil {
		t.Fatal("disabled constructor returned nil runtime")
	}
	if err := instance.Start(context.Background()); err != nil {
		t.Fatalf("disabled Start() error = %v", err)
	}
	if _, err := instance.Snapshot(); !errors.Is(err, ErrRuntimeDisabled) {
		t.Fatalf("disabled Snapshot() error = %v, want ErrRuntimeDisabled", err)
	}
	if _, err := instance.PairingState(); !errors.Is(err, ErrRuntimeDisabled) {
		t.Fatalf("disabled PairingState() error = %v, want ErrRuntimeDisabled", err)
	}
	if err := instance.Shutdown(); err != nil {
		t.Fatalf("disabled Shutdown() error = %v", err)
	}
	if err := instance.Shutdown(); err != nil {
		t.Fatalf("repeated disabled Shutdown() error = %v", err)
	}
}

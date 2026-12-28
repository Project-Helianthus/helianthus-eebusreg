package driver

import (
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// BindFlags registers the native eeBUS flags on the caller's flag set.
// The returned function reads the per-invocation options after parsing.
func (f *Factory) BindFlags(fs *flag.FlagSet) func() (enabled bool, options semdriver.Config) {
	cfg := peerBindConfig{
		PairingWindowMode: eebusruntime.PairingPolicyClosed,
		Interfaces:        []string{}, Subnets: []string{}, RemoteSKIAllowlist: []string{},
	}
	fs.BoolVar(&cfg.Enabled, "eebus-enabled", cfg.Enabled, "enable the eeBUS runtime")
	fs.Func("eebus-listen-port", "eeBUS SHIP listen port (0 remains unconfigured)", func(value string) error {
		parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 16)
		if err != nil {
			return fmt.Errorf("invalid eebus-listen-port %q", value)
		}
		cfg.ListenPort = uint16(parsed)
		return nil
	})
	fs.Func("eebus-interfaces", "comma-separated explicit eeBUS network interfaces", func(value string) error {
		cfg.Interfaces = normalizeEEBusInterfaces(value)
		return nil
	})
	fs.Func("eebus-subnets", "comma-separated explicit eeBUS network prefixes", func(value string) error {
		subnets, err := normalizeEEBusSubnets(value)
		if err != nil {
			return err
		}
		cfg.Subnets = subnets
		return nil
	})
	fs.Func("eebus-state-root", "eeBUS runtime state root", func(value string) error {
		path, err := normalizeEEBusPath("eebus-state-root", value)
		if err != nil {
			return err
		}
		cfg.StateRoot = path
		return nil
	})
	fs.BoolVar(&cfg.DiscoveryEnabled, "eebus-discovery-enabled", cfg.DiscoveryEnabled, "enable eeBUS discovery")
	fs.Func("eebus-certificate-path", "eeBUS certificate file path", func(value string) error {
		path, err := normalizeEEBusPath("eebus-certificate-path", value)
		if err != nil {
			return err
		}
		cfg.CertificatePath = path
		return nil
	})
	fs.Func("eebus-private-key-path", "eeBUS private-key file path", func(value string) error {
		path, err := normalizeEEBusPath("eebus-private-key-path", value)
		if err != nil {
			return err
		}
		cfg.PrivateKeyPath = path
		return nil
	})
	fs.Func("eebus-trust-store-path", "eeBUS trust-store file path", func(value string) error {
		path, err := normalizeEEBusPath("eebus-trust-store-path", value)
		if err != nil {
			return err
		}
		cfg.TrustStorePath = path
		return nil
	})
	fs.Func("eebus-remote-ski-allowlist", "comma-separated remote eeBUS SKI allowlist", func(value string) error {
		allowlist, err := normalizeEEBusRemoteSKIAllowlist(value)
		if err != nil {
			return err
		}
		cfg.RemoteSKIAllowlist = allowlist
		return nil
	})
	fs.Func("eebus-pairing-window-mode", "eeBUS pairing-window mode (closed only)", func(value string) error {
		mode := eebusruntime.PairingPolicy(strings.ToLower(strings.TrimSpace(value)))
		if mode != eebusruntime.PairingPolicyClosed {
			return fmt.Errorf("invalid eebus-pairing-window-mode %q", value)
		}
		cfg.PairingWindowMode = mode
		return nil
	})
	var socketDir string
	fs.Func("eebus-operator-socket-dir", "directory of the owner-only eeBUS operator socket (default beside the state root)", func(value string) error {
		dir, err := validateOperatorSocketDir(value)
		if err != nil {
			return err
		}
		socketDir = dir
		return nil
	})
	var fallbacks []eebusruntime.OutputPowerLimitFallback
	fs.Func("eebus-power-limit-fallbacks", "comma-separated direction:watts:resource power-limit fallbacks (direction consumption or production)", func(value string) error {
		parsed, err := parseEEBusPowerLimitFallbacks(value)
		if err != nil {
			return err
		}
		fallbacks = parsed
		return nil
	})
	var links []eebusruntime.RemoteLink
	fs.Func("eebus-remote-links", "comma-separated ski/entity-address:resource links of paired entities to resources of other drivers (ski/entity-address/phase:resource for one phase)", func(value string) error {
		parsed, err := parseEEBusRemoteLinks(value)
		if err != nil {
			return err
		}
		links = parsed
		return nil
	})
	return func() (bool, semdriver.Config) {
		options := peerRuntimeOptions{
			Config: eebusruntime.Config{
				Enabled: cfg.Enabled, StateRoot: cfg.StateRoot, DiscoveryEnabled: cfg.DiscoveryEnabled, PairingPolicy: cfg.PairingWindowMode,
				OutputPowerLimitFallbacks: fallbacks,
				RemoteLinks:               links,
			},
			Interfaces: &cfg.Interfaces, Subnets: &cfg.Subnets, ListenPort: &cfg.ListenPort, CertificatePath: cfg.CertificatePath,
			PrivateKeyPath: cfg.PrivateKeyPath, TrustStorePath: cfg.TrustStorePath, RemoteSKIAllowlist: &cfg.RemoteSKIAllowlist,
			OperatorSocketDir: socketDir,
		}
		raw, _ := json.Marshal(options)
		return cfg.Enabled, semdriver.Config{Enabled: cfg.Enabled, Options: raw}
	}
}

func parseEEBusPowerLimitFallbacks(value string) ([]eebusruntime.OutputPowerLimitFallback, error) {
	var fallbacks []eebusruntime.OutputPowerLimitFallback
	seen := map[string]struct{}{}
	for _, part := range strings.Split(value, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		refused := func(reason string) error {
			return fmt.Errorf("invalid eebus-power-limit-fallbacks entry %q: %s", item, reason)
		}
		fields := strings.SplitN(item, ":", 3)
		if len(fields) != 3 {
			return nil, refused("want direction:watts:resource")
		}
		direction := eebusruntime.PowerLimitDirection(fields[0])
		resource := semreg.ResourceID(fields[2])
		switch {
		case resource == "":
			return nil, refused("resource is empty")
		case resource.Validate() != nil:
			return nil, refused("resource is invalid")
		case direction == "":
			return nil, refused("direction is empty")
		case direction != eebusruntime.PowerLimitDirectionConsumption && direction != eebusruntime.PowerLimitDirectionProduction:
			return nil, refused("direction is invalid")
		}
		watts, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, refused("power is invalid")
		}
		if watts < 0 {
			return nil, refused("power is negative")
		}
		key := string(resource) + "\x00" + string(direction)
		if _, exists := seen[key]; exists {
			return nil, refused("duplicates resource and direction")
		}
		seen[key] = struct{}{}
		fallbacks = append(fallbacks, eebusruntime.OutputPowerLimitFallback{
			Resource: resource, Direction: direction,
			Power: semreg.Quantity{Number: wholeDecimal(watts), Unit: "unit.watt"},
		})
	}
	return fallbacks, nil
}

func wholeDecimal(value int64) semreg.Decimal {
	text := strconv.FormatInt(value, 10)
	if value == 0 {
		return semreg.Decimal{Coefficient: text}
	}
	coefficient := strings.TrimRight(text, "0")
	return semreg.Decimal{Coefficient: coefficient, Exponent10: int32(len(text) - len(coefficient))}
}

func normalizeEEBusInterfaces(value string) []string {
	return normalizeEEBusList(value, false)
}

func normalizeEEBusSubnets(value string) ([]string, error) {
	items := normalizeEEBusList(value, false)
	seen := make(map[string]struct{}, len(items))
	normalized := make([]string, 0, len(items))
	for _, item := range items {
		prefix, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("invalid eebus-subnets prefix %q", item)
		}
		canonical := prefix.Masked().String()
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		normalized = append(normalized, canonical)
	}
	sort.Strings(normalized)
	return normalized, nil
}

func normalizeEEBusRemoteSKIAllowlist(value string) ([]string, error) {
	items := normalizeEEBusList(value, true)
	for _, item := range items {
		decoded, err := hex.DecodeString(item)
		if err != nil || len(decoded) != 20 {
			return nil, fmt.Errorf("invalid eebus-remote-ski-allowlist entry %q", item)
		}
	}
	sort.Strings(items)
	return items, nil
}

func normalizeEEBusPath(flagName, value string) (string, error) {
	if strings.ContainsRune(value, '\x00') {
		return "", fmt.Errorf("invalid %s: path contains NUL", flagName)
	}
	return strings.TrimSpace(value), nil
}

func normalizeEEBusList(value string, lowercase bool) []string {
	parts := strings.Split(value, ",")
	seen := make(map[string]struct{}, len(parts))
	normalized := make([]string, 0, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if lowercase {
			item = strings.ToLower(item)
		}
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		normalized = append(normalized, item)
	}
	return normalized
}

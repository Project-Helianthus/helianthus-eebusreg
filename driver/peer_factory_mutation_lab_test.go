package driver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func privateStateRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func planFixture(t *testing.T, stateRoot, socketDir string) (*Factory, semdriver.InstancePlan) {
	t.Helper()
	factory := NewFactory()
	flags := flag.NewFlagSet("fixture", flag.ContinueOnError)
	bound := factory.BindFlags(flags)
	if err := flags.Parse([]string{
		"-eebus-enabled", "-eebus-interfaces=fixture0", "-eebus-subnets=192.0.2.0/24", "-eebus-listen-port=4712",
		"-eebus-remote-ski-allowlist=" + rawReadTarget().RemoteSKI, "-eebus-state-root=" + stateRoot, "-eebus-operator-socket-dir=" + socketDir,
	}); err != nil {
		t.Fatal(err)
	}
	_, config := bound()
	config.Instance = string(PrimaryInstance)
	plans, err := factory.plan(config, func(string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil })
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans = %v, %v", plans, err)
	}
	return factory, plans[0]
}

func labProfile(t *testing.T) eebusraw.MutationLabProfileV1 {
	t.Helper()
	hash := func(value int64) eebusraw.HashV1 {
		computed, err := rawText(t, value).ComputeHash()
		if err != nil {
			t.Fatal(err)
		}
		return computed
	}
	target := rawReadTarget()
	target.Operation = eebusraw.OperationV1Write
	return eebusraw.MutationLabProfileV1{
		Contract: eebusraw.MutationLabProfileContractV1, ProfileID: "fixture-lab-profile", Target: target,
		AllowedValueHashes: []eebusraw.HashV1{hash(21)}, RollbackValueHash: hash(20), MaximumProbeTTLSeconds: 60,
		SafetyPredicates: []string{"exact-target-capability-current", "rollback-representable"},
		EvidenceHashes:   []eebusraw.HashV1{eebusraw.HashV1("sha256:" + strings.Repeat("3", 64))},
		ExpiresAt:        time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func writeLabProfile(t *testing.T, root string, raw []byte) string {
	t.Helper()
	directory := filepath.Join(root, "eebusmutation")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "mutation-lab-profile-v1.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertProfileStopsConstruct(t *testing.T, root string) {
	t.Helper()
	factory, plan := planFixture(t, root, "")
	instance, err := factory.Construct(context.Background(), plan)
	if instance != nil || !errors.Is(err, errMutationLabProfile) || err.Error() != errMutationLabProfile.Error() {
		t.Fatalf("construct = %v, %v", instance, err)
	}
}

func TestMutationLabAbsentProfileLeavesTheConfigurationEmpty(t *testing.T) {
	for name, prepare := range map[string]func(*testing.T) string{
		"no state root": func(t *testing.T) string { return filepath.Join(privateStateRoot(t), "missing") },
		"no directory":  privateStateRoot,
		"no directory in a root with open permissions": func(t *testing.T) string {
			root := privateStateRoot(t)
			if err := os.Chmod(root, 0o755); err != nil {
				t.Fatal(err)
			}
			return root
		},
		"no file": func(t *testing.T) string {
			root := privateStateRoot(t)
			if err := os.Mkdir(filepath.Join(root, "eebusmutation"), 0o700); err != nil {
				t.Fatal(err)
			}
			return root
		},
	} {
		t.Run(name, func(t *testing.T) {
			factory, plan := planFixture(t, prepare(t), "")
			instance, err := factory.Construct(context.Background(), plan)
			if err != nil {
				t.Fatal(err)
			}
			if profiles := instance.(*peerInstance).config.MutationLabProfiles; len(profiles) != 0 {
				t.Fatalf("profiles = %+v", profiles)
			}
		})
	}
}

func TestMutationLabProfileInTheStateRootItselfIsRefused(t *testing.T) {
	root := privateStateRoot(t)
	if err := os.WriteFile(filepath.Join(root, "mutation-lab-profile-v1.json"), encodeJSON(t, labProfile(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	assertProfileStopsConstruct(t, root)
}

func TestMutationLabProfileDecoding(t *testing.T) {
	valid := string(encodeJSON(t, labProfile(t)))
	profile, err := decodeMutationLabProfile([]byte(valid))
	if err != nil || string(encodeJSON(t, profile)) != valid {
		t.Fatalf("profile = %+v, %v", profile, err)
	}
	withoutTTL := labProfile(t)
	withoutTTL.MaximumProbeTTLSeconds = 0
	id, ski := `"profile_id":"fixture-lab-profile"`, `"remote_ski":"`+rawReadTarget().RemoteSKI+`"`
	for name, raw := range map[string]string{
		"empty": "", "null": "null", "array": "[]", "two objects": valid + "{}", "trailing data": valid + "marker",
		"nested duplicate":        strings.Replace(valid, `"entity_address":[1]`, `"entity_address":[1],"entity_address":[2]`, 1),
		"duplicate":               strings.Replace(valid, id, `"profile_id":"other",`+id, 1),
		"unknown field":           strings.Replace(valid, id, id+`,"unknown":"marker"`, 1),
		"other case":              strings.Replace(valid, id, strings.Replace(id, "profile_id", "PROFILE_ID", 1), 1),
		"both cases":              strings.Replace(valid, id, id+","+strings.Replace(id, "profile_id", "PROFILE_ID", 1), 1),
		"target with other case":  strings.Replace(valid, ski, strings.Replace(ski, "remote_ski", "REMOTE_SKI", 1), 1),
		"target with both cases":  strings.Replace(valid, ski, ski+","+strings.Replace(ski, "remote_ski", "REMOTE_SKI", 1), 1),
		"profile without a limit": string(encodeJSON(t, withoutTTL)),
	} {
		if raw == valid {
			t.Fatalf("%s did not change the fixture", name)
		}
		if decoded, err := decodeMutationLabProfile([]byte(raw)); err == nil {
			t.Fatalf("%s accepted as %+v", name, decoded)
		}
	}
}

func TestMutationLabPlanReadsNothing(t *testing.T) {
	root := privateStateRoot(t)
	writeLabProfile(t, root, []byte("invalid"))
	factory, _ := planFixture(t, root, "")
	if planned := factory.planned[PrimaryInstance]; len(planned.config.MutationLabProfiles) != 0 {
		t.Fatalf("planned profiles = %+v", planned.config.MutationLabProfiles)
	}
	encoded, err := json.Marshal(factory.planned[PrimaryInstance].config.StateRoot)
	if err != nil || !strings.Contains(string(encoded), filepath.Base(root)) {
		t.Fatalf("planned state root = %s, %v", encoded, err)
	}
	assertProfileStopsConstruct(t, root)
}

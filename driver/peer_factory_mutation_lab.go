package driver

import (
	"encoding/json"
	"errors"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
)

const (
	mutationLabDirectory = "eebusmutation"
	mutationLabBasename  = "mutation-lab-profile-v1.json"
)

var errMutationLabProfile = errors.New("eeBUS mutation lab profile load failed")

func withMutationLabProfile(config eebusruntime.Config) (eebusruntime.Config, error) {
	config = detachRuntimeConfig(config)
	if !config.Enabled {
		return config, nil
	}
	root, err := validateEEBusStateRoot(config.StateRoot)
	if err != nil {
		return eebusruntime.Config{}, err
	}
	profile, err := loadMutationLabProfile(root)
	if err != nil {
		return eebusruntime.Config{}, err
	}
	if profile != nil {
		config.MutationLabProfiles = append(config.MutationLabProfiles, *profile)
	}
	return config, nil
}

func loadMutationLabProfile(stateRoot string) (*eebusraw.MutationLabProfileV1, error) {
	raw, present, err := readMutationLabProfile(stateRoot)
	if err != nil {
		return nil, errMutationLabProfile
	}
	if !present {
		return nil, nil
	}
	defer clear(raw)
	profile, err := decodeMutationLabProfile(raw)
	if err != nil {
		return nil, errMutationLabProfile
	}
	return &profile, nil
}

func decodeMutationLabProfile(raw []byte) (eebusraw.MutationLabProfileV1, error) {
	var profile eebusraw.MutationLabProfileV1
	if err := validateMutationLabKeys(raw); err != nil {
		return profile, err
	}
	if err := decodeStrictJSON(raw, &profile); err != nil {
		return eebusraw.MutationLabProfileV1{}, err
	}
	if eebusraw.ValidateMutationLabProfileV1(profile) != nil {
		return eebusraw.MutationLabProfileV1{}, errors.New("profile validation failed")
	}
	return profile.Clone(), nil
}

func validateMutationLabKeys(raw []byte) error {
	if jsonHasDuplicateKeys(raw) {
		return errors.New("profile JSON object key is duplicated")
	}
	var profile map[string]json.RawMessage
	if err := json.Unmarshal(raw, &profile); err != nil || profile == nil {
		return errors.New("profile JSON root is not an object")
	}
	if err := allowJSONKeys(profile,
		"contract", "profile_id", "target", "allowed_value_hashes", "rollback_value_hash",
		"maximum_probe_ttl_seconds", "safety_predicates", "evidence_hashes", "expires_at",
	); err != nil {
		return err
	}
	var target map[string]json.RawMessage
	if err := json.Unmarshal(profile["target"], &target); err != nil {
		return errors.New("profile target is not an object")
	}
	return allowJSONKeys(target,
		"remote_ski", "ship_id", "device_address", "entity_address", "feature_address",
		"feature_type", "feature_role", "function", "operation",
	)
}

func allowJSONKeys(object map[string]json.RawMessage, allowed ...string) error {
	known := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		known[key] = struct{}{}
	}
	for key := range object {
		if _, ok := known[key]; !ok {
			return errors.New("profile JSON object key is unknown")
		}
	}
	return nil
}

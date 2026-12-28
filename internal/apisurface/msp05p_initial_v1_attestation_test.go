package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"testing"
)

var msp05pInitialV1Names = map[string]struct{}{
	"Config":              {},
	"New":                 {},
	"PairingPolicy":       {},
	"PairingPolicyClosed": {},
}

var msp05pRemovedV2Names = map[string]struct{}{
	"ConfigV2":              {},
	"NewV2":                 {},
	"PairingPolicyV2":       {},
	"PairingPolicyV2Closed": {},
}

var msp05pPostM9OperatorAdminNames = map[string]struct{}{
	"AdminErrorCodeV1AdminBoundaryUnavailable": {},
	"AdminErrorCodeV1AssociationIncomplete":    {},
	"AdminErrorCodeV1AttemptTimeout":           {},
	"AdminErrorCodeV1BackoffActive":            {},
	"AdminErrorCodeV1CSRFRejected":             {},
	"AdminErrorCodeV1CandidateBusy":            {},
	"AdminErrorCodeV1CandidateExpired":         {},
	"AdminErrorCodeV1Disconnected":             {},
	"AdminErrorCodeV1DiscoveryUnavailable":     {},
	"AdminErrorCodeV1Forbidden":                {},
	"AdminErrorCodeV1IdempotencyConflict":      {},
	"AdminErrorCodeV1IdentityMismatch":         {},
	"AdminErrorCodeV1InvalidRequest":           {},
	"AdminErrorCodeV1ListenerUnavailable":      {},
	"AdminErrorCodeV1ObservationStale":         {},
	"AdminErrorCodeV1PairingClosed":            {},
	"AdminErrorCodeV1PersistenceFailure":       {},
	"AdminErrorCodeV1PINRequired":              {},
	"AdminErrorCodeV1PINOptional":              {},
	"AdminErrorCodeV1PINBusy":                  {},
	"AdminErrorCodeV1PINRejected":              {},
	"AdminErrorCodeV1PINUnavailable":           {},
	"AdminErrorCodeV1PINProtocolError":         {},
	"AdminErrorCodeV1SnapshotExpired":          {},
	"AdminErrorCodeV1StateConflict":            {},
	"AdminErrorCodeV1TerminalQuarantine":       {},
	"AdminErrorCodeV1TrustDenied":              {},
	"AdminErrorCodeV1Unauthenticated":          {},
	"AdminErrorCodeV1UnknownState":             {},
	"AdminViewV1Candidate":                     {},
	"AdminViewV1Connected":                     {},
	"AdminViewV1Discovered":                    {},
	"AdminViewV1Trusted":                       {},
	"NewOperatorRuntimeV1":                     {},
	"AdminErrorCodeV1":                         {},
	"AdminErrorV1":                             {},
	"AdminMutationResultV1":                    {},
	"ConnectResultV1":                          {},
	"ActiveActionV1":                           {},
	"AdminOutcomeV1":                           {},
	"AdminSelectionResultV1":                   {},
	"AdminSnapshotRequestV1":                   {},
	"AdminSnapshotV1":                          {},
	"AdminV1":                                  {},
	"AdminViewV1":                              {},
	"CancelRequestV1":                          {},
	"CandidateHandleV1":                        {},
	"CandidateV1":                              {},
	"ClosePairingWindowRequestV1":              {},
	"ConfirmRequestV1":                         {},
	"ConnectRequestV1":                         {},
	"ConnectedPartnerV1":                       {},
	"DiscoveredPartnerV1":                      {},
	"MutationPreconditionV1":                   {},
	"ObservationHandleV1":                      {},
	"OpenPairingWindowRequestV1":               {},
	"PartnerHandleV1":                          {},
	"RetryTrustedRequestV1":                    {},
	"SelectRequestV1":                          {},
	"SelectionHandleV1":                        {},
	"TrustedPartnerV1":                         {},
	"UntrustRequestV1":                         {},
}

func TestMSP05PPublicAPIAttestationIsInitialV1(t *testing.T) {
	doc, err := extract(moduleRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	root := msp05pRootSurface(t, doc)
	want := map[string]string{
		"Config":              "type Config struct{ Enabled bool; StateRoot string; Interface string; ListenAddress netip.AddrPort; DiscoveryEnabled bool; Remotes []Remote; PairingPolicy PairingPolicy; MutationLabProfiles []eebusraw.MutationLabProfileV1; OutputPowerLimitFallbacks []OutputPowerLimitFallback; OutputVehiclePeers []OutputVehiclePeer; RemoteLinks []RemoteLink }",
		"New":                 "func New(Config) (Runtime, error)",
		"PairingPolicy":       "type PairingPolicy string",
		"PairingPolicyClosed": `const PairingPolicyClosed PairingPolicy = "closed"`,
	}
	got := make(map[string]string, len(want))
	for _, symbol := range root.Symbols {
		if _, initialV1 := msp05pInitialV1Names[symbol.Name]; initialV1 {
			got[symbol.Name] = symbol.Signature
		}
		if _, removed := msp05pRemovedV2Names[symbol.Name]; removed {
			t.Errorf("removed pre-release V2 symbol remains public: %s", symbol.Name)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("MSP-05P initial v1 symbols = %v, want exactly %v", sortedMSP05PKeys(got), sortedMSP05PKeys(want))
	}
	for name, signature := range want {
		if got[name] != signature {
			t.Errorf("%s signature = %q, want %q", name, got[name], signature)
		}
	}

	wantStdlib := map[string]string{
		"context":   "context",
		"fmt":       "fmt",
		"net/netip": "netip",
		"time":      "time",
	}
	gotStdlib := map[string]string{}
	for _, imported := range root.Imports {
		if imported.DependencyKind == "standard_library" {
			gotStdlib[imported.Path] = imported.Qualifier
		}
	}
	if len(gotStdlib) != len(wantStdlib) {
		t.Fatalf("root standard-library public dependencies = %v, want %v", gotStdlib, wantStdlib)
	}
	for path, qualifier := range wantStdlib {
		if gotStdlib[path] != qualifier {
			t.Errorf("standard-library dependency %q qualifier = %q, want %q", path, gotStdlib[path], qualifier)
		}
	}

	projected := msp05pProjectFrozenV1(t, doc)
	payload, err := json.MarshalIndent(projected, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	payload = append(payload, '\n')
	if len(payload) != 95_480 {
		t.Fatalf("projected v1 API bytes = %d, want historical frozen 95480", len(payload))
	}
	digest := sha256.Sum256(payload)
	if got := hex.EncodeToString(digest[:]); got != msp04bFrozenPublicAPIHash {
		t.Fatalf("projected v1 API SHA-256 = %s, want %s", got, msp04bFrozenPublicAPIHash)
	}
}

func msp05pProjectFrozenV1(t *testing.T, source document) document {
	t.Helper()
	payload, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	var projected document
	if err := json.Unmarshal(payload, &projected); err != nil {
		t.Fatal(err)
	}
	root := msp05pRootSurface(t, projected)

	issue77Symbols := map[string]struct{}{
		"BuildRedactedSnapshotV1": {},
		"DeviceV1":                {},
		"EntityV1":                {},
		"FeatureV1":               {},
		"MetadataV1":              {},
		"MetadataValueV1":         {},
		"OpaqueObservationV1":     {},
		"OpaqueScalarV1":          {},
		"OpaqueValueV1":           {},
		"PairingObservationV1":    {},
		"RedactedDeviceV1":        {},
		"RedactedEntityV1":        {},
		"RedactedFeatureV1":       {},
		"RedactedServiceV1":       {},
		"RedactedSessionV1":       {},
		"RedactedSnapshotV1":      {},
		"RedactedSnapshotMetaV1":  {},
		"RedactedUseCaseV1":       {},
		"ServiceV1":               {},
		"SessionV1":               {},
		"SnapshotV1":              {},
		"UseCaseV1":               {},
	}
	symbols := root.Symbols[:0]
	for _, symbol := range root.Symbols {
		if outputBindingSymbol(symbol) {
			continue
		}
		if powerLimitConfigurationSymbol(symbol) {
			continue
		}
		if issue137ParticipationSymbol(symbol) {
			continue
		}
		if remoteMonitoringSymbol(symbol) {
			continue
		}
		if issue129NativeV2Symbol(symbol) {
			continue
		}
		if msp05pPostM9OperatorAdminSymbol(symbol) {
			continue
		}
		if symbol.Name == "RawFeatureRuntimeV1" ||
			symbol.Name == "RawMutationRuntimeV1" ||
			symbol.Name == "RawMutationOutcomeV1" {
			continue
		}
		if symbol.Receiver != nil && symbol.Receiver.Base == "RawMutationOutcomeV1" {
			continue
		}
		if symbol.Name == "PairingPolicy" || symbol.Name == "PairingPolicyClosed" {
			continue
		}
		if _, issue77 := issue77Symbols[symbol.Name]; issue77 {
			if symbol.Kind != "method" || symbol.Receiver == nil ||
				symbol.Receiver.Base != "SnapshotV1" {
				continue
			}
		}
		if symbol.Receiver != nil {
			if _, issue77 := issue77Symbols[symbol.Receiver.Base]; issue77 &&
				symbol.Receiver.Base != "SnapshotV1" {
				continue
			}
		}
		if symbol.Name == "Config" {
			symbol.Type = "struct{ Enabled bool; StateRoot string; Interface string; ListenPort int; Remotes []Remote }"
			symbol.Signature = "type Config struct{ Enabled bool; StateRoot string; Interface string; ListenPort int; Remotes []Remote }"
		}
		if symbol.Name == "Remote" {
			symbol.Type = "struct{ SKI string }"
			symbol.Signature = "type Remote struct{ SKI string }"
		}
		if symbol.Name == "Runtime" {
			symbol.Type = "interface{ PairingState() ([]PairingObservationV1, error); Shutdown() error; Snapshot() (SnapshotV1, error); Start(context.Context) error }"
			symbol.Signature = "type Runtime " + symbol.Type
		}
		if symbol.Name == "SnapshotMetaV1" {
			symbol.Type = `struct{ Contract string "json:\"contract\""; Runtime eebusraw.RedactedID "json:\"runtime\""; LocalSKI eebusraw.RedactedID "json:\"local_ski\""; MaskTier eebusraw.MaskTier "json:\"mask_tier\""; CapturedAt time.Time "json:\"captured_at\""; DataTimestamp time.Time "json:\"data_timestamp\""; DataHash string "json:\"data_hash,omitempty\"" }`
			symbol.Signature = "type SnapshotMetaV1 " + symbol.Type
		}
		symbols = append(symbols, symbol)
	}
	var historicalIssue77 []symbol
	if err := json.Unmarshal([]byte(msp05pHistoricalPreIssue77Symbols), &historicalIssue77); err != nil {
		t.Fatal(err)
	}
	symbols = append(symbols, historicalIssue77...)
	sort.Slice(symbols, func(left, right int) bool {
		return symbolKey(symbols[left]) < symbolKey(symbols[right])
	})
	root.Symbols = symbols

	imports := root.Imports[:0]
	hasEvidence := false
	for _, imported := range root.Imports {
		if imported.Path != "net/netip" && imported.Path != "github.com/Project-Helianthus/helianthus-semreg/semreg/v1" {
			imports = append(imports, imported)
		}
		hasEvidence = hasEvidence || imported.Path == modulePath+"/eebusevidence"
	}
	if !hasEvidence {
		imports = append(imports, importSurface{
			DependencyKind: "public_contract",
			Qualifier:      "eebusevidence",
			Path:           modulePath + "/eebusevidence",
		})
	}
	sort.Slice(imports, func(left, right int) bool {
		return imports[left].Qualifier+"\x00"+imports[left].Path <
			imports[right].Qualifier+"\x00"+imports[right].Path
	})
	root.Imports = imports
	for index := range projected.Packages {
		if projected.Packages[index].Path != modulePath+"/eebusraw" {
			continue
		}
		rawSymbols := projected.Packages[index].Symbols[:0]
		for _, symbol := range projected.Packages[index].Symbols {
			if msp0625RawSymbol(symbol) {
				continue
			}
			rawSymbols = append(rawSymbols, symbol)
		}
		projected.Packages[index].Symbols = rawSymbols
	}
	legacy := projected.Packages[:0]
	for _, candidate := range projected.Packages {
		if !isDriverPackagePath(candidate.Path) {
			legacy = append(legacy, candidate)
		}
	}
	projected.Packages = legacy
	return projected
}

func powerLimitConfigurationSymbol(symbol symbol) bool {
	switch symbol.Name {
	case "OutputVehiclePeer", "RemoteLink", "OutputPowerLimitFallback", "PowerLimitDirection", "PowerLimitDirectionConsumption", "PowerLimitDirectionProduction":
		return true
	default:
		return symbol.Receiver != nil && symbol.Receiver.Base == "OutputPowerLimitFallback"
	}
}

// issue129NativeV2Symbol is deliberately a closed inventory. It keeps the
// historical V1 projection byte-identical while making every new V2 export
// subject to its own API-surface attestation.
func issue129NativeV2Symbol(symbol symbol) bool {
	names := map[string]struct{}{
		"NativeSnapshotContractV2": {}, "NewNativeRuntimeV2": {}, "NewNativeSnapshotV2": {},
		"NativeDegradationV2": {}, "NativeDeviceV2": {}, "NativeEntityV2": {},
		"NativeFeatureV2": {}, "NativeObservationV2": {}, "NativePairingObservationV2": {},
		"NativeRuntimeObservationV2": {}, "NativeRuntimeV2": {}, "NativeServiceV2": {},
		"NativeSessionV2": {}, "NativeSnapshotMetaV2": {}, "NativeSnapshotV2": {},
		"NativeUseCaseV2": {}, "NativeValueV2": {}, "NativeAbsence": {},
		"NativeIdentityBasis": {},
	}
	if _, ok := names[symbol.Name]; ok {
		return true
	}
	if symbol.Receiver == nil {
		return false
	}
	methods := map[string]map[string]struct{}{
		"NativeSnapshotV2": {"Clone": {}, "Validate": {}},
		"NativeDeviceV2":   {"IdentityBasis": {}, "EntityIdentityBasis": {}, "FeatureIdentityBasis": {}},
	}
	_, ok := methods[symbol.Receiver.Base][symbol.Name]
	return ok
}

func msp05pPostM9OperatorAdminSymbol(symbol symbol) bool {
	if _, ok := msp05pPostM9OperatorAdminNames[symbol.Name]; ok {
		return true
	}
	if symbol.Receiver == nil {
		return false
	}
	_, ok := msp05pPostM9OperatorAdminNames[symbol.Receiver.Base]
	return ok
}

func msp0625RawSymbol(symbol symbol) bool {
	types := map[string]struct{}{
		"AuthScopeV1": {}, "ChangeabilityV1": {}, "ConstraintSetV1": {},
		"ConstraintStatusV1": {}, "ErrorCodeV1": {}, "ErrorDetailsV1": {}, "ErrorV1": {},
		"FeatureDataGetDataV1": {}, "FeatureDataGetRequestV1": {},
		"FeatureLocatorV1": {}, "FeatureRoleV1": {}, "FeatureTargetV1": {},
		"FeaturesGetDataV1": {}, "FeaturesGetRequestV1": {},
		"FullOperationsV1": {}, "FunctionDescriptorV1": {}, "HashV1": {},
		"ObservationSourceV1": {}, "OpaqueObservationV1": {}, "OperationV1": {},
		"ProtocolMessageV1": {}, "ReadAuthorizationV1": {}, "ReadFailureV1": {},
		"ReadObservationV1": {}, "ReadTokenV1": {}, "RuntimeBindingV1": {},
		"SourceLayerV1": {}, "ToolV1": {}, "TypedValueV1": {},
		"WriteAuthorizationV1": {}, "ModeV1": {}, "MutationStateV1": {},
		"ConstraintOverrideV1": {}, "FeatureDataSetRequestV1": {},
		"MutationGetRequestV1": {}, "MutationRollbackRequestV1": {},
		"AuditTransitionV1": {}, "ApplyVerificationV1": {},
		"RollbackVerificationV1": {}, "ConflictEvidenceV1": {},
		"NoContactEvidenceV1": {}, "RejectionVerificationV1": {},
		"NoEffectVerificationV1": {}, "OutcomeEvidenceV1": {},
		"RollbackV1": {}, "MutationV1": {},
		"MutationLabProfileV1": {},
	}
	if _, ok := types[symbol.Name]; ok {
		return true
	}
	if symbol.Receiver != nil {
		if _, ok := types[symbol.Receiver.Base]; ok {
			return true
		}
	}
	for _, name := range []string{
		"CanonicalSHA256V1",
		"DecodeTypedValueV1",
		"ErrSecretDetected",
		"MaskTierRaw",
		"MaximumReadTargetsV1",
		"MaximumReadTimeoutMSV1",
		"NewErrorV1",
		"NewTypedValueV1",
		"ValidateFeatureDataGetRequestV1",
		"ValidateFeatureDataGetDataV1",
		"ValidateFeatureDataSetRequestV1",
		"ValidateFeaturesGetRequestV1",
		"ValidateFeaturesGetDataV1",
		"ValidateMutationGetRequestV1",
		"ValidateMutationRollbackRequestV1",
		"ValidateMutationLabProfileV1",
		"ValidateMutationV1",
		"ValidateReadAuthorizationV1",
		"ValidateWriteAuthorizationV1",
		"MutationLabProfileContractV1",
		"IDKindDevice",
		"IDKindEntity",
		"IDKindFeature",
	} {
		if symbol.Name == name {
			return true
		}
	}
	for typeName := range types {
		if symbol.Type == typeName {
			return true
		}
	}
	return false
}

// This is the pre-issue77 raw snapshot surface. The issue77 contract is tested
// independently; projecting it away keeps MSP-04B/MSP-045 historical evidence immutable.
const msp05pHistoricalPreIssue77Symbols = `[
{"kind":"const","name":"FeatureRoleV1Special","type":"FeatureRoleV1","signature":"const FeatureRoleV1Special FeatureRoleV1 = \"special\"","value_kind":"string","value":"\"special\""},
{"kind":"type","name":"DeviceV1","type":"struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Entities []EntityV1 \"json:\\\"entities,omitempty\\\"\"; UseCaseClaims []UseCaseClaimV1 \"json:\\\"usecase_claims,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type DeviceV1 struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Entities []EntityV1 \"json:\\\"entities,omitempty\\\"\"; UseCaseClaims []UseCaseClaimV1 \"json:\\\"usecase_claims,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"EntityV1","type":"struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Features []FeatureV1 \"json:\\\"features,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type EntityV1 struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Features []FeatureV1 \"json:\\\"features,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"FeatureV1","type":"struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Role FeatureRoleV1 \"json:\\\"role\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type FeatureV1 struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Role FeatureRoleV1 \"json:\\\"role\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"PairingObservationV1","type":"struct{ Remote eebusraw.RedactedID \"json:\\\"remote\\\"\"; State eebusraw.PairingState \"json:\\\"state\\\"\"; Since time.Time \"json:\\\"since,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type PairingObservationV1 struct{ Remote eebusraw.RedactedID \"json:\\\"remote\\\"\"; State eebusraw.PairingState \"json:\\\"state\\\"\"; Since time.Time \"json:\\\"since,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"ServiceV1","type":"struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Kind ServiceKindV1 \"json:\\\"kind\\\"\"; Visible bool \"json:\\\"visible\\\"\"; Paired bool \"json:\\\"paired\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type ServiceV1 struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Kind ServiceKindV1 \"json:\\\"kind\\\"\"; Visible bool \"json:\\\"visible\\\"\"; Paired bool \"json:\\\"paired\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"SessionV1","type":"struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Remote eebusraw.RedactedID \"json:\\\"remote\\\"\"; State ObservedSessionStateV1 \"json:\\\"state\\\"\"; Since time.Time \"json:\\\"since,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type SessionV1 struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Remote eebusraw.RedactedID \"json:\\\"remote\\\"\"; State ObservedSessionStateV1 \"json:\\\"state\\\"\"; Since time.Time \"json:\\\"since,omitempty\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"SnapshotV1","type":"struct{ Meta SnapshotMetaV1 \"json:\\\"meta\\\"\"; Status RuntimeObservationV1 \"json:\\\"status\\\"\"; Pairing []PairingObservationV1 \"json:\\\"pairing,omitempty\\\"\"; Services []ServiceV1 \"json:\\\"services,omitempty\\\"\"; Sessions []SessionV1 \"json:\\\"sessions,omitempty\\\"\"; Topology TopologyV1 \"json:\\\"topology\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\" }","signature":"type SnapshotV1 struct{ Meta SnapshotMetaV1 \"json:\\\"meta\\\"\"; Status RuntimeObservationV1 \"json:\\\"status\\\"\"; Pairing []PairingObservationV1 \"json:\\\"pairing,omitempty\\\"\"; Services []ServiceV1 \"json:\\\"services,omitempty\\\"\"; Sessions []SessionV1 \"json:\\\"sessions,omitempty\\\"\"; Topology TopologyV1 \"json:\\\"topology\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"TopologyV1","type":"struct{ Devices []DeviceV1 \"json:\\\"devices,omitempty\\\"\" }","signature":"type TopologyV1 struct{ Devices []DeviceV1 \"json:\\\"devices,omitempty\\\"\" }","type_form":"defined","type_parameters":[]},
{"kind":"type","name":"UseCaseClaimV1","type":"struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","signature":"type UseCaseClaimV1 struct{ ID eebusraw.RedactedID \"json:\\\"id\\\"\"; Raw []eebusevidence.ObjectV1 \"json:\\\"raw,omitempty\\\"\"; Unknown []eebusraw.UnknownField \"json:\\\"unknown,omitempty\\\"\" }","type_form":"defined","type_parameters":[]}
]`

func msp05pRootSurface(t *testing.T, doc document) *surface {
	t.Helper()
	for index := range doc.Packages {
		if doc.Packages[index].Path == modulePath {
			return &doc.Packages[index]
		}
	}
	t.Fatal("root public package missing")
	return nil
}

func sortedMSP05PKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

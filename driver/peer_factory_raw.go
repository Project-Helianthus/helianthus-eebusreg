package driver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	rawFeatureContract                           = "helianthus.eebus.raw-feature-runtime.v1"
	sourceLayerRequest    eebusraw.SourceLayerV1 = "mcp"
	sourceLayerRouter     eebusraw.SourceLayerV1 = "gateway-router"
	maximumSafeInteger                           = uint64(9007199254740991)
	maximumRawTargetIndex                        = 15
)

var errDuplicateJSONKey = errors.New("JSON object key is duplicated")

type operatorCallerKey struct{}

func withOperatorCaller(ctx context.Context) context.Context {
	return context.WithValue(ctx, operatorCallerKey{}, true)
}

func operatorCaller(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	owner, _ := ctx.Value(operatorCallerKey{}).(bool)
	return owner
}

type rawCommandSpec struct {
	method string
	tool   eebusraw.ToolV1
	scope  eebusraw.AuthScopeV1
}

var rawCommandSpecs = []rawCommandSpec{
	{"features_get", eebusraw.ToolV1FeaturesGet, eebusraw.AuthScopeV1RawRead},
	{"features_data_get", eebusraw.ToolV1FeaturesDataGet, eebusraw.AuthScopeV1RawRead},
	{"features_data_set", eebusraw.ToolV1FeaturesDataSet, eebusraw.AuthScopeV1RawWrite},
	{"mutations_get", eebusraw.ToolV1MutationsGet, eebusraw.AuthScopeV1RawRead},
	{"mutations_rollback", eebusraw.ToolV1MutationsRollback, eebusraw.AuthScopeV1RawWrite},
}

type rawCommandMeta struct {
	Contract      string                     `json:"contract"`
	Tool          eebusraw.ToolV1            `json:"tool"`
	Scope         eebusraw.AuthScopeV1       `json:"scope"`
	MaskTier      eebusraw.MaskTier          `json:"mask_tier"`
	AuthScope     eebusraw.AuthScopeV1       `json:"auth_scope"`
	DataTimestamp string                     `json:"data_timestamp"`
	DataHash      eebusraw.HashV1            `json:"data_hash"`
	Runtime       *eebusraw.RuntimeBindingV1 `json:"runtime"`
}

type rawCommandEnvelope struct {
	Meta    rawCommandMeta    `json:"meta"`
	Request any               `json:"request"`
	Data    any               `json:"data"`
	Error   *eebusraw.ErrorV1 `json:"error"`
}

type rawCommandHashView struct {
	Contract  string                     `json:"contract"`
	Tool      eebusraw.ToolV1            `json:"tool"`
	Scope     eebusraw.AuthScopeV1       `json:"scope"`
	MaskTier  eebusraw.MaskTier          `json:"mask_tier"`
	AuthScope eebusraw.AuthScopeV1       `json:"auth_scope"`
	Runtime   *eebusraw.RuntimeBindingV1 `json:"runtime"`
	Request   any                        `json:"request"`
	Data      any                        `json:"data"`
	Error     *eebusraw.ErrorV1          `json:"error"`
}

func (instance *peerInstance) rawCommand(spec rawCommandSpec) semdriver.NativeMethod {
	return func(ctx context.Context, raw []byte) ([]byte, error) {
		reads, runtime, err := instance.nativeReads()
		if err != nil {
			return nil, err
		}
		request, terminal := decodeRawCommand(spec.tool, raw)
		if terminal != nil {
			return rawCommandReply(spec, reads.timestamp(), request, nil, terminal, nil)
		}
		if !operatorCaller(ctx) {
			return rawCommandReply(spec, reads.timestamp(), request, nil, eebusraw.NewErrorV1(
				eebusraw.ErrorCodeV1PermissionDenied,
				"raw eeBUS commands require the owner-only operator boundary", false, sourceLayerRouter,
			), nil)
		}
		data, terminal, binding := dispatchRawCommand(ctx, runtime, spec, request)
		if terminal != nil && (spec.tool != eebusraw.ToolV1FeaturesDataGet || terminal.Code != eebusraw.ErrorCodeV1PartialResult) {
			data = nil
		}
		if read, ok := data.(eebusraw.FeatureDataGetDataV1); ok {
			instance.recordRead(ctx, read)
		}
		return rawCommandReply(spec, reads.timestamp(), request, data, terminal, binding)
	}
}

func decodeRawCommand(tool eebusraw.ToolV1, raw []byte) (any, *eebusraw.ErrorV1) {
	switch tool {
	case eebusraw.ToolV1FeaturesGet:
		return decodeRawRequest(raw, eebusraw.ValidateFeaturesGetRequestV1)
	case eebusraw.ToolV1FeaturesDataGet:
		return decodeRawRequest(raw, eebusraw.ValidateFeatureDataGetRequestV1)
	case eebusraw.ToolV1FeaturesDataSet:
		return decodeRawRequest(raw, eebusraw.ValidateFeatureDataSetRequestV1)
	case eebusraw.ToolV1MutationsGet:
		return decodeRawRequest(raw, eebusraw.ValidateMutationGetRequestV1)
	case eebusraw.ToolV1MutationsRollback:
		return decodeRawRequest(raw, eebusraw.ValidateMutationRollbackRequestV1)
	default:
		return nil, malformedRawCommand()
	}
}

func malformedRawCommand() *eebusraw.ErrorV1 {
	return eebusraw.NewErrorV1(
		eebusraw.ErrorCodeV1InvalidArgument, "command request does not match the closed tool shape", false, sourceLayerRequest,
	)
}

func decodeRawRequest[T any](raw []byte, validate func(T) *eebusraw.ErrorV1) (any, *eebusraw.ErrorV1) {
	var request T
	if len(raw) == 0 || jsonHasDuplicateKeys(raw) || decodeStrictJSON(raw, &request) != nil {
		return nil, malformedRawCommand()
	}
	terminal := validate(request)
	if terminal == nil {
		return request, nil
	}
	if terminal.Code == eebusraw.ErrorCodeV1SecretDetected {
		return nil, eebusraw.NewErrorV1(
			eebusraw.ErrorCodeV1InvalidArgument, "command request was rejected by the protected input boundary", false, sourceLayerRequest,
		)
	}
	cloned := terminal.Clone()
	cloned.SourceLayer = sourceLayerRequest
	cloned.Message = "command request failed canonical validation"
	return request, &cloned
}

func dispatchRawCommand(ctx context.Context, runtime eebusruntime.Runtime, spec rawCommandSpec, request any) (any, *eebusraw.ErrorV1, *eebusraw.RuntimeBindingV1) {
	read := eebusraw.ReadAuthorizationV1{PrincipalClass: "owner", Scope: eebusraw.AuthScopeV1RawRead, Tool: spec.tool, MaskTier: eebusraw.MaskTierRaw}
	write := eebusraw.WriteAuthorizationV1{PrincipalClass: "owner", Scope: eebusraw.AuthScopeV1RawWrite, Tool: spec.tool, MaskTier: eebusraw.MaskTierRaw}
	unavailable := eebusraw.NewErrorV1(eebusraw.ErrorCodeV1Internal, "raw eeBUS command router is unavailable", false, sourceLayerRouter)
	if runtime == nil {
		return nil, unavailable, nil
	}
	var data any
	var terminal *eebusraw.ErrorV1
	var outcome eebusruntime.RawMutationOutcomeV1
	switch typed := request.(type) {
	case eebusraw.FeaturesGetRequestV1:
		data, terminal = nilableRead(runtime.FeaturesGet(ctx, read, typed))
	case eebusraw.FeatureDataGetRequestV1:
		data, terminal = nilableRead(runtime.FeaturesDataGet(ctx, read, typed))
	default:
		mutation, ok := runtime.(eebusruntime.RawMutationRuntimeV1)
		if !ok {
			return nil, unavailable, nil
		}
		switch typed := request.(type) {
		case eebusraw.FeatureDataSetRequestV1:
			outcome, terminal = mutation.FeaturesDataSet(ctx, write, typed)
		case eebusraw.MutationGetRequestV1:
			outcome, terminal = mutation.MutationsGet(ctx, read, typed)
		case eebusraw.MutationRollbackRequestV1:
			outcome, terminal = mutation.MutationsRollback(ctx, write, typed)
		default:
			return nil, unavailable, nil
		}
		data = outcome.Mutation
	}
	terminal, failure := validateRawTerminal(terminal)
	if failure != nil {
		return nil, failure, nil
	}
	binding, failure := validateRawOutcome(spec.tool, request, data, terminal, outcome.Runtime)
	if failure != nil {
		return nil, failure, nil
	}
	return data, terminal, binding
}

func nilableRead[T any](data T, terminal *eebusraw.ErrorV1) (any, *eebusraw.ErrorV1) {
	return data, terminal
}

func validateRawOutcome(tool eebusraw.ToolV1, request, data any, terminal *eebusraw.ErrorV1, outcomeRuntime *eebusraw.RuntimeBindingV1) (*eebusraw.RuntimeBindingV1, *eebusraw.ErrorV1) {
	if terminal != nil && terminal.Code == eebusraw.ErrorCodeV1TypedEmpty && tool != eebusraw.ToolV1FeaturesDataGet {
		return nil, rawContractViolation()
	}
	switch typed := data.(type) {
	case eebusraw.FeaturesGetDataV1:
		if reflect.ValueOf(typed).IsZero() {
			if terminal == nil {
				return nil, rawContractViolation()
			}
			return nil, nil
		}
		if failure := eebusraw.ValidateFeaturesGetDataV1(request.(eebusraw.FeaturesGetRequestV1), typed); failure != nil {
			return nil, rawValidationFailure(failure)
		}
		return requiredRuntime(boundRuntime(&typed.Runtime))
	case eebusraw.FeatureDataGetDataV1:
		if terminal != nil && terminal.Code != eebusraw.ErrorCodeV1PartialResult {
			valid := unboundTerminalSourceAllowed(terminal.SourceLayer)
			if terminal.Code == eebusraw.ErrorCodeV1TypedEmpty {
				valid = terminal.SourceLayer == eebusraw.SourceLayerV1Remote && !terminal.Retriable
			}
			if !reflect.ValueOf(typed).IsZero() || !valid {
				return nil, rawContractViolation()
			}
			return nil, nil
		}
		if failure := eebusraw.ValidateFeatureDataGetDataV1(request.(eebusraw.FeatureDataGetRequestV1), typed, terminal); failure != nil {
			return nil, rawValidationFailure(failure)
		}
		return requiredRuntime(featureDataRuntime(typed))
	case eebusraw.MutationV1:
		return validateRawMutation(request, typed, terminal, outcomeRuntime)
	default:
		return nil, rawContractViolation()
	}
}

func validateRawMutation(request any, mutation eebusraw.MutationV1, terminal *eebusraw.ErrorV1, outcomeRuntime *eebusraw.RuntimeBindingV1) (*eebusraw.RuntimeBindingV1, *eebusraw.ErrorV1) {
	if terminal != nil && terminal.Code == eebusraw.ErrorCodeV1PartialResult {
		return nil, rawContractViolation()
	}
	runtime := boundRuntime(outcomeRuntime)
	if outcomeRuntime != nil && runtime == nil {
		return nil, rawContractViolation()
	}
	if reflect.ValueOf(mutation).IsZero() {
		if terminal == nil || runtime == nil && !unboundTerminalSourceAllowed(terminal.SourceLayer) {
			return nil, rawContractViolation()
		}
		return runtime, nil
	}
	if failure := eebusraw.ValidateMutationV1(mutation); failure != nil {
		return nil, rawValidationFailure(failure)
	}
	mutationRuntime := boundRuntime(&mutation.Runtime)
	if !mutationMatchesRequest(request, mutation) || mutationRuntime == nil || runtime == nil || *runtime != *mutationRuntime {
		return nil, rawContractViolation()
	}
	return runtime, nil
}

func requiredRuntime(runtime *eebusraw.RuntimeBindingV1) (*eebusraw.RuntimeBindingV1, *eebusraw.ErrorV1) {
	if runtime == nil {
		return nil, rawContractViolation()
	}
	return runtime, nil
}

func featureDataRuntime(data eebusraw.FeatureDataGetDataV1) *eebusraw.RuntimeBindingV1 {
	var binding *eebusraw.RuntimeBindingV1
	for index := range data.Results {
		current := boundRuntime(&data.Results[index].Runtime)
		if current == nil || binding != nil && *binding != *current {
			return nil
		}
		binding = current
	}
	return binding
}

func boundRuntime(runtime *eebusraw.RuntimeBindingV1) *eebusraw.RuntimeBindingV1 {
	if runtime == nil || runtime.RuntimeEpoch == 0 || runtime.RuntimeEpoch > maximumSafeInteger ||
		runtime.ConnectionGeneration == 0 || runtime.ConnectionGeneration > maximumSafeInteger {
		return nil
	}
	bound := *runtime
	return &bound
}

func unboundTerminalSourceAllowed(layer eebusraw.SourceLayerV1) bool {
	switch layer {
	case sourceLayerRequest, sourceLayerRouter, "eebusreg-runtime", "eebusreg-coordinator":
		return true
	default:
		return false
	}
}

func mutationMatchesRequest(request any, mutation eebusraw.MutationV1) bool {
	switch typed := request.(type) {
	case eebusraw.FeatureDataSetRequestV1:
		if !reflect.DeepEqual(typed.Target, mutation.Target) {
			return false
		}
		requested, requestErr := typed.Value.ComputeHash()
		recorded, mutationErr := mutation.Requested.ComputeHash()
		return requestErr == nil && mutationErr == nil && requested == recorded
	case eebusraw.MutationGetRequestV1:
		return typed.MutationRef == mutation.MutationRef
	case eebusraw.MutationRollbackRequestV1:
		return typed.MutationRef == mutation.MutationRef
	default:
		return false
	}
}

func validateRawTerminal(terminal *eebusraw.ErrorV1) (*eebusraw.ErrorV1, *eebusraw.ErrorV1) {
	if terminal == nil {
		return nil, nil
	}
	cloned := terminal.Clone()
	if _, err := eebusraw.CanonicalSHA256V1(cloned); err != nil {
		if errors.Is(err, eebusraw.ErrSecretDetected) {
			return nil, rawSecretFailure()
		}
		return nil, rawContractViolation()
	}
	if !knownRawErrorCode(cloned.Code) || !knownRawSourceLayer(cloned.SourceLayer) || !boundedText(cloned.Message, 512) {
		return nil, rawContractViolation()
	}
	if details := cloned.Details; details != nil {
		if details.TargetIndex != nil && *details.TargetIndex > maximumRawTargetIndex ||
			details.Classification != "" && !boundedText(details.Classification, 128) || len(details.Unknown) > 256 {
			return nil, rawContractViolation()
		}
		for _, unknown := range details.Unknown {
			if !boundedText(unknown.Path, 1024) || !boundedText(unknown.Source, 256) || unknown.Value.Validate() != nil {
				return nil, rawContractViolation()
			}
		}
	}
	return &cloned, nil
}

func boundedText(value string, maximum int) bool {
	trimmed := strings.TrimSpace(value)
	return trimmed != "" && utf8.ValidString(trimmed) && utf8.RuneCountInString(trimmed) <= maximum
}

func rawValidationFailure(terminal *eebusraw.ErrorV1) *eebusraw.ErrorV1 {
	if terminal.Code == eebusraw.ErrorCodeV1SecretDetected {
		return rawSecretFailure()
	}
	return rawContractViolation()
}

func rawSecretFailure() *eebusraw.ErrorV1 {
	return eebusraw.NewErrorV1(
		eebusraw.ErrorCodeV1SecretDetected, "raw eeBUS response was rejected by the protected output boundary", false, sourceLayerRouter,
	)
}

func rawContractViolation() *eebusraw.ErrorV1 {
	return eebusraw.NewErrorV1(
		eebusraw.ErrorCodeV1Internal, "raw eeBUS command router returned an invalid contract result", false, sourceLayerRouter,
	)
}

func knownRawErrorCode(code eebusraw.ErrorCodeV1) bool {
	switch code {
	case eebusraw.ErrorCodeV1PermissionDenied, eebusraw.ErrorCodeV1InvalidArgument,
		eebusraw.ErrorCodeV1UnsupportedOperation, eebusraw.ErrorCodeV1PartialOperationForbidden,
		eebusraw.ErrorCodeV1ConstraintsUnknown, eebusraw.ErrorCodeV1ConstraintFailure,
		eebusraw.ErrorCodeV1StaleReadToken, eebusraw.ErrorCodeV1CASMismatch,
		eebusraw.ErrorCodeV1RuntimeEpochMismatch, eebusraw.ErrorCodeV1ConnectionGenerationMismatch,
		eebusraw.ErrorCodeV1IdempotencyConflict, eebusraw.ErrorCodeV1WriterBusy,
		eebusraw.ErrorCodeV1Disconnected, eebusraw.ErrorCodeV1Timeout, eebusraw.ErrorCodeV1Cancelled,
		eebusraw.ErrorCodeV1RemoteError, eebusraw.ErrorCodeV1TypedEmpty, eebusraw.ErrorCodeV1DecodeError,
		eebusraw.ErrorCodeV1PartialResult, eebusraw.ErrorCodeV1OutcomeUnknown, eebusraw.ErrorCodeV1Conflict,
		eebusraw.ErrorCodeV1RollbackFailed, eebusraw.ErrorCodeV1NoEffect, eebusraw.ErrorCodeV1NotFound,
		eebusraw.ErrorCodeV1SecretDetected, eebusraw.ErrorCodeV1Internal:
		return true
	default:
		return false
	}
}

func knownRawSourceLayer(layer eebusraw.SourceLayerV1) bool {
	switch layer {
	case "eebus-go-executor", "spine-go-round-trip", "ship-session", "remote":
		return true
	default:
		return unboundTerminalSourceAllowed(layer)
	}
}

func rawCommandReply(spec rawCommandSpec, timestamp string, request, data any, terminal *eebusraw.ErrorV1, runtime *eebusraw.RuntimeBindingV1) ([]byte, error) {
	if terminal != nil && terminal.Code == eebusraw.ErrorCodeV1SecretDetected {
		request, data, runtime = nil, nil, nil
	}
	hash, err := rawCommandHash(spec, request, data, terminal, runtime)
	if err != nil {
		request, data, runtime = nil, nil, nil
		terminal = rawContractViolation()
		if errors.Is(err, eebusraw.ErrSecretDetected) {
			terminal = rawSecretFailure()
		}
		hash, _ = rawCommandHash(spec, nil, nil, terminal, nil)
	}
	body, err := encodeRawCommand(spec, timestamp, hash, request, data, terminal, runtime)
	if err != nil {
		terminal = eebusraw.NewErrorV1(eebusraw.ErrorCodeV1Internal, "raw eeBUS response encoding failed", false, sourceLayerRouter)
		hash, _ = rawCommandHash(spec, nil, nil, terminal, nil)
		body, _ = encodeRawCommand(spec, timestamp, hash, nil, nil, terminal, nil)
	}
	if terminal != nil {
		return body, errors.New(string(terminal.Code))
	}
	return body, nil
}

func rawCommandHash(spec rawCommandSpec, request, data any, terminal *eebusraw.ErrorV1, runtime *eebusraw.RuntimeBindingV1) (eebusraw.HashV1, error) {
	return eebusraw.CanonicalSHA256V1(rawCommandHashView{
		Contract: rawFeatureContract, Tool: spec.tool, Scope: spec.scope, MaskTier: eebusraw.MaskTierRaw,
		AuthScope: spec.scope, Runtime: runtime, Request: request, Data: data, Error: terminal,
	})
}

func encodeRawCommand(spec rawCommandSpec, timestamp string, hash eebusraw.HashV1, request, data any, terminal *eebusraw.ErrorV1, runtime *eebusraw.RuntimeBindingV1) ([]byte, error) {
	return json.Marshal(rawCommandEnvelope{
		Meta: rawCommandMeta{
			Contract: rawFeatureContract, Tool: spec.tool, Scope: spec.scope, MaskTier: eebusraw.MaskTierRaw,
			AuthScope: spec.scope, DataTimestamp: timestamp, DataHash: hash, Runtime: runtime,
		},
		Request: request, Data: data, Error: terminal,
	})
}

func jsonHasDuplicateKeys(document []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	_, err := decodeUniqueJSON(decoder)
	return errors.Is(err, errDuplicateJSONKey)
}

func decodeUniqueJSON(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := map[string]any{}
		for decoder.More() {
			rawKey, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := rawKey.(string)
			if !ok {
				return nil, errors.New("JSON object key is not a string")
			}
			if _, exists := object[key]; exists {
				return nil, errDuplicateJSONKey
			}
			if object[key], err = decodeUniqueJSON(decoder); err != nil {
				return nil, err
			}
		}
		_, err := decoder.Token()
		return object, err
	case json.Delim('['):
		array := []any{}
		for decoder.More() {
			value, err := decodeUniqueJSON(decoder)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		_, err := decoder.Token()
		return array, err
	default:
		return token, nil
	}
}

func canonicalJSONHash(source []byte, exclusions ...[]string) ([]byte, string, error) {
	if !utf8.Valid(source) {
		return nil, "", errors.New("canonical JSON input is not valid UTF-8")
	}
	if err := validateJSONSurrogates(source); err != nil {
		return nil, "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	value, err := decodeUniqueJSON(decoder)
	if err != nil {
		return nil, "", fmt.Errorf("decode canonical JSON input: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, "", errors.New("canonical JSON input has trailing content")
	}
	for _, path := range exclusions {
		deleteJSONPath(value, path)
	}
	var canonical bytes.Buffer
	if err := writeCanonicalJSON(&canonical, value); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(canonical.Bytes())
	return canonical.Bytes(), "sha256:" + hex.EncodeToString(sum[:]), nil
}

func deleteJSONPath(value any, path []string) {
	object, ok := value.(map[string]any)
	if !ok {
		return
	}
	if len(path) == 1 {
		delete(object, path[0])
		return
	}
	deleteJSONPath(object[path[0]], path[1:])
}

func validateJSONSurrogates(source []byte) error {
	unpaired := errors.New("canonical JSON contains an unpaired Unicode surrogate")
	inString := false
	for index := 0; index < len(source); index++ {
		switch source[index] {
		case '"':
			inString = !inString
		case '\\':
			if !inString || index+1 >= len(source) {
				continue
			}
			index++
			if source[index] != 'u' {
				continue
			}
			unit, ok := jsonCodeUnit(source, index+1)
			if !ok {
				return errors.New("canonical JSON contains an invalid Unicode escape")
			}
			index += 4
			switch {
			case unit >= 0xd800 && unit <= 0xdbff:
				if index+2 >= len(source) || source[index+1] != '\\' || source[index+2] != 'u' {
					return unpaired
				}
				low, ok := jsonCodeUnit(source, index+3)
				if !ok || low < 0xdc00 || low > 0xdfff {
					return unpaired
				}
				index += 6
			case unit >= 0xdc00 && unit <= 0xdfff:
				return unpaired
			}
		}
	}
	return nil
}

func jsonCodeUnit(source []byte, start int) (uint64, bool) {
	if start+4 > len(source) {
		return 0, false
	}
	unit, err := strconv.ParseUint(string(source[start:start+4]), 16, 16)
	return unit, err == nil
}

func writeCanonicalJSON(target *bytes.Buffer, value any) error {
	switch typed := value.(type) {
	case nil:
		target.WriteString("null")
	case bool:
		target.WriteString(strconv.FormatBool(typed))
	case string:
		writeCanonicalString(target, typed)
	case json.Number:
		number, err := canonicalJSONNumber(typed)
		if err != nil {
			return err
		}
		target.WriteString(number)
	case []any:
		target.WriteByte('[')
		for index, item := range typed {
			if index > 0 {
				target.WriteByte(',')
			}
			if err := writeCanonicalJSON(target, item); err != nil {
				return err
			}
		}
		target.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(left, right string) int {
			return slices.Compare(utf16.Encode([]rune(left)), utf16.Encode([]rune(right)))
		})
		target.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				target.WriteByte(',')
			}
			writeCanonicalString(target, key)
			target.WriteByte(':')
			if err := writeCanonicalJSON(target, typed[key]); err != nil {
				return err
			}
		}
		target.WriteByte('}')
	default:
		return fmt.Errorf("unsupported canonical JSON value %T", value)
	}
	return nil
}

func writeCanonicalString(target *bytes.Buffer, value string) {
	target.WriteByte('"')
	for _, character := range value {
		switch character {
		case '\b':
			target.WriteString(`\b`)
		case '\t':
			target.WriteString(`\t`)
		case '\n':
			target.WriteString(`\n`)
		case '\f':
			target.WriteString(`\f`)
		case '\r':
			target.WriteString(`\r`)
		case '"', '\\':
			target.WriteByte('\\')
			target.WriteRune(character)
		default:
			if character < 0x20 {
				fmt.Fprintf(target, `\u%04x`, character)
			} else {
				target.WriteRune(character)
			}
		}
	}
	target.WriteByte('"')
}

func canonicalJSONNumber(number json.Number) (string, error) {
	text := number.String()
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return "", errors.New("canonical JSON number is not finite IEEE-754")
	}
	if value == 0 {
		if strings.HasPrefix(text, "-") {
			return "", errors.New("canonical JSON number is negative zero")
		}
		return "0", nil
	}
	exact, _, err := big.ParseFloat(text, 10, 512, big.ToNearestEven)
	if err != nil {
		return "", errors.New("canonical JSON number is invalid")
	}
	if exact.Abs(exact).Cmp(new(big.Float).SetUint64(maximumSafeInteger)) > 0 {
		return "", errors.New("canonical JSON number exceeds the portable safe-integer range")
	}
	if magnitude := math.Abs(value); magnitude >= 1e-6 {
		return strconv.FormatFloat(value, 'f', -1, 64), nil
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(value, 'e', -1, 64), "e-")
	return mantissa + "e-" + strings.TrimLeft(exponent, "0"), nil
}

package driver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
)

type rawRuntime struct {
	*pairingRuntime
	features  eebusraw.FeaturesGetDataV1
	data      eebusraw.FeatureDataGetDataV1
	outcome   eebusruntime.RawMutationOutcomeV1
	terminal  *eebusraw.ErrorV1
	calls     []eebusraw.ToolV1
	readAuth  eebusraw.ReadAuthorizationV1
	writeAuth eebusraw.WriteAuthorizationV1
}

var _ eebusruntime.RawMutationRuntimeV1 = (*rawRuntime)(nil)

func (runtime *rawRuntime) FeaturesGet(_ context.Context, auth eebusraw.ReadAuthorizationV1, _ eebusraw.FeaturesGetRequestV1) (eebusraw.FeaturesGetDataV1, *eebusraw.ErrorV1) {
	runtime.calls, runtime.readAuth = append(runtime.calls, eebusraw.ToolV1FeaturesGet), auth
	return runtime.features, runtime.terminal
}

func (runtime *rawRuntime) FeaturesDataGet(_ context.Context, auth eebusraw.ReadAuthorizationV1, _ eebusraw.FeatureDataGetRequestV1) (eebusraw.FeatureDataGetDataV1, *eebusraw.ErrorV1) {
	runtime.calls, runtime.readAuth = append(runtime.calls, eebusraw.ToolV1FeaturesDataGet), auth
	return runtime.data, runtime.terminal
}

func (runtime *rawRuntime) FeaturesDataSet(_ context.Context, auth eebusraw.WriteAuthorizationV1, _ eebusraw.FeatureDataSetRequestV1) (eebusruntime.RawMutationOutcomeV1, *eebusraw.ErrorV1) {
	runtime.calls, runtime.writeAuth = append(runtime.calls, eebusraw.ToolV1FeaturesDataSet), auth
	return runtime.outcome, runtime.terminal
}

func (runtime *rawRuntime) MutationsGet(_ context.Context, auth eebusraw.ReadAuthorizationV1, _ eebusraw.MutationGetRequestV1) (eebusruntime.RawMutationOutcomeV1, *eebusraw.ErrorV1) {
	runtime.calls, runtime.readAuth = append(runtime.calls, eebusraw.ToolV1MutationsGet), auth
	return runtime.outcome, runtime.terminal
}

func (runtime *rawRuntime) MutationsRollback(_ context.Context, auth eebusraw.WriteAuthorizationV1, _ eebusraw.MutationRollbackRequestV1) (eebusruntime.RawMutationOutcomeV1, *eebusraw.ErrorV1) {
	runtime.calls, runtime.writeAuth = append(runtime.calls, eebusraw.ToolV1MutationsRollback), auth
	return runtime.outcome, runtime.terminal
}

func rawBinding() eebusraw.RuntimeBindingV1 {
	return eebusraw.RuntimeBindingV1{RuntimeEpoch: 7, ConnectionGeneration: 3}
}

func rawReadTarget() eebusraw.FeatureTargetV1 {
	return eebusraw.FeatureTargetV1{
		RemoteSKI: strings.Repeat("a", 40), SHIPID: "fixture-ship-id", DeviceAddress: "0",
		EntityAddress: []uint64{1}, FeatureAddress: 2, FeatureType: "Measurement",
		FeatureRole: eebusraw.FeatureRoleV1Server, Function: "measurementListData", Operation: eebusraw.OperationV1Read,
	}
}

func rawLocator() eebusraw.FeatureLocatorV1 {
	target := rawReadTarget()
	return eebusraw.FeatureLocatorV1{
		RemoteSKI: target.RemoteSKI, SHIPID: target.SHIPID, DeviceAddress: target.DeviceAddress,
		EntityAddress: target.EntityAddress, FeatureAddress: target.FeatureAddress,
		FeatureType: target.FeatureType, FeatureRole: target.FeatureRole,
	}
}

func rawText(t *testing.T, text any) eebusraw.TypedValueV1 {
	t.Helper()
	value, err := eebusraw.NewTypedValueV1(text)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func rawSetRequest(t *testing.T) eebusraw.FeatureDataSetRequestV1 {
	t.Helper()
	target := rawReadTarget()
	target.Operation = eebusraw.OperationV1Write
	return eebusraw.FeatureDataSetRequestV1{
		Target: target, Value: rawText(t, "fixture-value"), ReadToken: strings.Repeat("E", 43),
		IdempotencyKey: "fixture-set-key-01", Mode: eebusraw.ModeV1Apply,
	}
}

func rawRequest(t *testing.T, method string) []byte {
	t.Helper()
	var request any
	switch method {
	case "features_get":
		request = eebusraw.FeaturesGetRequestV1{Target: rawLocator()}
	case "features_data_get":
		request = eebusraw.FeatureDataGetRequestV1{Targets: []eebusraw.FeatureTargetV1{rawReadTarget()}}
	case "features_data_set":
		request = rawSetRequest(t)
	case "mutations_get":
		request = eebusraw.MutationGetRequestV1{MutationRef: strings.Repeat("M", 43)}
	case "mutations_rollback":
		request = eebusraw.MutationRollbackRequestV1{MutationRef: strings.Repeat("M", 43), IdempotencyKey: "fixture-rollback-key-01"}
	default:
		t.Fatalf("no request for %s", method)
	}
	return encodeJSON(t, request)
}

func encodeJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func rawObservation(t *testing.T, target eebusraw.FeatureTargetV1, binding eebusraw.RuntimeBindingV1, text string, at time.Time) eebusraw.ReadObservationV1 {
	t.Helper()
	value := rawText(t, text)
	received := at.Add(time.Millisecond)
	observation := eebusraw.ReadObservationV1{
		Target: target, Runtime: binding,
		RawRequest:  eebusraw.ProtocolMessageV1{Classifier: "READ", CorrelationKey: 1, Function: target.Function},
		RawResponse: eebusraw.ProtocolMessageV1{Classifier: "REPLY", CorrelationKey: 1, Function: target.Function, Data: &value},
		Value:       value, RequestedAt: at, ReceivedAt: received, DataTimestamp: received, Source: eebusraw.ObservationSourceV1Live,
		ReadToken: eebusraw.ReadTokenV1{
			ReadToken: strings.Repeat("E", 43), ExpiresAt: at.Add(time.Minute),
			BindingHash: eebusraw.HashV1("sha256:" + strings.Repeat("1", 64)),
		},
	}
	var err error
	if observation.DataHash, err = observation.ComputeDataHash(); err != nil {
		t.Fatal(err)
	}
	return observation
}

func rawFeatures(t *testing.T, at time.Time) eebusraw.FeaturesGetDataV1 {
	t.Helper()
	data := eebusraw.FeaturesGetDataV1{
		Feature: rawLocator(), Description: "fixture feature", Runtime: rawBinding(),
		DataTimestamp: at, Source: eebusraw.ObservationSourceV1Live,
	}
	var err error
	if data.DataHash, err = data.ComputeDataHash(); err != nil {
		t.Fatal(err)
	}
	return data
}

func rawMutation(t *testing.T, at time.Time) eebusraw.MutationV1 {
	t.Helper()
	request := rawSetRequest(t)
	transition := eebusraw.AuditTransitionV1{Sequence: 1, State: eebusraw.MutationStateV1Prepared, TransitionedAt: at}
	var err error
	transition.TransitionHash, err = eebusraw.CanonicalSHA256V1(struct {
		Sequence       uint64                   `json:"sequence"`
		State          eebusraw.MutationStateV1 `json:"state"`
		TransitionedAt time.Time                `json:"transitioned_at"`
		Classification string                   `json:"classification,omitempty"`
		PreviousHash   *eebusraw.HashV1         `json:"previous_hash"`
	}{Sequence: 1, State: transition.State, TransitionedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return eebusraw.MutationV1{
		MutationRef: strings.Repeat("M", 43), State: eebusraw.MutationStateV1Prepared, Mode: request.Mode,
		Target: request.Target, Runtime: rawBinding(), Before: rawText(t, "before-value"), Requested: request.Value,
		CreatedAt: at, UpdatedAt: at, Audit: []eebusraw.AuditTransitionV1{transition},
	}
}

func rawFixtureTime() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }

func newRawWorld(t *testing.T) (*pairingWorld, *rawRuntime) {
	t.Helper()
	world := newPairingWorld(t, "heating.east")
	at, binding := rawFixtureTime(), rawBinding()
	runtime := &rawRuntime{
		pairingRuntime: world.runtime,
		features:       rawFeatures(t, at),
		data: eebusraw.FeatureDataGetDataV1{
			Results: []eebusraw.ReadObservationV1{rawObservation(t, rawReadTarget(), binding, "48.5", at)}, Complete: true,
		},
		outcome: eebusruntime.RawMutationOutcomeV1{Mutation: rawMutation(t, at), Runtime: &binding},
	}
	world.instance.mu.Lock()
	world.instance.runtime = runtime
	world.instance.mu.Unlock()
	return world, runtime
}

type rawReply struct {
	Meta struct {
		Contract  string                     `json:"contract"`
		Tool      string                     `json:"tool"`
		Scope     string                     `json:"scope"`
		MaskTier  string                     `json:"mask_tier"`
		AuthScope string                     `json:"auth_scope"`
		DataHash  string                     `json:"data_hash"`
		Runtime   *eebusraw.RuntimeBindingV1 `json:"runtime"`
	} `json:"meta"`
	Request json.RawMessage   `json:"request"`
	Data    json.RawMessage   `json:"data"`
	Error   *eebusraw.ErrorV1 `json:"error"`
	body    string
}

func (reply rawReply) empty(field json.RawMessage) bool { return string(field) == "null" }

func callRaw(t *testing.T, world *pairingWorld, ctx context.Context, method string, request []byte) rawReply {
	t.Helper()
	body, err := world.invoke(ctx, method, request)
	reply := rawReply{body: string(body)}
	if decodeErr := json.Unmarshal(body, &reply); decodeErr != nil {
		t.Fatalf("%s reply = %q: %v", method, body, decodeErr)
	}
	if (err == nil) != (reply.Error == nil) || err != nil && err.Error() != string(reply.Error.Code) {
		t.Fatalf("%s call error = %v; envelope error = %+v", method, err, reply.Error)
	}
	return reply
}

func assertRawTerminal(t *testing.T, reply rawReply, code eebusraw.ErrorCodeV1, source eebusraw.SourceLayerV1, runtime *eebusraw.RuntimeBindingV1) {
	t.Helper()
	if reply.Error == nil || reply.Error.Code != code || reply.Error.SourceLayer != source || !reply.empty(reply.Data) {
		t.Fatalf("terminal reply = %s; want %s from %s", reply.body, code, source)
	}
	if (reply.Meta.Runtime == nil) != (runtime == nil) || runtime != nil && *reply.Meta.Runtime != *runtime {
		t.Fatalf("terminal runtime = %+v; want %+v", reply.Meta.Runtime, runtime)
	}
}

func ownerContext() context.Context { return withOperatorCaller(context.Background()) }

func TestRawMethodsAnswerTheOwnerOnly(t *testing.T) {
	scopes := map[string]struct {
		tool  eebusraw.ToolV1
		scope eebusraw.AuthScopeV1
	}{
		"features_get":       {eebusraw.ToolV1FeaturesGet, eebusraw.AuthScopeV1RawRead},
		"features_data_get":  {eebusraw.ToolV1FeaturesDataGet, eebusraw.AuthScopeV1RawRead},
		"features_data_set":  {eebusraw.ToolV1FeaturesDataSet, eebusraw.AuthScopeV1RawWrite},
		"mutations_get":      {eebusraw.ToolV1MutationsGet, eebusraw.AuthScopeV1RawRead},
		"mutations_rollback": {eebusraw.ToolV1MutationsRollback, eebusraw.AuthScopeV1RawWrite},
	}
	for method, want := range scopes {
		t.Run(method, func(t *testing.T) {
			world, runtime := newRawWorld(t)
			request := rawRequest(t, method)
			refused := callRaw(t, world, context.Background(), method, request)
			assertRawTerminal(t, refused, eebusraw.ErrorCodeV1PermissionDenied, sourceLayerRouter, nil)
			again := callRaw(t, world, context.Background(), method, request)
			if refused.Meta.DataHash == "" || refused.Meta.DataHash != again.Meta.DataHash || len(runtime.calls) != 0 {
				t.Fatalf("refusals %q %q reached the runtime %v", refused.Meta.DataHash, again.Meta.DataHash, runtime.calls)
			}
			reply := callRaw(t, world, ownerContext(), method, request)
			if reply.Error != nil || reply.empty(reply.Data) || reply.empty(reply.Request) || reply.Meta.Runtime == nil || *reply.Meta.Runtime != rawBinding() {
				t.Fatalf("owner reply = %s", reply.body)
			}
			meta := reply.Meta
			if meta.Contract != rawFeatureContract || meta.Tool != string(want.tool) || meta.Scope != string(want.scope) || meta.AuthScope != string(want.scope) || meta.MaskTier != "raw" {
				t.Fatalf("owner meta = %+v", meta)
			}
			if len(runtime.calls) != 1 || runtime.calls[0] != want.tool {
				t.Fatalf("runtime calls = %v", runtime.calls)
			}
			read := eebusraw.ReadAuthorizationV1{PrincipalClass: "owner", Scope: want.scope, Tool: want.tool, MaskTier: eebusraw.MaskTierRaw}
			write := eebusraw.WriteAuthorizationV1{PrincipalClass: "owner", Scope: want.scope, Tool: want.tool, MaskTier: eebusraw.MaskTierRaw}
			if want.scope == eebusraw.AuthScopeV1RawRead && runtime.readAuth != read || want.scope == eebusraw.AuthScopeV1RawWrite && runtime.writeAuth != write {
				t.Fatalf("authorization read %+v write %+v", runtime.readAuth, runtime.writeAuth)
			}
		})
	}
}

func TestRawMethodsRejectInputBeforeTheRuntime(t *testing.T) {
	request := string(rawRequest(t, "features_get"))
	duplicate := strings.Replace(request, `"remote_ski":`, `"remote_ski":"`+strings.Repeat("a", 40)+`","remote_ski":`, 1)
	for name, input := range map[string]string{
		"empty input":     "",
		"unknown field":   strings.Replace(request, `{`, `{"unknown":true,`, 1),
		"duplicate field": duplicate,
		"trailing data":   request + `{}`,
		"secret":          strings.Replace(request, "fixture-ship-id", "Bearer fixture-secret", 1),
	} {
		t.Run(name, func(t *testing.T) {
			world, runtime := newRawWorld(t)
			for _, ctx := range []context.Context{context.Background(), ownerContext()} {
				reply := callRaw(t, world, ctx, "features_get", []byte(input))
				assertRawTerminal(t, reply, eebusraw.ErrorCodeV1InvalidArgument, sourceLayerRequest, nil)
				if !reply.empty(reply.Request) || strings.Contains(reply.body, "fixture-secret") {
					t.Fatalf("rejected input was echoed: %s", reply.body)
				}
			}
			if len(runtime.calls) != 0 {
				t.Fatalf("rejected input reached the runtime: %v", runtime.calls)
			}
		})
	}
}

func TestRawFeatureReadsKeepTheirTerminalContract(t *testing.T) {
	binding := rawBinding()
	second := rawReadTarget()
	second.FeatureAddress = 3
	request := encodeJSON(t, eebusraw.FeatureDataGetRequestV1{Targets: []eebusraw.FeatureTargetV1{rawReadTarget(), second}})
	partialData := eebusraw.FeatureDataGetDataV1{
		Results: []eebusraw.ReadObservationV1{rawObservation(t, rawReadTarget(), binding, "48.5", rawFixtureTime())},
		Failures: []eebusraw.ReadFailureV1{{TargetIndex: 1, Target: second, Error: *eebusraw.NewErrorV1(
			eebusraw.ErrorCodeV1Timeout, "fixture timeout", true, eebusraw.SourceLayerV1SpineRoundTrip,
		)}},
	}
	t.Run("partial result keeps its data", func(t *testing.T) {
		world, runtime := newRawWorld(t)
		runtime.data = partialData
		runtime.terminal = eebusraw.NewErrorV1(eebusraw.ErrorCodeV1PartialResult, "one target timed out", true, eebusraw.SourceLayerV1SpineRoundTrip)
		reply := callRaw(t, world, ownerContext(), "features_data_get", request)
		if reply.Error == nil || reply.Error.Code != eebusraw.ErrorCodeV1PartialResult || reply.empty(reply.Data) || *reply.Meta.Runtime != binding {
			t.Fatalf("partial reply = %s", reply.body)
		}
	})
	t.Run("mixed connection generations are refused", func(t *testing.T) {
		world, runtime := newRawWorld(t)
		other := binding
		other.ConnectionGeneration++
		runtime.data = eebusraw.FeatureDataGetDataV1{Complete: true, Results: []eebusraw.ReadObservationV1{
			rawObservation(t, rawReadTarget(), binding, "48.5", rawFixtureTime()), rawObservation(t, second, other, "49", rawFixtureTime()),
		}}
		assertRawTerminal(t, callRaw(t, world, ownerContext(), "features_data_get", request), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
	})
	for _, test := range []struct {
		name      string
		code      eebusraw.ErrorCodeV1
		source    eebusraw.SourceLayerV1
		retriable bool
		kept      bool
	}{
		{"typed empty from the remote", eebusraw.ErrorCodeV1TypedEmpty, eebusraw.SourceLayerV1Remote, false, true},
		{"typed empty from the runtime", eebusraw.ErrorCodeV1TypedEmpty, eebusraw.SourceLayerV1Runtime, false, false},
		{"retriable typed empty", eebusraw.ErrorCodeV1TypedEmpty, eebusraw.SourceLayerV1Remote, true, false},
		{"disconnected at the request", eebusraw.ErrorCodeV1Disconnected, sourceLayerRequest, true, true},
		{"disconnected at the router", eebusraw.ErrorCodeV1Disconnected, sourceLayerRouter, true, true},
		{"disconnected in the runtime", eebusraw.ErrorCodeV1Disconnected, eebusraw.SourceLayerV1Runtime, true, true},
		{"disconnected in the coordinator", eebusraw.ErrorCodeV1Disconnected, "eebusreg-coordinator", true, true},
		{"disconnected in the executor", eebusraw.ErrorCodeV1Disconnected, eebusraw.SourceLayerV1Executor, true, false},
		{"disconnected in the round trip", eebusraw.ErrorCodeV1Disconnected, eebusraw.SourceLayerV1SpineRoundTrip, true, false},
		{"disconnected in the session", eebusraw.ErrorCodeV1Disconnected, "ship-session", true, false},
		{"disconnected at the remote", eebusraw.ErrorCodeV1Disconnected, eebusraw.SourceLayerV1Remote, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			world, runtime := newRawWorld(t)
			runtime.data = eebusraw.FeatureDataGetDataV1{}
			runtime.terminal = eebusraw.NewErrorV1(test.code, "read ended without data", test.retriable, test.source)
			code, source := eebusraw.ErrorCodeV1Internal, sourceLayerRouter
			if test.kept {
				code, source = test.code, test.source
			}
			reply := callRaw(t, world, ownerContext(), "features_data_get", rawRequest(t, "features_data_get"))
			assertRawTerminal(t, reply, code, source, nil)
			if _, recorded := world.instance.sourceForSKI(rawReadTarget().RemoteSKI); recorded {
				t.Fatal("a read without data recorded a source")
			}
		})
	}
	for _, method := range []string{"features_get", "mutations_get"} {
		t.Run("typed empty is refused for "+method, func(t *testing.T) {
			world, runtime := newRawWorld(t)
			runtime.features, runtime.outcome = eebusraw.FeaturesGetDataV1{}, eebusruntime.RawMutationOutcomeV1{}
			runtime.terminal = eebusraw.NewErrorV1(eebusraw.ErrorCodeV1TypedEmpty, "not a data read", false, eebusraw.SourceLayerV1Runtime)
			assertRawTerminal(t, callRaw(t, world, ownerContext(), method, rawRequest(t, method)), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
		})
	}
}

func TestRawFeatureOutputIsValidated(t *testing.T) {
	invalid := func(change func(*rawRuntime)) rawReply {
		world, runtime := newRawWorld(t)
		change(runtime)
		return callRaw(t, world, ownerContext(), "features_get", rawRequest(t, "features_get"))
	}
	assertRawTerminal(t, invalid(func(runtime *rawRuntime) {
		runtime.features.DataHash = eebusraw.HashV1("sha256:" + strings.Repeat("0", 64))
	}), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
	secret := invalid(func(runtime *rawRuntime) {
		runtime.features = eebusraw.FeaturesGetDataV1{}
		runtime.terminal = eebusraw.NewErrorV1(eebusraw.ErrorCodeV1Internal, "Bearer fixture-secret", false, eebusraw.SourceLayerV1Runtime)
	})
	assertRawTerminal(t, secret, eebusraw.ErrorCodeV1SecretDetected, sourceLayerRouter, nil)
	if strings.Contains(secret.body, "fixture-secret") || !secret.empty(secret.Request) {
		t.Fatalf("secret output reply = %s", secret.body)
	}
	opaque := rawText(t, map[string]any{"status": "opaque"})
	for _, test := range []struct {
		name, message, classification, path, source string
		kept                                        bool
	}{
		{"valid", "fixed error", "", "/remote/error", "runtime", true},
		{"empty path", "fixed error", "", "", "runtime", false},
		{"blank source", "fixed error", "", "/remote/error", "  ", false},
		{"blank classification", "fixed error", " ", "/remote/error", "runtime", false},
		{"message is not text", string([]byte{0xff}), "", "/remote/error", "runtime", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := invalid(func(runtime *rawRuntime) {
				runtime.features = eebusraw.FeaturesGetDataV1{}
				runtime.terminal = eebusraw.NewErrorV1(eebusraw.ErrorCodeV1InvalidArgument, test.message, false, eebusraw.SourceLayerV1Runtime)
				runtime.terminal.Details = &eebusraw.ErrorDetailsV1{
					Classification: test.classification,
					Unknown:        []eebusraw.OpaqueObservationV1{{Path: test.path, Source: test.source, Value: opaque}},
				}
			})
			code, source := eebusraw.ErrorCodeV1Internal, sourceLayerRouter
			if test.kept {
				code, source = eebusraw.ErrorCodeV1InvalidArgument, eebusraw.SourceLayerV1Runtime
			}
			assertRawTerminal(t, reply, code, source, nil)
		})
	}
}

func TestRawMutationOutcomesStayBoundToTheirRuntime(t *testing.T) {
	binding := rawBinding()
	other := binding
	other.ConnectionGeneration++
	disconnected := func(source eebusraw.SourceLayerV1) *eebusraw.ErrorV1 {
		return eebusraw.NewErrorV1(eebusraw.ErrorCodeV1Disconnected, "operation lost its session", true, source)
	}
	call := func(t *testing.T, method string, outcome eebusruntime.RawMutationOutcomeV1, terminal *eebusraw.ErrorV1) rawReply {
		t.Helper()
		world, runtime := newRawWorld(t)
		runtime.outcome, runtime.terminal = outcome, terminal
		return callRaw(t, world, ownerContext(), method, rawRequest(t, method))
	}
	bound := eebusruntime.RawMutationOutcomeV1{Runtime: &binding}
	for _, method := range []string{"features_data_set", "mutations_get", "mutations_rollback"} {
		t.Run(method, func(t *testing.T) {
			for _, source := range []eebusraw.SourceLayerV1{"eebus-go-executor", "spine-go-round-trip", "ship-session", "remote"} {
				assertRawTerminal(t, call(t, method, bound, disconnected(source)), eebusraw.ErrorCodeV1Disconnected, source, &binding)
				assertRawTerminal(t, call(t, method, eebusruntime.RawMutationOutcomeV1{}, disconnected(source)), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
			}
			complete := eebusruntime.RawMutationOutcomeV1{Mutation: rawMutation(t, rawFixtureTime()), Runtime: &binding}
			partial := eebusraw.NewErrorV1(eebusraw.ErrorCodeV1PartialResult, "partial mutations are forbidden", true, eebusraw.SourceLayerV1Runtime)
			for _, outcome := range []eebusruntime.RawMutationOutcomeV1{{}, bound, complete} {
				assertRawTerminal(t, call(t, method, outcome, partial), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
			}
			for _, runtime := range []*eebusraw.RuntimeBindingV1{nil, &other} {
				mismatched := eebusruntime.RawMutationOutcomeV1{Mutation: complete.Mutation, Runtime: runtime}
				assertRawTerminal(t, call(t, method, mismatched, nil), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
			}
			foreign := complete.Clone()
			foreign.Mutation.MutationRef = strings.Repeat("Q", 43)
			foreign.Mutation.Target.FeatureAddress++
			assertRawTerminal(t, call(t, method, foreign, nil), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
		})
	}
	notFound := eebusraw.NewErrorV1(eebusraw.ErrorCodeV1NotFound, "raw mutation was not found", false, eebusraw.SourceLayerV1Runtime)
	reply := call(t, "mutations_get", eebusruntime.RawMutationOutcomeV1{}, notFound)
	assertRawTerminal(t, reply, eebusraw.ErrorCodeV1NotFound, eebusraw.SourceLayerV1Runtime, nil)
	if reply.Error.Message != notFound.Message {
		t.Fatalf("not found message = %q", reply.Error.Message)
	}
	stale := eebusraw.NewErrorV1(eebusraw.ErrorCodeV1StaleReadToken, "read token expired", false, eebusraw.SourceLayerV1Runtime)
	first, second := call(t, "features_data_set", bound, stale), call(t, "features_data_set", bound, stale)
	unbound := call(t, "features_data_set", eebusruntime.RawMutationOutcomeV1{}, stale)
	if first.Meta.DataHash != second.Meta.DataHash || first.Meta.DataHash == unbound.Meta.DataHash {
		t.Fatalf("stale token hashes %q %q unbound %q", first.Meta.DataHash, second.Meta.DataHash, unbound.Meta.DataHash)
	}
}

func TestRawMethodsWithoutMutationRuntimeAreUnavailable(t *testing.T) {
	world := newPairingWorld(t, "heating.east")
	for _, method := range []string{"features_data_set", "mutations_get", "mutations_rollback"} {
		assertRawTerminal(t, callRaw(t, world, ownerContext(), method, rawRequest(t, method)), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
	}
	world.instance.mu.Lock()
	world.instance.runtime = nil
	world.instance.mu.Unlock()
	assertRawTerminal(t, callRaw(t, world, ownerContext(), "features_get", rawRequest(t, "features_get")), eebusraw.ErrorCodeV1Internal, sourceLayerRouter, nil)
	world.instance.runtime = world.runtime
}

func TestCanonicalJSONHashes(t *testing.T) {
	for _, test := range []struct {
		name, input, canonical string
		exclusion              []string
	}{
		{"key order", `{"z":0,"a":1}`, `{"a":1,"z":0}`, nil},
		{"code unit order", "{\"outer\":{\"\ue000\":\"bmp\",\"😀\":\"supplementary\"},\"\\r\":\"cr\",\"1\":\"one\",\"€\":\"euro\"}",
			"{\"\\r\":\"cr\",\"1\":\"one\",\"outer\":{\"😀\":\"supplementary\",\"\ue000\":\"bmp\"},\"€\":\"euro\"}", nil},
		{"explicit null", `{"a":null}`, `{"a":null}`, nil},
		{"empty object", `{}`, `{}`, nil},
		{"large integer text", `{"n":"9007199254740992"}`, `{"n":"9007199254740992"}`, nil},
		{"numbers", `[1.0,1e3,0.000001,1e-7,-2.50]`, `[1,1000,0.000001,1e-7,-2.5]`, nil},
		{"escapes", `["\u0001\/\"\\\ud83d\ude00"]`, "[\"\\u0001/\\\"\\\\😀\"]", nil},
		{"excluded path", `{"data":{"ref":"opaque","value":1},"tool":"x"}`, `{"data":{"value":1},"tool":"x"}`, []string{"data", "ref"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var exclusions [][]string
			if test.exclusion != nil {
				exclusions = append(exclusions, test.exclusion)
			}
			canonical, hash, err := canonicalJSONHash([]byte(test.input), exclusions...)
			want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(test.canonical)))
			if err != nil || string(canonical) != test.canonical || hash != want {
				t.Fatalf("canonical = %s hash %s, %v; want %s hash %s", canonical, hash, err, test.canonical, want)
			}
		})
	}
	for _, input := range []string{
		`{"n":-0}`, `{"n":9007199254740992}`, `{"n":-9007199254740992}`, `{"n":NaN}`, `{"n":Infinity}`, `{"open":`,
		`{"a":1,"a":2}`, `{} {}`, `["\ud800"]`, `["\udc00"]`, "[\"\xff\"]",
	} {
		if canonical, _, err := canonicalJSONHash([]byte(input)); err == nil {
			t.Fatalf("input %q accepted as %s", input, canonical)
		}
	}
}

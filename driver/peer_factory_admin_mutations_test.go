package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

const (
	fixturePIN = "A1b2C3d4"
	otherPIN   = "a1b2c3d4"
)

func (world *consoleWorld) mutate(t *testing.T, method string, input map[string]any) (pairingCallResult, error) {
	t.Helper()
	return world.mutateIn(context.Background(), t, method, input)
}

func (world *consoleWorld) mutateIn(ctx context.Context, t *testing.T, method string, input map[string]any) (pairingCallResult, error) {
	t.Helper()
	body, err := world.invoke(ctx, method, encodeJSON(t, input))
	result := pairingCallResult{}
	if len(body) != 0 {
		if decodeErr := json.Unmarshal(body, &result); decodeErr != nil {
			t.Fatalf("%s = %q: %v", method, body, decodeErr)
		}
	}
	if err != nil && len(body) != 0 && result != (pairingCallResult{Code: err.Error()}) {
		t.Fatalf("%s = %s, %v", method, body, err)
	}
	return result, err
}

func (world *consoleWorld) selection(t *testing.T) (string, uint64) {
	t.Helper()
	revision := world.admin.snapshot.StateRevision
	row := world.partners(t, "discovered")[0]
	result, err := world.mutate(t, "select", map[string]any{
		"ski": fixtureSKI, "observation_id": row.ObservationID, "idempotency_key": "select-fixture", "expected_state_revision": revision,
	})
	if err != nil || result.SelectionID == "" {
		t.Fatalf("select = %+v, %v", result, err)
	}
	world.audit.take()
	return result.SelectionID, result.StateRevision
}

func assertFailure(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || err.Error() != code {
		t.Fatalf("error = %v; want %s", err, code)
	}
}

func assertAudit(t *testing.T, events []operatorAuditEvent, action string, wants ...[4]string) {
	t.Helper()
	if len(events) != len(wants) {
		t.Fatalf("audit events = %+v; want %d", events, len(wants))
	}
	for index, want := range wants {
		event := events[index]
		got := [4]string{event.IdempotencyOutcome, event.PriorStateClass, event.ResultingStateClass, event.Reason}
		if event.Action != action || got != want || event.RequestID == "" || event.Timestamp.IsZero() {
			t.Fatalf("audit[%d] = %+v; want %s %v", index, event, action, want)
		}
	}
}

func assertNoSecret(t *testing.T, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(strings.ToLower(text), strings.ToLower(secret)) {
			t.Fatalf("output contains %q: %s", secret, text)
		}
	}
}

func TestSelectPicksOneOfTwoEndpointsOfTheSameSKI(t *testing.T) {
	for index, endpoint := range []string{"192.0.2.10:4712", "192.0.2.11:4712"} {
		t.Run(endpoint, func(t *testing.T) {
			world := newConsoleWorld(t)
			row := world.partners(t, "discovered")[index]
			if row.Endpoint != endpoint || row.RemoteSKI != fixtureSKI {
				t.Fatalf("row = %+v", row)
			}
			selected, err := world.mutate(t, "select", map[string]any{
				"ski": fixtureSKI, "observation_id": row.ObservationID, "idempotency_key": "select-1", "expected_state_revision": 21,
			})
			if err != nil || selected.StateRevision != 22 || selected.Outcome != "candidate_selected" || !canonicalToken(selected.SelectionID) {
				t.Fatalf("select = %+v, %v", selected, err)
			}
			request := world.admin.selected[0]
			if len(world.admin.selected) != 1 || handleByte(request.Observation) != byte(11+index) || request.ExpectedSKI != fixtureSKI || request.IdempotencyKey != "select-1" || request.ExpectedStateRevision != 21 {
				t.Fatalf("selected = %+v observation %d", request, handleByte(request.Observation))
			}
			connected, err := world.mutate(t, "connect", map[string]any{
				"selection_id": selected.SelectionID, "idempotency_key": "connect-1", "expected_state_revision": 22,
			})
			if err != nil || connected.ActionID != "action-1" || connected.StateRevision != 23 {
				t.Fatalf("connect = %+v, %v", connected, err)
			}
			if got := world.admin.connected[0]; handleByte(got.Selection) != byte(111+index) || got.PIN != nil || got.IdempotencyKey != "connect-1" || got.ExpectedStateRevision != 22 {
				t.Fatalf("connected selection %d request %+v", handleByte(got.Selection), got.MutationPreconditionV1)
			}
		})
	}
}

func TestIdentifiersFailClosed(t *testing.T) {
	other := strings.Repeat("b", 40)
	for _, test := range []struct {
		name, method, code string
		change             map[string]any
	}{
		{"observation without key", "select", "invalid_request", map[string]any{"idempotency_key": ""}},
		{"observation without revision", "select", "invalid_request", map[string]any{"expected_state_revision": 0}},
		{"observation without SKI", "select", "invalid_request", map[string]any{"ski": ""}},
		{"observation with malformed SKI", "select", "invalid_request", map[string]any{"ski": strings.ToUpper(fixtureSKI)}},
		{"unknown observation", "select", "observation_stale", map[string]any{"observation_id": "unknown"}},
		{"observation of another revision", "select", "observation_stale", map[string]any{"expected_state_revision": 20}},
		{"key with surrounding space", "select", "invalid_request", map[string]any{"idempotency_key": " key"}},
		{"unknown selection", "connect", "observation_stale", map[string]any{"selection_id": "unknown"}},
		{"selection without key", "connect", "invalid_request", map[string]any{"idempotency_key": ""}},
		{"selection without revision", "connect", "invalid_request", map[string]any{"expected_state_revision": 0}},
		{"selection of another SKI", "connect", "identity_mismatch", map[string]any{"ski": other}},
		{"unknown partner", "retry_trusted", "snapshot_expired", map[string]any{"partner_id": "unknown"}},
		{"partner without key", "retry_trusted", "invalid_request", map[string]any{"idempotency_key": ""}},
		{"partner of another revision", "untrust", "snapshot_expired", map[string]any{"expected_state_revision": 20}},
		{"partner of another SKI", "untrust", "identity_mismatch", map[string]any{"ski": other}},
	} {
		t.Run(test.name, func(t *testing.T) {
			world := newConsoleWorld(t)
			input := map[string]any{"idempotency_key": "key-1", "expected_state_revision": 21}
			switch test.method {
			case "select":
				input["ski"], input["observation_id"] = fixtureSKI, world.partners(t, "discovered")[0].ObservationID
			case "connect":
				input["selection_id"], input["expected_state_revision"] = world.selection(t)
				world.admin.selected = nil
			default:
				input["partner_id"] = world.partners(t, "trusted")[0].PartnerID
			}
			for key, value := range test.change {
				input[key] = value
			}
			_, err := world.mutate(t, test.method, input)
			assertFailure(t, err, test.code)
			if len(world.admin.selected)+len(world.admin.connected)+len(world.admin.retried)+len(world.admin.untrusted) != 0 {
				t.Fatal("a refused request reached the administration runtime")
			}
			if events := world.audit.take(); len(events) != 1 || events[0].Reason != test.code || events[0].ResultingStateClass != "rejected" {
				t.Fatalf("audit = %+v", events)
			}
		})
	}
	t.Run("connected partner grants no trust action", func(t *testing.T) {
		world := newConsoleWorld(t)
		_, err := world.mutate(t, "untrust", map[string]any{
			"partner_id": world.partners(t, "connected")[0].PartnerID, "idempotency_key": "key-1", "expected_state_revision": 21,
		})
		assertFailure(t, err, "snapshot_expired")
	})
	t.Run("expired observation", func(t *testing.T) {
		world := newConsoleWorld(t)
		id := world.partners(t, "discovered")[0].ObservationID
		world.clock.advance(capabilityLife)
		_, err := world.mutate(t, "select", map[string]any{"ski": fixtureSKI, "observation_id": id, "idempotency_key": "key-1", "expected_state_revision": 21})
		assertFailure(t, err, "observation_stale")
	})
}

func TestTrustedPartnerActionsAcceptAnIdentifier(t *testing.T) {
	for _, method := range []string{"retry_trusted", "untrust"} {
		t.Run(method, func(t *testing.T) {
			world := newConsoleWorld(t)
			at := world.clock.read()
			world.runtime.snapshot = pairedSnapshot(t, fixtureSKI, at)
			world.runtime.sourceNotice(remoteValue(fixtureSKI, at))
			id := world.partners(t, "trusted")[0].PartnerID
			result, err := world.mutate(t, method, map[string]any{"partner_id": id, "idempotency_key": "key-1", "expected_state_revision": 21})
			if err != nil || result.StateRevision != 22 {
				t.Fatalf("%s = %+v, %v", method, result, err)
			}
			source, _ := world.instance.sourceForSKI(fixtureSKI)
			if method == "retry_trusted" {
				if len(world.admin.retried) != 1 || handleByte(world.admin.retried[0].Partner) != 1 || source.availability == "withdrawn" {
					t.Fatalf("retried = %d source %+v", len(world.admin.retried), source)
				}
				return
			}
			if len(world.admin.untrusted) != 1 || handleByte(world.admin.untrusted[0].Partner) != 1 {
				t.Fatalf("untrusted = %d", len(world.admin.untrusted))
			}
			if winner, _ := world.instance.authoritative(world.instance.defaultElement(fixtureSKI)); winner.ski != "" {
				t.Fatalf("an untrusted remote is still authoritative: %+v", winner)
			}
		})
	}
}

func TestMutationReplayReturnsTheFirstResult(t *testing.T) {
	world := newConsoleWorld(t)
	input := map[string]any{
		"ski": fixtureSKI, "observation_id": world.partners(t, "discovered")[0].ObservationID,
		"idempotency_key": "lost-reply", "expected_state_revision": 21,
	}
	first, err := world.mutate(t, "select", input)
	if err != nil || first.Replayed {
		t.Fatalf("first select = %+v, %v", first, err)
	}
	second, err := world.mutate(t, "select", input)
	if err != nil || !second.Replayed {
		t.Fatalf("second select = %+v, %v", second, err)
	}
	second.Replayed = false
	if first != second || len(world.admin.selected) != 1 {
		t.Fatalf("replay = %+v; first = %+v after %d calls", second, first, len(world.admin.selected))
	}
	input["ski"] = strings.Repeat("a", 40)
	_, err = world.mutate(t, "select", input)
	assertFailure(t, err, "idempotency_conflict")
	_, err = world.mutate(t, "close_pairing_window", map[string]any{"idempotency_key": "lost-reply"})
	assertFailure(t, err, "idempotency_conflict")
	events := world.audit.take()
	assertAudit(t, events[:3], "select_observation",
		[4]string{"executed", "precondition_accepted", "changed", "candidate_selected"},
		[4]string{"replayed", "request_received", "changed", "candidate_selected"},
		[4]string{"conflict", "request_received", "rejected", "idempotency_conflict"})
	assertNoSecret(t, fmt.Sprintf("%+v", events), fixtureSKI, "lost-reply", first.SelectionID)
	world.clock.advance(mutationReplayLife)
	if result, err := world.mutate(t, "close_pairing_window", map[string]any{"idempotency_key": "lost-reply"}); err != nil || result.Replayed {
		t.Fatalf("an expired key was still bound: %+v, %v", result, err)
	}
}

func TestMutationFailureLeavesTheKeyUsable(t *testing.T) {
	world := newConsoleWorld(t)
	open := func(revision uint64) (pairingCallResult, error) {
		return world.mutate(t, "open_pairing_window", map[string]any{
			"duration_ns": int64(time.Minute), "idempotency_key": "stale-then-current", "expected_state_revision": revision,
		})
	}
	_, err := open(20)
	assertFailure(t, err, "state_conflict")
	current, err := open(21)
	if err != nil || current.Replayed || current.StateRevision != 22 {
		t.Fatalf("current = %+v, %v", current, err)
	}
	retry, err := open(21)
	if err != nil || !retry.Replayed || retry.StateRevision != 22 || retry.Outcome != "open_empty" || len(world.admin.opened) != 2 {
		t.Fatalf("retry = %+v, %v after %d calls", retry, err, len(world.admin.opened))
	}
	for index := range maximumMutationReplays - 1 {
		if _, err := world.mutate(t, "open_pairing_window", map[string]any{"duration_ns": int64(time.Minute), "idempotency_key": fmt.Sprintf("fill-%d", index)}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = world.mutate(t, "open_pairing_window", map[string]any{"duration_ns": int64(time.Minute), "idempotency_key": "above-capacity"})
	assertFailure(t, err, "admin_boundary_unavailable")
}

func TestConnectReplayIsBoundToThePIN(t *testing.T) {
	world := newConsoleWorld(t)
	selection, revision := world.selection(t)
	connect := func(pin string) (pairingCallResult, error) {
		return world.mutate(t, "connect_with_pin", map[string]any{
			"selection_id": selection, "pin": pin, "idempotency_key": "connect-key", "expected_state_revision": revision,
		})
	}
	first, err := connect(fixturePIN)
	if err != nil || first.ActionID != "action-1" || first.Replayed {
		t.Fatalf("first = %+v, %v", first, err)
	}
	replay, err := connect(fixturePIN)
	if err != nil || replay.ActionID != "action-1" || !replay.Replayed {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	_, err = connect(otherPIN)
	assertFailure(t, err, "idempotency_conflict")
	_, err = world.mutate(t, "connect", map[string]any{"selection_id": selection, "idempotency_key": "connect-key", "expected_state_revision": revision})
	assertFailure(t, err, "idempotency_conflict")
	if len(world.admin.connected) != 1 || world.admin.pins[0] != fixturePIN {
		t.Fatalf("connect calls = %d", len(world.admin.connected))
	}
	if world.admin.connected[0].PIN[0] != 0 {
		t.Fatal("the method kept its PIN copy after the call")
	}
	events := world.audit.take()
	assertAudit(t, events, "connect_selection",
		[4]string{"executed", "precondition_accepted", "changed", "connection_started"},
		[4]string{"replayed", "request_received", "changed", "connection_started"},
		[4]string{"conflict", "request_received", "rejected", "idempotency_conflict"},
		[4]string{"conflict", "request_received", "rejected", "idempotency_conflict"})
	assertNoSecret(t, fmt.Sprintf("%+v", events), fixturePIN, fixtureSKI, "connect-key", selection)
	assertNoSecret(t, fmt.Sprintf("%+v", world.instance.console.connectReplays), fixturePIN, selection)
}

func TestConnectRejectsAMalformedPINWithoutEchoingIt(t *testing.T) {
	world := newConsoleWorld(t)
	selection, revision := world.selection(t)
	for _, encoded := range []string{`"A1b2C3d"`, `"A1b2C3d4A1b2C3d4A"`, `"A1b2C3dZ"`, `12345678`, `"A1b2\u0043d4"`} {
		raw := fmt.Sprintf(`{"selection_id":%q,"idempotency_key":"malformed","expected_state_revision":%d,"pin":%s}`, selection, revision, encoded)
		body, err := world.invoke(context.Background(), "connect_with_pin", []byte(raw))
		assertFailure(t, err, "invalid_request")
		assertNoSecret(t, string(body)+err.Error()+fmt.Sprintf("%+v", world.audit.take()), "a1b2", "12345678")
	}
	for _, raw := range []string{`{"pin":"A1b2C3d4","unknown":1}`, `{"pin":"A1b2C3d4"`} {
		body, err := world.invoke(context.Background(), "connect_with_pin", []byte(raw))
		assertFailure(t, err, "pairing request is invalid")
		assertNoSecret(t, string(body)+err.Error()+fmt.Sprintf("%+v", world.audit.take()), fixturePIN)
	}
	if len(world.admin.connected) != 0 || len(world.instance.console.connectReplays) != 0 || len(world.instance.console.connectInFlight) != 0 {
		t.Fatal("a refused PIN left state behind")
	}
}

func TestConnectAuditReportsARuntimeRefusal(t *testing.T) {
	world := newConsoleWorld(t)
	selection, revision := world.selection(t)
	world.admin.connectFailure = &eebusruntime.AdminErrorV1{Code: eebusruntime.AdminErrorCodeV1PairingClosed}
	input := map[string]any{"selection_id": selection, "pin": fixturePIN, "idempotency_key": "refused", "expected_state_revision": revision}
	_, err := world.mutate(t, "connect_with_pin", input)
	assertFailure(t, err, "pairing_closed")
	assertAudit(t, world.audit.take(), "connect_selection", [4]string{"executed", "precondition_accepted", "rejected", "pairing_closed"})
	if len(world.instance.console.connectReplays) != 0 {
		t.Fatal("a refused connection reserved its key")
	}
}

type observedContext struct {
	context.Context
	observed chan struct{}
}

func (ctx observedContext) Done() <-chan struct{} {
	select {
	case ctx.observed <- struct{}{}:
	default:
	}
	return ctx.Context.Done()
}

type connectOutcome struct {
	result pairingCallResult
	err    error
}

func TestConcurrentConnectsShareOneAction(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprintf("panic %t", panics), func(t *testing.T) {
			world := newConsoleWorld(t)
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			defer slog.SetDefault(previous)
			selection, revision := world.selection(t)
			started, release := make(chan struct{}), make(chan struct{})
			world.admin.connectStarted, world.admin.connectRelease = started, release
			if panics {
				world.admin.connectPanic = "panic with " + fixturePIN
			}
			request := func(pin string) []byte {
				return encodeJSON(t, map[string]any{"selection_id": selection, "pin": pin, "idempotency_key": "shared", "expected_state_revision": revision})
			}
			outcomes := make(chan connectOutcome, 2)
			launch := func(ctx context.Context, raw []byte) {
				body, err := world.invoke(ctx, "connect_with_pin", raw)
				result := pairingCallResult{}
				_ = json.Unmarshal(body, &result)
				outcomes <- connectOutcome{result, err}
			}
			go launch(context.Background(), request(fixturePIN))
			<-started
			cancelled, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := world.invoke(cancelled, "connect_with_pin", request(fixturePIN))
			assertFailure(t, err, "attempt_timeout")
			_, err = world.invoke(context.Background(), "connect_with_pin", request(otherPIN))
			assertFailure(t, err, "idempotency_conflict")
			follower := observedContext{context.Background(), make(chan struct{}, 1)}
			go launch(follower, request(fixturePIN))
			<-follower.observed
			close(release)
			replayed := 0
			for range 2 {
				outcome := <-outcomes
				if panics {
					assertFailure(t, outcome.err, "admin_boundary_unavailable")
				} else if outcome.err != nil || outcome.result.ActionID != "action-1" {
					t.Fatalf("connect = %+v", outcome)
				}
				if outcome.result.Replayed {
					replayed++
				}
			}
			if !panics && replayed != 1 || len(world.admin.connected) != 1 || len(world.instance.console.connectInFlight) != 0 {
				t.Fatalf("replayed %d, connects %d, in flight %d", replayed, len(world.admin.connected), len(world.instance.console.connectInFlight))
			}
			if panics {
				_, err := world.invoke(context.Background(), "connect_with_pin", request(fixturePIN))
				assertFailure(t, err, "admin_boundary_unavailable")
				if len(world.admin.connected) != 1 {
					t.Fatal("a retry repeated an effect that already started")
				}
			}
			assertNoSecret(t, fmt.Sprintf("%+v", world.audit.take())+logged.String(), fixturePIN, "panic", "shared")
		})
	}
}

func TestAuditFailureDoesNotChangeTheResult(t *testing.T) {
	world := newConsoleWorld(t)
	world.instance.console.audit = func(operatorAuditEvent) { panic("audit") }
	if result, err := world.mutate(t, "open_pairing_window", map[string]any{"duration_ns": int64(time.Second)}); err != nil || result.Outcome != "open_empty" {
		t.Fatalf("open = %+v, %v", result, err)
	}
	for value, want := range map[string]string{"": "unknown_state", "open_empty": "open_empty", "Bearer x": "unknown_state", strings.Repeat("a", 65): "unknown_state", "9a": "unknown_state", "a9_b": "a9_b"} {
		if got := auditReason(value); got != want {
			t.Fatalf("reason %q = %q; want %q", value, got, want)
		}
	}
}

func TestAuditIsLoggedWithoutIdentity(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	defer slog.SetDefault(previous)
	world := newConsoleWorld(t)
	world.instance.console.audit = logOperatorAudit
	selection, revision := world.selection(t)
	logged.Reset()
	if _, err := world.mutate(t, "connect_with_pin", map[string]any{"selection_id": selection, "pin": fixturePIN, "idempotency_key": "logged", "expected_state_revision": revision}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "connect_selection") || !strings.Contains(logged.String(), "connection_started") {
		t.Fatalf("log = %s", logged.String())
	}
	assertNoSecret(t, logged.String(), fixturePIN, fixtureSKI, selection, `"logged"`)
}

func TestConsoleNeedsEntropy(t *testing.T) {
	if _, err := newOperatorConsole(time.Now, strings.NewReader("short"), nil); err == nil {
		t.Fatal("a console without entropy was created")
	}
	world := newConsoleWorld(t)
	world.instance.console.random = failingReader{}
	if code := world.operator(t, "partners", `{"view":"trusted"}`).code(); code != "admin_boundary_unavailable" {
		t.Fatalf("listing without entropy = %q", code)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("entropy unavailable") }

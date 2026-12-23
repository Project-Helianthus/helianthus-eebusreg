package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type namespaceReply struct {
	Name   string              `json:"name"`
	Caller string              `json:"caller"`
	Member semdriver.MemberKey `json:"member"`
	Input  map[string]any      `json:"input"`
	Reply  json.RawMessage     `json:"reply"`
	Error  string              `json:"error"`
}

type namespaceRecorder struct {
	*consoleWorld
	replies []namespaceReply
}

func (recorder *namespaceRecorder) keep(name, caller, local string, input map[string]any, body []byte, err error) {
	entry := namespaceReply{
		Name: name, Caller: caller, Input: maps.Clone(input), Reply: body,
		Member: pairingMemberKey(semdriver.NamespaceID(Kind), recorder.instance.key, semdriver.NodeID(recorder.session.root.ID), local),
	}
	if _, secret := entry.Input["pin"]; secret {
		entry.Input["pin"] = "<PIN>"
	}
	if err != nil {
		entry.Error = err.Error()
	}
	recorder.replies = append(recorder.replies, entry)
}

func (recorder *namespaceRecorder) method(t *testing.T, name, caller, method string, input map[string]any) map[string]any {
	t.Helper()
	ctx := context.Background()
	if caller == "operator" {
		ctx = ownerContext()
	}
	body, err := recorder.invoke(ctx, method, encodeJSON(t, input))
	recorder.keep(name, caller, method, input, body, err)
	decoded := struct {
		Data map[string]any `json:"data"`
	}{}
	if len(body) != 0 {
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("%s = %s: %v", name, body, err)
		}
	}
	return decoded.Data
}

func (recorder *namespaceRecorder) mutation(t *testing.T, name, method string, input map[string]any) string {
	t.Helper()
	recorder.method(t, name, "ordinary", method, input)
	result := pairingCallResult{}
	if err := json.Unmarshal(recorder.replies[len(recorder.replies)-1].Reply, &result); err != nil {
		t.Fatal(err)
	}
	return result.SelectionID
}

func firstRow(t *testing.T, data map[string]any, list, field string) string {
	t.Helper()
	rows, _ := data[list].([]any)
	if len(rows) == 0 {
		t.Fatalf("%s is empty in %v", list, data)
	}
	value, _ := rows[0].(map[string]any)[field].(string)
	return value
}

func recordAdministration(t *testing.T, recorder *namespaceRecorder) {
	t.Helper()
	outcome := eebusruntime.AdminOutcomeV1("connection_completed")
	recorder.admin.action = &eebusruntime.ActiveActionV1{
		ActionID: "action-1", Kind: "connect", State: "terminal", Outcome: &outcome, Expiry: recorder.admin.snapshot.WindowDeadline,
	}
	recorder.method(t, "status", "ordinary", "status", map[string]any{})
	partners := func(view string) map[string]any {
		return recorder.method(t, "partners "+view, "ordinary", "partners", map[string]any{"view": view})
	}
	recorder.method(t, "partners invalid view", "ordinary", "partners", map[string]any{"view": "other"})
	partners("candidate")
	partners("trusted")
	partner := firstRow(t, partners("connected"), "partners", "partner_id")
	observation := firstRow(t, partners("discovered"), "partners", "observation_id")
	root := recorder.method(t, "spine root", "ordinary", "spine", map[string]any{"partner_id": partner, "request": "root"})
	device := firstRow(t, root, "nodes", "node_id")
	page := map[string]any{"partner_id": partner, "request": "children", "snapshot_id": root["snapshot_id"], "parent_node_id": device}
	page["cursor"] = recorder.method(t, "spine children", "ordinary", "spine", maps.Clone(page))["next_cursor"]
	page["request"] = "continue"
	recorder.method(t, "spine continuation", "ordinary", "spine", page)
	recorder.method(t, "spine used continuation", "ordinary", "spine", page)

	selection := map[string]any{"ski": fixtureSKI, "observation_id": observation, "idempotency_key": "fixture-select", "expected_state_revision": 21}
	selected := recorder.mutation(t, "select", "select", selection)
	recorder.mutation(t, "select replay", "select", selection)
	conflict := maps.Clone(selection)
	conflict["ski"] = strings.Repeat("a", 40)
	recorder.mutation(t, "select conflict", "select", conflict)
	recorder.mutation(t, "connect_with_pin", "connect_with_pin", map[string]any{
		"selection_id": selected, "pin": fixturePIN, "idempotency_key": "fixture-connect-pin", "expected_state_revision": 22,
	})
	selection["observation_id"] = firstRow(t, partners("discovered"), "partners", "observation_id")
	selection["idempotency_key"], selection["expected_state_revision"] = "fixture-select-2", 23
	selected = recorder.mutation(t, "select again", "select", selection)
	recorder.mutation(t, "connect", "connect", map[string]any{"selection_id": selected, "idempotency_key": "fixture-connect", "expected_state_revision": 24})
	recorder.mutation(t, "open_pairing_window", "open_pairing_window", map[string]any{"duration_ns": 60000000000})
	recorder.mutation(t, "confirm", "confirm", map[string]any{"ski": fixtureSKI})
	recorder.mutation(t, "cancel", "cancel", map[string]any{"ski": fixtureSKI})
	recorder.mutation(t, "close_pairing_window", "close_pairing_window", map[string]any{})
	for index, method := range []string{"retry_trusted", "untrust"} {
		recorder.mutation(t, method, method, map[string]any{
			"partner_id": firstRow(t, partners("trusted"), "partners", "partner_id"), "idempotency_key": "fixture-" + method, "expected_state_revision": 29 + index,
		})
	}
}

func recordReads(t *testing.T, recorder *namespaceRecorder, caller string) {
	t.Helper()
	digest := func(data map[string]any, list string) any {
		row := data[list].([]any)[0].(map[string]any)
		if id, redacted := row["id"].(map[string]any); redacted {
			return id["digest"]
		}
		return row["id_digest"]
	}
	read := func(name, method string, input map[string]any) map[string]any {
		return recorder.method(t, name, caller, method, input)
	}
	read("runtime_status_get", "runtime_status_get", map[string]any{})
	service := digest(read("services_list", "services_list", map[string]any{}), "services")
	read("services_get", "services_get", map[string]any{"id_digest": service})
	session := digest(read("sessions_list", "sessions_list", map[string]any{}), "sessions")
	read("sessions_get", "sessions_get", map[string]any{"id_digest": session})
	read("topology_get", "topology_get", map[string]any{})
	read("pairing_status_get", "pairing_status_get", map[string]any{})
	captured := read("snapshot_capture", "snapshot_capture", map[string]any{})
	evidence := map[string]any{"evidence_ref": captured["evidence_refs"].(map[string]any)["runtime_status_ref"]}
	read("runtime_status_get evidence", "runtime_status_get", evidence)
	drop := map[string]any{"snapshot_ref": captured["snapshot_ref"]}
	read("snapshot_drop", "snapshot_drop", drop)
	read("snapshot_drop repeated", "snapshot_drop", drop)
	read("runtime_status_get after drop", "runtime_status_get", evidence)
}

func namespaceReplies(t *testing.T) []byte {
	t.Helper()
	recorder := &namespaceRecorder{consoleWorld: newKeyedConsoleWorld(t, string(PrimaryInstance))}
	at, binding := recorder.clock.read(), rawBinding()
	recorder.runtime.snapshot = topologySnapshot(t, at)
	recorder.runtime.sourceNotice(remoteValue(fixtureSKI, at))
	recorder.instance.mu.Lock()
	recorder.instance.runtime = &rawRuntime{
		pairingRuntime: recorder.runtime, features: rawFeatures(t, at),
		data:    eebusraw.FeatureDataGetDataV1{Results: []eebusraw.ReadObservationV1{rawObservation(t, rawReadTarget(), binding, "48.5", at)}, Complete: true},
		outcome: eebusruntime.RawMutationOutcomeV1{Mutation: rawMutation(t, at), Runtime: &binding},
	}
	recorder.instance.mu.Unlock()
	for _, member := range []string{"remotes", "sources", "pairing_status"} {
		body, err := recorder.session.reader(member)(context.Background())
		recorder.keep(member, "ordinary", member, nil, body, err)
	}
	recordAdministration(t, recorder)
	for _, caller := range []string{"ordinary", "operator"} {
		recordReads(t, recorder, caller)
		for _, command := range rawCommandSpecs {
			input := map[string]any{}
			if err := json.Unmarshal(rawRequest(t, command.method), &input); err != nil {
				t.Fatal(err)
			}
			recorder.method(t, command.method, caller, command.method, input)
		}
	}
	recorder.instance.mu.Lock()
	recorder.instance.admin, recorder.instance.degraded = nil, degradedListenerUnavailable
	recorder.instance.mu.Unlock()
	recorder.method(t, "status read-only", "ordinary", "status", map[string]any{})
	recorder.method(t, "partners read-only", "ordinary", "partners", map[string]any{"view": "trusted"})
	covered := map[string]bool{}
	for _, reply := range recorder.replies {
		covered[string(reply.Member.Local)] = true
	}
	for method := range recorder.session.methods {
		if !covered[method] {
			t.Fatalf("method %s has no recorded reply", method)
		}
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(recorder.replies); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func TestOperatorNamespaceFixture(t *testing.T) {
	recorded, err := os.ReadFile(filepath.Join("testdata", "operator_namespace.json"))
	if err != nil {
		t.Fatal(err)
	}
	replies := namespaceReplies(t)
	assertNoSecret(t, string(replies), fixturePIN)
	got, want := strings.Split(string(replies), "\n"), strings.Split(string(recorded), "\n")
	for index := range min(len(got), len(want)) {
		if got[index] != want[index] {
			t.Fatalf("line %d = %s; recorded %s", index+1, got[index], want[index])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("replies have %d lines; recorded %d", len(got), len(want))
	}
}

func runtimeOutcomes(t *testing.T, path, function string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]bool{}
	for _, declaration := range file.Decls {
		if found, ok := declaration.(*ast.FuncDecl); ok && found.Name.Name == function {
			ast.Inspect(found, func(node ast.Node) bool {
				if clause, ok := node.(*ast.CaseClause); ok && len(outcomes) == 0 {
					for _, expression := range clause.List {
						literal, ok := expression.(*ast.BasicLit)
						if !ok {
							t.Fatalf("%s lists an outcome that is not a literal", function)
						}
						value, err := strconv.Unquote(literal.Value)
						if err != nil {
							t.Fatal(err)
						}
						outcomes[value] = true
					}
				}
				return true
			})
		}
	}
	if len(outcomes) == 0 {
		t.Fatalf("%s in %s lists no outcome", function, path)
	}
	return outcomes
}

func TestOperatorNamespaceFixtureOutcomesAreDefinedByTheRuntime(t *testing.T) {
	actions := runtimeOutcomes(t, filepath.Join("..", "admin_v1_validation.go"), "validOperatorAdminV1ActionOutcome")
	mutations := runtimeOutcomes(t, filepath.Join("..", "internal", "eebusfacade", "operator_admin_v1.go"), "mapOperatorAdminV1CoordinatorOutcome")
	mutations["pairing_closed"] = true
	recorded, err := os.ReadFile(filepath.Join("testdata", "operator_namespace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture any
	if err := json.Unmarshal(recorded, &fixture); err != nil {
		t.Fatal(err)
	}
	actionCount, mutationCount := 0, 0
	var walk func(parent string, value any)
	walk = func(parent string, value any) {
		switch node := value.(type) {
		case []any:
			for _, child := range node {
				walk(parent, child)
			}
		case map[string]any:
			for key, child := range node {
				if key == "outcome" {
					allowed := mutations
					if parent == "active_action" {
						allowed, actionCount = actions, actionCount+1
					} else {
						mutationCount++
					}
					if outcome, ok := child.(string); !ok || !allowed[outcome] {
						t.Errorf("%s outcome %v is not one the runtime defines", parent, child)
					}
				}
				walk(key, child)
			}
		}
	}
	walk("", fixture)
	if actionCount == 0 || mutationCount == 0 {
		t.Fatalf("fixture holds %d action and %d mutation outcomes", actionCount, mutationCount)
	}
}

package driver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

const fixtureSKI = "0123456789abcdef0123456789abcdef01234567"

type consoleClock struct {
	mu  sync.Mutex
	now time.Time
}

func (clock *consoleClock) read() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *consoleClock) advance(delta time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(delta)
}

type countingReader struct {
	mu   sync.Mutex
	next uint64
}

func (reader *countingReader) Read(target []byte) (int, error) {
	reader.mu.Lock()
	defer reader.mu.Unlock()
	for index := range target {
		reader.next = reader.next*6364136223846793005 + 1442695040888963407
		target[index] = byte(reader.next >> 56)
	}
	return len(target), nil
}

type auditLog struct {
	mu     sync.Mutex
	events []operatorAuditEvent
}

func (log *auditLog) record(event operatorAuditEvent) {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.events = append(log.events, event)
}

func (log *auditLog) take() []operatorAuditEvent {
	log.mu.Lock()
	defer log.mu.Unlock()
	events := log.events
	log.events = nil
	return events
}

type consoleAdmin struct {
	mu             sync.Mutex
	snapshot       eebusruntime.AdminSnapshotV1
	failure        *eebusruntime.AdminErrorV1
	connectFailure *eebusruntime.AdminErrorV1
	action         *eebusruntime.ActiveActionV1
	connectStarted chan struct{}
	connectRelease chan struct{}
	connectPanic   string
	views          []eebusruntime.AdminViewV1
	opened         []eebusruntime.OpenPairingWindowRequestV1
	closed         []eebusruntime.ClosePairingWindowRequestV1
	selected       []eebusruntime.SelectRequestV1
	connected      []eebusruntime.ConnectRequestV1
	pins           []string
	confirmed      []eebusruntime.ConfirmRequestV1
	cancelled      []eebusruntime.CancelRequestV1
	retried        []eebusruntime.RetryTrustedRequestV1
	untrusted      []eebusruntime.UntrustRequestV1
}

func (admin *consoleAdmin) Snapshot(_ context.Context, request eebusruntime.AdminSnapshotRequestV1) (eebusruntime.AdminSnapshotV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.views = append(admin.views, request.View)
	if admin.failure != nil {
		return eebusruntime.AdminSnapshotV1{}, admin.failure
	}
	snapshot := admin.snapshot
	snapshot.ActiveAction = admin.action
	if admin.action != nil && admin.action.State == "terminal" {
		admin.action = nil
	}
	return snapshot, nil
}

func (admin *consoleAdmin) advance(precondition eebusruntime.MutationPreconditionV1, outcome eebusruntime.AdminOutcomeV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	if precondition.ExpectedStateRevision != admin.snapshot.StateRevision {
		return eebusruntime.AdminMutationResultV1{}, &eebusruntime.AdminErrorV1{Code: eebusruntime.AdminErrorCodeV1StateConflict}
	}
	admin.snapshot.StateRevision++
	return eebusruntime.AdminMutationResultV1{StateRevision: admin.snapshot.StateRevision, Outcome: outcome}, nil
}

func (admin *consoleAdmin) OpenPairingWindow(_ context.Context, request eebusruntime.OpenPairingWindowRequestV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.opened = append(admin.opened, request)
	return admin.advance(request.MutationPreconditionV1, "open_empty")
}

func (admin *consoleAdmin) ClosePairingWindow(_ context.Context, request eebusruntime.ClosePairingWindowRequestV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.closed = append(admin.closed, request)
	return admin.advance(request.MutationPreconditionV1, "pairing_closed")
}

func (admin *consoleAdmin) Select(_ context.Context, request eebusruntime.SelectRequestV1) (eebusruntime.AdminSelectionResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.selected = append(admin.selected, request)
	result, failure := admin.advance(request.MutationPreconditionV1, "candidate_selected")
	return eebusruntime.AdminSelectionResultV1{
		AdminMutationResultV1: result, Selection: opaqueHandle[eebusruntime.SelectionHandleV1](handleByte(request.Observation) + 100),
	}, failure
}

func (admin *consoleAdmin) Connect(_ context.Context, request eebusruntime.ConnectRequestV1) (eebusruntime.ConnectResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	admin.connected = append(admin.connected, request)
	admin.pins = append(admin.pins, string(request.PIN))
	started, release, failure, message := admin.connectStarted, admin.connectRelease, admin.connectFailure, admin.connectPanic
	admin.mu.Unlock()
	if started != nil {
		close(started)
		<-release
	}
	if message != "" {
		panic(message)
	}
	if failure != nil {
		return eebusruntime.ConnectResultV1{}, failure
	}
	admin.mu.Lock()
	defer admin.mu.Unlock()
	result, conflict := admin.advance(request.MutationPreconditionV1, "connection_started")
	return eebusruntime.ConnectResultV1{AdminMutationResultV1: result, ActionID: "action-1"}, conflict
}

func (admin *consoleAdmin) Confirm(_ context.Context, request eebusruntime.ConfirmRequestV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.confirmed = append(admin.confirmed, request)
	return admin.advance(request.MutationPreconditionV1, "trusted")
}

func (admin *consoleAdmin) Cancel(_ context.Context, request eebusruntime.CancelRequestV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.cancelled = append(admin.cancelled, request)
	return admin.advance(request.MutationPreconditionV1, "cancelled")
}

func (admin *consoleAdmin) RetryTrusted(_ context.Context, request eebusruntime.RetryTrustedRequestV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.retried = append(admin.retried, request)
	return admin.advance(request.MutationPreconditionV1, "retry_requested")
}

func (admin *consoleAdmin) Untrust(_ context.Context, request eebusruntime.UntrustRequestV1) (eebusruntime.AdminMutationResultV1, *eebusruntime.AdminErrorV1) {
	admin.mu.Lock()
	defer admin.mu.Unlock()
	admin.untrusted = append(admin.untrusted, request)
	return admin.advance(request.MutationPreconditionV1, "revoked")
}

func opaqueHandle[T any](marker byte) T {
	token := [32]byte{marker}
	return *(*T)(unsafe.Pointer(&token))
}

func handleByte[T any](handle T) byte { return *(*byte)(unsafe.Pointer(&handle)) }

type consoleWorld struct {
	*pairingWorld
	admin *consoleAdmin
	clock *consoleClock
	audit *auditLog
}

func consoleSnapshot(at time.Time) eebusruntime.AdminSnapshotV1 {
	return eebusruntime.AdminSnapshotV1{
		StateRevision: 21, CapturedAt: at, Status: "OPEN_EMPTY", Window: "open", WindowDeadline: at.Add(time.Minute),
		Register: "advertised", Listener: "listening", Discovery: "browsing",
		TrustedCount: 1, ConnectedCount: 1, DiscoveredCount: 2, CandidateCount: 1,
		Trusted: []eebusruntime.TrustedPartnerV1{{
			Partner: opaqueHandle[eebusruntime.PartnerHandleV1](1), SKI: fixtureSKI, SHIPID: "ship-1", TrustState: "durably_trusted", LastSeen: at,
		}},
		Connected: []eebusruntime.ConnectedPartnerV1{{
			SKI: fixtureSKI, SHIPID: "ship-1", Endpoint: "192.0.2.10:4712", TrustState: "durably_trusted", ConnectionState: "connected", LastSeen: at,
		}},
		Discovered: []eebusruntime.DiscoveredPartnerV1{
			{Observation: opaqueHandle[eebusruntime.ObservationHandleV1](11), SKI: fixtureSKI, Endpoint: "192.0.2.10:4712", ObservationRevision: 3, Brand: "Example", Type: "HeatingSystem", Model: "Example family", LastSeen: at},
			{Observation: opaqueHandle[eebusruntime.ObservationHandleV1](12), SKI: fixtureSKI, Endpoint: "192.0.2.11:4712", ObservationRevision: 4, Brand: "Example", Type: "HeatingSystem", Model: "Example family", LastSeen: at},
		},
		Candidates: []eebusruntime.CandidateV1{{
			Candidate: opaqueHandle[eebusruntime.CandidateHandleV1](31), SKI: fixtureSKI, State: "tls_bound", ExpiresAt: at.Add(time.Minute),
		}},
	}
}

func newConsoleWorld(t *testing.T) *consoleWorld {
	t.Helper()
	return newKeyedConsoleWorld(t, "heating.east")
}

func newKeyedConsoleWorld(t *testing.T, key string) *consoleWorld {
	t.Helper()
	world := &consoleWorld{pairingWorld: newPairingWorld(t, key), clock: &consoleClock{now: rawFixtureTime()}, audit: &auditLog{}}
	world.admin = &consoleAdmin{snapshot: consoleSnapshot(world.clock.read())}
	entropy := &countingReader{}
	console, err := newOperatorConsole(world.clock.read, entropy, world.audit.record)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := newNativeReads(world.clock.read, entropy, nativeReadTimeout)
	if err != nil {
		t.Fatal(err)
	}
	world.instance.mu.Lock()
	defer world.instance.mu.Unlock()
	world.instance.admin, world.instance.console, world.instance.reads = world.admin, console, reads
	return world
}

type operatorReply struct {
	Contract      string          `json:"contract"`
	RequestID     string          `json:"request_id"`
	StateRevision uint64          `json:"state_revision"`
	Data          json.RawMessage `json:"data"`
	Error         *struct {
		Code string `json:"code"`
	} `json:"error"`
	body string
}

func (reply operatorReply) code() string {
	if reply.Error == nil {
		return ""
	}
	return reply.Error.Code
}

func (world *consoleWorld) operator(t *testing.T, method string, input any) operatorReply {
	t.Helper()
	raw, ok := input.(string)
	if !ok {
		raw = string(encodeJSON(t, input))
	}
	body, err := world.invoke(context.Background(), method, []byte(raw))
	reply := operatorReply{body: string(body)}
	if decodeErr := json.Unmarshal(body, &reply); decodeErr != nil {
		t.Fatalf("%s reply = %q, %v: %v", method, body, err, decodeErr)
	}
	if reply.Contract != operatorAdminContract || reply.RequestID == "" {
		t.Fatalf("%s envelope = %s", method, body)
	}
	if (err == nil) != (reply.Error == nil) || err != nil && err.Error() != reply.code() {
		t.Fatalf("%s call error = %v; envelope = %s", method, err, body)
	}
	return reply
}

func (world *consoleWorld) partners(t *testing.T, view string) []operatorPartnerRow {
	t.Helper()
	reply := world.operator(t, "partners", map[string]string{"view": view})
	data := operatorPartners{}
	if err := json.Unmarshal(reply.Data, &data); err != nil || reply.Error != nil {
		t.Fatalf("%s partners = %s: %v", view, reply.body, err)
	}
	return data.Partners
}

func TestStatusReportsTheAdministrationState(t *testing.T) {
	world := newConsoleWorld(t)
	outcome := eebusruntime.AdminOutcomeV1("pin_required")
	expiry := world.clock.read().Add(time.Minute)
	world.admin.action = &eebusruntime.ActiveActionV1{ActionID: "action-42", Kind: "connect", State: "terminal", Outcome: &outcome, Retryable: true, Expiry: expiry}
	reply := world.operator(t, "status", `{}`)
	status := operatorStatus{}
	if err := json.Unmarshal(reply.Data, &status); err != nil {
		t.Fatal(err)
	}
	want := operatorStatus{
		Readiness: operatorReadiness{Process: processReady, EEBus: readinessReady}, Status: "OPEN_EMPTY", Window: "open",
		WindowDeadline: world.clock.read().Add(time.Minute), Register: "advertised", Listener: "listening", Discovery: "browsing",
		TrustedCount: 1, ConnectedCount: 1, DiscoveredCount: 2, CandidateCount: 1,
	}
	action := status.ActiveAction
	status.ActiveAction = nil
	if reply.StateRevision != 21 || status != want {
		t.Fatalf("status = %+v revision %d; want %+v", status, reply.StateRevision, want)
	}
	if action == nil || *action != (operatorActiveAction{ActionID: "action-42", Kind: "connect", State: "terminal", Outcome: "pin_required", Retryable: true, ExpiresAt: expiry}) {
		t.Fatalf("active action = %+v", action)
	}
	if strings.Contains(reply.body, "remote_ski") {
		t.Fatalf("status names a partner: %s", reply.body)
	}
	for _, input := range []string{`{"view":"trusted"}`, `[]`, `{} {}`, `{"padding":"` + strings.Repeat("x", maximumOperatorInputBytes) + `"}`} {
		if code := world.operator(t, "status", input).code(); code != "invalid_request" {
			t.Fatalf("status with input %.40q = %q", input, code)
		}
	}
}

func TestStatusReturnsATerminalActionThatAnotherReadAcknowledged(t *testing.T) {
	terminal := func(world *consoleWorld) *eebusruntime.ActiveActionV1 {
		outcome := eebusruntime.AdminOutcomeV1("connection_completed")
		return &eebusruntime.ActiveActionV1{ActionID: "action-7", Kind: "connect", State: "terminal", Outcome: &outcome, Expiry: world.clock.read().Add(time.Minute)}
	}
	shown := func(t *testing.T, world *consoleWorld) bool {
		t.Helper()
		return strings.Contains(world.operator(t, "status", `{}`).body, `"action_id":"action-7"`)
	}
	for name, acknowledge := range map[string]func(*testing.T, *consoleWorld){
		"member read":   func(t *testing.T, world *consoleWorld) { world.read(t, "pairing_status") },
		"partners view": func(t *testing.T, world *consoleWorld) { world.partners(t, "connected") },
	} {
		t.Run(name, func(t *testing.T) {
			world := newConsoleWorld(t)
			world.admin.action = terminal(world)
			acknowledge(t, world)
			if world.admin.action != nil {
				t.Fatal("the read did not reach the administration snapshot")
			}
			if !shown(t, world) || shown(t, world) {
				t.Fatal("the terminal action was not returned exactly once")
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		world := newConsoleWorld(t)
		world.admin.action = terminal(world)
		world.read(t, "pairing_status")
		world.clock.advance(time.Minute)
		if shown(t, world) {
			t.Fatal("an expired action was returned")
		}
	})
	t.Run("window closed", func(t *testing.T) {
		world := newConsoleWorld(t)
		world.admin.action = terminal(world)
		world.read(t, "pairing_status")
		world.call(t, "close_pairing_window", map[string]any{})
		if shown(t, world) {
			t.Fatal("the action outlived the closed window")
		}
	})
}

func TestReadinessFollowsTheInstance(t *testing.T) {
	endpoint := newOperatorEndpoint()
	endpoint.update(false, true)
	for _, test := range []struct {
		name     string
		enabled  bool
		started  bool
		degraded degradedReason
		endpoint *operatorEndpoint
		want     operatorReadiness
	}{
		{"disabled", false, true, "", nil, operatorReadiness{processReady, readinessDisabled, ""}},
		{"starting", true, false, "", nil, operatorReadiness{processReady, readinessStarting, ""}},
		{"ready", true, true, "", newOperatorEndpoint(), operatorReadiness{processReady, readinessReady, ""}},
		{"start failed", true, false, degradedListenerUnavailable, nil, operatorReadiness{processReady, readinessDegraded, degradedListenerUnavailable}},
		{"no operator socket", true, true, "", endpoint, operatorReadiness{processReady, readinessDegraded, degradedAdminBoundaryUnavailable}},
	} {
		t.Run(test.name, func(t *testing.T) {
			instance := &peerInstance{config: eebusruntime.Config{Enabled: test.enabled}, started: test.started, degraded: test.degraded, endpoint: test.endpoint}
			if got := instance.readiness(); got != test.want {
				t.Fatalf("readiness = %+v; want %+v", got, test.want)
			}
		})
	}
}

func TestPartnersListsEachView(t *testing.T) {
	world := newConsoleWorld(t)
	at := world.clock.read()
	trusted, connected := world.partners(t, "trusted"), world.partners(t, "connected")
	discovered, candidate := world.partners(t, "discovered"), world.partners(t, "candidate")
	if len(trusted) != 1 || len(connected) != 1 || len(discovered) != 2 || len(candidate) != 1 {
		t.Fatalf("rows = %d %d %d %d", len(trusted), len(connected), len(discovered), len(candidate))
	}
	ids := []string{trusted[0].PartnerID, connected[0].PartnerID, discovered[0].ObservationID, discovered[1].ObservationID}
	for index, id := range ids {
		if !canonicalToken(id) || slices.Contains(ids[:index], id) {
			t.Fatalf("ids = %q", ids)
		}
	}
	trusted[0].PartnerID, connected[0].PartnerID, discovered[0].ObservationID, discovered[1].ObservationID = "", "", "", ""
	wants := [][]operatorPartnerRow{
		{{View: "trusted", RemoteSKI: fixtureSKI, RemoteSHIPID: "ship-1", TrustState: "durably_trusted", LastSeen: at}},
		{{View: "connected", RemoteSKI: fixtureSKI, RemoteSHIPID: "ship-1", Endpoint: "192.0.2.10:4712", TrustState: "durably_trusted", ConnectionState: "connected", LastSeen: at}},
		{
			{View: "discovered", RemoteSKI: fixtureSKI, Brand: "Example", DeviceType: "HeatingSystem", Model: "Example family", Endpoint: "192.0.2.10:4712", LastSeen: at, ObservationRevision: 3},
			{View: "discovered", RemoteSKI: fixtureSKI, Brand: "Example", DeviceType: "HeatingSystem", Model: "Example family", Endpoint: "192.0.2.11:4712", LastSeen: at, ObservationRevision: 4},
		},
		{{View: "candidate", RemoteSKI: fixtureSKI, CandidateState: "tls_bound", CandidateExpiresAt: at.Add(time.Minute)}},
	}
	for index, got := range [][]operatorPartnerRow{trusted, connected, discovered, candidate} {
		if !slices.Equal(got, wants[index]) {
			t.Fatalf("view %d = %+v; want %+v", index, got, wants[index])
		}
	}
	if again := world.partners(t, "discovered"); again[0].ObservationID != ids[2] || again[1].ObservationID != ids[3] {
		t.Fatalf("a second listing changed the ids: %+v", again)
	}
	for _, input := range []string{``, `{}`, `{"view":"other"}`, `{"view":"trusted","extra":1}`} {
		if code := world.operator(t, "partners", input).code(); code != "invalid_request" {
			t.Fatalf("partners with input %q = %q", input, code)
		}
	}
}

func TestPartnersFailsWithoutPartialRows(t *testing.T) {
	world := newConsoleWorld(t)
	template := world.admin.snapshot.Discovered[0]
	world.admin.snapshot.Discovered = nil
	for index := range maximumCapabilitiesPerKind + 1 {
		template.ObservationRevision = uint64(index + 1)
		world.admin.snapshot.Discovered = append(world.admin.snapshot.Discovered, template)
	}
	reply := world.operator(t, "partners", `{"view":"discovered"}`)
	if reply.code() != "admin_boundary_unavailable" || string(reply.Data) != "null" {
		t.Fatalf("listing above the capacity = %s", reply.body)
	}
	world.admin.snapshot.Discovered = world.admin.snapshot.Discovered[:maximumCapabilitiesPerKind]
	world.admin.snapshot.StateRevision++
	if rows := world.partners(t, "discovered"); len(rows) != maximumCapabilitiesPerKind {
		t.Fatalf("listing at the capacity = %d rows", len(rows))
	}
	world.admin.snapshot.Candidates = append(world.admin.snapshot.Candidates, world.admin.snapshot.Candidates[0])
	if reply := world.operator(t, "partners", `{"view":"candidate"}`); reply.code() != "admin_boundary_unavailable" {
		t.Fatalf("two candidates = %s", reply.body)
	}
}

func TestAdministrationFailuresKeepTheirCode(t *testing.T) {
	world := newConsoleWorld(t)
	for code, want := range map[eebusruntime.AdminErrorCodeV1]string{
		eebusruntime.AdminErrorCodeV1StateConflict: "state_conflict",
		eebusruntime.AdminErrorCodeV1BackoffActive: "backoff_active",
		"fixture-private-detail":                   "unknown_state",
	} {
		world.admin.failure = &eebusruntime.AdminErrorV1{Code: code}
		for method, input := range map[string]string{"status": `{}`, "partners": `{"view":"trusted"}`} {
			reply := world.operator(t, method, input)
			if reply.code() != want || strings.Contains(reply.body, "private") {
				t.Fatalf("%s after %s = %s", method, code, reply.body)
			}
		}
	}
	if code := adminFailureCode(errors.New("fixture-private-detail")); code != "admin_boundary_unavailable" {
		t.Fatalf("untyped failure = %q", code)
	}
}

func TestAdministrationWithoutAnOperatorRuntime(t *testing.T) {
	world := newConsoleWorld(t)
	world.instance.admin = nil
	reply := world.operator(t, "status", `{}`)
	status := operatorStatus{}
	if err := json.Unmarshal(reply.Data, &status); err != nil || reply.code() != "admin_boundary_unavailable" || status.Readiness.EEBus != readinessReady {
		t.Fatalf("status = %s", reply.body)
	}
	for method, input := range map[string]string{"partners": `{"view":"trusted"}`, "spine": `{"partner_id":"x","request":"root"}`} {
		if reply := world.operator(t, method, input); reply.code() != "admin_boundary_unavailable" || string(reply.Data) != "null" {
			t.Fatalf("%s = %s", method, reply.body)
		}
	}
	for _, method := range []string{"open_pairing_window", "close_pairing_window", "select", "connect", "confirm", "cancel", "retry_trusted", "untrust"} {
		body, err := world.invoke(context.Background(), method, []byte(`{"ski":"`+fixtureSKI+`"}`))
		if err == nil || err.Error() != "admin_boundary_unavailable" || string(body) != `{"code":"admin_boundary_unavailable"}` {
			t.Fatalf("%s = %s, %v", method, body, err)
		}
	}
}

package driver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

const localFixtureSKI = "4444444444444444444444444444444444444444"

func remoteValue(ski string, at time.Time) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceValue, SKI: ski, Generation: 4, Value: "48.5", ObservedAt: at}
}

func validSnapshot(t *testing.T, draft eebusruntime.SnapshotV1) eebusruntime.SnapshotV1 {
	t.Helper()
	draft.Meta.DataHash = ""
	snapshot, err := eebusruntime.NewSnapshotV1(draft)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func snapshotMeta(t *testing.T, at time.Time) eebusruntime.SnapshotMetaV1 {
	t.Helper()
	id, err := eebusraw.RedactID(eebusraw.IDKindPeer, "fixture-runtime")
	if err != nil {
		t.Fatal(err)
	}
	return eebusruntime.SnapshotMetaV1{
		Contract: eebusruntime.SnapshotContractV1, Runtime: id, LocalSKI: localFixtureSKI,
		MaskTier: eebusraw.MaskTierRaw, CapturedAt: at.Add(time.Second), DataTimestamp: at,
	}
}

func pairedSnapshot(t *testing.T, ski string, at time.Time) eebusruntime.SnapshotV1 {
	t.Helper()
	draft := remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	draft.Meta = snapshotMeta(t, at)
	draft.Status = eebusruntime.RuntimeObservationV1{State: eebusruntime.ObservedRuntimeStateV1Ready}
	draft.Services[0].Kind = eebusruntime.ServiceKindV1Remote
	draft.Sessions[0].ID, draft.Sessions[0].Since = "fixture-session", at
	draft.Pairing[0].Since = at
	return validSnapshot(t, draft)
}

func topologySnapshot(t *testing.T, at time.Time) eebusruntime.SnapshotV1 {
	t.Helper()
	draft := pairedSnapshot(t, fixtureSKI, at)
	ship, name, identifier, description, available := "fixture-ship", "fixture name", "fixture-identifier", "fixture device", true
	draft.Services[0].SHIPID, draft.Services[0].Name, draft.Services[0].Identifier = &ship, &name, &identifier
	draft.Devices = []eebusruntime.DeviceV1{{SKI: fixtureSKI, SHIPID: &ship, Address: "device-1", Type: "HeatingSystem", Description: &description}}
	for _, entity := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		draft.Entities = append(draft.Entities, eebusruntime.EntityV1{DeviceAddress: "device-1", EntityAddress: "device-1:" + entity, Type: "Zone"})
	}
	draft.Features = []eebusruntime.FeatureV1{
		{DeviceAddress: "device-1", EntityAddress: "device-1:a", FeatureAddress: "device-1:a:1", Type: "Measurement", Role: "server"},
		{DeviceAddress: "device-1", EntityAddress: "device-1:a", FeatureAddress: "device-1:a:2", Type: "Setpoint", Role: "server"},
	}
	draft.UseCases = []eebusruntime.UseCaseV1{{ContextAddress: "device-1:a:1", Name: "fixtureUseCase", Actor: "fixtureActor", Availability: &available}}
	return validSnapshot(t, draft)
}

type readReply struct {
	Meta struct {
		Tool          string            `json:"tool"`
		Scope         string            `json:"scope"`
		MaskTier      string            `json:"mask_tier"`
		AuthScope     string            `json:"auth_scope"`
		Mode          string            `json:"mode"`
		DataTimestamp string            `json:"data_timestamp"`
		DataHash      string            `json:"data_hash"`
		Runtime       readRuntimeStatus `json:"runtime"`
	} `json:"meta"`
	Data  json.RawMessage `json:"data"`
	Error *readError      `json:"error"`
	body  string
}

func (world *consoleWorld) nativeRead(ctx context.Context, t *testing.T, method string, input any) readReply {
	t.Helper()
	raw, ok := input.(string)
	if !ok {
		raw = string(encodeJSON(t, input))
	}
	body, err := world.invoke(ctx, method, []byte(raw))
	reply := readReply{body: string(body)}
	if decodeErr := json.Unmarshal(body, &reply); decodeErr != nil {
		t.Fatalf("%s = %q, %v: %v", method, body, err, decodeErr)
	}
	if (err == nil) != (reply.Error == nil) || err != nil && err.Error() != reply.Error.Code {
		t.Fatalf("%s call error %v envelope %s", method, err, body)
	}
	tier, scope := "redacted", "eebus.public.read"
	if operatorCaller(ctx) {
		tier, scope = "raw", "eebus.raw.read"
	}
	if reply.Meta.Tool != "eebus_v1_"+method || reply.Meta.MaskTier != tier || reply.Meta.AuthScope != scope || !strings.HasPrefix(reply.Meta.DataHash, "sha256:") {
		t.Fatalf("%s meta = %s", method, body)
	}
	return reply
}

func decodeData[T any](t *testing.T, reply readReply) T {
	t.Helper()
	var data T
	if err := json.Unmarshal(reply.Data, &data); err != nil || reply.Error != nil {
		t.Fatalf("reply = %s: %v", reply.body, err)
	}
	return data
}

func assertReadError(t *testing.T, reply readReply, mode, code string) {
	t.Helper()
	if reply.Error == nil || reply.Error.Code != code || reply.Meta.Mode != mode || string(reply.Data) != "null" || *reply.Error != *publicReadError(code) {
		t.Fatalf("reply = %s; want %s %s", reply.body, mode, code)
	}
}

func newReadWorld(t *testing.T) *consoleWorld {
	t.Helper()
	world := newConsoleWorld(t)
	world.runtime.snapshot = topologySnapshot(t, world.clock.read())
	return world
}

func listedDigest(t *testing.T, ctx context.Context, world *consoleWorld, kind string) string {
	t.Helper()
	rows := decodeData[map[string][]struct {
		IDDigest string              `json:"id_digest"`
		ID       eebusraw.RedactedID `json:"-"`
		Raw      json.RawMessage     `json:"id"`
	}](t, world.nativeRead(ctx, t, kind+"_list", ``))[kind]
	if len(rows) != 1 {
		t.Fatalf("%s rows = %d", kind, len(rows))
	}
	if rows[0].IDDigest != "" {
		return rows[0].IDDigest
	}
	id := eebusraw.RedactedID{}
	if err := json.Unmarshal(rows[0].Raw, &id); err != nil {
		t.Fatal(err)
	}
	return id.Digest
}

var fixtureIdentities = []string{
	fixtureSKI, localFixtureSKI, "fixture-ship", "fixture name", "fixture-identifier", "fixture device", "fixture-session", "device-1",
}

func TestNativeReadsAreRedactedForOrdinaryCallersAndRawForTheOwner(t *testing.T) {
	world := newReadWorld(t)
	for _, caller := range []struct {
		name string
		ctx  context.Context
	}{{"ordinary", context.Background()}, {"owner", ownerContext()}} {
		t.Run(caller.name, func(t *testing.T) {
			digests := map[string]string{"services_get": listedDigest(t, caller.ctx, world, "services"), "sessions_get": listedDigest(t, caller.ctx, world, "sessions")}
			output := ""
			for _, spec := range nativeReadSpecs {
				if spec.method == "snapshot_drop" {
					continue
				}
				input := map[string]string{}
				if digest := digests[spec.method]; digest != "" {
					input["id_digest"] = digest
				}
				reply := world.nativeRead(caller.ctx, t, spec.method, input)
				if reply.Error != nil || string(reply.Data) == "null" || reply.Meta.Mode != "live" || reply.Meta.Scope != spec.scope || reply.Meta.Runtime.State != "ready" {
					t.Fatalf("%s = %s", spec.method, reply.body)
				}
				if again := world.nativeRead(caller.ctx, t, spec.method, input); again.Meta.DataHash != reply.Meta.DataHash {
					t.Fatalf("%s hash changed between equal reads", spec.method)
				}
				output += reply.body
			}
			for _, identity := range fixtureIdentities {
				if strings.Contains(output, identity) != operatorCaller(caller.ctx) {
					t.Fatalf("%s output and %q disagree with the caller", caller.name, identity)
				}
			}
		})
	}
	public := world.nativeRead(context.Background(), t, "topology_get", ``)
	owner := world.nativeRead(ownerContext(), t, "topology_get", ``)
	raw := decodeData[rawTopology](t, owner)
	source := world.runtime.snapshot
	if len(raw.Devices) != 1 || !reflect.DeepEqual(raw.Entities, source.Entities) || !reflect.DeepEqual(raw.Features, source.Features) || len(raw.UseCases) != 1 || public.Meta.DataHash == owner.Meta.DataHash {
		t.Fatalf("raw topology = %s", owner.body)
	}
	if devices := decodeData[redactedTopology](t, public).Devices; len(devices) != 1 || len(devices[0].Entities) != 9 {
		t.Fatalf("redacted topology = %s", public.body)
	}
}

func TestSnapshotCaptureServesEvidenceUntilItIsDropped(t *testing.T) {
	for _, ctx := range []context.Context{context.Background(), ownerContext()} {
		world := newReadWorld(t)
		services, sessions := listedDigest(t, ctx, world, "services"), listedDigest(t, ctx, world, "sessions")
		captured := decodeData[capturedRoot](t, world.nativeRead(ctx, t, "snapshot_capture", ``))
		if captured.ExpiresAt != readTimestamp(world.clock.read().Add(activeSnapshotLife)) || captured.SnapshotContentHash == "" {
			t.Fatalf("captured = %+v", captured)
		}
		refs := captured.EvidenceRefs
		evidence := map[string]map[string]string{
			"runtime_status_get": {"evidence_ref": refs.RuntimeStatusRef},
			"services_list":      {"evidence_ref": refs.ServicesListRef},
			"services_get":       {"evidence_ref": refs.ServicesGetRef, "id_digest": services},
			"sessions_list":      {"evidence_ref": refs.SessionsListRef},
			"sessions_get":       {"evidence_ref": refs.SessionsGetRef, "id_digest": sessions},
			"topology_get":       {"evidence_ref": refs.TopologyRef},
			"pairing_status_get": {"evidence_ref": refs.PairingStatusRef},
		}
		live := map[string]string{}
		for method, input := range evidence {
			selector := map[string]string{}
			if digest := input["id_digest"]; digest != "" {
				selector["id_digest"] = digest
			}
			live[method] = string(world.nativeRead(ctx, t, method, selector).Data)
		}
		world.runtime.snapshotErr = errors.New("runtime unavailable")
		for method, input := range evidence {
			if reply := world.nativeRead(ctx, t, method, input); reply.Meta.Mode != "evidence" || string(reply.Data) != live[method] {
				t.Fatalf("%s evidence = %s; live data %s", method, reply.body, live[method])
			}
		}
		other := ownerContext()
		if operatorCaller(ctx) {
			other = context.Background()
		}
		assertReadError(t, world.nativeRead(other, t, "topology_get", evidence["topology_get"]), "evidence", "permission_denied")
		assertReadError(t, world.nativeRead(ctx, t, "topology_get", evidence["services_list"]), "evidence", "permission_denied")
		assertReadError(t, world.nativeRead(other, t, "snapshot_drop", map[string]string{"snapshot_ref": captured.SnapshotRef}), "live", "permission_denied")
		drop := func(reference string) string {
			return decodeData[dropResult](t, world.nativeRead(ctx, t, "snapshot_drop", map[string]string{"snapshot_ref": reference})).Status
		}
		if got := []string{drop(refs.TopologyRef), drop(captured.SnapshotRef), drop(captured.SnapshotRef), drop(refs.TopologyRef)}; !slices.Equal(got, []string{"already_gone", "dropped", "already_gone", "already_gone"}) {
			t.Fatalf("drops = %v", got)
		}
		for method, input := range evidence {
			assertReadError(t, world.nativeRead(ctx, t, method, input), "evidence", "snapshot_gone")
		}
		world.clock.advance(droppedSnapshotLife)
		assertReadError(t, world.nativeRead(ctx, t, "topology_get", evidence["topology_get"]), "evidence", "not_found")
	}
}

func TestSnapshotStoreIsBoundedForEachCaller(t *testing.T) {
	world := newReadWorld(t)
	first := decodeData[capturedRoot](t, world.nativeRead(context.Background(), t, "snapshot_capture", ``))
	for range maximumActiveSnapshots - 1 {
		world.nativeRead(context.Background(), t, "snapshot_capture", ``)
	}
	assertReadError(t, world.nativeRead(context.Background(), t, "snapshot_capture", ``), "live", "quota_exceeded")
	if reply := world.nativeRead(ownerContext(), t, "snapshot_capture", ``); reply.Error != nil {
		t.Fatalf("ordinary captures used the owner quota: %s", reply.body)
	}
	world.clock.advance(activeSnapshotLife - time.Nanosecond)
	reference := map[string]string{"evidence_ref": first.EvidenceRefs.TopologyRef}
	if reply := world.nativeRead(context.Background(), t, "topology_get", reference); reply.Error != nil {
		t.Fatalf("evidence before its deadline = %s", reply.body)
	}
	world.clock.advance(time.Nanosecond)
	assertReadError(t, world.nativeRead(context.Background(), t, "topology_get", reference), "evidence", "snapshot_gone")
	reads := world.instance.reads
	for range maximumDroppedRoots + 4 {
		captured := decodeData[capturedRoot](t, world.nativeRead(context.Background(), t, "snapshot_capture", ``))
		world.nativeRead(context.Background(), t, "snapshot_drop", map[string]string{"snapshot_ref": captured.SnapshotRef})
	}
	reads.mu.Lock()
	dropped, active := reads.countLocked(publicReads(), true), reads.countLocked(publicReads(), false)
	reads.mu.Unlock()
	if dropped != maximumDroppedRoots || active != 0 {
		t.Fatalf("dropped roots = %d, active roots = %d", dropped, active)
	}
	reads.random = failingReader{}
	assertReadError(t, world.nativeRead(context.Background(), t, "snapshot_capture", ``), "live", "contract_violation")
	reads.random = &countingReader{next: 99}
	if reply := world.nativeRead(context.Background(), t, "snapshot_capture", ``); reply.Error != nil {
		t.Fatalf("a failed capture used the quota: %s", reply.body)
	}
}

func TestNativeReadsValidateTheirInput(t *testing.T) {
	world := newReadWorld(t)
	world.runtime.snapshotErr = errors.New("a refused request must not read the runtime")
	token := world.instance.console.requestID()
	for method, inputs := range map[string][]string{
		"runtime_status_get": {`{"tier":"raw"}`, `{"mask_tier":"raw"}`, `{"id_digest":"x"}`, `[]`, `{"evidence_ref":1}`, `{"evidence_ref":"` + token + `"}`, `{} {}`},
		"services_get":       {``, `{}`, `{"id_digest":"` + strings.Repeat("A", 42) + `B"}`, `{"id_digest":"sha256:` + strings.Repeat("A", 64) + `"}`},
		"sessions_get":       {`{"evidence_ref":"x"}`},
		"snapshot_capture":   {`{"evidence_ref":"x"}`},
		"snapshot_drop":      {``, `{"snapshot_ref":""}`, `{"snapshot_ref":"x","snapshot_ref":"y"}`},
	} {
		for _, input := range inputs {
			for _, ctx := range []context.Context{context.Background(), ownerContext()} {
				assertReadError(t, world.nativeRead(ctx, t, method, input), "live", "invalid_argument")
			}
		}
	}
}

func TestNativeReadsReportRuntimeFailures(t *testing.T) {
	world := newReadWorld(t)
	valid := world.runtime.snapshot
	absent := "sha256:" + strings.Repeat("a", 64)
	assertReadError(t, world.nativeRead(context.Background(), t, "services_get", map[string]string{"id_digest": absent}), "live", "not_found")
	assertReadError(t, world.nativeRead(ownerContext(), t, "sessions_get", map[string]string{"id_digest": absent}), "live", "not_found")
	for name, test := range map[string]struct {
		snapshot eebusruntime.SnapshotV1
		err      error
		code     string
	}{
		"unavailable":     {valid, errors.New("private backend detail"), "backend_unavailable"},
		"deadline":        {valid, context.DeadlineExceeded, "timeout"},
		"invalid":         {eebusruntime.SnapshotV1{}, nil, "contract_violation"},
		"above the bound": {eebusruntime.SnapshotV1{Services: make([]eebusruntime.ServiceV1, maximumCollectionSize+1)}, nil, "contract_violation"},
	} {
		t.Run(name, func(t *testing.T) {
			world.runtime.snapshot, world.runtime.snapshotErr = test.snapshot, test.err
			for _, ctx := range []context.Context{context.Background(), ownerContext()} {
				reply := world.nativeRead(ctx, t, "services_list", ``)
				assertReadError(t, reply, "live", test.code)
				if strings.Contains(reply.body, "private") {
					t.Fatalf("reply exposes the cause: %s", reply.body)
				}
			}
		})
	}
	world.runtime.snapshot, world.runtime.snapshotErr = valid, nil
	if _, err := newNativeReads(time.Now, failingReader{}, time.Second); err == nil {
		t.Fatal("reads without a pseudonym key were created")
	}
}

type blockedRuntime struct {
	*pairingRuntime
	mu      sync.Mutex
	blocked int
	entered chan struct{}
	release chan struct{}
}

func (runtime *blockedRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	runtime.mu.Lock()
	wait := runtime.blocked > 0
	if wait {
		runtime.blocked--
	}
	runtime.mu.Unlock()
	if wait {
		runtime.entered <- struct{}{}
		<-runtime.release
	}
	return runtime.pairingRuntime.Snapshot()
}

func TestBlockedOrdinaryReadsDoNotBlockTheOwner(t *testing.T) {
	world := newReadWorld(t)
	reads, err := newNativeReads(world.clock.read, &countingReader{}, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &blockedRuntime{pairingRuntime: world.runtime, blocked: maximumLiveWorkers, entered: make(chan struct{}, maximumLiveWorkers), release: make(chan struct{})}
	spec := nativeReadSpecs[0]
	results := make(chan readEnvelope, maximumLiveWorkers)
	for range maximumLiveWorkers {
		go func() { results <- reads.call(context.Background(), spec, nil, publicReads(), runtime) }()
	}
	for range maximumLiveWorkers {
		<-runtime.entered
	}
	for range maximumLiveWorkers {
		if envelope := <-results; envelope.Error == nil || envelope.Error.Code != "timeout" {
			t.Fatalf("blocked read = %+v", envelope)
		}
	}
	if envelope := reads.call(context.Background(), spec, nil, publicReads(), runtime); envelope.Error == nil || envelope.Error.Code != "timeout" {
		t.Fatalf("read above the worker bound = %+v", envelope)
	}
	reads.timeout = nativeReadTimeout
	if envelope := reads.call(context.Background(), spec, nil, ownerReads(), runtime); envelope.Error != nil {
		t.Fatalf("owner read = %+v", envelope.Error)
	}
	close(runtime.release)
	if envelope := reads.call(context.Background(), spec, nil, publicReads(), runtime); envelope.Error != nil {
		t.Fatalf("read after release = %+v", envelope.Error)
	}
}

func TestPseudonymsDependOnTheKeyAndTheDomain(t *testing.T) {
	world := newReadWorld(t)
	digests := func(entropy uint64) (string, string, string) {
		reads, err := newNativeReads(world.clock.read, &countingReader{next: entropy}, nativeReadTimeout)
		if err != nil {
			t.Fatal(err)
		}
		projection, code := reads.project(world.runtime, publicReads())
		if code != "" {
			t.Fatal(code)
		}
		redacted := projection.redacted
		return redacted.Services[0].ID.Digest, redacted.Sessions[0].Remote.Digest, redacted.Topology.Devices[0].ID.Digest
	}
	service, remote, device := digests(1)
	sameService, sameRemote, sameDevice := digests(1)
	otherService, otherRemote, otherDevice := digests(2)
	if service != sameService || remote != sameRemote || device != sameDevice {
		t.Fatal("equal keys gave different pseudonyms")
	}
	if service == otherService || remote == otherRemote || device == otherDevice {
		t.Fatal("another key gave an equal pseudonym")
	}
	stable, err := eebusruntime.BuildRedactedSnapshotV1(world.runtime.snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if service == stable.Services[0].ID.Digest || service == remote || remote == device {
		t.Fatal("a pseudonym can be linked to another identity")
	}
}

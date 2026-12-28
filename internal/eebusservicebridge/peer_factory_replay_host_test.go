package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	shipmodel "github.com/Project-Helianthus/helianthus-ship-go/model"
)

func openReplayHost(t *testing.T, ctx context.Context, factory *replayOwnerFactory, instances ...host.InstanceConfig) *host.Site {
	t.Helper()
	instances = append(instances,
		host.InstanceConfig{Kind: replayOwnerKind, Instance: "owner", Enabled: true},
		host.InstanceConfig{Kind: replayOwnerKind, Instance: "shadow", Enabled: true})

	site, err := host.Open(ctx, host.Config{
		InstallationKey: replayInstallation, BridgeID: replayBridge, StateDir: t.TempDir(), Instances: instances,
	}, eebusdriver.NewFactory(), factory)
	requireReplay(t, err)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		requireReplay(t, site.Close(closeCtx))
	})
	requireReplay(t, site.Start(ctx))
	requireReplay(t, site.WaitInitial(ctx))
	for _, instance := range instances {
		select {
		case failure := <-factory.failures:
			t.Fatal(failure)
		default:
		}
		status, err := site.Snapshot(life.Ref{Driver: instance.Kind, Instance: instance.Instance})
		requireReplay(t, err)
		if status.ObservedState != life.ObservedRunning {
			t.Fatalf("%s/%s state = %s (%s)", instance.Kind, instance.Instance, status.ObservedState, status.Reason)
		}
	}
	return site
}

func replayInstance(t *testing.T, root string, network replayNetwork, name string, peer *replayPeer) host.InstanceConfig {
	t.Helper()
	port := reserveReplayPortOn(t, network.address)
	options, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: root, Interface: network.interfaceName, ListenAddress: replayEndpoint(network.address, port),
		DiscoveryEnabled: true, PairingPolicy: eebusruntime.PairingPolicyClosed,
		Remotes: []eebusruntime.Remote{{SKI: peer.ski}},
	})
	requireReplay(t, err)
	return host.InstanceConfig{Kind: eebusdriver.Kind, Instance: semdriver.InstanceKey(name), Enabled: true, Options: options}
}

func replayNativeKey(instance semdriver.InstanceKey, name string, facet tree.Keyword) tree.Key {
	segment, err := tree.NativeSegment(semdriver.NamespaceID(eebusdriver.Kind), semdriver.MemberID(name))
	if err != nil {
		panic(err)
	}
	return tree.Key{
		Node:  tree.NodePath{Installation: replayInstallation, Driver: eebusdriver.Kind, Instance: instance},
		Facet: facet, Domain: tree.KeywordNative, Segment: segment,
	}
}

func replayPairingCall(ctx context.Context, site *host.Site, instance semdriver.InstanceKey, name string, data map[string]any) (err error) {
	cut, err := site.Cut(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cut.Close()) }()
	method := tree.MethodRef(replayNativeKey(instance, name, tree.KeywordMethods).String())
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	prepared, err := cut.Prepare(ctx, host.MethodSelection{Method: method, Input: tree.Input{Encoded: encoded}})
	if err != nil {
		return err
	}
	receipt, err := site.Invoke(ctx, prepared)
	if err != nil {
		return err
	}
	result, err := site.WaitOutcome(ctx, receipt.ID)
	if err == nil && result.Error != "" {
		err = errors.New(result.Error)
	}
	return err
}

func pairReplay(t *testing.T, ctx context.Context, site *host.Site, instance semdriver.InstanceKey, peer *replayPeer, factory *replayOwnerFactory) replayConnection {
	t.Helper()
	ref := life.Ref{Driver: eebusdriver.Kind, Instance: instance}
	var status replayPairingStatus
	var selectAnswers []replaySelectAnswer
	var connectAnsweredAt time.Time
	defer func() {
		if t.Failed() {
			if connectAnsweredAt.IsZero() {
				logReplaySelectAnswers(t, selectAnswers, connectAnsweredAt)
			}
			logReplayPairingStatus(t, site, ref, nil)
			logReplayPairingFailure(t, ctx, site, instance, peer, factory)
		}
	}()
	var windowOpenedAt time.Time
	openWindow := func() {
		windowOpenedAt = time.Now()
		if err := replayPairingCall(ctx, site, instance, "open_pairing_window", map[string]any{"duration_ns": int64(time.Minute)}); err != nil {
			t.Fatalf("open pairing window: %s", replayPairingAnswer(err))
		}
	}
	openWindow()
	reopenExpiredWindow := func(answer string, pending bool) bool {
		if !pending && answer != "unknown_state" && answer != "pairing_closed" {
			return false
		}
		if time.Since(windowOpenedAt) < time.Minute || ctx.Err() != nil {
			return false
		}
		native, err := readReplayPairingStatus(ctx, site, instance)
		if err != nil || native.Status != "PAIRING_CLOSED" {
			return false
		}
		openWindow()
		return true
	}
	identity := map[string]any{"ski": peer.ski}
	connectRepeats := 0
	waitReplay(t, ctx, "select and connect a SHIP candidate", func() bool {
		err := replayPairingCall(ctx, site, instance, "select", identity)
		answer := replayPairingAnswer(err)
		if !slices.ContainsFunc(selectAnswers, func(previous replaySelectAnswer) bool { return previous.answer == answer }) {
			selectAnswers = append(selectAnswers, replaySelectAnswer{answer: answer, at: time.Now()})
		}
		logReplayPairingStatus(t, site, ref, &status)
		if err != nil {
			pending := replaySelectPending(answer)
			if !reopenExpiredWindow(answer, pending) && !pending {
				t.Fatalf("select: %s", answer)
			}
			return false
		}
		if err := replayPairingCall(ctx, site, instance, "connect", identity); err != nil {
			answer := replayPairingAnswer(err)
			pending := replayConnectStale(answer)
			if reopenExpiredWindow(answer, pending) {
				return false
			}
			if !pending {
				t.Fatalf("connect: %s", answer)
			}
			connectRepeats++
			t.Logf("connect answer=%q select retry=%d", answer, connectRepeats)
			return false
		}
		connectAnsweredAt = time.Now()
		return true
	})
	status = replayPairingStatus{}
	logReplayPairingStatus(t, site, ref, &status)
	logReplaySelectAnswers(t, selectAnswers, connectAnsweredAt)
	connection := nextReplayConnection(t, ctx, peer)
	if connection.ski < peer.ski {
		t.Log("SHIP identity order: registered host sorts before peer")
	} else {
		t.Log("SHIP identity order: registered host sorts after peer")
	}
	confirmAnswers := map[string]struct{}{}
	waitReplay(t, ctx, "operator confirmation of the SHIP candidate", func() bool {
		answer := replayPairingAnswer(replayPairingCall(ctx, site, instance, "confirm", identity))
		if _, seen := confirmAnswers[answer]; !seen {
			t.Logf("confirm answer=%q elapsed_since_connect=%s", answer, time.Since(connectAnsweredAt))
			confirmAnswers[answer] = struct{}{}
		}
		logReplayPairingStatus(t, site, ref, &status)
		switch answer {
		case "ok":
			return true
		case "candidate is absent", "association_incomplete", "candidate_expired":
			return false
		default:
			t.Fatalf("confirm: %s", answer)
			return false
		}
	})
	waitReplay(t, ctx, "durable SHIP pairing", func() bool {
		body, err := readReplayNative(ctx, site, instance, "remotes")
		if err != nil {
			t.Fatalf("read remotes: %s", replayPairingAnswer(err))
		}
		var rows []struct {
			SKI     string `json:"ski"`
			Pairing string `json:"pairing_state"`
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode remotes: %s", replayPairingAnswer(err))
		}
		return slices.ContainsFunc(rows, func(row struct {
			SKI     string `json:"ski"`
			Pairing string `json:"pairing_state"`
		}) bool {
			return row.SKI == peer.ski && row.Pairing == "paired"
		})
	})
	return connection
}

func replaySelectPending(answer string) bool {
	return answer == "discovered partner is absent" || answer == "observation_stale"
}

func replayConnectStale(answer string) bool {
	return answer == "observation_stale" || answer == "state_conflict"
}

func TestReplaySelectPending(t *testing.T) {
	for _, test := range []struct {
		answer string
		want   bool
	}{
		{answer: "discovered partner is absent", want: true},
		{answer: "observation_stale", want: true},
		{answer: "state_conflict"},
		{answer: "candidate_busy"},
		{answer: "ok"},
	} {
		if got := replaySelectPending(test.answer); got != test.want {
			t.Errorf("select pending for %q = %t, want %t", test.answer, got, test.want)
		}
	}
}

func TestReplayConnectStale(t *testing.T) {
	for _, test := range []struct {
		answer string
		want   bool
	}{
		{answer: "observation_stale", want: true},
		{answer: "state_conflict", want: true},
		{answer: "ok"},
		{answer: "candidate_busy"},
		{answer: "pairing_closed"},
		{answer: "identity_mismatch"},
		{answer: "unknown answer"},
	} {
		if got := replayConnectStale(test.answer); got != test.want {
			t.Errorf("connect stale for %q = %t, want %t", test.answer, got, test.want)
		}
	}
}

func (trace *replaySHIPLog) endpoints(remote string) (local, far, pair string) {
	if peer := trace.peers[remote]; peer != "" {
		return "registered-for-" + peer, peer, remote
	}
	if ski := trace.partners[remote]; ski != "" {
		peer := trace.peers[ski]
		return peer, "registered-for-" + peer, ski
	}
	return "unknown", "unknown", remote
}

func (trace *replaySHIPLog) snapshot() ([]replaySHIPLine, []string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	phases := make(map[string]string)
	closes := make(map[string]time.Time)
	var latestClose time.Time
	var lines []string
	for _, event := range trace.events.ordered() {
		local, remote, pair := trace.endpoints(event.remote)
		detail := fmt.Sprintf("local=%s remote_ski=%s", local, event.remote)
		switch event.kind {
		case "phase":
			if event.phase != shipmodel.SmeStateError {
				phases[event.remote] = replaySHIPPhase(event.phase)
			}
			detail += " phase=" + replaySHIPPhase(event.phase)
		case "close", "disconnect callback":
			closes[pair], latestClose = event.at, event.at
			initiator := "unknown"
			switch event.initiator {
			case "local":
				initiator = local
			case "remote":
				initiator = remote
			}
			phase := phases[event.remote]
			if phase == "" {
				phase = "unknown"
			}
			detail += fmt.Sprintf(" initiator=%s phase=%s", initiator, phase)
		case "cleanup":
			detail = "replay body ended; fixture cleanup follows"
		case "attempt started", "attempt postponed", "attempt failed":
			if closedAt := closes[pair]; !closedAt.IsZero() {
				detail += fmt.Sprintf(" elapsed_since_close=%s", event.at.Sub(closedAt))
			} else if event.remote == "" && !latestClose.IsZero() {
				detail += fmt.Sprintf(" elapsed_since_any_close=%s", event.at.Sub(latestClose))
			}
		default:
			detail = "local=unknown remote_ski=unknown"
		}
		lines = append(lines, fmt.Sprintf("%s %s %s %s", event.at.UTC().Format(time.RFC3339Nano), event.kind, detail, event.reason))
	}
	return trace.raw.ordered(), lines
}

func replaySHIPPhase(state shipmodel.ShipMessageExchangeState) string {
	var phase string
	switch {
	case state <= shipmodel.CmiStateServerEvaluate:
		phase = "CMI"
	case state <= shipmodel.SmeHelloStateRejected:
		phase = "HELLO"
	case state <= shipmodel.SmeProtHStateServerOk:
		phase = "PROTOCOL"
	case state <= shipmodel.SmePinStateAskOk:
		phase = "PIN"
	default:
		phase = "ACCESS"
		switch state {
		case shipmodel.SmeStateApproved:
			phase = "APPROVED"
		case shipmodel.SmeStateComplete:
			phase = "COMPLETE"
		case shipmodel.SmeStateError:
			phase = "ERROR"
		}
	}
	return fmt.Sprintf("%s(%d)", phase, state)
}

func (trace *replaySHIPLog) report(t *testing.T) {
	t.Helper()
	raw, events := trace.snapshot()
	t.Log("SHIP library log from both hosts (bounded, oldest first; SKIs on SHIP messages identify the remote):")
	for _, line := range raw {
		t.Logf("%s %s %s", line.at.UTC().Format(time.RFC3339Nano), line.level, line.message)
	}
	t.Log("SHIP phase, close and hub attempt observations (bounded, oldest first):")
	for _, event := range events {
		t.Log(event)
	}
	t.Log("The SHIP log can omit close initiators, connection identifiers and hub decisions that return without logging. No attempt line means no attempt was reported.")
}

type replaySelectAnswer struct {
	answer string
	at     time.Time
}

func logReplaySelectAnswers(t *testing.T, answers []replaySelectAnswer, connectAnsweredAt time.Time) {
	t.Helper()
	t.Log("elapsed_since_connect is the answer timestamp minus the successful admin connect answer timestamp; negative means the answer came first. It does not measure SHIP connection establishment.")
	for _, answer := range answers {
		at := answer.at.UTC().Format(time.RFC3339Nano)
		if connectAnsweredAt.IsZero() {
			t.Logf("select answer=%q returned_at=%s connect did not succeed", answer.answer, at)
		} else {
			t.Logf("select answer=%q returned_at=%s elapsed_since_connect=%s", answer.answer, at, answer.at.Sub(connectAnsweredAt))
		}
	}
	if !connectAnsweredAt.IsZero() {
		t.Logf("admin connect answer=%q returned_at=%s", "ok", connectAnsweredAt.UTC().Format(time.RFC3339Nano))
	}
}

type replayPairingStatus struct {
	observed life.ObservedState
	desired  life.DesiredState
	reason   life.ReasonCode
	failure  string
}

func logReplayPairingStatus(t *testing.T, site *host.Site, ref life.Ref, previous *replayPairingStatus) {
	t.Helper()
	status, err := site.Snapshot(ref)
	current := replayPairingStatus{observed: status.ObservedState, desired: status.DesiredState, reason: status.Reason}
	if err != nil {
		current.failure = replayPairingAnswer(err)
	}
	if previous != nil {
		if *previous == current {
			return
		}
		*previous = current
	}
	if current.failure != "" {
		t.Logf("instance status unavailable: %s", current.failure)
		return
	}
	t.Logf("instance observed=%s desired=%s reason=%q", current.observed, current.desired, current.reason)
}

func replayPairingAnswer(err error) string {
	if err == nil {
		return "ok"
	}
	var unavailable *replayNativeReadUnavailable
	if errors.As(err, &unavailable) {
		return unavailable.Error()
	}
	message := err.Error()
	switch message {
	case "discovered partner is absent", "candidate is absent", "association_incomplete", "candidate_expired",
		"admin_boundary_unavailable", "admin is unavailable", "runtime is unavailable", "state_conflict", "identity_mismatch",
		"observation_stale", "pairing_closed", "listener_unavailable", "discovery_unavailable", "attempt_timeout", "backoff_active", "candidate_busy",
		"disconnected", "trust_denied", "persistence_failure", "terminal_quarantine", "unknown_state", "context canceled", "context deadline exceeded":
		return message
	}
	if strings.Contains(message, "publish runtime snapshot:") {
		return "publish runtime snapshot failed"
	}
	for _, pending := range []string{"discovered partner is absent", "candidate is absent", "association_incomplete", "candidate_expired"} {
		if strings.Contains(message, pending) {
			return pending
		}
	}
	var validation *semreg.Error
	if errors.As(err, &validation) {
		return string(validation.ID)
	}
	return fmt.Sprintf("%T", err)
}

func logReplayPairingFailure(t *testing.T, ctx context.Context, site *host.Site, instance semdriver.InstanceKey, peer *replayPeer, factory *replayOwnerFactory) {
	t.Helper()
	t.Logf("peer connections=%d closed_connections=%d", peer.connectionCount.Load(), peer.closedCount.Load())
	failures := len(factory.failures)
	t.Logf("setting owner factory failures=%d", failures)
	for range failures {
		t.Logf("setting owner factory failure: %s", replayPairingAnswer(<-factory.failures))
	}
	if deadline, ok := t.Deadline(); ctx.Err() != nil && ok {
		diagnosticCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		defer cancel()
		ctx = diagnosticCtx
	}
	if status, err := readReplayPairingStatus(ctx, site, instance); err != nil {
		t.Logf("native pairing status unavailable: %s", replayPairingAnswer(err))
	} else {
		t.Logf("native pairing status=%q reason=%q", status.Status, status.Reason)
	}
	logReplayPairingRows[struct {
		ShipState    string `json:"ship_state"`
		PairingState string `json:"pairing_state"`
	}](t, ctx, site, instance, "remotes")
	logReplayPairingRows[struct {
		Availability  string `json:"availability"`
		Stopped       bool   `json:"stopped"`
		Declared      bool   `json:"declared"`
		Authoritative bool   `json:"authoritative"`
	}](t, ctx, site, instance, "sources")
}

type replayNativePairingStatus struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func readReplayPairingStatus(ctx context.Context, site *host.Site, instance semdriver.InstanceKey) (replayNativePairingStatus, error) {
	var status replayNativePairingStatus
	body, err := readReplayNative(ctx, site, instance, "pairing_status")
	if err != nil {
		return status, err
	}
	err = json.Unmarshal(body, &status)
	return status, err
}

func logReplayPairingRows[T any](t *testing.T, ctx context.Context, site *host.Site, instance semdriver.InstanceKey, name string) {
	t.Helper()
	body, err := readReplayNative(ctx, site, instance, name)
	if err != nil {
		t.Logf("native %s unavailable: %s", name, replayPairingAnswer(err))
		return
	}
	var rows []T
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Logf("native %s decoding failed: %s", name, replayPairingAnswer(err))
		return
	}
	t.Logf("native %s rows=%+v", name, rows)
}

func nextReplayConnection(t *testing.T, ctx context.Context, peer *replayPeer) replayConnection {
	t.Helper()
	select {
	case connection := <-peer.connections:
		return connection
	case <-ctx.Done():
		t.Fatalf("waiting for native SHIP connection: %v", ctx.Err())
		return replayConnection{}
	}
}

func readReplayNative(ctx context.Context, site *host.Site, instance semdriver.InstanceKey, name string) (_ []byte, err error) {
	cut, err := site.Cut(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, cut.Close()) }()
	key := replayNativeKey(instance, name, tree.KeywordAttributes)
	value, err := cut.Tree().Read(ctx, tree.AttrRef(key.String()), tree.ReadOptions{})
	if err != nil {
		return value.Encoded, err
	}
	return replayNativeReadValue(name, value)
}

type replayNativeReadUnavailable struct {
	member   string
	instance *tree.InstanceState
}

func (failure *replayNativeReadUnavailable) Error() string {
	state := "unknown"
	if failure.instance != nil {
		state = fmt.Sprintf("%s generation=%d", failure.instance.Name, failure.instance.Generation)
	}
	return fmt.Sprintf("native %s read returned status=%s instance=%s", failure.member, tree.StatusUnavailable, state)
}

func replayNativeReadValue(name string, value tree.Value) ([]byte, error) {
	if value.Status == tree.StatusUnavailable {
		return value.Encoded, &replayNativeReadUnavailable{member: name, instance: value.Instance}
	}
	return value.Encoded, nil
}

func TestReplayNativeUnavailableRead(t *testing.T) {
	for _, test := range []struct {
		state *tree.InstanceState
		want  string
	}{
		{state: &tree.InstanceState{Name: "running", Generation: 7}, want: "native remotes read returned status=unavailable instance=running generation=7"},
		{want: "native remotes read returned status=unavailable instance=unknown"},
	} {
		body, err := replayNativeReadValue("remotes", tree.Value{Status: tree.StatusUnavailable, Instance: test.state})
		if len(body) != 0 || err == nil {
			t.Fatalf("unavailable native read returned %q, %v", body, err)
		}
		if got := replayPairingAnswer(errors.Join(err)); got != test.want {
			t.Errorf("diagnostic = %q, want %q", got, test.want)
		}
	}
	body, err := replayNativeReadValue("remotes", tree.Value{Status: tree.StatusCurrent, Encoded: []byte("[]")})
	if string(body) != "[]" || err != nil {
		t.Fatalf("current native read returned %q, %v", body, err)
	}
}

type replayIdentity struct {
	nodes []string
	links []string
}

func captureReplaySource(t *testing.T, ctx context.Context, site *host.Site, recording twoHostRecording, asset, exclude semreg.AssetID, want semreg.Freshness) (replayIdentity, semreg.AssetID) {
	t.Helper()
	var identity replayIdentity
	var found semreg.AssetID
	waitReplay(t, ctx, "SemReg source with freshness "+string(want), func() bool {
		cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
		requireReplay(t, err)
		identity = replayIdentity{}
		for _, snapshot := range cut.Snapshots {
			if snapshot.AssetID == exclude || (asset != "" && snapshot.AssetID != asset) {
				continue
			}
			for _, envelope := range snapshot.Facts {
				if envelope.Key.FactID != recording.Expected.InboundFact {
					continue
				}
				for _, candidate := range envelope.Candidates {
					if candidate.Value == nil || candidate.Value.Quantity == nil || candidate.Quality.Freshness != want ||
						candidate.Origin.SourceID == nil || candidate.Origin.BindingID == nil {
						continue
					}
					quantity := candidate.Value.Quantity
					if quantity.Unit != recording.Expected.InboundUnit || quantity.Number.Coefficient != recording.Expected.InboundCoefficient ||
						quantity.Number.Exponent10 != recording.Expected.InboundExponent {
						t.Fatalf("wrong SemReg quantity: %+v", quantity)
					}
					found = snapshot.AssetID
					for _, binding := range snapshot.Bindings {
						if binding.BindingID == *candidate.Origin.BindingID {
							subject, _, _ := strings.Cut(string(binding.BindingID), "@")
							identity.nodes = append(identity.nodes, subject)
						}
					}
					for _, link := range snapshot.IdentityLinks {
						if link.BindingID == *candidate.Origin.BindingID && link.Resource != nil {
							identity.nodes = append(identity.nodes, string(*link.Resource))
							subject, _, _ := strings.Cut(string(link.BindingID), "@")
							identity.links = append(identity.links, string(link.AssetID)+"/"+subject+"/"+string(*link.Resource))
						}
					}
					slices.Sort(identity.nodes)
					slices.Sort(identity.links)
					return len(identity.nodes) > 0 && len(identity.links) > 0
				}
			}
		}
		return false
	})
	return identity, found
}

func captureReplayCut(t *testing.T, ctx context.Context, site *host.Site) semdriver.SemanticCut {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	return cut
}

func replayAsset(t *testing.T, cut semdriver.SemanticCut) semreg.AssetID {
	t.Helper()
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if resource.ResourceID == replayInverter && resource.State == semreg.ResourceCurrent {
				return snapshot.AssetID
			}
		}
	}
	t.Fatal("configured setting owner did not publish its inverter")
	return ""
}

func requireReplayOmission(t *testing.T, ref graph.CutRef, asset semreg.AssetID) {
	t.Helper()
	if ref.Completeness != graph.CutPartial || !slices.Contains(ref.NotIncluded, graph.NotIncludedAsset{AssetID: asset, Reason: graph.NotIncludedExcluded}) {
		t.Fatalf("SemReg did not report the excluded inverter asset: %+v", ref.NotIncluded)
	}
}

func resumeReplayCut(t *testing.T, ctx context.Context, input semdriver.SemanticInput, baseline graph.CutRef, source semdriver.Session) graph.CutRef {
	t.Helper()
	stamp, err := source.Prepare(nil)
	requireReplay(t, err)
	changes, err := input.Resume(ctx, semdriver.Cursor{}, semdriver.Filter{})
	requireReplay(t, err)
	ref, err := singleReplaySourceCommit(changes, baseline, stamp.AssetID)
	requireReplay(t, err)
	return ref
}

func singleReplaySourceCommit(changes semdriver.Changes, baseline graph.CutRef, sourceAsset semreg.AssetID) (graph.CutRef, error) {
	var match graph.CutRef
	var count int
	previous := replayCutSnapshot(baseline, sourceAsset)
	for _, commit := range changes.Commits {
		ref := commit.Ref
		snapshot := replayCutSnapshot(ref, sourceAsset)
		// The publishing session's member changes when it introduces the
		// conflict. The omitted asset can stay excluded across other commits.
		if snapshot != previous || (count > 0 && ref.CutID == match.CutID) {
			match = ref
			count++
		}
		previous = snapshot
	}
	if changes.Resync || count != 1 {
		return graph.CutRef{}, fmt.Errorf("resume did not return exactly one commit for source asset %q: resync=%t source commits=%d total commits=%d", sourceAsset, changes.Resync, count, len(changes.Commits))
	}
	return match, nil
}

func replayCutSnapshot(ref graph.CutRef, asset semreg.AssetID) semreg.SnapshotID {
	for _, member := range ref.Members {
		if member.AssetID == asset {
			return member.SnapshotID
		}
	}
	return ""
}

func TestReplayPartialCutRejectsDuplicateCommit(t *testing.T) {
	shadow := graph.CutMember{AssetID: "asset:replay:shadow", SnapshotID: "snapshot:before"}
	inverter := graph.CutMember{AssetID: "asset:replay:inverter", SnapshotID: "snapshot:inverter"}
	other := graph.CutMember{AssetID: "asset:replay:other", SnapshotID: "snapshot:other"}
	baseline := graph.CutRef{Members: []graph.CutMember{shadow, inverter, other}}
	shadow.SnapshotID = "snapshot:conflict"
	omission := graph.CutRef{
		CutID: "cut:omission", Completeness: graph.CutPartial, Members: []graph.CutMember{shadow, inverter, other},
		NotIncluded: []graph.NotIncludedAsset{{AssetID: inverter.AssetID, Reason: graph.NotIncludedExcluded}},
	}
	other.SnapshotID = "snapshot:after"
	unrelated := graph.CutRef{
		CutID: "cut:unrelated", Completeness: graph.CutPartial, Members: []graph.CutMember{shadow, inverter, other}, NotIncluded: omission.NotIncluded,
	}
	changes := semdriver.Changes{Commits: []semdriver.SemanticCut{{Ref: omission}, {Ref: unrelated}, {Ref: omission}}}
	_, err := singleReplaySourceCommit(changes, baseline, shadow.AssetID)
	if err == nil || !strings.Contains(err.Error(), "source commits=2") {
		t.Fatalf("duplicate replay separated by a peer update returned %v", err)
	}
}

func replayRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp(os.TempDir(), "ep-")
	requireReplay(t, err)
	t.Cleanup(func() { requireReplay(t, os.RemoveAll(root)) })
	canonical, err := filepath.EvalSymlinks(root)
	requireReplay(t, err)
	return canonical
}

func replayStop(t *testing.T, ctx context.Context, site *host.Site, instance host.InstanceConfig) {
	t.Helper()
	ref := life.Ref{Driver: instance.Kind, Instance: instance.Instance}
	status, err := site.Snapshot(ref)
	requireReplay(t, err)
	_, err = site.SetDesired(ctx, ref, life.MethodStop, status.DesiredRevision)
	requireReplay(t, err)
	waitReplay(t, ctx, "registered instance stop", func() bool {
		status, err := site.Snapshot(ref)
		requireReplay(t, err)
		return status.ObservedState == life.ObservedStopped
	})
}

func replayReconnect(t *testing.T, ctx context.Context, site *host.Site, instance semdriver.InstanceKey, previous replayConnection) replayConnection {
	t.Helper()
	peer := previous.peer
	// The hub's reconnect schedule can delay a dial by up to 20 seconds.
	connection := awaitReplayReconnect(t, ctx, peer, 21*time.Second, func() error {
		return replayPairingCall(ctx, site, instance, "retry_trusted", map[string]any{"ski": peer.ski})
	}, func() time.Time {
		return readReplayBackoff(t, ctx, site, instance, peer.ski)
	})
	return awaitReplayDiscoveredConnection(t, ctx, peer, connection, previous.ski)
}

func awaitReplayDiscoveredConnection(t *testing.T, ctx context.Context, peer *replayPeer, connection replayConnection, expectedSKI string) replayConnection {
	t.Helper()
	for {
		if connection.ski != expectedSKI {
			t.Fatal("reopened instance changed its SHIP identity")
		}
		var closed bool
		waitReplay(t, ctx, "peer discovery or link closure", func() bool {
			connection.host.mu.Lock()
			ready := connection.host.address != ""
			connection.host.mu.Unlock()
			select {
			case <-connection.done:
				closed = true
				return true
			default:
				return ready
			}
		})
		if !closed {
			return connection
		}
		connection = nextReplayConnection(t, ctx, peer)
	}
}

func TestReplayReconnectFollowsLiveConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	peer := &replayPeer{connections: make(chan replayConnection, 1)}
	first := replayConnection{ski: "fixture-host", host: &replayHostEndpoint{}, done: make(chan struct{})}
	next := replayConnection{
		ski: first.ski, host: &replayHostEndpoint{address: "d:_n:fixture-host"}, done: make(chan struct{}),
	}
	close(first.done)
	peer.connections <- next

	if got := awaitReplayDiscoveredConnection(t, ctx, peer, first, first.ski); got.done != next.done {
		t.Fatal("reconnect did not return the live connection with a host address")
	}
}

// awaitReplayReconnect does not finish while the host has not found its partner.
// A link that opens after the answer discovery_unavailable is held back until a
// retry answers ok or candidate_busy: the hub gives these only for a partner it
// has found.
func awaitReplayReconnect(t *testing.T, ctx context.Context, peer *replayPeer, busyWait time.Duration, retryTrusted func() error, readBackoff func() time.Time) replayConnection {
	t.Helper()
	var held *replayConnection
	missing := false
	for {
		if ctx.Err() != nil {
			t.Fatalf("waiting for trusted peer rediscovery: %v", ctx.Err())
		}
		answer := replayPairingAnswer(retryTrusted())
		t.Logf("trusted retry: %s", answer)
		var delay time.Duration
		switch answer {
		case "ok":
			missing = false
		case "candidate_busy":
			delay, missing = busyWait, false
		case "backoff_active":
			delay = time.Until(readBackoff())
		case "discovery_unavailable":
			delay, missing = time.Second, true
		case "observation_stale", "state_conflict":
			delay = time.Second
		default:
			t.Fatalf("trusted retry: %s", answer)
		}
		switch {
		case !missing && held != nil:
			return *held
		case answer == "ok":
			return nextReplayConnection(t, ctx, peer)
		case held != nil:
			select {
			case <-time.After(delay):
			case <-ctx.Done():
			}
		default:
			connection, ready := waitReplayReconnect(t, ctx, peer, delay)
			if !ready {
				continue
			}
			if !missing {
				return connection
			}
			held = &connection
		}
	}
}

func TestReplayReconnectRetriesAfterCandidateBusy(t *testing.T) {
	const busyWait = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	peer := &replayPeer{connections: make(chan replayConnection, 1)}
	want := replayConnection{ski: "fixture-peer", done: make(chan struct{})}
	attempts := 0
	var busyAt time.Time
	connection := awaitReplayReconnect(t, ctx, peer, busyWait, func() error {
		attempts++
		if attempts == 1 {
			busyAt = time.Now()
			return errors.New("candidate_busy")
		}
		if elapsed := time.Since(busyAt); elapsed < busyWait {
			t.Fatalf("retried after %s, before the %s wait expired", elapsed, busyWait)
		}
		peer.connections <- want
		return nil
	}, func() time.Time {
		t.Fatal("retry unexpectedly read backoff")
		return time.Time{}
	})
	if attempts != 2 || connection.ski != want.ski || connection.done != want.done {
		t.Fatalf("retry attempts = %d, received connection for %q, want two attempts and the queued connection for %q", attempts, connection.ski, want.ski)
	}
}

func readReplayBackoff(t *testing.T, ctx context.Context, site *host.Site, instance semdriver.InstanceKey, ski string) time.Time {
	t.Helper()
	body, err := readReplayNative(ctx, site, instance, "pairing_status")
	requireReplay(t, err)
	status := struct {
		Backoffs []struct {
			SKI      string    `json:"ski"`
			Deadline time.Time `json:"deadline"`
		} `json:"backoffs"`
	}{}
	requireReplay(t, json.Unmarshal(body, &status))
	for _, backoff := range status.Backoffs {
		if backoff.SKI == ski {
			if backoff.Deadline.IsZero() {
				t.Fatal("active backoff has no retry deadline")
			}
			return backoff.Deadline
		}
	}
	return time.Time{}
}

func waitReplayReconnect(t *testing.T, ctx context.Context, peer *replayPeer, delay time.Duration) (replayConnection, bool) {
	t.Helper()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case connection := <-peer.connections:
		return connection, true
	case <-timer.C:
		return replayConnection{}, false
	case <-ctx.Done():
		t.Fatalf("waiting for trusted retry: %v", ctx.Err())
		return replayConnection{}, false
	}
}

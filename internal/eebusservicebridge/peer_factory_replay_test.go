package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	shiplog "github.com/Project-Helianthus/helianthus-ship-go/logging"
	shipmodel "github.com/Project-Helianthus/helianthus-ship-go/model"
	"github.com/Project-Helianthus/helianthus-ship-go/ship"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestRegisteredPeerStartsNativeLoopbackNode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	port := reserveReplayPort(t)
	endpoint := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
	// The protected admin Unix socket must fit the native sockaddr path.
	root, err := os.MkdirTemp(os.TempDir(), "ep-")
	if err != nil {
		t.Fatal(err)
	}
	temporary := root
	t.Cleanup(func() { _ = os.RemoveAll(temporary) })
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	peerRoot := filepath.Join(root, "peer")
	if err := os.Mkdir(peerRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	config := eebusruntime.Config{
		Enabled: true, StateRoot: peerRoot, Interface: "loopback-fixture",
		ListenAddress: endpoint, PairingPolicy: eebusruntime.PairingPolicyClosed,
	}
	options, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.replay", BridgeID: "bridge.replay", StateDir: filepath.Join(root, "host"),
		Instances: []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: "registered-peer", Enabled: true, Options: options}},
	}, eebusdriver.NewFactory())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	var dialer net.Dialer
	connection, err := dialer.DialContext(ctx, "tcp4", endpoint.String())
	if err != nil {
		status, statusErr := site.Runtime().Snapshot(site.Runtime().Plan().Instances[0].Ref)
		t.Fatalf("public factory did not start its configured native listener: %v; status=%+v (%v)", err, status, statusErr)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
}

func requireReplay(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func waitReplay(t *testing.T, ctx context.Context, label string, ready func() bool) {
	t.Helper()
	ticks := time.NewTicker(20 * time.Millisecond)
	defer ticks.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", label, ctx.Err())
		case <-ticks.C:
		}
	}
}

func TestReplaySettingOwnerPublishesAndWithdraws(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recorded := readTwoHostRecording(t)
	factory := newReplayOwner(recorded.Expected.OutputHz)
	site := openReplayHost(t, ctx, factory)
	owner := <-factory.ready
	cut := captureReplayCut(t, ctx, site)
	asset := replayAsset(t, cut)
	if len(cut.SettingRoutes) != 1 || !strings.HasPrefix(string(cut.SettingRoutes[0].Route.BindingID), string(replayBinding)+"@") {
		t.Fatalf("setting owner route is absent: %+v", cut.SettingRoutes)
	}
	for _, snapshot := range cut.Snapshots {
		if snapshot.AssetID != asset {
			continue
		}
		route := cut.SettingRoutes[0].Route
		result, err := owner.session.ScopedOperations().Invoke(ctx, semdriver.OperationRequest{
			AssetID: asset, BindingID: route.BindingID, CapabilityInstanceID: route.CapabilityInstance,
			Operation: replayPV(recorded.Expected.Operation),
			Arguments: []semreg.TypedField{{ID: recorded.Expected.Argument, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
				Number: semreg.Decimal{Coefficient: recorded.Expected.OwnerCoefficient, Exponent10: recorded.Expected.OwnerExponent}, Unit: "unit.watt",
			}}}},
			ExpectedSemanticRevision: snapshot.Revisions.Semantic, ExpectedCapabilityRevision: snapshot.Revisions.Capabilities,
			ExpectedCapabilityInstanceRevision: "1", ExpectedDriverGeneration: route.DriverGeneration, ExpectedSourceEpochID: route.SourceEpochID,
			Preconditions: []operation.Precondition{}, Timeout: 2 * time.Second,
		})
		requireReplay(t, err)
		if result.KernelOutcome != operation.OutcomeAcknowledgedUnverified || result.Acknowledgement != operation.AckAccepted {
			t.Fatalf("owner callback completed without the expected caller result: %+v", result)
		}
		select {
		case dispatch := <-factory.calls:
			if dispatch.Route != route || dispatch.Request.Operation.ID != recorded.Expected.Operation {
				t.Fatalf("setting owner received a different dispatch: %+v", dispatch)
			}
		case <-ctx.Done():
			t.Fatal("terminal result had no setting owner dispatch")
		}
	}
	requireReplay(t, owner.update(ctx, recorded.Expected.UpdatedHz, "2"))
	shadow := <-factory.shadow
	input := owner.session.SemanticInput()
	baseline, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceCurrent, "1"))
	requireReplayOmission(t, resumeReplayCut(t, ctx, input, baseline.Ref, shadow.session), asset)
	recoverReplayInverter(t, ctx, site, owner, shadow, asset, recorded.Expected.OutputHz)
	withdrawReplayInverter(t, ctx, site, owner)
}

func recoverReplayInverter(t *testing.T, ctx context.Context, site *host.Site, owner, shadow *replayOwner, asset semreg.AssetID, hz int64) {
	t.Helper()
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceWithdrawn, "2"))
	requireReplay(t, owner.update(ctx, hz, "3"))
	cut := captureReplayCut(t, ctx, site)
	if cut.Ref.Completeness != graph.CutComplete || replayAsset(t, cut) != asset {
		t.Fatalf("clearing the exclusion did not restore a complete cut for the same inverter asset: %+v", cut.Ref)
	}
}

func withdrawReplayInverter(t *testing.T, ctx context.Context, site *host.Site, owner *replayOwner) {
	t.Helper()
	requireReplay(t, owner.setResource(ctx, semreg.ResourceWithdrawn, "2"))
	final := captureReplayCut(t, ctx, site)
	if final.Ref.Completeness != graph.CutComplete {
		t.Fatalf("withdrawal must reach a complete SemReg cut, got %+v", final.Ref)
	}
	for _, snapshot := range final.Snapshots {
		for _, resource := range snapshot.Resources {
			if resource.ResourceID == replayInverter && resource.State == semreg.ResourceCurrent {
				t.Fatal("withdrawn inverter still current in SemReg")
			}
		}
	}
}

func TestReplayPartialCutReportsExcludedAsset(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recorded := readTwoHostRecording(t)
	factory := newReplayOwner(recorded.Expected.OutputHz)
	site := openReplayHost(t, ctx, factory)
	owner, shadow := <-factory.ready, <-factory.shadow
	asset := replayAsset(t, captureReplayCut(t, ctx, site))
	input := owner.session.SemanticInput()
	baseline, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceCurrent, "1"))
	requireReplayOmission(t, resumeReplayCut(t, ctx, input, baseline.Ref, shadow.session), asset)
}

func TestReplayPartialCutWithUnrelatedPeerUpdate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	factory := newReplayOwner(49)
	site := openReplayHost(t, ctx, factory)
	owner, shadow := <-factory.ready, <-factory.shadow
	other := seedReplayOtherInverter(t, ctx, owner)
	asset := replayAsset(t, captureReplayCut(t, ctx, site))
	input := owner.session.SemanticInput()
	baseline, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	excluded := make(chan error, 1)
	go func() { excluded <- shadow.setResource(ctx, semreg.ResourceCurrent, "1") }()
	updateReplayOtherFrequency(t, ctx, other)
	requireReplay(t, <-excluded)
	requireReplayOmission(t, resumeReplayCut(t, ctx, input, baseline.Ref, shadow.session), asset)
}

func (connection replayConnection) observePartialAndWithdrawal(t *testing.T, ctx context.Context, site *host.Site, owner, shadow *replayOwner, target *model.FeatureAddressType, recoveredHz int64) {
	t.Helper()
	asset := replayAsset(t, captureReplayCut(t, ctx, site))
	input := owner.session.SemanticInput()
	baseline, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceCurrent, "1"))
	requireReplayOmission(t, resumeReplayCut(t, ctx, input, baseline.Ref, shadow.session), asset)
	discovery := connection.discovery(t, ctx)
	feature := replayInverterFeature(discovery, model.FeatureTypeTypeMeasurement)
	if feature == nil || feature.String() != target.String() || !connection.hasInverterUseCase(t, ctx, target) {
		t.Fatal("partial cut withdrew the existing inverter or its use case")
	}
	recoverReplayInverter(t, ctx, site, owner, shadow, asset, recoveredHz)
	connection.requireRead(t, ctx, target, recoveredHz)
	if !connection.hasInverterUseCase(t, ctx, target) || connection.journal.removed(target) {
		t.Fatal("inverter or its use case was removed before its owner withdrew it")
	}
	withdrawReplayInverter(t, ctx, site, owner)
	connection.requireRemoval(t, ctx, target)
	if replayInverterFeature(connection.discovery(t, ctx), model.FeatureTypeTypeMeasurement) != nil ||
		connection.hasInverterUseCase(t, ctx, target) {
		t.Fatal("withdrawn inverter or its use case remains in peer discovery")
	}
}

func TestRegisteredPeerTwoHostReplay(t *testing.T) {
	recorded := readTwoHostRecording(t)
	network := replayNetworkForTest(t)
	runReplayWithSHIPLog(t, "values_limit_withdrawal_and_retention", func(t *testing.T) {
		testRegisteredReplayLifecycle(t, recorded, network)
	})
	runReplayWithSHIPLog(t, "two_instances_and_revocation", func(t *testing.T) {
		testRegisteredReplayIsolation(t, recorded, network)
	})
	runReplayWithSHIPLog(t, "publish_only", func(t *testing.T) {
		testRegisteredReplaySingleRole(t, recorded, network, true)
	})
	runReplayWithSHIPLog(t, "consume_only", func(t *testing.T) {
		testRegisteredReplaySingleRole(t, recorded, network, false)
	})
}

// SHIP exposes a process-wide logger. These serial subtests install it before
// starting either host and restore it after the hosts' cleanup callbacks.
func runReplayWithSHIPLog(t *testing.T, name string, run func(*testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		previous := shiplog.Log()
		trace := newReplaySHIPLog()
		shiplog.SetLogging(trace)
		t.Cleanup(func() {
			shiplog.SetLogging(previous)
			if t.Failed() {
				trace.report(t)
			}
		})
		defer trace.add("test", "replay body ended; fixture cleanup follows", replaySHIPEvent{kind: "cleanup"})
		run(t)
	})
}

type replaySHIPBuffer[T any] struct {
	entries []T
	next    int
}

func (buffer *replaySHIPBuffer[T]) add(entry T) {
	if len(buffer.entries) < cap(buffer.entries) {
		buffer.entries = append(buffer.entries, entry)
		return
	}
	buffer.entries[buffer.next] = entry
	buffer.next = (buffer.next + 1) % len(buffer.entries)
}

func (buffer *replaySHIPBuffer[T]) ordered() []T {
	return slices.Concat(buffer.entries[buffer.next:], buffer.entries[:buffer.next])
}

type replaySHIPLine struct {
	at             time.Time
	level, message string
}

type replaySHIPEvent struct {
	at                      time.Time
	kind, remote, initiator string
	phase                   shipmodel.ShipMessageExchangeState
	reason                  string
}

type replaySHIPLog struct {
	mu       sync.Mutex
	raw      replaySHIPBuffer[replaySHIPLine]
	events   replaySHIPBuffer[replaySHIPEvent]
	peers    map[string]string // fixture peer SKI to name
	partners map[string]string // registered host SKI to fixture peer SKI
}

func newReplaySHIPLog() *replaySHIPLog {
	return &replaySHIPLog{
		raw:      replaySHIPBuffer[replaySHIPLine]{entries: make([]replaySHIPLine, 0, 384)},
		events:   replaySHIPBuffer[replaySHIPEvent]{entries: make([]replaySHIPEvent, 0, 256)},
		peers:    make(map[string]string),
		partners: make(map[string]string),
	}
}

func (trace *replaySHIPLog) registerPeer(ski, name string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.peers[ski] = name
}

func (trace *replaySHIPLog) observePeer(peer, remote string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.partners[remote] = peer
}

func (trace *replaySHIPLog) peerDisconnected(peer, remote string) {
	trace.observePeer(peer, remote)
	trace.add("hub callback", "RemoteSKIDisconnected", replaySHIPEvent{
		kind: "disconnect callback", remote: remote, reason: "RemoteSKIDisconnected supplies no initiator or reason",
	})
}

func (trace *replaySHIPLog) add(level, message string, event replaySHIPEvent) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	now := time.Now()
	const maxLineBytes = 2048
	if len(message) > maxLineBytes {
		message = strings.Clone(message[:maxLineBytes]) + " [truncated]"
	}
	trace.raw.add(replaySHIPLine{at: now, level: level, message: strings.ReplaceAll(message, "\n", "\\n")})
	if event.kind != "" {
		event.at = now
		trace.events.add(event)
	}
}

func replaySHIPMessage(args []any) string { return strings.TrimSuffix(fmt.Sprintln(args...), "\n") }

func (trace *replaySHIPLog) Trace(args ...any) {
	trace.add("TRACE", replaySHIPMessage(args), replaySHIPTraceEvent(args))
}

func replaySHIPTraceEvent(args []any) replaySHIPEvent {
	if len(args) != 3 {
		return replaySHIPEvent{}
	}
	first, _ := args[0].(string)
	second, _ := args[1].(string)
	if phase, ok := args[2].(shipmodel.ShipMessageExchangeState); ok && second == "SHIP state changed to:" {
		return replaySHIPEvent{kind: "phase", remote: first, phase: phase}
	}
	if first != "Send:" && first != "Recv:" {
		return replaySHIPEvent{}
	}
	payload, _ := args[2].(string)
	if !strings.HasPrefix(payload, `{"connectionClose":`) {
		return replaySHIPEvent{}
	}
	var closeMessage shipmodel.ConnectionClose
	if json.Unmarshal(ship.JsonFromEEBUSJson([]byte(payload)), &closeMessage) != nil ||
		closeMessage.ConnectionClose.Phase != shipmodel.ConnectionClosePhaseTypeAnnounce {
		return replaySHIPEvent{}
	}
	reason := "SHIP close announcement"
	if closeMessage.ConnectionClose.Reason != nil {
		reason += ": " + string(*closeMessage.ConnectionClose.Reason)
	}
	initiator := "local"
	if first == "Recv:" {
		initiator = "remote"
	}
	return replaySHIPEvent{kind: "close", remote: second, initiator: initiator, reason: reason}
}

func (trace *replaySHIPLog) Debug(args ...any) {
	message := replaySHIPMessage(args)
	trace.add("DEBUG", message, replaySHIPDebugEvent(args, message))
}

func replaySHIPDebugEvent(args []any, message string) replaySHIPEvent {
	switch message {
	case "initiating protected SHIP connection":
		return replaySHIPEvent{kind: "attempt started", reason: message}
	case "closing existing double connection":
		return replaySHIPEvent{kind: "duplicate connection closed", reason: message}
	}
	if len(args) < 3 {
		return replaySHIPEvent{}
	}
	first, _ := args[0].(string)
	second, _ := args[1].(string)
	switch first {
	case "trying to connect to":
		return replaySHIPEvent{kind: "attempt started", remote: second, reason: message}
	case "connection to":
		return replaySHIPEvent{kind: "attempt failed", remote: second, reason: message}
	}
	switch strings.TrimSpace(second) {
	case "SHIP handshake error:":
		return replaySHIPEvent{kind: "close", remote: first, initiator: "local", reason: fmt.Sprint(args[2])}
	case "websocket read error:", "error writing to websocket:", "error writing sensitive websocket control frame:":
		initiator := "unknown"
		if closeError, ok := args[2].(*websocket.CloseError); ok && closeError.Code != websocket.CloseAbnormalClosure {
			initiator = "remote"
		}
		return replaySHIPEvent{kind: "close", remote: first, initiator: initiator, reason: second + fmt.Sprint(args[2])}
	default:
		return replaySHIPEvent{}
	}
}

func (trace *replaySHIPLog) Debugf(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	event := replaySHIPEvent{reason: message}
	switch format {
	case "delaying connection to %s by %s to minimize double connection probability":
		event.kind = "attempt postponed"
	case "initiating connection to %s at %s:%s%s":
		event.kind = "attempt started"
	case "connection to %s failed: %s":
		event.kind = "attempt failed"
	case "closing %s double connection, as the existing connection will be used":
		event.kind = "duplicate connection closed"
	}
	if strings.HasPrefix(event.kind, "attempt ") && len(args) > 0 {
		event.remote, _ = args[0].(string)
	}
	trace.add("DEBUG", message, event)
}

func (trace *replaySHIPLog) Tracef(format string, args ...any) {
	trace.add("TRACE", fmt.Sprintf(format, args...), replaySHIPEvent{})
}

func (trace *replaySHIPLog) Info(args ...any) {
	trace.add("INFO", replaySHIPMessage(args), replaySHIPEvent{})
}

func (trace *replaySHIPLog) Infof(format string, args ...any) {
	trace.add("INFO", fmt.Sprintf(format, args...), replaySHIPEvent{})
}

func (trace *replaySHIPLog) Error(args ...any) {
	trace.add("ERROR", replaySHIPMessage(args), replaySHIPEvent{})
}

func (trace *replaySHIPLog) Errorf(format string, args ...any) {
	trace.add("ERROR", fmt.Sprintf(format, args...), replaySHIPEvent{})
}

func TestReplaySHIPLogKeepsNewestLinesAndRestoresLogger(t *testing.T) {
	previous := shiplog.Log()
	runReplayWithSHIPLog(t, "capture", func(t *testing.T) {
		trace := shiplog.Log().(*replaySHIPLog)
		shiplog.Log().Info("discard this line")
		for range cap(trace.raw.entries) - 2 {
			shiplog.Log().Trace("traffic")
		}
		shiplog.Log().Infof("penultimate %d", 1)
		shiplog.Log().Error("newest", 2)
		lines, _ := trace.snapshot()
		if len(lines) != cap(trace.raw.entries) || lines[0].message != "traffic" ||
			lines[len(lines)-2].message != "penultimate 1" || lines[len(lines)-1].message != "newest 2" {
			t.Fatal("SHIP log did not retain the newest lines in order")
		}
	})
	if shiplog.Log() != previous {
		t.Fatal("SHIP logger was not restored")
	}
}

func TestReplaySHIPLogReportsCloseAndSubsequentAttempts(t *testing.T) {
	const peerSKI = "fixture-peer"
	const hostSKI = "fixture-host"
	trace := newReplaySHIPLog()
	trace.registerPeer(peerSKI, "peer")
	trace.Trace(peerSKI, "SHIP state changed to:", shipmodel.SmeHelloStateReadyListen)
	trace.Trace(hostSKI, "SHIP state changed to:", shipmodel.SmeStateComplete)
	trace.Trace(peerSKI, "SHIP state changed to:", shipmodel.SmeStateError)
	trace.Debug(peerSKI, "SHIP handshake error:", "handshake timeout")
	trace.Debug(hostSKI, "websocket read error: ", &websocket.CloseError{Code: 4001, Text: "handshake timeout"})
	trace.peerDisconnected(peerSKI, hostSKI)
	trace.Debugf("delaying connection to %s by %s to minimize double connection probability", peerSKI, time.Second)
	trace.Debug("trying to connect to", peerSKI, "at", "fixture-address")
	trace.Debug("connection to", peerSKI, "failed: ", "dial refused")
	trace.Trace(peerSKI, "SHIP state changed to:", shipmodel.CmiStateClientWait)
	trace.Debug(peerSKI, "websocket read error: ", &websocket.CloseError{Code: websocket.CloseAbnormalClosure, Text: "unexpected EOF"})

	_, events := trace.snapshot()
	got := strings.Join(events, "\n")
	for _, want := range []string{
		"close local=registered-for-peer remote_ski=fixture-peer initiator=registered-for-peer phase=HELLO(8)",
		"close local=peer remote_ski=fixture-host initiator=registered-for-peer phase=COMPLETE(38)",
		"handshake timeout",
		"attempt postponed local=registered-for-peer remote_ski=fixture-peer elapsed_since_close=",
		"attempt started local=registered-for-peer remote_ski=fixture-peer elapsed_since_close=",
		"attempt failed local=registered-for-peer remote_ski=fixture-peer elapsed_since_close=",
		"dial refused",
		"close local=registered-for-peer remote_ski=fixture-peer initiator=unknown phase=CMI(2)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in SHIP events:\n%s", want, got)
		}
	}
}

func testRegisteredReplayLifecycle(t *testing.T, recorded twoHostRecording, network replayNetwork) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	peer := startReplayPeer(t, recorded, network, "replay-duplex", true, true)
	instance := replayInstance(t, filepath.Join(replayRoot(t), "node"), network, "duplex", peer)

	firstOwner := newReplayOwner(recorded.Expected.OutputHz)
	first := openReplayHost(t, ctx, firstOwner, instance)
	connection := pairReplay(t, ctx, first, instance.Instance, peer, firstOwner)
	identity, asset := captureReplaySource(t, ctx, first, recorded, "", "", semreg.FreshnessFresh)
	feature := connection.inverter(t, ctx, model.FeatureTypeTypeMeasurement)
	connection.requireRead(t, ctx, feature, recorded.Expected.OutputHz)
	connection.requireOwnerWrite(t, ctx, firstOwner, recorded)
	inboundPair := connection.requireClientPair(t, ctx)
	connection.subscription(t, ctx, feature, false)
	connection.requireSubscriptionList(t, ctx, feature, 1)
	firstSetting := <-firstOwner.ready
	other := seedReplayOtherInverter(t, ctx, <-firstOwner.shadow)
	otherFeature := replayOtherMeasurement(t, ctx, connection, feature)
	connection.requireRead(t, ctx, otherFeature, 61)
	connection.requireUpdate(t, ctx, firstSetting, feature, recorded.Expected.UpdatedHz, "2", true)
	updateReplayOtherFrequency(t, ctx, other)
	connection.requireRead(t, ctx, otherFeature, 62)
	connection.requireNotifications(t, ctx, feature, recorded.Expected.UpdatedHz, true)
	requireReplayOnlyMeasurementValue(t, connection, feature)
	peer.hub.DisconnectSKI(connection.ski, "synthetic temporary disconnect")
	stale, _ := captureReplaySource(t, ctx, first, recorded, asset, "", semreg.FreshnessStale)
	requireSameReplayIdentity(t, identity, stale)
	connection.waitClosed(t, ctx)
	reconnected := replayReconnect(t, ctx, first, instance.Instance, connection)
	captureReplaySource(t, ctx, first, recorded, asset, "", semreg.FreshnessFresh)
	reconnected.requireUpdate(t, ctx, firstSetting, feature, recorded.Expected.ReleasedHz, "3", true)
	replayStop(t, ctx, first, instance)
	reconnected.requireRemoval(t, ctx, feature)
	reconnected.waitClosed(t, ctx)

	secondOwner := newReplayOwner(recorded.Expected.OutputHz)
	second := openReplayHost(t, ctx, secondOwner, instance)
	reopened := replayReconnect(t, ctx, second, instance.Instance, reconnected)
	identityAfter, _ := captureReplaySource(t, ctx, second, recorded, asset, "", semreg.FreshnessFresh)
	requireSameReplayIdentity(t, identity, identityAfter)
	after := reopened.inverter(t, ctx, model.FeatureTypeTypeMeasurement)
	if after.String() != feature.String() || !reflect.DeepEqual(reopened.requireClientPair(t, ctx), inboundPair) {
		t.Fatal("reopened instance moved an output address or the accepted inbound feature pair")
	}
	reopened.requireUpdate(t, ctx, <-secondOwner.ready, after, recorded.Expected.UpdatedHz, "2", true)
	reopened.subscription(t, ctx, after, true)
	reopened.requireSubscriptionList(t, ctx, after, 0)
	requireReplay(t, peer.subs.ReleaseServer(reopened.ski, inboundPair))
	replayStop(t, ctx, second, instance)
	reopened.waitClosed(t, ctx)

	thirdOwner := newReplayOwner(recorded.Expected.OutputHz)
	third := openReplayHost(t, ctx, thirdOwner, instance)
	released := replayReconnect(t, ctx, third, instance.Instance, reopened)
	current := released.inverter(t, ctx, model.FeatureTypeTypeMeasurement)
	setting := <-thirdOwner.ready
	released.requireUpdate(t, ctx, setting, current, recorded.Expected.ReleasedHz, "2", false)
	released.observePartialAndWithdrawal(t, ctx, third, setting, <-thirdOwner.shadow, current, recorded.Expected.OutputHz)
}

const replayOtherBinding semreg.NativeBindingID = "binding:replay:other-inverter"

func replayOtherFrequency(owner *replayOwner, hz int64, revision string) semreg.FactCandidate {
	fact := owner.fact(replayFrequency, hz, "1")
	binding := replayOtherBinding
	fact.BindingID, fact.Origin.BindingID = &binding, &binding
	fact.CandidateID += semreg.CandidateID(".other." + revision)
	return fact
}

func seedReplayOtherInverter(t *testing.T, ctx context.Context, owner *replayOwner) *replayOwner {
	t.Helper()
	other := &replayOwner{session: owner.session, resource: "resource:replay:other-inverter"}
	evidence := replayEvidence("other inverter")
	requireReplay(t, owner.commit(ctx, semreg.PublicationBatch{
		ObservedAt:      owner.point(),
		ResourceUpserts: []semreg.Resource{other.resourceRecord(semreg.ResourceCurrent, "1")},
		BindingUpserts: []semreg.NativeBinding{{
			BindingID: replayOtherBinding, NativeResource: evidence, State: semreg.BindingCurrent, Revision: "1",
		}},
		IdentityLinkUpserts: []semreg.IdentityLink{{
			BindingID: replayOtherBinding, Resource: &other.resource, State: semreg.LinkQualified,
			Basis: []semreg.EvidenceRef{evidence}, Revision: "1",
		}},
		FactUpserts: []semreg.FactCandidate{replayOtherFrequency(other, 61, "1")},
	}, nil))
	return other
}

func replayOtherMeasurement(t *testing.T, ctx context.Context, connection replayConnection, target *model.FeatureAddressType) *model.FeatureAddressType {
	t.Helper()
	var feature *model.FeatureAddressType
	waitReplay(t, ctx, "second inverter measurement feature", func() bool {
		discovery := connection.discovery(t, ctx)
		for _, entry := range discovery.FeatureInformation {
			if entry.Description == nil || entry.Description.FeatureAddress == nil {
				continue
			}
			address := entry.Description.FeatureAddress
			if slices.Equal(address.Entity, target.Entity) || len(address.Entity) == 0 ||
				entry.Description.FeatureType == nil || *entry.Description.FeatureType != model.FeatureTypeTypeMeasurement ||
				entry.Description.Role == nil || *entry.Description.Role != model.RoleTypeServer {
				continue
			}
			feature = address
			return true
		}
		return false
	})
	return feature
}

func updateReplayOtherFrequency(t *testing.T, ctx context.Context, other *replayOwner) {
	t.Helper()
	requireReplay(t, other.commit(ctx, semreg.PublicationBatch{
		ObservedAt:      other.point(),
		FactUpserts:     []semreg.FactCandidate{replayOtherFrequency(other, 62, "2")},
		FactWithdrawals: []semreg.CandidateID{replayOtherFrequency(other, 61, "1").CandidateID},
	}, nil))
}

func TestReplayOtherAssetFrequencyCommitsIndependently(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	factory := newReplayOwner(49)
	site := openReplayHost(t, ctx, factory)
	owner := <-factory.ready
	other := seedReplayOtherInverter(t, ctx, <-factory.shadow)
	requireReplay(t, owner.update(ctx, 51, "2"))
	updateReplayOtherFrequency(t, ctx, other)

	cut := captureReplayCut(t, ctx, site)
	type observation struct {
		asset  semreg.AssetID
		number semreg.Decimal
	}
	frequencies := map[semreg.ResourceID]observation{}
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			if envelope.Key.FactID != replayFrequency || len(envelope.Candidates) != 1 || len(envelope.Key.Dimensions) != 1 {
				continue
			}
			value := envelope.Candidates[0].Value
			resource := envelope.Key.Dimensions[0].Value.Text
			if value != nil && value.Quantity != nil && resource != nil {
				frequencies[semreg.ResourceID(*resource)] = observation{snapshot.AssetID, value.Quantity.Number}
			}
		}
	}
	first, second := frequencies[owner.resource], frequencies[other.resource]
	if len(frequencies) != 2 || first.asset == "" || second.asset == "" || first.asset == second.asset ||
		first.number != (semreg.Decimal{Coefficient: "51"}) || second.number != (semreg.Decimal{Coefficient: "62"}) {
		t.Fatalf("frequency commit crossed asset boundaries: %+v", frequencies)
	}
}

func requireReplayOnlyMeasurementValue(t *testing.T, connection replayConnection, target *model.FeatureAddressType) {
	t.Helper()
	connection.journal.mu.Lock()
	defer connection.journal.mu.Unlock()
	var functions []model.FunctionType
	client := connection.peer.measure.Address()
	for _, frame := range connection.journal.notices {
		header := frame.Header
		if header.AddressSource == nil || header.AddressSource.String() != target.String() ||
			header.AddressDestination == nil || header.AddressDestination.String() != client.String() {
			continue
		}
		for _, command := range frame.Payload.Cmd {
			if command.Function != nil {
				functions = append(functions, *command.Function)
			}
		}
	}
	if !slices.Equal(functions, []model.FunctionType{model.FunctionTypeMeasurementListData}) {
		t.Fatalf("observed %v on the first inverter measurement feature, want one value notification", functions)
	}
}

func requireSameReplayIdentity(t *testing.T, before, after replayIdentity) {
	t.Helper()
	if !slices.Equal(before.nodes, after.nodes) || !slices.Equal(before.links, after.links) {
		t.Fatalf("SemReg identities changed: before=%+v after=%+v", before, after)
	}
}

func testRegisteredReplaySingleRole(t *testing.T, recorded twoHostRecording, network replayNetwork, publishes bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	factory := newReplayOwner(recorded.Expected.OutputHz)
	name := "replay-consumer"
	if publishes {
		name = "replay-publisher"
	}
	peer := startReplayPeer(t, recorded, network, name, publishes, !publishes)
	instance := replayInstance(t, filepath.Join(replayRoot(t), "node"), network, name, peer)
	site := openReplayHost(t, ctx, factory, instance)
	connection := pairReplay(t, ctx, site, instance.Instance, peer, factory)
	if publishes {
		captureReplaySource(t, ctx, site, recorded, "", "", semreg.FreshnessFresh)
		connection.requireClientPair(t, ctx)
		return
	}
	feature := connection.inverter(t, ctx, model.FeatureTypeTypeMeasurement)
	connection.requireRead(t, ctx, feature, recorded.Expected.OutputHz)
}

func testRegisteredReplayIsolation(t *testing.T, recorded twoHostRecording, network replayNetwork) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	root := replayRoot(t)
	east := startReplayPeer(t, recorded, network, "replay-east", true, true)
	west := startReplayPeer(t, recorded, network, "replay-west", true, true)
	eastConfig := replayInstance(t, filepath.Join(root, "east"), network, "east", east)
	westConfig := replayInstance(t, filepath.Join(root, "west"), network, "west", west)
	firstOwner := newReplayOwner(recorded.Expected.OutputHz)
	first := openReplayHost(t, ctx, firstOwner, eastConfig, westConfig)
	eastConnection := pairReplay(t, ctx, first, eastConfig.Instance, east, firstOwner)
	eastIdentity, eastAsset := captureReplaySource(t, ctx, first, recorded, "", "", semreg.FreshnessFresh)
	westConnection := pairReplay(t, ctx, first, westConfig.Instance, west, firstOwner)
	westIdentity, westAsset := captureReplaySource(t, ctx, first, recorded, "", eastAsset, semreg.FreshnessFresh)
	eastFeature := eastConnection.inverter(t, ctx, model.FeatureTypeTypeMeasurement)
	westFeature := westConnection.inverter(t, ctx, model.FeatureTypeTypeMeasurement)
	if eastAsset == westAsset || eastConnection.ski == westConnection.ski || *eastFeature.Device == *westFeature.Device ||
		slices.Equal(eastIdentity.nodes, westIdentity.nodes) || slices.Equal(eastIdentity.links, westIdentity.links) {
		t.Fatal("distinct replay instances share a node, source or link identity")
	}
	for _, item := range []struct {
		connection replayConnection
		feature    *model.FeatureAddressType
	}{{eastConnection, eastFeature}, {westConnection, westFeature}} {
		item.connection.requireClientPair(t, ctx)
		item.connection.subscription(t, ctx, item.feature, false)
	}
	requireReplay(t, (<-firstOwner.ready).update(ctx, recorded.Expected.UpdatedHz, "2"))
	eastConnection.requireNotifications(t, ctx, eastFeature, recorded.Expected.UpdatedHz, true)
	westConnection.requireNotifications(t, ctx, westFeature, recorded.Expected.UpdatedHz, true)
	replayStop(t, ctx, first, eastConfig)
	replayStop(t, ctx, first, westConfig)
	eastConnection.waitClosed(t, ctx)
	westConnection.waitClosed(t, ctx)

	reopenedOwner := newReplayOwner(recorded.Expected.OutputHz)
	reopened := openReplayHost(t, ctx, reopenedOwner, eastConfig, westConfig)
	resumedEast := replayReconnect(t, ctx, reopened, eastConfig.Instance, eastConnection)
	resumedWest := replayReconnect(t, ctx, reopened, westConfig.Instance, westConnection)
	resumedEast.requireClientPair(t, ctx)
	resumedWest.requireClientPair(t, ctx)
	captureReplaySource(t, ctx, reopened, recorded, eastAsset, "", semreg.FreshnessFresh)
	captureReplaySource(t, ctx, reopened, recorded, westAsset, "", semreg.FreshnessFresh)
	setting := <-reopenedOwner.ready
	requireReplay(t, setting.update(ctx, recorded.Expected.UpdatedHz, "2"))
	resumedEast.requireNotifications(t, ctx, eastFeature, recorded.Expected.UpdatedHz, true)
	resumedWest.requireNotifications(t, ctx, westFeature, recorded.Expected.UpdatedHz, true)
	requireReplay(t, replayPairingCall(ctx, reopened, eastConfig.Instance, "untrust", map[string]any{"ski": east.ski}))
	resumedEast.waitClosed(t, ctx)
	waitReplay(t, ctx, "revocation withdraws the east SemReg source", func() bool {
		for _, snapshot := range captureReplayCut(t, ctx, reopened).Snapshots {
			if snapshot.AssetID == eastAsset {
				for _, envelope := range snapshot.Facts {
					if envelope.Key.FactID == recorded.Expected.InboundFact && len(envelope.Candidates) != 0 {
						return false
					}
				}
			}
		}
		return true
	})
	resumedWest.requireClientPair(t, ctx)
	resumedWest.requireUpdate(t, ctx, setting, westFeature, recorded.Expected.ReleasedHz, "3", true)
}

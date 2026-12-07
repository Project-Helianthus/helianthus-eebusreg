package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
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
	_, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceCurrent, "1"))
	requireReplayOmission(t, resumeReplayCut(t, ctx, input), asset)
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
	_, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceCurrent, "1"))
	requireReplayOmission(t, resumeReplayCut(t, ctx, input), asset)
}

func (connection replayConnection) observePartialAndWithdrawal(t *testing.T, ctx context.Context, site *host.Site, owner, shadow *replayOwner, target *model.FeatureAddressType, recoveredHz int64) {
	t.Helper()
	asset := replayAsset(t, captureReplayCut(t, ctx, site))
	input := owner.session.SemanticInput()
	_, err := input.Capture(ctx, semdriver.Filter{})
	requireReplay(t, err)
	requireReplay(t, shadow.setResource(ctx, semreg.ResourceCurrent, "1"))
	requireReplayOmission(t, resumeReplayCut(t, ctx, input), asset)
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
	if replayRaceEnabled && runtime.GOOS == "linux" {
		t.Skip("Linux race runs omit the registered two-host replay until helianthus-eebusreg issue 453 is resolved.")
	}
	recorded := readTwoHostRecording(t)
	network := replayNetworkForTest(t)
	t.Run("values_limit_withdrawal_and_retention", func(t *testing.T) {
		testRegisteredReplayLifecycle(t, recorded, network)
	})
	t.Run("two_instances_and_revocation", func(t *testing.T) {
		testRegisteredReplayIsolation(t, recorded, network)
	})
	t.Run("publish_only", func(t *testing.T) {
		testRegisteredReplaySingleRole(t, recorded, network, true)
	})
	t.Run("consume_only", func(t *testing.T) {
		testRegisteredReplaySingleRole(t, recorded, network, false)
	})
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
	connection.requireUpdate(t, ctx, firstSetting, feature, recorded.Expected.UpdatedHz, "2", true)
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

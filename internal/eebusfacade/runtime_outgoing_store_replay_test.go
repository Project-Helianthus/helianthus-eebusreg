//go:build linux || darwin

package eebusfacade

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusstore"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
)

func TestOutgoingAttemptPublishesWithNativeStoreAndWitness(t *testing.T) {
	root := filepath.Join(canonicalRuntimeTempDir(t), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	rootBinding, err := nativeProtectedRootBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := openNativeProtectedWitness(root, sha256.Sum256([]byte("synthetic host")))
	if err != nil {
		t.Fatal(err)
	}
	key := witness.keyMaterial()
	provider := &nativeProtectedIdentityProvider{
		key: key, rootBinding: rootBinding, witness: witness,
		anchorIdentity: nativeProtectedDerive(key[:], "anchor", rootBinding[:]),
	}
	binding := eebusstore.KeyProviderBinding{ID: nativeProtectedProviderID, Version: nativeProtectedProviderVersion, Provider: provider}
	bootstrap, outcome := eebusstore.OpenAssociationBridge(root, []eebusstore.KeyProviderBinding{binding})
	if bootstrap == nil {
		t.Fatalf("bootstrap store: %s", outcome)
	}
	ctx := context.Background()
	bootstrapErr := bootstrapNativeProtectedIdentity(ctx, bootstrap, provider)
	view, outcome := bootstrap.ReloadControl(ctx)
	closeErr := bootstrap.Close()
	if bootstrapErr != nil || closeErr != nil || outcome != "opened_current" || !provider.restoreAnchor(view) {
		t.Fatalf("bootstrap=%v reload=%s close=%v", bootstrapErr, outcome, closeErr)
	}
	material, err := nativeProtectedMaterialFromControl(root, view, provider, binding)
	if err != nil {
		t.Fatal(err)
	}
	startCtx, cancelStart := context.WithCancel(ctx)
	defer cancelStart()
	resources, err := classifyRuntimeFirstTrust(startCtx, RuntimeConfig{StateRoot: root}, material, defaultRuntimeDependencies)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := resources.Close(); err != nil {
			t.Error(err)
		}
	})
	cancelStart()
	coordinator := resources.coordinator
	bridge := newOperatorAdminV1Bridge(coordinator, newOperatorAdminV1BridgeServiceSpy(), &msp04cOrdinalReader{next: 700})
	attachOperatorAdminV1TestActionFacade(bridge)
	_, failure := bridge.openOperatorAdminV1(ctx, time.Minute)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	coordinator.visiblePairingCandidatesUpdated([]shipapi.PairingCandidateRef{{
		CandidateRef: "synthetic-peer", SKI: operatorAdminV1BridgeTestSKI,
	}})
	snapshot, failure := bridge.snapshotOperatorAdminV1(ctx)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	if len(snapshot.discovered) != 1 {
		t.Fatalf("discovered peers = %d, want 1", len(snapshot.discovered))
	}
	selection, _, failure := bridge.selectOperatorAdminV1(ctx, snapshot.discovered[0].reference, operatorAdminV1BridgeTestSKI)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	connectCtx, cancelConnect := context.WithCancel(ctx)
	defer cancelConnect()
	_, failure = bridge.connectOperatorAdminV1(connectCtx, selection)
	requireOperatorAdminV1BridgeSuccess(t, failure)
	cancelConnect()
	outgoing := newFirstTrustOutgoingAttemptBridge(resources)
	t.Cleanup(func() {
		if err := outgoing.shutdown(); err != nil {
			t.Error(err)
		}
	})
	handle, err := outgoing.Prepare(issue75SHIPRequest(operatorAdminV1BridgeTestSKI, "127.0.0.1"))
	if err != nil {
		t.Fatalf("prepare: %v, state=%s/%s/%s", err, coordinator.state(), coordinator.recoveryState(), coordinator.recoveryReason())
	}
	permit, err := outgoing.AuthorizeLaunch(handle)
	if err != nil || permit.Decision != shipapi.OutgoingAttemptDecisionPermit {
		t.Fatalf("authorize: %v decision=%v, state=%s/%s/%s", err, permit.Decision, coordinator.state(), coordinator.recoveryState(), coordinator.recoveryReason())
	}
	outgoing.bindConnectedRemote(func(ski string) bool { return ski == operatorAdminV1BridgeTestSKI })
	outgoing.OutgoingAttemptConnectionClosed(operatorAdminV1BridgeTestSKI, false, permit.Metadata)
	current, outcome := resources.store.ReloadControl(ctx)
	if outcome != "opened_current" || len(current.control.attempts) != 0 {
		t.Fatalf("reload after duplicate dial: outcome=%s attempts=%d", outcome, len(current.control.attempts))
	}
	scope := firstTrustRuntimeRetryScope(operatorAdminV1BridgeTestSKI)
	state, count, _, ok := coordinator.retryState(scope)
	if !ok || state != "RETRY_READY" || count != 0 || permit.Context.Err() == nil {
		t.Fatalf("retired duplicate dial: retry=%s/%d/%t context=%v", state, count, ok, permit.Context.Err())
	}
}

package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type existingInstallation struct {
	runtime eebusruntime.Runtime
	admin   eebusruntime.AdminV1
	actions int
}

func startExistingInstallation(t *testing.T, ctx context.Context, config eebusruntime.Config) *existingInstallation {
	t.Helper()
	installed, admin, err := eebusruntime.NewOperatorRuntimeV1(config)
	requireReplay(t, err)
	t.Cleanup(func() { requireReplay(t, installed.Shutdown()) })
	requireReplay(t, installed.Start(ctx))
	return &existingInstallation{runtime: installed, admin: admin}
}

func (existing *existingInstallation) view(t *testing.T, ctx context.Context, view eebusruntime.AdminViewV1) eebusruntime.AdminSnapshotV1 {
	t.Helper()
	snapshot, failure := existing.admin.Snapshot(ctx, eebusruntime.AdminSnapshotRequestV1{View: view})
	if failure != nil {
		t.Fatalf("existing installation %s view: %s (%v)", view, failure.Code, ctx.Err())
	}
	return snapshot
}

func (existing *existingInstallation) precondition(snapshot eebusruntime.AdminSnapshotV1) eebusruntime.MutationPreconditionV1 {
	existing.actions++
	return eebusruntime.MutationPreconditionV1{
		IdempotencyKey: fmt.Sprintf("existing-%d", existing.actions), ExpectedStateRevision: snapshot.StateRevision,
	}
}

func (existing *existingInstallation) connect(t *testing.T, ctx context.Context, ski string) bool {
	t.Helper()
	snapshot := existing.view(t, ctx, eebusruntime.AdminViewV1Discovered)
	index := slices.IndexFunc(snapshot.Discovered, func(row eebusruntime.DiscoveredPartnerV1) bool { return row.SKI == ski })
	if index < 0 {
		return false
	}
	selected, failure := existing.admin.Select(ctx, eebusruntime.SelectRequestV1{
		MutationPreconditionV1: existing.precondition(snapshot), Observation: snapshot.Discovered[index].Observation, ExpectedSKI: ski,
	})
	if failure == nil {
		snapshot.StateRevision = selected.StateRevision
		_, failure = existing.admin.Connect(ctx, eebusruntime.ConnectRequestV1{
			MutationPreconditionV1: existing.precondition(snapshot), Selection: selected.Selection,
		})
	}
	if failure == nil {
		return true
	}
	if !replayConnectStale(string(failure.Code)) {
		t.Fatalf("existing installation connect: %s", failure.Code)
	}
	return false
}

func (existing *existingInstallation) confirm(t *testing.T, ctx context.Context, ski string) bool {
	t.Helper()
	snapshot := existing.view(t, ctx, eebusruntime.AdminViewV1Candidate)
	index := slices.IndexFunc(snapshot.Candidates, func(row eebusruntime.CandidateV1) bool { return row.SKI == ski && row.AssociationComplete })
	if index < 0 {
		return false
	}
	_, failure := existing.admin.Confirm(ctx, eebusruntime.ConfirmRequestV1{
		MutationPreconditionV1: existing.precondition(snapshot), Candidate: snapshot.Candidates[index].Candidate, ExpectedSKI: ski,
	})
	if failure != nil && failure.Code != eebusruntime.AdminErrorCodeV1CandidateExpired && !replayConnectStale(string(failure.Code)) {
		t.Fatalf("existing installation confirm: %s", failure.Code)
	}
	return failure == nil
}

func (existing *existingInstallation) pair(t *testing.T, ctx context.Context, peer *replayPeer) (string, replayConnection) {
	t.Helper()
	snapshot := existing.view(t, ctx, eebusruntime.AdminViewV1Trusted)
	if _, failure := existing.admin.OpenPairingWindow(ctx, eebusruntime.OpenPairingWindowRequestV1{
		MutationPreconditionV1: existing.precondition(snapshot), Duration: 5 * time.Minute,
	}); failure != nil {
		t.Fatalf("existing installation pairing window: %s", failure.Code)
	}
	waitReplay(t, ctx, "existing installation connects to its partner", func() bool { return existing.connect(t, ctx, peer.ski) })
	connection := nextReplayConnection(t, ctx, peer)
	waitReplay(t, ctx, "existing installation confirms its partner", func() bool { return existing.confirm(t, ctx, peer.ski) })
	waitReplay(t, ctx, "existing installation trusts its partner", func() bool {
		snapshot = existing.view(t, ctx, eebusruntime.AdminViewV1Trusted)
		return len(snapshot.Trusted) == 1 && snapshot.Trusted[0].SKI == peer.ski
	})
	if connection.ski != snapshot.LocalSKI {
		t.Fatal("the partner saw another local SKI than the installation reported")
	}
	return snapshot.LocalSKI, connection
}

func hostedOutcome(ctx context.Context, site *host.Site, name string, input map[string]any) (_ tree.Outcome, err error) {
	cut, err := site.Cut(ctx)
	if err != nil {
		return tree.Outcome{}, err
	}
	defer func() { err = errors.Join(err, cut.Close()) }()
	encoded, err := json.Marshal(input)
	if err != nil {
		return tree.Outcome{}, err
	}
	method := tree.MethodRef(replayNativeKey(eebusdriver.PrimaryInstance, name, tree.KeywordMethods).String())
	prepared, err := cut.Prepare(ctx, host.MethodSelection{Method: method, Input: tree.Input{Encoded: encoded}})
	if err != nil {
		return tree.Outcome{}, err
	}
	receipt, err := site.Invoke(ctx, prepared)
	if err != nil {
		return tree.Outcome{}, err
	}
	return site.WaitOutcome(ctx, receipt.ID)
}

func callHostedMethod[T any](t *testing.T, ctx context.Context, site *host.Site, name string, input map[string]any) T {
	t.Helper()
	outcome, err := hostedOutcome(ctx, site, name, input)
	requireReplay(t, err)
	if outcome.Error != "" {
		t.Fatalf("%s: %s", name, outcome.Error)
	}
	var reply struct {
		Data T `json:"data"`
	}
	requireReplay(t, json.Unmarshal(outcome.Native, &reply))
	return reply.Data
}

type hostedStatus struct {
	Window         string `json:"pairing_window"`
	TrustedCount   int    `json:"trusted_count"`
	ConnectedCount int    `json:"connected_count"`
	Readiness      struct {
		State string `json:"eebus_readiness"`
	} `json:"readiness"`
}

type hostedPartners struct {
	Partners []struct {
		RemoteSKI string `json:"remote_ski"`
	} `json:"partners"`
}

func requireOneLiveRuntime(t *testing.T, ctx context.Context, site *host.Site, network replayNetwork, config eebusruntime.Config) {
	t.Helper()
	live := 0
	for _, planned := range site.Runtime().Plan().Instances {
		if planned.Ref.Driver == eebusdriver.Kind {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("the host runs %d eeBUS instances, want one", live)
	}
	config.ListenAddress = replayEndpoint(network.address, reserveReplayPortOn(t, network.address))
	second, err := eebusruntime.New(config)
	requireReplay(t, err)
	startErr := second.Start(ctx)
	requireReplay(t, second.Shutdown())
	if startErr == nil {
		t.Fatal("a second runtime started on the state root of the hosted instance")
	}
}

func requireKeptTrust(t *testing.T, ctx context.Context, site *host.Site, ski string) {
	t.Helper()
	status := callHostedMethod[hostedStatus](t, ctx, site, "status", map[string]any{})
	if status.Readiness.State != "READY" || status.TrustedCount != 1 || status.Window != "closed" {
		t.Fatalf("status after the driver opened the state root = %+v", status)
	}
	partners := callHostedMethod[hostedPartners](t, ctx, site, "partners", map[string]any{"view": "trusted"})
	if len(partners.Partners) != 1 || partners.Partners[0].RemoteSKI != ski {
		t.Fatalf("trusted partners after the driver opened the state root = %+v", partners)
	}
}

func TestRegisteredPeerKeepsTrustFromExistingStateRoot(t *testing.T) {
	recorded := readTwoHostRecording(t)
	network := replayNetworkForTest(t)
	runReplayWithSHIPLog(t, "existing_state_root", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		peer := startReplayPeer(t, recorded, network, "existing", true, true)
		instance := replayInstance(t, filepath.Join(replayRoot(t), "node"), network, string(eebusdriver.PrimaryInstance), peer)
		var config eebusruntime.Config
		requireReplay(t, json.Unmarshal(instance.Options, &config))

		existing := startExistingInstallation(t, ctx, config)
		localSKI, connection := existing.pair(t, ctx, peer)
		requireReplay(t, existing.runtime.Shutdown())
		connection.waitClosed(t, ctx)

		owner := newReplayOwner(recorded.Expected.OutputHz)
		site := openReplayHost(t, ctx, owner, instance)
		requireKeptTrust(t, ctx, site, peer.ski)
		requireOneLiveRuntime(t, ctx, site, network, config)
		reconnected := replayReconnect(t, ctx, site, instance.Instance, connection)
		if reconnected.ski != localSKI {
			t.Fatal("the registered instance uses another local SKI than the existing installation")
		}
		waitReplay(t, ctx, "trusted partner connected without pairing", func() bool {
			status := callHostedMethod[hostedStatus](t, ctx, site, "status", map[string]any{})
			if status.Window != "closed" || status.TrustedCount != 1 {
				t.Fatalf("status while the trusted partner reconnects = %+v", status)
			}
			return status.ConnectedCount == 1
		})
		requireKeptTrust(t, ctx, site, peer.ski)
	})
}

func TestDriverNamespaceHasSurfaceNames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	network := replayNetworkForTest(t)
	peer := &replayPeer{ski: strings.Repeat("a", 40)}
	instance := replayInstance(t, filepath.Join(replayRoot(t), "node"), network, string(eebusdriver.PrimaryInstance), peer)
	site := openReplayHost(t, ctx, newReplayOwner(50), instance)
	// Partners the test does not configure, announced as another test run on this computer announces its own.
	others := []string{
		startReplayPeer(t, twoHostRecording{}, network, "namespace-east", false, false).ski,
		startReplayPeer(t, twoHostRecording{}, network, "namespace-west", false, false).ski,
	}
	waitReplay(t, ctx, "the driver lists the announced partners", func() bool {
		body, err := readReplayNative(ctx, site, instance.Instance, "remotes")
		requireReplay(t, err)
		return strings.Contains(string(body), others[0]) && strings.Contains(string(body), others[1])
	})
	cut, err := site.Cut(ctx)
	requireReplay(t, err)
	defer func() { requireReplay(t, cut.Close()) }()

	graphQL := regexp.MustCompile(`^[_A-Za-z][_0-9A-Za-z]*$`)
	verbs := map[tree.EntryKind][]tree.Verb{
		tree.EntryAttribute: {tree.VerbDescribe, tree.VerbRead},
		tree.EntryMethod:    {tree.VerbDescribe, tree.VerbPrepare, tree.VerbCall},
		tree.EntryView:      {tree.VerbDescribe},
	}
	found := map[tree.EntryKind][]string{}
	remoteNode := regexp.MustCompile(`^[0-9a-f]{40}$`)
	left := map[string]bool{}
	_, err = cut.Walk(ctx, host.WalkFilter{PageSize: 100}, func(entry host.WalkEntry) error {
		descriptor := entry.Descriptor
		if descriptor.Domain != tree.KeywordNative || descriptor.Instance.Driver != eebusdriver.Kind || descriptor.Kind == tree.EntryNode {
			return nil
		}
		if descriptor.Namespace != semdriver.NamespaceID(eebusdriver.Kind) {
			return fmt.Errorf("%s is in namespace %q", descriptor.Ref, descriptor.Namespace)
		}
		for _, verb := range verbs[descriptor.Kind] {
			name, err := tree.DriverNames(descriptor.Namespace, verb, string(descriptor.Ref))
			if err != nil {
				return errors.Join(fmt.Errorf("%s %s", verb, descriptor.Ref), err)
			}
			if !graphQL.MatchString(name.GraphQL) || name.GraphQL != "eebusreg_"+string(verb) || name.MCP != "eebusreg_v1_"+string(verb) || name.Key != string(descriptor.Ref) {
				return fmt.Errorf("%s %s has names %+v", verb, descriptor.Ref, name)
			}
		}
		if descriptor.Kind != tree.EntryView {
			key, err := tree.ParseKey(string(descriptor.Ref))
			if err != nil {
				return errors.Join(fmt.Errorf("node of %s", descriptor.Ref), err)
			}
			// The driver names the node of a remote by its SKI. Only the entries of the other nodes are fixed.
			if node := string(key.Node.Transport); remoteNode.MatchString(node) && node != peer.ski {
				left[node] = true
				return nil
			}
		}
		found[descriptor.Kind] = append(found[descriptor.Kind], descriptor.Local)
		return nil
	})
	requireReplay(t, err)
	if !left[others[0]] || !left[others[1]] {
		t.Fatalf("the walk met no node for an announced partner: left out %v, announced %q", left, others)
	}
	for kind, want := range map[tree.EntryKind][]string{
		tree.EntryAttribute: {"pairing_status", "remotes", "sources"},
		tree.EntryMethod: {
			"cancel", "close_pairing_window", "confirm", "connect", "connect_with_pin", "features_data_get",
			"features_data_set", "features_get", "mutations_get", "mutations_rollback", "open_pairing_window", "pairing_status_get",
			"partners", "retry_trusted", "runtime_status_get", "select", "services_get", "services_list",
			"sessions_get", "sessions_list", "snapshot_capture", "snapshot_drop", "spine", "status",
			"topology_get", "untrust",
		},
		tree.EntryView: {"remotes"},
	} {
		got := found[kind]
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s entries = %q, want %q", kind, got, want)
		}
	}
}

func TestOperatorSocketReachesHostedMethods(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the operator socket needs Linux peer credentials")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	peer := &replayPeer{ski: strings.Repeat("a", 40)}
	root := filepath.Join(replayRoot(t), "node")
	instance := replayInstance(t, root, replayNetworkForTest(t), string(eebusdriver.PrimaryInstance), peer)
	factory := eebusdriver.NewFactory()
	site, err := host.Open(ctx, host.Config{
		InstallationKey: replayInstallation, BridgeID: replayBridge, StateDir: t.TempDir(), Instances: []host.InstanceConfig{instance},
	}, factory)
	requireReplay(t, err)
	t.Cleanup(func() { requireReplay(t, site.Close(context.Background())) })
	requireReplay(t, site.Start(ctx))
	requireReplay(t, site.WaitInitial(ctx))
	stop, err := factory.ServeOperator(eebusdriver.PrimaryInstance, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		outcome, err := hostedOutcome(request.Context(), site, strings.TrimPrefix(request.URL.Path, "/"), map[string]any{})
		if err != nil {
			http.Error(writer, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = writer.Write(outcome.Native)
	}))
	requireReplay(t, err)
	defer func() { requireReplay(t, stop(context.Background())) }()

	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(root+"-operator", "operator-mcp.sock"))
	}}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Get("http://operator/runtime_status_get")
	requireReplay(t, err)
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	requireReplay(t, err)
	if !strings.Contains(string(raw), `"mask_tier":"raw"`) {
		t.Fatalf("reply on the operator socket = %s", raw)
	}
	redacted, err := hostedOutcome(ctx, site, "runtime_status_get", map[string]any{})
	requireReplay(t, err)
	if !strings.Contains(string(redacted.Native), `"mask_tier":"redacted"`) {
		t.Fatalf("reply to an ordinary caller = %s", redacted.Native)
	}
}

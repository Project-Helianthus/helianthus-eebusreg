package eebusfacade_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipcert "github.com/Project-Helianthus/helianthus-ship-go/cert"
	"github.com/Project-Helianthus/helianthus-ship-go/hub"
	"github.com/Project-Helianthus/helianthus-ship-go/mdns"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

const (
	identityManufacturer = "SyntheticBrand"
	identitySerial       = "SYNTHETIC-SERIAL-1"
	identityInstance     = semdriver.InstanceKey("instance.identity")
)

type identityPeer struct {
	local *spine.DeviceLocal
	subs  *session.Instance
	hub   *hub.Hub
	ski   string
	grid  spineapi.FeatureLocalInterface
	mu    sync.Mutex
	link  *identityLink
}

type identityLink struct {
	ski      string
	closed   chan struct{}
	receiver func() *spine.DeviceRemote
	writer   shipapi.ShipConnectionDataWriterInterface
	readback atomic.Pointer[settingReadback]
}

func (link *identityLink) HandleShipPayloadMessage(payload []byte) {
	if readback := link.readback.Load(); readback != nil {
		readback.received(payload)
	}
	link.receiver().HandleShipPayloadMessage(payload)
}

func (link *identityLink) WriteShipMessageWithPayload(payload []byte) {
	readback := link.readback.Load()
	if readback != nil {
		readback.sending(payload)
	}
	link.writer.WriteShipMessageWithPayload(payload)
	if readback != nil {
		readback.sent(payload)
	}
}

func (peer *identityPeer) SetupRemoteDevice(ski string, writer shipapi.ShipConnectionDataWriterInterface) shipapi.ShipConnectionDataReaderInterface {
	_ = peer.subs.Trust(ski, true)
	link := &identityLink{ski: ski, closed: make(chan struct{}), writer: writer}
	link.receiver = sync.OnceValue(func() *spine.DeviceRemote {
		return peer.local.SetupRemoteDevice(ski, link).(*spine.DeviceRemote)
	})
	peer.mu.Lock()
	peer.link = link
	peer.mu.Unlock()
	return link
}

func (peer *identityPeer) RemoteSKIConnected(ski string) { peer.subs.RemoteSKIConnected(nil, ski) }

func (peer *identityPeer) RemoteSKIDisconnected(ski string) {
	peer.mu.Lock()
	defer peer.mu.Unlock()
	peer.subs.RemoteSKIDisconnected(nil, ski)
	peer.local.RemoveRemoteDevice(ski)
	if peer.link != nil && peer.link.ski == ski {
		close(peer.link.closed)
		peer.link = nil
	}
}

func (peer *identityPeer) currentLink() *identityLink {
	peer.mu.Lock()
	defer peer.mu.Unlock()
	return peer.link
}

func (*identityPeer) AllowWaitingForTrust(string) bool                                  { return true }
func (*identityPeer) VisibleRemoteServicesUpdated([]shipapi.RemoteService)              {}
func (*identityPeer) ServiceShipIDUpdate(string, string)                                {}
func (*identityPeer) ServicePairingDetailUpdate(string, *shipapi.ConnectionStateDetail) {}

func identityNetwork(t *testing.T) (string, netip.Addr) {
	t.Helper()
	interfaces, err := net.Interfaces()
	requireIdentity(t, err)
	var name string
	var fallback netip.Addr
	for _, candidate := range interfaces {
		loopback := candidate.Flags&net.FlagLoopback != 0
		if candidate.Flags&(net.FlagUp|net.FlagMulticast) != net.FlagUp|net.FlagMulticast ||
			(!loopback && candidate.Flags&(net.FlagRunning|net.FlagPointToPoint) != net.FlagRunning) {
			continue
		}
		addresses, err := candidate.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			network, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			parsed, _ := netip.AddrFromSlice(network.IP)
			parsed = parsed.Unmap()
			if !parsed.Is4() {
				continue
			}
			if loopback {
				return candidate.Name, parsed
			}
			if !fallback.IsValid() {
				name, fallback = candidate.Name, parsed
			}
		}
	}
	if !fallback.IsValid() {
		t.Fatal("no multicast-capable interface with an IPv4 address")
	}
	return name, fallback
}

func identityPort(t *testing.T, address netip.Addr) netip.AddrPort {
	t.Helper()
	reservation, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(address, 0)))
	requireIdentity(t, err)
	port := uint16(reservation.Addr().(*net.TCPAddr).Port)
	requireIdentity(t, reservation.Close())
	return netip.AddrPortFrom(address, port)
}

// A grid connection point is no heating device: its manufacturer data is read
// only because every paired device states one.
func startIdentityPeer(t *testing.T, networkName string, address netip.Addr) *identityPeer {
	t.Helper()
	const name = "identity-peer"
	certificate, err := shipcert.CreateCertificate("", "Synthetic", "ZZ", name)
	requireIdentity(t, err)
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	requireIdentity(t, err)
	ski, err := shipcert.SkiFromCertificate(leaf)
	requireIdentity(t, err)
	local := spine.NewDeviceLocal("", "", "", name, "d:_n:"+name,
		model.DeviceTypeTypeEnergyManagementSystem, model.NetworkManagementFeatureSetTypeSmart)
	peer := &identityPeer{local: local, ski: ski}
	local.EntityForType(model.EntityTypeTypeDeviceInformation).
		FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceClassification, model.RoleTypeServer).
		SetData(model.FunctionTypeDeviceClassificationManufacturerData, &model.DeviceClassificationManufacturerDataType{
			BrandName:    util.Ptr(model.DeviceClassificationStringType(identityManufacturer)),
			SerialNumber: util.Ptr(model.DeviceClassificationStringType(identitySerial)),
		})
	grid := spine.NewEntityLocal(local, model.EntityTypeTypeGridConnectionPointOfPremises, []model.AddressEntityType{3}, 0)
	configuration := grid.GetOrAddFeature(model.FeatureTypeTypeDeviceConfiguration, model.RoleTypeServer)
	peer.grid = configuration
	key := model.DeviceConfigurationKeyIdType(1)
	for function, data := range map[model.FunctionType]any{
		model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData: &model.DeviceConfigurationKeyValueDescriptionListDataType{
			DeviceConfigurationKeyValueDescriptionData: []model.DeviceConfigurationKeyValueDescriptionDataType{{
				KeyId: &key, KeyName: util.Ptr(model.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor),
				ValueType: util.Ptr(model.DeviceConfigurationKeyValueTypeTypeScaledNumber), Unit: util.Ptr(model.UnitOfMeasurementTypepct),
			}},
		},
		model.FunctionTypeDeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{
				KeyId: &key, Value: &model.DeviceConfigurationKeyValueValueType{
					ScaledNumber: &model.ScaledNumberType{Number: util.Ptr(model.NumberType(35)), Scale: util.Ptr(model.ScaleType(0))},
				},
			}},
		},
	} {
		configuration.AddFunctionType(function, true, false)
		configuration.SetData(function, data)
	}
	local.AddEntity(grid)
	grid.AddUseCaseSupport(model.UseCaseActorTypeGridConnectionPoint, model.UseCaseNameTypeMonitoringOfGridConnectionPoint,
		"1.0.0", model.UseCaseDocumentSubRevisionRelease, true, []model.UseCaseScenarioSupportType{1})
	peer.subs, err = session.Attach(session.AttachConfig{Device: local, StateRoot: t.TempDir()})
	requireIdentity(t, err)
	t.Cleanup(func() { requireIdentity(t, peer.subs.Close()) })
	service := shipapi.NewServiceDetails(ski)
	service.SetShipID(name)
	service.SetDeviceType(string(model.DeviceTypeTypeEnergyManagementSystem))
	listen := identityPort(t, address)
	discovery := mdns.NewMDNS(ski, "Synthetic", name, service.DeviceType(), name, name, int(listen.Port()), []string{networkName}, mdns.MdnsProviderSelectionGoZeroConfOnly)
	peer.hub, err = hub.NewHubWithListenerPolicy(peer, discovery, int(listen.Port()), certificate, service,
		shipapi.ListenerPolicy{ListenAddress: listen, DiscoveryEnabled: true})
	requireIdentity(t, err)
	t.Cleanup(peer.hub.Shutdown)
	peer.hub.SetAutoAccept(true)
	requireIdentity(t, peer.hub.SetPairingRegistration(true))
	requireIdentity(t, peer.hub.StartWithPolicy())
	return peer
}

func requireIdentity(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func awaitIdentity(t *testing.T, ctx context.Context, what string, ready func() bool) {
	t.Helper()
	for !ready() {
		if ctx.Err() != nil {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// allocationRecorder is the public factory with the answers of the host's
// identity port written down on their way to the driver.
type allocationRecorder struct {
	*eebusdriver.Factory
	mu        sync.Mutex
	allocated map[semdriver.NodeKey]semreg.ResourceID
}

func (recorder *allocationRecorder) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	instance, err := recorder.Factory.Construct(ctx, plan)
	return recordedInstance{instance, recorder}, err
}

func (recorder *allocationRecorder) slots() map[string]semreg.ResourceID {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	slots := map[string]semreg.ResourceID{}
	for key, id := range recorder.allocated {
		slots[key.Anchor.Slot] = id
	}
	return slots
}

type recordedInstance struct {
	semdriver.Instance
	recorder *allocationRecorder
}

func (instance recordedInstance) Start(ctx context.Context, session semdriver.Session) error {
	identified, ok := session.(semdriver.ResourceIdentitySession)
	if !ok {
		return errors.New("the host session has no resource identity port")
	}
	return instance.Instance.Start(ctx, recordedSession{identified, instance.recorder})
}

type recordedSession struct {
	semdriver.ResourceIdentitySession
	recorder *allocationRecorder
}

func (session recordedSession) ResourceIdentity() semdriver.ResourceIdentity {
	return recordedIdentity{session.ResourceIdentitySession.ResourceIdentity(), session.recorder}
}

type recordedIdentity struct {
	semdriver.ResourceIdentity
	recorder *allocationRecorder
}

func (identity recordedIdentity) Allocate(key semdriver.NodeKey) (semreg.ResourceID, error) {
	id, err := identity.ResourceIdentity.Allocate(key)
	if err == nil {
		identity.recorder.mu.Lock()
		identity.recorder.allocated[key] = id
		identity.recorder.mu.Unlock()
	}
	return id, err
}

func openIdentityHost(t *testing.T, ctx context.Context, stateDir string, options []byte, factory semdriver.Factory) (*host.Site, func()) {
	t.Helper()
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.eebus", StateDir: stateDir,
		Instances: []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: identityInstance, Enabled: true, Options: options}},
	}, factory)
	requireIdentity(t, err)
	stop := sync.OnceFunc(func() {
		closing, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := site.Close(closing); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	requireIdentity(t, site.Start(ctx))
	requireIdentity(t, site.WaitInitial(ctx))
	status, err := site.Snapshot(life.Ref{Driver: eebusdriver.Kind, Instance: identityInstance})
	requireIdentity(t, err)
	if status.ObservedState != life.ObservedRunning {
		t.Fatalf("state = %s (%s)", status.ObservedState, status.Reason)
	}
	return site, stop
}

func identityKey(name string, facet tree.Keyword) tree.Key {
	segment, err := tree.NativeSegment(semdriver.NamespaceID(eebusdriver.Kind), semdriver.MemberID(name))
	if err != nil {
		panic(err)
	}
	return tree.Key{
		Node:  tree.NodePath{Installation: "installation.synthetic", Driver: eebusdriver.Kind, Instance: identityInstance},
		Facet: facet, Domain: tree.KeywordNative, Segment: segment,
	}
}

func identityCall(ctx context.Context, site *host.Site, name string, data map[string]any) (err error) {
	cut, err := site.Cut(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cut.Close()) }()
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	prepared, err := cut.Prepare(ctx, host.MethodSelection{
		Method: tree.MethodRef(identityKey(name, tree.KeywordMethods).String()), Input: tree.Input{Encoded: encoded},
	})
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

func pairIdentityPeer(t *testing.T, ctx context.Context, site *host.Site, ski string) {
	t.Helper()
	input := map[string]any{"ski": ski}
	requireIdentity(t, identityCall(ctx, site, "open_pairing_window", map[string]any{"duration_ns": int64(2 * time.Minute)}))
	var last error
	step := func(name string) func() bool {
		return func() bool {
			last = identityCall(ctx, site, name, input)
			return last == nil
		}
	}
	awaitIdentity(t, ctx, "select and connect", func() bool { return step("select")() && step("connect")() })
	awaitIdentity(t, ctx, "confirm", step("confirm"))
}

// publishedIdentity returns the resources of the peer by anchor slot and whether
// its curtailment factor is published as a fresh value.
func publishedIdentity(t *testing.T, ctx context.Context, site *host.Site) (map[string]semreg.ResourceID, bool) {
	t.Helper()
	graph, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	requireIdentity(t, err)
	resources := map[string]semreg.ResourceID{}
	available := false
	for _, snapshot := range graph.Snapshots {
		for _, resource := range snapshot.Resources {
			if slot := resource.Anchor.Slot; slot != nil && strings.HasPrefix(*slot, "device/d:_n:identity-peer") {
				resources[*slot] = resource.ResourceID
			}
		}
		for _, fact := range snapshot.Facts {
			if fact.Key.FactID != "infrastructure.limit.pv_curtailment_factor" {
				continue
			}
			for _, candidate := range fact.Candidates {
				available = available || candidate.Value != nil && candidate.Quality.Availability == semreg.AvailabilityAvailable &&
					candidate.Quality.Freshness == semreg.FreshnessFresh
			}
		}
	}
	return resources, available
}

func admittedClaims(t *testing.T, stateDir string) []semdriver.ManufacturerSerialClaim {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "identity", "checkpoint.json"))
	requireIdentity(t, err)
	var checkpoint struct {
		Serials []struct {
			Claim semdriver.ManufacturerSerialClaim `json:"claim"`
		} `json:"manufacturer_serials"`
	}
	requireIdentity(t, json.Unmarshal(data, &checkpoint))
	var claims []semdriver.ManufacturerSerialClaim
	for _, record := range checkpoint.Serials {
		claims = append(claims, record.Claim)
	}
	return claims
}

func awaitPublishedIdentity(t *testing.T, ctx context.Context, site *host.Site, peer *identityPeer, what string, available bool) map[string]semreg.ResourceID {
	t.Helper()
	var resources map[string]semreg.ResourceID
	t.Log("awaiting " + what)
	awaitIdentity(t, ctx, what, func() bool {
		if available {
			_ = identityCall(ctx, site, "retry_trusted", map[string]any{"ski": peer.ski})
		}
		var got bool
		resources, got = publishedIdentity(t, ctx, site)
		return got == available && (!available || len(resources) != 0)
	})
	return resources
}

func TestPairedPeerIdentityClaimIsAdmittedAndKept(t *testing.T) {
	if identityProofRaceEnabled() {
		requireIdentityProofWithoutRace(t)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	networkName, address := identityNetwork(t)
	peer := startIdentityPeer(t, networkName, address)
	root, err := os.MkdirTemp(os.TempDir(), "ei-")
	requireIdentity(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	root, err = filepath.EvalSymlinks(root)
	requireIdentity(t, err)
	options, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: filepath.Join(root, "node"), Interface: networkName, ListenAddress: identityPort(t, address),
		DiscoveryEnabled: true, PairingPolicy: eebusruntime.PairingPolicyClosed,
		Remotes: []eebusruntime.Remote{{SKI: peer.ski}},
	})
	requireIdentity(t, err)
	stateDir := t.TempDir()

	site, stop := openIdentityHost(t, ctx, stateDir, options, eebusdriver.NewFactory())
	pairIdentityPeer(t, ctx, site, peer.ski)
	first := awaitPublishedIdentity(t, ctx, site, peer, "first publication", true)
	var claim []semdriver.ManufacturerSerialClaim
	awaitIdentity(t, ctx, "admitted claim", func() bool {
		claim = admittedClaims(t, stateDir)
		return len(claim) != 0
	})
	rootID := first["device/d:_n:identity-peer/entity/3"]
	if len(claim) != 1 || claim[0].Manufacturer != identityManufacturer || claim[0].Serial != identitySerial ||
		rootID == "" || claim[0].Member.ID != rootID || claim[0].Member.Bridge != "bridge.eebus" {
		t.Fatalf("claims = %+v, resources = %v", claim, first)
	}

	previous := disconnectIdentityPeer(t, ctx, site, peer)
	_, reconnected := reconnectIdentityPeer(t, ctx, site, peer, previous)
	if !maps.Equal(first, reconnected) {
		t.Fatalf("reconnect changed identities: %v, %v", first, reconnected)
	}

	stop()
	recorder := &allocationRecorder{Factory: eebusdriver.NewFactory(), allocated: map[semdriver.NodeKey]semreg.ResourceID{}}
	restarted, _ := openIdentityHost(t, ctx, stateDir, options, recorder)
	awaitIdentity(t, ctx, "allocation after restart", func() bool {
		_ = identityCall(ctx, restarted, "retry_trusted", map[string]any{"ski": peer.ski})
		return len(recorder.slots()) != 0
	})
	if again := recorder.slots(); !maps.Equal(first, again) {
		t.Fatalf("restart changed identities: %v, %v", first, again)
	}
	after := admittedClaims(t, stateDir)
	if len(after) != 1 || after[0].Member.ID != rootID {
		t.Fatalf("claims after restart = %+v", after)
	}
}

func requireIdentityProofWithoutRace(t *testing.T) {
	t.Helper()
	const proof = "TestPairedPeerIdentityClaimIsAdmittedAndKept"
	command := exec.Command("go", "test", "-race=false", "-count=1", "-timeout", "6m", "-v", ".", "-run", "^"+proof+"$")
	environment := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GOWORK=") {
			environment = append(environment, entry)
		}
	}
	command.Env = append(environment, "GOWORK=off")
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: "+proof) {
		t.Fatalf("paired peer identity proof: %v\n%s", err, output)
	}
}

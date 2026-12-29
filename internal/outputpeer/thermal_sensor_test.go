package outputpeer_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebus-go/session"
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipcert "github.com/Project-Helianthus/helianthus-ship-go/cert"
	"github.com/Project-Helianthus/helianthus-ship-go/hub"
	"github.com/Project-Helianthus/helianthus-ship-go/mdns"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

const (
	thermalInstallation = "installation.thermal"
	thermalReceiver     = semdriver.InstanceKey("instance.thermal")
	outdoorElement      = "thermal.measurement.outdoor_air_temperature"
	terminalAirElement  = "thermal.measurement.terminal_unit_air_temperature"
	generatorElement    = "thermal.measurement.heat_generator_flow_temperature"

	thermalScenarioTime = 3 * time.Minute
	thermalPollInterval = 250 * time.Millisecond
	// A refused retry keeps one of the 128 replay entries of the receiver until
	// the admin revision moves, and a lost discovery may not move it.
	thermalRetryInterval = 3 * time.Second
)

// thermalOutputRuntime gives the output binding the node of a prepared service.
type thermalOutputRuntime struct {
	eebusruntime.Runtime
	node *eebusfacade.OutputNode
}

func (r *thermalOutputRuntime) OutputNode() (*eebusfacade.OutputNode, error) { return r.node, nil }

// thermalSender serves the device of a real output binding over SHIP.
type thermalSender struct {
	device  spineapi.DeviceLocalInterface
	binding *eebusruntime.OutputBinding
	subs    *session.Instance
	hub     *hub.Hub
	ski     string

	// held stands for the connection of the hub in a sender without a hub.
	held *shipapi.ConnectionStateDetail
	// events keeps the reports of the hub about its connections in one order.
	events sync.Mutex

	mu   sync.Mutex
	link *thermalLink
}

// thermalLink is one SHIP data link of the sender to the receiver.
type thermalLink struct {
	ski    string
	opened time.Time
	ended  chan struct{}
	device spineapi.DeviceLocalInterface
	writer shipapi.ShipConnectionDataWriterInterface

	// setupMu orders the setup of the SPINE peer and the end of the link.
	setupMu  sync.Mutex
	receiver shipapi.ShipConnectionDataReaderInterface
	retired  bool

	readsMu sync.Mutex
	reads   map[string]bool
}

// HandleShipPayloadMessage sets up the SPINE peer with the first frame: setup
// sends discovery, so it waits for the receiver. A frame of a retired link is
// dropped, because the peer of its SKI belongs to a later link.
func (link *thermalLink) HandleShipPayloadMessage(payload []byte) {
	link.setupMu.Lock()
	if link.receiver == nil && !link.retired {
		link.receiver = link.device.SetupRemoteDevice(link.ski, link.writer)
	}
	receiver, retired := link.receiver, link.retired
	link.setupMu.Unlock()
	if retired {
		return
	}
	receiver.HandleShipPayloadMessage(payload)
	link.recordRead(payload)
}

// recordRead notes the entity whose measurement values the receiver has read.
// The sender has answered the read by then.
func (link *thermalLink) recordRead(payload []byte) {
	var frame model.Datagram
	if json.Unmarshal(payload, &frame) != nil || len(frame.Datagram.Payload.Cmd) != 1 {
		return
	}
	header := frame.Datagram.Header
	if header.CmdClassifier == nil || *header.CmdClassifier != model.CmdClassifierTypeRead || header.AddressDestination == nil ||
		frame.Datagram.Payload.Cmd[0].MeasurementListData == nil {
		return
	}
	link.readsMu.Lock()
	defer link.readsMu.Unlock()
	link.reads[fmt.Sprint(header.AddressDestination.Entity)] = true
}

func (link *thermalLink) hasRead(entity spineapi.EntityLocalInterface) bool {
	link.readsMu.Lock()
	defer link.readsMu.Unlock()
	return link.reads[fmt.Sprint(entity.Address().Entity)]
}

func (sender *thermalSender) hasRead(entity spineapi.EntityLocalInterface) bool {
	link := sender.currentLink()
	return link != nil && link.hasRead(entity)
}

func (sender *thermalSender) currentLink() *thermalLink {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	return sender.link
}

// endLink retires the data link to a receiver, if there is one.
func (sender *thermalSender) endLink(ski string) {
	sender.mu.Lock()
	link := sender.link
	if link == nil || link.ski != ski {
		sender.mu.Unlock()
		return
	}
	sender.link = nil
	sender.mu.Unlock()
	// A setup that has begun ends before the peer is removed, and none follows.
	link.setupMu.Lock()
	link.retired = true
	link.setupMu.Unlock()
	sender.subs.RemoteSKIDisconnected(nil, ski)
	sender.device.RemoveRemoteDeviceConnection(ski)
	close(link.ended)
}

func (sender *thermalSender) SetupRemoteDevice(ski string, writer shipapi.ShipConnectionDataWriterInterface) shipapi.ShipConnectionDataReaderInterface {
	_ = sender.subs.Trust(ski, true)
	link := &thermalLink{ski: ski, opened: time.Now(), ended: make(chan struct{}), reads: map[string]bool{},
		device: sender.device, writer: writer}
	sender.events.Lock()
	defer sender.events.Unlock()
	sender.mu.Lock()
	defer sender.mu.Unlock()
	sender.link = link
	return link
}

// RemoteSKIConnected ends the link that the new connection supersedes: the hub
// does not report the closure of a superseded connection.
func (sender *thermalSender) RemoteSKIConnected(ski string) {
	sender.events.Lock()
	defer sender.events.Unlock()
	sender.endLink(ski)
	sender.subs.RemoteSKIConnected(nil, ski)
}

// heldConnection returns the state of the connection that the hub holds to a
// receiver, or nil. Without a connection the hub answers with the stored detail
// of the service, and with one it answers with a new detail. The stored detail
// may be replaced in between.
func (sender *thermalSender) heldConnection(ski string) *shipapi.ConnectionStateDetail {
	if sender.hub == nil {
		return sender.held
	}
	service := sender.hub.ServiceForSKI(ski)
	before := service.ConnectionStateDetail()
	detail := sender.hub.PairingDetailForSki(ski)
	if detail == before || detail == service.ConnectionStateDetail() {
		return nil
	}
	return detail
}

// establishedLink returns the current link once its connection exchanges data.
// SHIP asks for the link before it completes the handshake, and a disconnect in
// between aborts the handshake instead of closing a data link.
func (sender *thermalSender) establishedLink() (*thermalLink, string) {
	link := sender.currentLink()
	if link == nil {
		return nil, "no link"
	}
	held := sender.heldConnection(link.ski)
	if held == nil {
		return nil, "link without a held connection"
	}
	if state := held.State(); state != shipapi.ConnectionStateCompleted {
		return nil, fmt.Sprintf("link in connection state %d", state)
	}
	if sender.currentLink() != link {
		return nil, "link superseded"
	}
	return link, "link established"
}

// RemoteSKIDisconnected also reports a connection that never became a data link.
// The hub releases a connection before it reports the closure, so the report can
// arrive when the next connection is already open. It names only the SKI: while
// the hub holds a connection, the report belongs to an earlier one. A link that
// did end then retires when the held connection is reported as connected or closed.
func (sender *thermalSender) RemoteSKIDisconnected(ski string) {
	sender.events.Lock()
	defer sender.events.Unlock()
	if sender.heldConnection(ski) != nil {
		return
	}
	sender.subs.RemoteSKIDisconnected(nil, ski)
	sender.endLink(ski)
}
func (*thermalSender) AllowWaitingForTrust(string) bool                                  { return true }
func (*thermalSender) VisibleRemoteServicesUpdated([]shipapi.RemoteService)              {}
func (*thermalSender) ServiceShipIDUpdate(string, string)                                {}
func (*thermalSender) ServicePairingDetailUpdate(string, *shipapi.ConnectionStateDetail) {}

func requireThermal(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func thermalDiscoveryNetwork(t *testing.T) (string, netip.Addr) {
	t.Helper()
	interfaces, err := net.Interfaces()
	requireThermal(t, err)
	name, address := thermalDiscoveryInterface(interfaces, (*net.Interface).Addrs)
	if !address.IsValid() {
		t.Fatal("no multicast-capable interface with a usable IPv4 address")
	}
	return name, address
}

// thermalDiscoveryInterface prefers multicast loopback and keeps the address
// paired with its interface so SHIP can use it for both discovery and TCP.
func thermalDiscoveryInterface(interfaces []net.Interface, interfaceAddrs func(*net.Interface) ([]net.Addr, error)) (string, netip.Addr) {
	const upMulticast = net.FlagUp | net.FlagMulticast
	var fallbackName string
	var fallbackAddr netip.Addr
	for _, candidate := range interfaces {
		if candidate.Flags&upMulticast != upMulticast {
			continue
		}
		loopback := candidate.Flags&net.FlagLoopback != 0
		if !loopback && (fallbackAddr.IsValid() || candidate.Flags&(net.FlagRunning|net.FlagPointToPoint) != net.FlagRunning) {
			continue
		}
		addresses, err := interfaceAddrs(&candidate)
		if err != nil {
			continue
		}
		for _, address := range addresses {
			network, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			ip, _ := netip.AddrFromSlice(network.IP)
			ip = ip.Unmap()
			unicast := ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
			if !ip.Is4() || !unicast {
				continue
			}
			if loopback {
				return candidate.Name, ip
			}
			fallbackName, fallbackAddr = candidate.Name, ip
			break
		}
	}
	return fallbackName, fallbackAddr
}

func TestThermalDiscoverySelectsAnAddressOnAMulticastInterface(t *testing.T) {
	const upMulticast = net.FlagUp | net.FlagMulticast
	loopback := net.Interface{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}
	multicastLoopback := net.Interface{Name: "lo", Flags: upMulticast | net.FlagLoopback}
	ethernet := net.Interface{Name: "eth0", Flags: upMulticast | net.FlagRunning}
	ipv6Only := net.Interface{Name: "eth1", Flags: ethernet.Flags}
	addresses := map[string][]net.Addr{
		"lo":   {&net.IPNet{IP: net.IPv4(127, 0, 0, 2), Mask: net.CIDRMask(8, 32)}},
		"eth0": {&net.IPNet{IP: net.IPv4(192, 0, 2, 10), Mask: net.CIDRMask(24, 32)}},
		"eth1": {&net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)}},
	}
	for _, test := range []struct {
		name       string
		interfaces []net.Interface
		wantName   string
		wantIP     netip.Addr
	}{
		{"loopback lacks multicast", []net.Interface{loopback, ipv6Only, ethernet}, ethernet.Name, netip.MustParseAddr("192.0.2.10")},
		{"multicast loopback takes precedence", []net.Interface{ethernet, multicastLoopback}, multicastLoopback.Name, netip.MustParseAddr("127.0.0.2")},
		{"no multicast IPv4 endpoint", []net.Interface{loopback, ipv6Only}, "", netip.Addr{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			name, address := thermalDiscoveryInterface(test.interfaces, func(candidate *net.Interface) ([]net.Addr, error) {
				return addresses[candidate.Name], nil
			})
			if name != test.wantName || address != test.wantIP {
				t.Fatalf("mDNS interface and address = (%q, %v), want (%q, %v)", name, address, test.wantName, test.wantIP)
			}
		})
	}
}

func thermalPort(t *testing.T, address netip.Addr) netip.AddrPort {
	t.Helper()
	reservation, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(address, 0)))
	requireThermal(t, err)
	port := reservation.Addr().(*net.TCPAddr).AddrPort().Port()
	requireThermal(t, reservation.Close())
	return netip.AddrPortFrom(address, port)
}

// newThermalSender returns a sender without a hub.
func newThermalSender(t *testing.T, interfaceName string) *thermalSender {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: interfaceName, ListenPort: 4711, ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
	}, "0123456789abcdef0123456789abcdef")
	requireThermal(t, err)
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.OpenOutputNode(eebusfacade.NewOutputServiceBackend(service))
	requireThermal(t, err)
	binding, err := eebusruntime.NewOutputBinding(&thermalOutputRuntime{node: node}, t.TempDir())
	requireThermal(t, err)
	sender := &thermalSender{device: service.LocalDevice(), binding: binding}
	sender.subs, err = session.Attach(session.AttachConfig{Device: sender.device, StateRoot: t.TempDir()})
	requireThermal(t, err)
	t.Cleanup(func() { requireThermal(t, sender.subs.Close()) })
	return sender
}

func startThermalSender(t *testing.T, interfaceName string, address netip.Addr) *thermalSender {
	t.Helper()
	const name = "thermal-sender"
	sender := newThermalSender(t, interfaceName)
	certificate, err := shipcert.CreateCertificate("", "Synthetic", "ZZ", name)
	requireThermal(t, err)
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	requireThermal(t, err)
	ski, err := shipcert.SkiFromCertificate(leaf)
	requireThermal(t, err)
	sender.ski = ski
	details := shipapi.NewServiceDetails(ski)
	details.SetShipID(name)
	details.SetDeviceType(string(model.DeviceTypeTypeEnergyManagementSystem))
	listen := thermalPort(t, address)
	// Browsers keep one service for each instance name, so another run needs another name.
	discovery := mdns.NewMDNS(ski, "Synthetic", name, details.DeviceType(), name, name+"-"+ski[:16], int(listen.Port()),
		[]string{interfaceName}, mdns.MdnsProviderSelectionGoZeroConfOnly)
	sender.hub, err = hub.NewHubWithListenerPolicy(sender, discovery, int(listen.Port()), certificate, details,
		shipapi.ListenerPolicy{ListenAddress: listen, DiscoveryEnabled: true})
	requireThermal(t, err)
	t.Cleanup(sender.hub.Shutdown)
	sender.hub.SetAutoAccept(true)
	requireThermal(t, sender.hub.SetPairingRegistration(true))
	requireThermal(t, sender.hub.StartWithPolicy())
	return sender
}

// withdraw removes one entity. A later entity at its address is unread again.
func (sender *thermalSender) withdraw(t *testing.T, resource string) {
	t.Helper()
	requireThermal(t, sender.binding.Withdraw(resource))
	if link := sender.currentLink(); link != nil {
		link.readsMu.Lock()
		defer link.readsMu.Unlock()
		clear(link.reads)
	}
}

// apply serves one temperature in hundredths of a kelvin. An empty text reports
// the element as missing.
func (sender *thermalSender) apply(t *testing.T, family, resource, element, hundredths string) {
	t.Helper()
	result := eebusruntime.LensResult{Family: family, ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true}
	if hundredths == "" {
		result.MissingElements = []string{element}
	} else {
		result.Facts = []eebusruntime.LensFact{{
			Element: element, Unit: "unit.kelvin",
			Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: hundredths, Exponent: -2},
			Quality: eebusruntime.LensQuality{Assertion: "observed"},
		}}
	}
	losses := sender.binding.Apply(result)
	if hundredths == "" != slices.Contains(losses, element) {
		t.Fatalf("losses of %s with reading %q: %v", resource, hundredths, losses)
	}
}

func openThermalReceiver(t *testing.T, ctx context.Context, interfaceName string, address netip.Addr, partner string) *host.Site {
	t.Helper()
	// The operator socket of the receiver needs a short path.
	root, err := os.MkdirTemp("", "th-")
	requireThermal(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	root, err = filepath.EvalSymlinks(root)
	requireThermal(t, err)
	options, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: filepath.Join(root, "node"), Interface: interfaceName, ListenAddress: thermalPort(t, address),
		DiscoveryEnabled: true, PairingPolicy: eebusruntime.PairingPolicyClosed,
		Remotes: []eebusruntime.Remote{{SKI: partner}},
	})
	requireThermal(t, err)
	site, err := host.Open(ctx, host.Config{
		InstallationKey: thermalInstallation, BridgeID: "bridge.thermal", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: thermalReceiver, Enabled: true, Options: options}},
	}, eebusdriver.NewFactory())
	requireThermal(t, err)
	t.Cleanup(func() {
		closing, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := site.Close(closing); err != nil {
			t.Error(err)
		}
	})
	requireThermal(t, site.Start(ctx))
	requireThermal(t, site.WaitInitial(ctx))
	return site
}

func thermalCall(ctx context.Context, site *host.Site, name string, input map[string]any) (err error) {
	cut, err := site.Cut(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cut.Close()) }()
	segment, err := tree.NativeSegment(semdriver.NamespaceID(eebusdriver.Kind), semdriver.MemberID(name))
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	method := tree.Key{
		Node:  tree.NodePath{Installation: thermalInstallation, Driver: eebusdriver.Kind, Instance: thermalReceiver},
		Facet: tree.KeywordMethods, Domain: tree.KeywordNative, Segment: segment,
	}
	prepared, err := cut.Prepare(ctx, host.MethodSelection{Method: tree.MethodRef(method.String()), Input: tree.Input{Encoded: encoded}})
	if err != nil {
		return err
	}
	receipt, err := site.Invoke(ctx, prepared)
	if err != nil {
		return err
	}
	outcome, err := site.WaitOutcome(ctx, receipt.ID)
	if err == nil && outcome.Error != "" {
		err = errors.New(outcome.Error)
	}
	return err
}

func awaitThermal(t *testing.T, ctx context.Context, what string, ready func() (bool, any)) {
	t.Helper()
	for {
		done, last := ready()
		if done {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("%s: last observation %v", what, last)
		}
		time.Sleep(thermalPollInterval)
	}
}

// isThermalReplacement reports whether current is another link to the receiver
// of previous.
func isThermalReplacement(previous, current *thermalLink) bool {
	return current != nil && current != previous && current.ski == previous.ski
}

// pairThermal pairs the receiver with the sender and connects once more: the
// first connection starts before the receiver trusts its partner.
func pairThermal(t *testing.T, ctx context.Context, site *host.Site, sender *thermalSender) {
	t.Helper()
	input := map[string]any{"ski": sender.ski}
	requireThermal(t, thermalCall(ctx, site, "open_pairing_window", map[string]any{"duration_ns": int64(2 * time.Minute)}))
	awaitThermal(t, ctx, "select and connect", func() (bool, any) {
		err := thermalCall(ctx, site, "select", input)
		if err == nil {
			err = thermalCall(ctx, site, "connect", input)
		}
		return err == nil, err
	})
	awaitThermal(t, ctx, "confirm", func() (bool, any) {
		err := thermalCall(ctx, site, "confirm", input)
		return err == nil, err
	})
	var previous *thermalLink
	awaitThermal(t, ctx, "first link established", func() (bool, any) {
		link, state := sender.establishedLink()
		previous = link
		return link != nil, state
	})
	reconnectThermal(t, ctx, site, sender, previous)
}

// thermalNextRetry returns the earliest time of another trusted retry after the
// answer to the one sent at sent, or the answer as an error when the retry must
// not be sent again. A temporary refusal has started no dial, and the end of the
// scenario is not an answer of the receiver.
func thermalNextRetry(ctx context.Context, sent time.Time, err error) (time.Time, error) {
	next := sent.Add(thermalRetryInterval)
	if err == nil || ctx.Err() != nil {
		return next, nil
	}
	switch eebusruntime.AdminErrorCodeV1(err.Error()) {
	case eebusruntime.AdminErrorCodeV1BackoffActive, eebusruntime.AdminErrorCodeV1CandidateBusy,
		eebusruntime.AdminErrorCodeV1DiscoveryUnavailable, eebusruntime.AdminErrorCodeV1ObservationStale,
		eebusruntime.AdminErrorCodeV1StateConflict:
		return next, nil
	}
	return time.Time{}, fmt.Errorf("trusted retry refused: %w", err)
}

// reconnectThermal ends the previous link and waits for the first publication
// that the receiver observed on a replacement. The sender keeps its trust: a
// safe SHIP close takes half a second, and the receiver may dial again in that
// time. The hub then supersedes the closing connection or refuses the dial,
// depending on the order of the two SKIs.
func reconnectThermal(t *testing.T, ctx context.Context, site *host.Site, sender *thermalSender, previous *thermalLink) {
	t.Helper()
	entities := sender.device.Entities()
	outdoor := entities[len(entities)-1]
	sender.hub.DisconnectSKI(previous.ski, "reconnect")
	select {
	case <-previous.ended:
	case <-ctx.Done():
		t.Fatal("the first link was not retired")
	}
	accepted, answer, due := false, "", time.Time{}
	awaitThermal(t, ctx, "trusted reconnect and first publication", func() (bool, any) {
		link := sender.currentLink()
		if !isThermalReplacement(previous, link) {
			if now := time.Now(); !accepted && !now.Before(due) {
				err := thermalCall(ctx, site, "retry_trusted", map[string]any{"ski": sender.ski})
				if next := fmt.Sprint(err); next != answer {
					answer = next
					t.Logf("trusted retry: %s", answer)
				}
				accepted = err == nil
				due, err = thermalNextRetry(ctx, now, err)
				requireThermal(t, err)
			}
			return false, fmt.Sprintf("no replacement link, trusted retry accepted=%t (%s)", accepted, answer)
		}
		if !link.hasRead(outdoor) {
			return false, "replacement link open, outdoor measurement not read"
		}
		published := receivedTemperatures(t, ctx, site, link.opened)
		return len(published) != 0 && sender.currentLink() == link,
			fmt.Sprintf("outdoor measurement read on the replacement link, published since it opened: %v", published)
	})
	// The hub names only the SKI, so a late report of the first closure looks like this.
	link := sender.currentLink()
	sender.RemoteSKIDisconnected(previous.ski)
	if !isThermalReplacement(previous, link) || sender.currentLink() != link {
		t.Fatal("a late report of the first closure ended the replacement link")
	}
}

// receivedTemperatures returns every usable thermal quantity the receiver holds
// and observed at or after since. The zero time selects all of them.
func receivedTemperatures(t *testing.T, ctx context.Context, site *host.Site, since time.Time) []string {
	t.Helper()
	// The wait that calls this reports its own timeout with the last observation.
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.WithoutCancel(ctx), semdriver.Filter{})
	requireThermal(t, err)
	received, err := usableTemperatures(cut, since)
	requireThermal(t, err)
	return received
}

// usableTemperatures names each quantity with the kind and slot of the resource
// that it belongs to.
func usableTemperatures(cut semdriver.SemanticCut, since time.Time) ([]string, error) {
	var received []string
	subjects := map[string]string{}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if resource.Anchor.Slot != nil {
				subjects[string(resource.ResourceID)] = string(resource.Kind) + " " + *resource.Anchor.Slot
			}
		}
	}
	for _, snapshot := range cut.Snapshots {
		for _, fact := range snapshot.Facts {
			if !strings.HasPrefix(string(fact.Key.FactID), "thermal.") {
				continue
			}
			for _, candidate := range fact.Candidates {
				if candidate.Value == nil || candidate.Value.Quantity == nil ||
					candidate.Quality.Availability != semreg.AvailabilityAvailable || candidate.Quality.Freshness != semreg.FreshnessFresh {
					continue
				}
				observed, err := strconv.ParseInt(string(candidate.Times.ReceivedAt.UnixNanoseconds), 10, 64)
				if err != nil {
					return nil, err
				}
				if !since.IsZero() && observed < since.UnixNano() {
					continue
				}
				quantity := candidate.Value.Quantity
				subject := ""
				if len(fact.Key.Dimensions) == 1 && fact.Key.Dimensions[0].Value.Text != nil {
					subject = subjects[*fact.Key.Dimensions[0].Value.Text]
				}
				received = append(received, subject+" "+string(fact.Key.FactID)+" "+quantity.Number.Coefficient+"e"+
					strconv.Itoa(int(quantity.Number.Exponent10))+" "+string(quantity.Unit)+" "+string(candidate.Quality.Assertion))
			}
		}
	}
	return received, nil
}

func TestThermalReplacementRequiresANewLinkToTheSameReceiver(t *testing.T) {
	const receiver, other = "synthetic-receiver", "other-synthetic-receiver"
	type event struct {
		ski       string
		connected bool
		held      bool // the hub holds a connection when it reports a closure
	}
	for _, test := range []struct {
		name        string
		events      []event
		ended       bool
		replacement bool
	}{
		{"link still open", nil, false, false},
		{"closed", []event{{receiver, false, false}}, true, false},
		{"closed and a later dial refused", []event{{receiver, false, false}, {receiver, false, false}}, true, false},
		{"another receiver closed", []event{{other, false, false}}, false, false},
		{"closed and another receiver connected", []event{{receiver, false, false}, {other, true, false}}, true, false},
		{"closed and connected", []event{{receiver, false, false}, {receiver, true, false}}, true, true},
		{"superseded without a reported closure", []event{{receiver, true, false}}, true, true},
		{"superseded and the first closure reported late", []event{{receiver, true, false}, {receiver, false, true}}, true, true},
		{"replacement closed after the late report", []event{{receiver, true, false}, {receiver, false, true}, {receiver, false, false}}, true, false},
		{"closure reported before the next connection has a link", []event{{receiver, false, true}, {receiver, true, false}}, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sender := newThermalSender(t, "lo")
			sender.apply(t, "outdoor temperature", "outdoor", outdoorElement, "26815")
			entities := sender.device.Entities()
			outdoor := entities[len(entities)-1]
			sender.held = shipapi.NewConnectionStateDetail(shipapi.ConnectionStateCompleted, nil)
			if link, state := sender.establishedLink(); link != nil {
				t.Fatalf("established without a link: %s", state)
			}
			sender.RemoteSKIConnected(receiver)
			sender.SetupRemoteDevice(receiver, nil)
			previous := sender.currentLink()
			for _, state := range []shipapi.ConnectionState{shipapi.ConnectionStateInProgress, shipapi.ConnectionStateError, shipapi.ConnectionStateCompleted} {
				sender.held = shipapi.NewConnectionStateDetail(state, nil)
				link, got := sender.establishedLink()
				if completed := state == shipapi.ConnectionStateCompleted; (link == previous) != completed || (link != nil) != completed {
					t.Fatalf("established = %t in connection state %d (%s)", link != nil, state, got)
				}
			}
			sender.held = nil
			if link, state := sender.establishedLink(); link != nil {
				t.Fatalf("established without a held connection: %s", state)
			}
			previous.reads[fmt.Sprint(outdoor.Address().Entity)] = true
			if !sender.hasRead(outdoor) {
				t.Fatal("the read on the open link is not recorded")
			}
			for _, next := range test.events {
				sender.held = nil
				if next.held {
					sender.held = shipapi.NewConnectionStateDetail(shipapi.ConnectionStateInProgress, nil)
				}
				if next.connected {
					sender.RemoteSKIConnected(next.ski)
					sender.SetupRemoteDevice(next.ski, nil)
				} else {
					sender.RemoteSKIDisconnected(next.ski)
				}
			}
			ended := false
			select {
			case <-previous.ended:
				ended = true
			default:
			}
			replacement := isThermalReplacement(previous, sender.currentLink())
			if ended != test.ended || replacement != test.replacement {
				t.Fatalf("ended, replacement = %t, %t, want %t, %t", ended, replacement, test.ended, test.replacement)
			}
			if sender.hasRead(outdoor) == test.ended {
				t.Fatalf("read of the previous link counts = %t after ended = %t", !test.ended, test.ended)
			}
			if !ended {
				return
			}
			// SHIP may have dispatched the first frame of the previous link before
			// the link ended. Any frame sets up a peer, also an undecodable one.
			frame := []byte("undecodable")
			if replacement {
				sender.currentLink().HandleShipPayloadMessage(frame)
			}
			peer := sender.device.RemoteDeviceForSki(receiver)
			if (peer != nil) != replacement {
				t.Fatalf("live peer = %t, want %t", peer != nil, replacement)
			}
			previous.HandleShipPayloadMessage(frame)
			if sender.device.RemoteDeviceForSki(receiver) != peer {
				t.Fatal("a late frame of the ended link set up its peer again")
			}
		})
	}
}

func TestThermalTrustedRetryStopsAtATerminalRefusal(t *testing.T) {
	running := context.Background()
	expired, cancel := context.WithCancel(running)
	cancel()
	for _, test := range []struct {
		ctx     context.Context
		answer  error
		refused bool
	}{
		{running, nil, false},
		{running, errors.New("backoff_active"), false},
		{running, errors.New("candidate_busy"), false},
		{running, errors.New("discovery_unavailable"), false},
		{running, errors.New("observation_stale"), false},
		{running, errors.New("state_conflict"), false},
		{running, errors.New("terminal_quarantine"), true},
		{running, errors.New("trust_denied"), true},
		{running, errors.New("persistence_failure"), true},
		{running, errors.New("trusted partner is absent"), true},
		{expired, context.DeadlineExceeded, false},
	} {
		_, refusal := thermalNextRetry(test.ctx, time.Now(), test.answer)
		if (refusal != nil) != test.refused || test.refused && !errors.Is(refusal, test.answer) {
			t.Errorf("refusal of the answer %v = %v, want refused %t", test.answer, refusal, test.refused)
		}
	}
	// At an unchanged admin revision no replay entry of a refused retry is evicted,
	// so an unavailable discovery must not use them all up before the scenario ends.
	const replayEntries = 128
	start := time.Unix(1_700_000_000, 0)
	sent, due := 0, start
	for now := start; now.Before(start.Add(thermalScenarioTime)); now = now.Add(thermalPollInterval) {
		if now.Before(due) {
			continue
		}
		sent++
		var err error
		due, err = thermalNextRetry(running, now, errors.New("discovery_unavailable"))
		requireThermal(t, err)
	}
	if sent < 2 || sent >= replayEntries {
		t.Errorf("%d retries during an unavailable discovery, want several and fewer than %d", sent, replayEntries)
	}
}

func TestThermalPublicationExcludesValuesObservedBeforeTheLink(t *testing.T) {
	opened := time.Unix(1_700_000_000, 500)
	cut := semdriver.SemanticCut{Snapshots: []semreg.Snapshot{{Facts: []semreg.FactEnvelope{{
		Key: semreg.FactKey{FactID: outdoorElement},
		Candidates: []semreg.FactCandidate{{
			Value: &semreg.Value{Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "26815", Exponent10: -2}, Unit: "unit.kelvin"}},
			Quality: semreg.Quality{
				Assertion: semreg.AssertionObserved, Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessFresh,
			},
			Times: semreg.Times{ReceivedAt: semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(opened.UnixNano(), 10))}},
		}},
	}}}}}
	for _, test := range []struct {
		name  string
		since time.Time
		want  int
	}{
		{"any time", time.Time{}, 1},
		{"observed after the link opened", opened.Add(-time.Nanosecond), 1},
		{"observed as the link opened", opened, 1},
		{"observed before the link opened", opened.Add(time.Nanosecond), 0},
	} {
		got, err := usableTemperatures(cut, test.since)
		if err != nil || len(got) != test.want {
			t.Errorf("%s: usable temperatures = %v, %v, want %d", test.name, got, err, test.want)
		}
	}
}

func TestReceivingNodeReadsTheOutdoorSensorBesideEquipmentSensors(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *thermalSender){
		"value absent": func(t *testing.T, sender *thermalSender) {
			sender.apply(t, "outdoor temperature", "outdoor", outdoorElement, "")
		},
		"sensor withdrawn": func(t *testing.T, sender *thermalSender) {
			sender.withdraw(t, "outdoor")
		},
	} {
		t.Run(name, func(t *testing.T) { receiveOutdoorBesideEquipment(t, end) })
	}
}

func receiveOutdoorBesideEquipment(t *testing.T, end func(*testing.T, *thermalSender)) {
	ctx, cancel := context.WithTimeout(context.Background(), thermalScenarioTime)
	defer cancel()
	interfaceName, address := thermalDiscoveryNetwork(t)
	sender := startThermalSender(t, interfaceName, address)
	outdoor := func(hundredths string) {
		t.Helper()
		sender.apply(t, "outdoor temperature", "outdoor", outdoorElement, hundredths)
	}
	unit := func(hundredths string) {
		t.Helper()
		sender.apply(t, "terminal unit temperature", "unit", terminalAirElement, hundredths)
	}
	generator := func(hundredths string) {
		t.Helper()
		sender.apply(t, "heat generator temperature", "generator", generatorElement, hundredths)
	}
	outdoor("26815")
	site := openThermalReceiver(t, ctx, interfaceName, address, sender.ski)
	pairThermal(t, ctx, site, sender)

	// The outdoor value is the only temperature the receiver may hold.
	expect := func(label, hundredths string) {
		t.Helper()
		var want []string
		if hundredths != "" {
			want = []string{"resource.thermal_system device/" + string(*sender.device.Address()) + " " + outdoorElement + " " +
				hundredths + "e-2 unit.kelvin observed"}
		}
		awaitThermal(t, ctx, label, func() (bool, any) {
			got := receivedTemperatures(t, ctx, site, time.Time{})
			return slices.Equal(got, want), got
		})
	}
	// Frames keep their order on the link, so an outdoor value that is sent after
	// this read arrives when the receiver knows the equipment sensor.
	awaitEquipmentRead := func(label string) {
		t.Helper()
		entities := sender.device.Entities()
		added := entities[len(entities)-1]
		awaitThermal(t, ctx, "receiver reads the "+label, func() (bool, any) { return sender.hasRead(added), added.Address() })
	}

	expect("outdoor sensor alone", "26815")
	unit("29515")
	awaitEquipmentRead("terminal unit")
	outdoor("27015")
	expect("outdoor sensor beside a terminal unit", "27015")
	generator("31315")
	awaitEquipmentRead("heat generator")
	outdoor("26915")
	expect("outdoor sensor beside a terminal unit and a heat generator", "26915")
	unit("29615")
	generator("31415")
	outdoor("27115")
	expect("every sensor changed", "27115")

	sender.withdraw(t, "unit")
	outdoor("26615")
	expect("terminal unit withdrawn", "26615")
	unit("29715")
	awaitEquipmentRead("terminal unit that returned")
	outdoor("26715")
	expect("terminal unit returned", "26715")

	end(t, sender)
	expect("no outdoor reading beside equipment readings", "")
}

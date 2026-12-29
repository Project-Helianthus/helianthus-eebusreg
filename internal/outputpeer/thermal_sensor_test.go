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
	opened  chan string
	closed  chan string

	readsMu sync.Mutex
	reads   map[string]bool
}

type thermalLink struct {
	sender   *thermalSender
	receiver func() shipapi.ShipConnectionDataReaderInterface
}

func (link thermalLink) HandleShipPayloadMessage(payload []byte) {
	link.receiver().HandleShipPayloadMessage(payload)
	link.sender.recordRead(payload)
}

// recordRead notes the entity whose measurement values the receiver has read.
func (sender *thermalSender) recordRead(payload []byte) {
	var frame model.Datagram
	if json.Unmarshal(payload, &frame) != nil || len(frame.Datagram.Payload.Cmd) != 1 {
		return
	}
	header := frame.Datagram.Header
	if header.CmdClassifier == nil || *header.CmdClassifier != model.CmdClassifierTypeRead || header.AddressDestination == nil ||
		frame.Datagram.Payload.Cmd[0].MeasurementListData == nil {
		return
	}
	sender.readsMu.Lock()
	defer sender.readsMu.Unlock()
	sender.reads[fmt.Sprint(header.AddressDestination.Entity)] = true
}

func (sender *thermalSender) hasRead(entity spineapi.EntityLocalInterface) bool {
	sender.readsMu.Lock()
	defer sender.readsMu.Unlock()
	return sender.reads[fmt.Sprint(entity.Address().Entity)]
}

func (sender *thermalSender) SetupRemoteDevice(ski string, writer shipapi.ShipConnectionDataWriterInterface) shipapi.ShipConnectionDataReaderInterface {
	_ = sender.subs.Trust(ski, true)
	sender.opened <- ski
	// Setup sends discovery, so it waits for the first frame of the receiver.
	return thermalLink{sender, sync.OnceValue(func() shipapi.ShipConnectionDataReaderInterface {
		return sender.device.SetupRemoteDevice(ski, writer)
	})}
}

func (sender *thermalSender) RemoteSKIConnected(ski string) {
	sender.subs.RemoteSKIConnected(nil, ski)
}

func (sender *thermalSender) RemoteSKIDisconnected(ski string) {
	sender.subs.RemoteSKIDisconnected(nil, ski)
	sender.device.RemoveRemoteDeviceConnection(ski)
	sender.closed <- ski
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

func startThermalSender(t *testing.T, interfaceName string, address netip.Addr) *thermalSender {
	t.Helper()
	const name = "thermal-sender"
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: interfaceName, ListenPort: 4711, ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
	}, "0123456789abcdef0123456789abcdef")
	requireThermal(t, err)
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.OpenOutputNode(eebusfacade.NewOutputServiceBackend(service))
	requireThermal(t, err)
	binding, err := eebusruntime.NewOutputBinding(&thermalOutputRuntime{node: node}, t.TempDir())
	requireThermal(t, err)

	certificate, err := shipcert.CreateCertificate("", "Synthetic", "ZZ", name)
	requireThermal(t, err)
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	requireThermal(t, err)
	ski, err := shipcert.SkiFromCertificate(leaf)
	requireThermal(t, err)
	sender := &thermalSender{device: service.LocalDevice(), binding: binding, ski: ski,
		opened: make(chan string, 16), closed: make(chan string, 16), reads: map[string]bool{}}
	sender.subs, err = session.Attach(session.AttachConfig{Device: sender.device, StateRoot: t.TempDir()})
	requireThermal(t, err)
	t.Cleanup(func() { requireThermal(t, sender.subs.Close()) })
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
	sender.readsMu.Lock()
	defer sender.readsMu.Unlock()
	clear(sender.reads)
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
		time.Sleep(250 * time.Millisecond)
	}
}

func thermalLinkEvent(t *testing.T, ctx context.Context, what string, events <-chan string) string {
	t.Helper()
	select {
	case ski := <-events:
		return ski
	case <-ctx.Done():
		t.Fatalf("the link was not %s", what)
		return ""
	}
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
	receiver := thermalLinkEvent(t, ctx, "opened", sender.opened)
	sender.hub.SetAutoAccept(false)
	sender.hub.UnregisterRemoteSKI(receiver)
	thermalLinkEvent(t, ctx, "closed", sender.closed)
	sender.hub.SetAutoAccept(true)
	sender.hub.RegisterRemoteSKI(receiver)
	awaitThermal(t, ctx, "first publication of the trusted partner", func() (bool, any) {
		err := thermalCall(ctx, site, "retry_trusted", input)
		return len(receivedTemperatures(t, ctx, site)) != 0, err
	})
}

// receivedTemperatures returns every usable thermal quantity the receiver holds,
// with the kind and slot of the resource that it belongs to.
func receivedTemperatures(t *testing.T, ctx context.Context, site *host.Site) []string {
	t.Helper()
	// The wait that calls this reports its own timeout with the last observation.
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.WithoutCancel(ctx), semdriver.Filter{})
	requireThermal(t, err)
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
	return received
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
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
			got := receivedTemperatures(t, ctx, site)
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

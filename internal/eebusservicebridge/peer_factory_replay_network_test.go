package eebusservicebridge_test

import (
	"errors"
	"net"
	"net/netip"
	"testing"
)

type replayNetwork struct {
	interfaceName string
	address       netip.Addr
}

func replayNetworkForTest(t *testing.T) replayNetwork {
	t.Helper()
	interfaces, err := net.Interfaces()
	requireReplay(t, err)
	network, err := selectReplayNetwork(interfaces, (*net.Interface).Addrs)
	requireReplay(t, err)
	return network
}

func selectReplayNetwork(interfaces []net.Interface, interfaceAddrs func(*net.Interface) ([]net.Addr, error)) (replayNetwork, error) {
	const multicastUp = net.FlagUp | net.FlagMulticast
	var fallback replayNetwork
	for _, iface := range interfaces {
		if iface.Flags&multicastUp != multicastUp {
			continue
		}
		loopback := iface.Flags&net.FlagLoopback != 0
		if !loopback && (fallback.address.IsValid() || iface.Flags&(net.FlagRunning|net.FlagPointToPoint) != net.FlagRunning) {
			continue
		}
		addresses, err := interfaceAddrs(&iface)
		if err != nil {
			continue
		}
		address := replayUnicastIPv4(addresses)
		if !address.IsValid() {
			continue
		}
		network := replayNetwork{interfaceName: iface.Name, address: address}
		if loopback {
			return network, nil
		}
		fallback = network
	}
	if fallback.address.IsValid() {
		return fallback, nil
	}
	return replayNetwork{}, errors.New("no multicast-capable interface with a usable IPv4 unicast address for the two-host replay")
}

func replayUnicastIPv4(addresses []net.Addr) netip.Addr {
	for _, address := range addresses {
		var ip net.IP
		switch address := address.(type) {
		case *net.IPNet:
			ip = address.IP
		case *net.IPAddr:
			ip = address.IP
		}
		parsed, _ := netip.AddrFromSlice(ip)
		parsed = parsed.Unmap()
		if parsed.Is4() && (parsed.IsGlobalUnicast() || parsed.IsLoopback() || parsed.IsLinkLocalUnicast()) {
			return parsed
		}
	}
	return netip.Addr{}
}

func replayEndpoint(address netip.Addr, port uint16) netip.AddrPort {
	return netip.AddrPortFrom(address, port)
}

func reserveReplayPort(t *testing.T) uint16 {
	t.Helper()
	return reserveReplayPortOn(t, netip.AddrFrom4([4]byte{127, 0, 0, 1}))
}

func reserveReplayPortOn(t *testing.T, address netip.Addr) uint16 {
	t.Helper()
	reservation, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(replayEndpoint(address, 0)))
	requireReplay(t, err)
	port := uint16(reservation.Addr().(*net.TCPAddr).Port)
	requireReplay(t, reservation.Close())
	return port
}

func TestReplayNetworkSelection(t *testing.T) {
	const multicastUp = net.FlagUp | net.FlagMulticast
	const eligible = multicastUp | net.FlagRunning
	loopback := net.Interface{Name: "test-loopback", Flags: multicastUp | net.FlagLoopback}
	downLoopback := net.Interface{Name: loopback.Name, Flags: net.FlagMulticast | net.FlagLoopback}
	loopbackWithoutMulticast := net.Interface{Name: loopback.Name, Flags: net.FlagUp | net.FlagLoopback}
	ethernet := net.Interface{Name: "test-ethernet", Flags: eligible}
	otherEthernet := net.Interface{Name: "test-other-ethernet", Flags: eligible}
	noCarrier := net.Interface{Name: "test-no-carrier", Flags: multicastUp}
	pointToPoint := net.Interface{Name: "test-point-to-point", Flags: eligible | net.FlagPointToPoint}
	ipv6Only := net.Interface{Name: "test-ipv6-only", Flags: eligible}
	invalidIPv4 := net.Interface{Name: "test-invalid-ipv4", Flags: eligible}
	ethernetIP := net.IPv4(192, 0, 2, 10)
	loopbackIP := net.IPv4(127, 0, 0, 2)
	addresses := map[string][]net.Addr{
		loopback.Name:      {&net.IPNet{IP: loopbackIP, Mask: net.CIDRMask(8, 32)}},
		ethernet.Name:      {&net.IPNet{IP: ethernetIP, Mask: net.CIDRMask(24, 32)}},
		otherEthernet.Name: {&net.IPAddr{IP: net.IPv4(198, 51, 100, 10)}},
		noCarrier.Name:     {&net.IPAddr{IP: net.IPv4(192, 0, 2, 11)}},
		pointToPoint.Name:  {&net.IPAddr{IP: net.IPv4(192, 0, 2, 12)}},
		ipv6Only.Name:      {&net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)}},
		invalidIPv4.Name:   {&net.IPAddr{IP: net.IPv4zero}, &net.IPAddr{IP: net.IPv4bcast}, &net.IPAddr{IP: net.IPv4(224, 0, 0, 1)}},
	}
	wantLoopback := replayNetwork{loopback.Name, netip.MustParseAddr("127.0.0.2")}
	wantEthernet := replayNetwork{ethernet.Name, netip.MustParseAddr("192.0.2.10")}
	for _, tc := range []struct {
		name       string
		interfaces []net.Interface
		want       replayNetwork
	}{
		{"prefers multicast loopback", []net.Interface{ethernet, loopback}, wantLoopback},
		{"passes over down loopback", []net.Interface{downLoopback, ethernet}, wantEthernet},
		{"passes over non-multicast loopback", []net.Interface{loopbackWithoutMulticast, ethernet}, wantEthernet},
		{"keeps first eligible non-loopback interface", []net.Interface{ethernet, otherEthernet}, wantEthernet},
		{"passes over interface without carrier", []net.Interface{noCarrier, ethernet}, wantEthernet},
		{"passes over point-to-point interface", []net.Interface{pointToPoint, ethernet}, wantEthernet},
		{"passes over IPv6-only interface", []net.Interface{ipv6Only, ethernet}, wantEthernet},
		{"passes over interface without a unicast address", []net.Interface{invalidIPv4, ethernet}, wantEthernet},
		{"no eligible interface", []net.Interface{loopbackWithoutMulticast, noCarrier, pointToPoint, ipv6Only}, replayNetwork{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectReplayNetwork(tc.interfaces, func(iface *net.Interface) ([]net.Addr, error) {
				return addresses[iface.Name], nil
			})
			if tc.want.address.IsValid() {
				if err != nil || got != tc.want {
					t.Fatalf("selected (%q, %s, %v), want (%q, %s, nil)", got.interfaceName, got.address, err, tc.want.interfaceName, tc.want.address)
				}
			} else if err == nil || got != tc.want {
				t.Fatalf("selected (%q, %s, %v), want zero network and an error", got.interfaceName, got.address, err)
			}
		})
	}
}

package eebusservicebridge_test

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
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

func reserveReplayPort(t *testing.T) uint16 {
	t.Helper()
	reservation, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(reservation.Addr().(*net.TCPAddr).Port)
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

package charger_test

import (
	"net/netip"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/charger"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestChargerOutputEndedSessionReleasesPublication(t *testing.T) {
	// The publication map is keyed by the output node. Closing the session of
	// one node releases that node, without a replacement by the binding. A node
	// whose session is open keeps its publication.
	port := chargerListenPort
	chargerListenPort++
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface:     "fixture-interface",
		ListenPort:    port,
		ListenAddress: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)),
	}, chargerNodeToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Shutdown() })
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	ended, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	binding, _ := newSwappableBinding(t, &chargerRuntime{node: ended})
	openBinding, open := newSwappableBinding(t, &chargerRuntime{})
	publishFrequency(t, binding)
	publishFrequency(t, openBinding)
	if !charger.PublicationHas(ended) || !charger.PublicationHas(open) {
		t.Fatal("published nodes are absent")
	}
	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for charger.PublicationHas(ended) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if charger.PublicationHas(ended) {
		t.Fatal("the ended session is still published")
	}
	if !charger.PublicationHas(open) {
		t.Fatal("the open session lost its publication")
	}
}

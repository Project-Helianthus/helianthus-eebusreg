package driver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestRemoteLinksFlag(t *testing.T) {
	ski := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	factory := NewFactory()
	fs := flag.NewFlagSet("links", flag.ContinueOnError)
	read := factory.BindFlags(fs)
	if err := fs.Parse([]string{"-eebus-remote-links", " " + ski + "/1:resource:charger:one ,, " + other + "/1.2/ab:resource.charger.two"}); err != nil {
		t.Fatal(err)
	}
	_, config := read()
	options, err := decodeRuntimeConfig(config.Options)
	if err != nil {
		t.Fatal(err)
	}
	want := []eebusruntime.RemoteLink{
		{Resource: "resource:charger:one", RemoteSKI: ski, RemoteEntity: []uint{1}},
		{Resource: "resource.charger.two", RemoteSKI: other, RemoteEntity: []uint{1, 2}, Phase: "ab"},
	}
	if !reflect.DeepEqual(options.RemoteLinks, want) {
		t.Fatalf("links = %+v, want %+v", options.RemoteLinks, want)
	}
	detached := detachRuntimeConfig(options.Config)
	detached.RemoteLinks[1].RemoteEntity[0] = 9
	if options.RemoteLinks[1].RemoteEntity[0] != 1 {
		t.Fatal("a detached link shares its entity address")
	}
	if !runtimeOptionsRecognized(json.RawMessage(`{"RemoteLinks":[]}`)) {
		t.Fatal("remote links are not a recognized runtime option")
	}
	for _, value := range []string{
		ski, ski + "/1", ski + ":resource.x", "/1:resource.x", ski + "/:resource.x", ski + "/1:",
		ski + "/x:resource.x", ski + "/1.:resource.x", ski + "/1/:resource.x",
	} {
		fs := flag.NewFlagSet("links", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		NewFactory().BindFlags(fs)
		if err := fs.Parse([]string{"-eebus-remote-links", value}); err == nil || !strings.Contains(err.Error(), "eebus-remote-links entry") {
			t.Fatalf("%q error = %v", value, err)
		}
	}
}

type linkedMonitoringSession struct {
	*gridMonitoringSession
	granted map[semreg.ResourceID]bool
}

func (session linkedMonitoringSession) OpenObservation(resource semreg.ResourceID) (semdriver.ObservationPublication, error) {
	if session.granted[resource] {
		return nil, &semreg.Error{ID: semreg.IdentityNotQualified, Detail: "observation owner is unavailable"}
	}
	return nil, errors.New("no observation grant")
}

func linkedMonitoring(t *testing.T, link eebusruntime.RemoteLink, granted bool) (*gridMonitoringSession, *peerMonitoring) {
	t.Helper()
	session := &gridMonitoringSession{}
	session.root.Bridge, session.root.ID = "bridge.electrical", "resource.electrical-driver"
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	monitoring := &peerMonitoring{links: configuredPeerLinks(eebusruntime.Config{RemoteLinks: []eebusruntime.RemoteLink{link}})}
	grants := map[semreg.ResourceID]bool{link.Resource: granted}
	if err := monitoring.start(linkedMonitoringSession{session, grants}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(monitoring.close)
	return session, monitoring
}

func TestManagedRemoteLinkLeavesTheEntityWithoutOwnResource(t *testing.T) {
	ski := strings.Repeat("a", 40)
	link := eebusruntime.RemoteLink{Resource: "resource.native.meter", RemoteSKI: strings.ToUpper(ski), RemoteEntity: []uint{3}}
	for name, test := range map[string]struct {
		change  func(*eebusruntime.RemoteLink)
		granted bool
		own     bool
		state   string
	}{
		"link and grant":  {granted: true, state: "waiting"},
		"link alone":      {own: true, state: "not_granted"},
		"another device":  {change: func(link *eebusruntime.RemoteLink) { link.RemoteSKI = strings.Repeat("b", 40) }, granted: true, own: true, state: "waiting"},
		"another address": {change: func(link *eebusruntime.RemoteLink) { link.RemoteEntity = []uint{3, 1} }, granted: true, own: true, state: "waiting"},
	} {
		t.Run(name, func(t *testing.T) {
			configured := link
			if test.change != nil {
				test.change(&configured)
			}
			session, monitoring := linkedMonitoring(t, configured, test.granted)
			if err := monitoring.source(monitoredNotice(ski, "synthetic-grid-device", 4, monitoredPower())); err != nil {
				t.Fatal(err)
			}
			if own := len(session.batch.ResourceUpserts) != 0; own != test.own {
				t.Fatalf("own resources = %+v", session.batch.ResourceUpserts)
			}
			monitoring.syncLinks()
			statuses := monitoring.linkStatus()
			if len(statuses) == 0 || statuses[0].Resource != string(link.Resource) || statuses[0].State != test.state || statuses[0].Reason == "" {
				t.Fatalf("status = %+v", statuses)
			}
		})
	}
}

func TestRemoteLinkStatusIsPartOfTheDriverStatus(t *testing.T) {
	ski := strings.Repeat("a", 40)
	_, monitoring := linkedMonitoring(t, eebusruntime.RemoteLink{Resource: "resource.native.meter", RemoteSKI: ski, RemoteEntity: []uint{3}}, false)
	monitoring.syncLinks()
	world := newConsoleWorld(t)
	world.instance.mu.Lock()
	world.instance.monitoring = monitoring
	world.instance.mu.Unlock()
	body, err := world.instance.readPairingStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"pairing status": body, "operator status": world.operator(t, "status", `{}`).Data} {
		var status struct {
			Links []inbound.LinkStatus `json:"remote_links"`
		}
		if err := json.Unmarshal(raw, &status); err != nil {
			t.Fatal(err)
		}
		if len(status.Links) != 1 || status.Links[0].State != "not_granted" || status.Links[0].Entity != "3" || status.Links[0].SKI != ski {
			t.Fatalf("%s = %s", name, raw)
		}
	}
}

type withdrawalStartSession struct {
	*pairingSession
	exposed, resume, fenced chan struct{}
	firstRoot               sync.Once
	identityReads           int
}

func (session *withdrawalStartSession) Root() semdriver.NodeRef {
	session.firstRoot.Do(func() {
		close(session.exposed)
		<-session.resume
	})
	return session.pairingSession.Root()
}

func (session *withdrawalStartSession) ResourceIdentity() semdriver.ResourceIdentity {
	session.identityReads++
	if session.identityReads == 2 {
		// Hold monitoring.start before it can synchronize with close.
		<-session.fenced
	}
	return nil
}

func TestRemoteLinkStartRacesWithWithdrawal(t *testing.T) {
	world := newStartWorld(t)
	world.operator.startErr = nil
	session := &withdrawalStartSession{
		pairingSession: world.session,
		exposed:        make(chan struct{}),
		resume:         make(chan struct{}),
		fenced:         make(chan struct{}),
	}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	world.instance.config.RemoteLinks = []eebusruntime.RemoteLink{{
		Resource: "resource.native", RemoteSKI: strings.Repeat("a", 40), RemoteEntity: []uint{1},
	}}
	finished := make(chan error, 1)
	go func() { finished <- world.instance.Start(context.Background(), session) }()
	<-session.exposed
	close(session.resume)
	world.instance.FenceWithdrawal()
	close(session.fenced)
	if err := <-finished; err == nil || !strings.Contains(err.Error(), "instance withdrawn") {
		t.Fatalf("start after withdrawal returned %v", err)
	}
}

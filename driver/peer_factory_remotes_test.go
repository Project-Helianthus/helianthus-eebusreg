package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestManagedPairingNamespaceCaptureObservesWithoutPublication(t *testing.T) {
	ctx := context.Background()
	const key = "heating.east"
	first, late := strings.Repeat("a", 40), strings.Repeat("b", 40)
	runtime := &pairingRuntime{snapshot: eebusruntime.SnapshotV1{
		Services: []eebusruntime.ServiceV1{{SKI: first}},
	}}
	instance, err := New(key, eebusruntime.Config{})
	if err != nil {
		t.Fatal(err)
	}
	owner := instance.(*peerInstance)
	owner.runtime = runtime
	managed := hostsession.Open(t, Kind, key, NewFactory().Descriptor())
	session := &pairingCaptureSession{
		declarationSession: &declarationSession{Session: managed},
		native:             &pairingCaptureRegistry{NativeRegistry: managed.Native()},
	}
	if err := owner.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Stop(ctx) })
	runtime.sourceNotice(eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceValue, SKI: first, Generation: 1, Value: "48.5",
	})
	runtime.snapshot.Services[0].Paired = true
	runtime.snapshot.Services = append(runtime.snapshot.Services, eebusruntime.ServiceV1{SKI: late})
	want := []pairingRemote{
		{SKI: first, ShipState: "unknown", PairingState: "paired"},
		{SKI: late, ShipState: "unknown", PairingState: "unpaired"},
	}
	before := owner.sourceViews()
	begins := session.begins
	for range 3 {
		if err := session.native.capture(ctx, want, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := owner.sourceViews(); session.begins != begins || len(session.committed) != 0 || !reflect.DeepEqual(got, before) {
		t.Fatalf("capture changed sources from %+v to %+v, with declarations %+v", before, got, session.committed)
	}

	// Block the owner in its commit so the captures overlap a declaration.
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	session.beforeCommit = func([]semdriver.Source) {
		close(entered)
		<-release
	}
	change := eebusfacade.RemoteTransportNotice{Kind: eebusfacade.RemoteTransportRemotesChanged}
	go func() {
		defer close(done)
		runtime.transportNotice(change)
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("snapshot change did not reach the publisher")
	}
	var captureErr error
	for range 3 {
		if captureErr = session.native.capture(ctx, want, 2); captureErr != nil {
			break
		}
	}
	close(release)
	<-done
	if captureErr != nil {
		t.Fatal(captureErr)
	}
	runtime.transportNotice(change)
	if session.begins != begins+1 || len(session.committed) != 1 || session.committed[0].PathKey != owner.defaultPath(first, 1) {
		t.Fatalf("snapshot change committed %+v", session.committed)
	}
}

func TestPairingOwnerRetriesFailedDeclarationAndPublishesSibling(t *testing.T) {
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	world := newPairingWorld(t, "heating.east")
	world.runtime.snapshot.Services = []eebusruntime.ServiceV1{{SKI: first}, {SKI: second}}
	for _, ski := range []string{first, second} {
		world.runtime.sourceNotice(eebusfacade.RemoteSourceNotice{
			Kind: eebusfacade.RemoteSourceValue, SKI: ski, Generation: 1, Value: "48.5",
		})
	}
	world.runtime.snapshot.Services[0].Paired = true
	world.runtime.snapshot.Services[1].Paired = true
	world.session.rejectedPath = world.instance.defaultPath(first, 1)
	change := eebusfacade.RemoteTransportNotice{Kind: eebusfacade.RemoteTransportRemotesChanged}
	world.runtime.transportNotice(change)
	firstRecord, _ := world.instance.sourceForSKI(first)
	if firstRecord.declared || firstRecord.declaring || len(world.session.sources) != 1 ||
		world.session.sources[0].PathKey != world.instance.defaultPath(second, 1) {
		t.Fatalf("failed declaration stopped a sibling: first %+v, sources %+v", firstRecord, world.session.sources)
	}
	world.session.rejectedPath = ""
	world.runtime.transportNotice(change)
	world.runtime.transportNotice(change)
	firstRecord, _ = world.instance.sourceForSKI(first)
	if !firstRecord.declared || len(world.session.sources) != 2 ||
		world.session.sources[1].PathKey != world.instance.defaultPath(first, 1) {
		t.Fatalf("recovery did not declare only the pending source: first %+v, sources %+v", firstRecord, world.session.sources)
	}
}

type pairingCaptureSession struct {
	*declarationSession
	native *pairingCaptureRegistry
}

type pairingNativeSurface = semdriver.NativeRegistry

func (session *pairingCaptureSession) Native() pairingNativeSurface { return session.native }

type pairingCaptureRegistry struct {
	semdriver.NativeRegistry
	members []pairingCaptureMember
}

type pairingCaptureMember struct {
	local semdriver.MemberID
	read  semdriver.NativeReader
}

func (registry *pairingCaptureRegistry) ReadMember(node semdriver.NodeRef, spec semdriver.MemberSpec, read semdriver.NativeReader) error {
	if err := registry.NativeRegistry.ReadMember(node, spec, read); err != nil {
		return err
	}
	registry.members = append(registry.members, pairingCaptureMember{local: spec.Local, read: read})
	return nil
}

func (registry *pairingCaptureRegistry) capture(ctx context.Context, want []pairingRemote, nodeCount int) error {
	nodes, foundRemotes := 0, false
	for _, member := range registry.members {
		if member.local == "pairing_status" {
			continue
		}
		body, err := member.read(ctx)
		if err != nil {
			return fmt.Errorf("capture %s: %w", member.local, err)
		}
		switch member.local {
		case "ski":
			nodes++
		case "remotes":
			foundRemotes = true
			var rows []pairingRemote
			if err := json.Unmarshal(body, &rows); err != nil {
				return err
			}
			if !reflect.DeepEqual(rows, want) {
				return fmt.Errorf("captured remotes %+v; want %+v", rows, want)
			}
		}
	}
	if !foundRemotes || nodes != nodeCount {
		return fmt.Errorf("capture found remotes = %v and %d remote nodes; want %d nodes", foundRemotes, nodes, nodeCount)
	}
	return nil
}

func TestPairingNativeRemotesObserveWithoutPublishing(t *testing.T) {
	ctx := context.Background()
	world := newPairingWorld(t, "heating.east")
	pending, sibling := strings.Repeat("a", 40), strings.Repeat("b", 40)
	first, second := "synthetic/pending", "synthetic/sibling"
	world.runtime.snapshot.Services = []eebusruntime.ServiceV1{{SKI: pending}, {SKI: sibling, Paired: true}}
	for _, value := range []struct{ ski, path string }{{pending, first}, {sibling, second}} {
		if err := world.instance.recordPairedValue(ctx, value.ski, semdriver.Element{}, 3, 1, "48.5", time.Time{}, value.path); err != nil {
			t.Fatal(err)
		}
	}
	world.instance.onTransport("disconnected", sibling)
	before := world.instance.sourceViews()
	reads := world.runtime.reads
	world.runtime.snapshot.Services[0].Paired = true
	world.runtime.snapshot.Services[1].Paired = false
	late := strings.Repeat("c", 40)
	world.runtime.snapshot.Services = append(world.runtime.snapshot.Services, eebusruntime.ServiceV1{SKI: late})

	want := []pairingRemote{
		{SKI: pending, ShipState: "unknown", PairingState: "paired"},
		{SKI: sibling, ShipState: "unknown", PairingState: "unpaired"},
		{SKI: late, ShipState: "unknown", PairingState: "unpaired"},
	}
	for range 3 {
		var rows []pairingRemote
		if err := json.Unmarshal(world.read(t, "remotes"), &rows); err != nil || !reflect.DeepEqual(rows, want) {
			t.Fatalf("remotes = %+v, %v; want %+v", rows, err, want)
		}
		_ = world.read(t, "sources")
		_ = world.read(t, "ship_state")
		_ = world.read(t, "last_value")
	}
	if got := world.instance.sourceViews(); !reflect.DeepEqual(got, before) {
		t.Fatalf("capture changed sources from %+v to %+v", before, got)
	}
	if len(world.session.nodes) != 2 || len(world.session.sources) != 1 || world.session.sources[0].PathKey != second ||
		world.runtime.reads != reads || len(world.admin.calls) != 0 {
		t.Fatalf("capture changed owner state: nodes %d, sources %+v, feature reads %d, mutations %v",
			len(world.session.nodes), world.session.sources, world.runtime.reads, world.admin.calls)
	}
}

func TestPairingNativeRemotesWithoutActiveHostSession(t *testing.T) {
	ctx := context.Background()
	ski := strings.Repeat("d", 40)
	runtime := &pairingRuntime{}
	instance := &peerInstance{runtime: runtime}
	if body, err := instance.readRemotes(ctx); err != nil || string(body) != "[]" {
		t.Fatalf("empty remotes = %s, %v", body, err)
	}
	runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	var rows []pairingRemote
	body, err := instance.readRemotes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &rows); err != nil || !reflect.DeepEqual(rows,
		[]pairingRemote{{SKI: ski, ShipState: "connected", PairingState: "paired"}}) {
		t.Fatalf("remotes without host session = %s, %v", body, err)
	}
	runtime.snapshotErr = errors.New("synthetic snapshot failure")
	if body, err := instance.readRemotes(ctx); body != nil || !errors.Is(err, runtime.snapshotErr) {
		t.Fatalf("failed snapshot = %s, %v", body, err)
	}
	instance.runtime = nil
	if body, err := instance.readRemotes(ctx); body != nil || err == nil || err.Error() != "runtime is unavailable" {
		t.Fatalf("missing runtime = %s, %v", body, err)
	}
}

func TestPairingDiscoveryRegistersNodesWithoutReadingAcrossActivations(t *testing.T) {
	ctx := context.Background()
	first, late := strings.Repeat("a", 40), strings.Repeat("b", 40)
	world := newPairingWorld(t, "heating.east")
	if report := world.instance.Stop(ctx); !report.Confirmed {
		t.Fatal(report.Err)
	}
	world.runtime.snapshot.Services = []eebusruntime.ServiceV1{{SKI: first, Paired: true}}
	world.runtime.transportNotice(eebusfacade.RemoteTransportNotice{Kind: eebusfacade.RemoteTransportRemotesChanged})
	world.runtime.sourceNotice(eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceValue, SKI: first, Generation: 1, Value: "48.5",
	})
	if len(world.session.nodes) != 0 || len(world.session.sources) != 0 {
		t.Fatal("a stopped instance registered nodes or sources")
	}
	restart := func() *pairingSession {
		session := &pairingSession{root: world.session.root, methods: map[string]semdriver.NativeMethod{}}
		session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
		if err := world.instance.Start(ctx, session); err != nil {
			t.Fatal(err)
		}
		return session
	}
	session := restart()
	if len(session.nodes) != 1 || string(session.nodes[0].Local) != first ||
		len(session.sources) != 1 || session.sources[0].PathKey != world.instance.defaultPath(first, 1) {
		t.Fatalf("initial activation: nodes %+v, sources %+v", session.nodes, session.sources)
	}
	world.runtime.snapshot.Services = append(world.runtime.snapshot.Services, eebusruntime.ServiceV1{SKI: late})
	changed := eebusfacade.RemoteTransportNotice{Kind: eebusfacade.RemoteTransportRemotesChanged}
	world.runtime.transportNotice(changed)
	world.runtime.transportNotice(changed)
	if len(session.nodes) != 2 || string(session.nodes[1].Local) != late || len(session.sources) != 1 ||
		len(session.members) != 13 {
		t.Fatalf("late discovery: nodes %+v, members %+v, sources %+v", session.nodes, session.members, session.sources)
	}
	if report := world.instance.Stop(ctx); !report.Confirmed {
		t.Fatal(report.Err)
	}
	session = restart()
	if len(session.nodes) != 2 || string(session.nodes[0].Local) != first || string(session.nodes[1].Local) != late ||
		len(session.members) != 13 {
		t.Fatalf("restart namespace: nodes %+v, members %+v", session.nodes, session.members)
	}
}

package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestPairingDeclaresSourceInManagedSession(t *testing.T) {
	ctx := context.Background()
	const key = "heating.east"
	created, err := New(key, eebusruntime.Config{})
	if err != nil {
		t.Fatal(err)
	}
	instance := created.(*peerInstance)
	runtime := &pairingRuntime{}
	instance.runtime = runtime
	ski := strings.Repeat("a", 40)
	runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connecting, eebusraw.PairingStateUnpaired, false)
	session := &declarationSession{Session: hostsession.Open(t, Kind, key, NewFactory().Descriptor())}
	if err := instance.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Stop(ctx) })
	if err := instance.recordPairedValue(ski, semdriver.Element{}, producerPriority, 1, "48.5", time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	drainPairingPublications(t, instance)
	if len(session.committed) != 0 {
		t.Fatal("unpaired source was declared")
	}
	runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	if err := instance.publishReady(ctx); err != nil {
		t.Fatalf("publishReady: %v", err)
	}
	if len(session.committed) != 1 || session.committed[0].PathKey != key+"/"+ski+"/1" {
		t.Fatalf("committed declarations: %+v", session.committed)
	}
	record, ok := instance.sourceForSKI(ski)
	if !ok || !record.declared || record.value != "48.5" {
		t.Fatalf("paired source record: %+v", record)
	}
	if err := instance.publishReady(ctx); err != nil {
		t.Fatalf("second publishReady: %v", err)
	}
	if len(session.committed) != 1 {
		t.Fatalf("second publishReady repeated the declaration: %+v", session.committed)
	}

	monitoring := &peerMonitoring{}
	if err := monitoring.start(session.Session); err != nil {
		t.Fatal(err)
	}
	defer monitoring.close()
	notice := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 1,
		Configuration: []eebusfacade.QualifiedConfigurationValue{{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint",
			EntityType: "GridConnectionPointOfPremises", Field: "powerLimitationFactor",
			Generation: 1, ObservedAt: time.Unix(1, 0), Unit: "%", Coefficient: 35, Carrier: "reply",
		}},
	}
	if err := monitoring.source(notice); err != nil {
		t.Fatalf("qualified inbound publication after declaration: %v", err)
	}
	if !monitoring.active[notice.SKI].published {
		t.Fatal("qualified inbound fixture did not publish")
	}
}

func TestPairingSourcePublicationDoesNotBlockTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const key = "heating.east"
	ski := strings.Repeat("a", 40)
	created, err := New(key, eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "test-interface",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4711"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := created.(*peerInstance)
	runtime := &pairingRuntime{
		snapshot: remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true),
	}
	instance.runtime = runtime
	session := &declarationSession{Session: hostsession.Open(t, Kind, key, NewFactory().Descriptor())}
	entered, release, monitored := make(chan struct{}), make(chan struct{}), make(chan struct{})
	path := instance.defaultPath(ski, 1)
	session.beforeCommit = func(sources []semdriver.Source) {
		if len(sources) == 1 && sources[0].PathKey == path {
			close(entered)
			<-release
		}
	}
	session.afterCommit = func(sources []semdriver.Source) {
		if len(sources) > 0 && sources[0].PathKey != path {
			close(monitored)
		}
	}
	if err := instance.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			close(release)
		}
		instance.Stop(ctx)
	}()
	valueReturned := make(chan struct{})
	go func() {
		runtime.sourceNotice(eebusfacade.RemoteSourceNotice{
			Kind: eebusfacade.RemoteSourceValue, SKI: ski, Generation: 1, Value: "48.5",
		})
		close(valueReturned)
	}()
	awaitPairingSignal(t, ctx, entered, "paired declaration did not reach commit")
	awaitPairingSignal(t, ctx, valueReturned, "raw source callback waited for the registry commit")
	if record, ok := instance.sourceForSKI(ski); !ok || record.declared || record.value != "48.5" {
		t.Fatalf("source before commit: %+v", record)
	}

	type remotesResult struct {
		body []byte
		err  error
	}
	remotes := make(chan remotesResult, 1)
	go func() {
		body, err := instance.readRemotes(ctx)
		remotes <- remotesResult{body: body, err: err}
	}()
	select {
	case result := <-remotes:
		var rows []pairingRemote
		if result.err != nil || json.Unmarshal(result.body, &rows) != nil ||
			len(rows) != 1 || rows[0] != (pairingRemote{SKI: ski, ShipState: "connected", PairingState: "paired"}) {
			t.Fatalf("remotes during a pending commit: %s (%v)", result.body, result.err)
		}
	case <-ctx.Done():
		t.Fatal("remotes read waited for the registry commit")
	}

	monitoringReturned := make(chan struct{})
	notice := monitoringConfiguration(35)
	go func() {
		runtime.sourceNotice(notice)
		close(monitoringReturned)
	}()
	awaitPairingSignal(t, ctx, monitoringReturned, "monitoring callback waited for the registry commit")
	notice.Configuration[0].Coefficient = 25
	close(release)
	released = true
	awaitPairingSignal(t, ctx, monitored, "qualified monitoring did not commit after the paired declaration")
	if record, ok := instance.sourceForSKI(ski); !ok || !record.declared || record.value != "48.5" {
		t.Fatalf("paired source record: %+v", record)
	}
	assertMonitoringCoefficient(t, ctx, session, "35")
}

func TestManagedMonitoringCommitsDuringStartup(t *testing.T) {
	ctx := context.Background()
	const key = "heating.east"
	created, err := New(key, eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "test-interface",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4711"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := created.(*peerInstance)
	runtime := &startupPairingRuntime{}
	instance.runtime = runtime
	session := &declarationSession{Session: hostsession.Open(t, Kind, key, NewFactory().Descriptor())}
	if err := instance.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Stop(ctx) })
	assertMonitoringCoefficient(t, ctx, session, "35")

	runtime.sourceNotice(monitoringConfiguration(25))
	assertMonitoringCoefficient(t, ctx, session, "25")
}

type startupPairingRuntime struct {
	pairingRuntime
}

func (runtime *startupPairingRuntime) Start(ctx context.Context) error {
	if err := runtime.pairingRuntime.Start(ctx); err != nil {
		return err
	}
	runtime.sourceNotice(monitoringConfiguration(35))
	return nil
}

func monitoringConfiguration(coefficient int64) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: strings.Repeat("a", 40), Generation: 1,
		Configuration: []eebusfacade.QualifiedConfigurationValue{{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint",
			EntityType: "GridConnectionPointOfPremises", Field: "powerLimitationFactor",
			Generation: 1, ObservedAt: time.Unix(coefficient, 0), Unit: "%", Coefficient: coefficient, Carrier: "reply",
		}},
	}
}

func assertMonitoringCoefficient(t *testing.T, ctx context.Context, session semdriver.Session, want string) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range cut.Snapshots {
		for _, fact := range snapshot.Facts {
			if fact.Key.FactID != "infrastructure.limit.pv_curtailment_factor" {
				continue
			}
			if len(fact.Candidates) != 1 || fact.Candidates[0].Value == nil ||
				fact.Candidates[0].Value.Quantity == nil || fact.Candidates[0].Value.Quantity.Number.Coefficient != want {
				t.Fatalf("managed curtailment factor: %+v, want coefficient %s", fact, want)
			}
			return
		}
	}
	t.Fatalf("managed curtailment factor is missing, want coefficient %s", want)
}

func awaitPairingSignal(t *testing.T, ctx context.Context, signal <-chan struct{}, failure string) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatal(failure)
	}
}

type declarationSession struct {
	semdriver.Session
	committed    []semdriver.Source
	beforeCommit func([]semdriver.Source)
	afterCommit  func([]semdriver.Source)
}

func (s *declarationSession) Publisher() semdriver.Publisher { return s }

func (s *declarationSession) ResourceIdentity() semdriver.ResourceIdentity {
	return s.Session.(semdriver.ResourceIdentitySession).ResourceIdentity()
}

func (s *declarationSession) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := s.Session.Publisher().Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &declarationTransaction{PublicationTransaction: tx, session: s}, nil
}

type declarationTransaction struct {
	semdriver.PublicationTransaction
	session *declarationSession
	sources []semdriver.Source
}

func (t *declarationTransaction) DeclareSource(source semdriver.Source) error {
	if err := t.PublicationTransaction.DeclareSource(source); err != nil {
		return err
	}
	t.sources = append(t.sources, source)
	return nil
}

func (t *declarationTransaction) Commit(ctx context.Context) error {
	if t.session.beforeCommit != nil {
		t.session.beforeCommit(t.sources)
	}
	if err := t.PublicationTransaction.Commit(ctx); err != nil {
		return err
	}
	t.session.committed = append(t.session.committed, t.sources...)
	if t.session.afterCommit != nil {
		t.session.afterCommit(t.sources)
	}
	return nil
}

type pairingTransaction struct {
	semdriver.PublicationTransaction
	session *pairingSession
	staged  bool
	sources []semdriver.Source
}

func (tx *pairingTransaction) Stage(semreg.PublicationBatch) error {
	tx.staged = true
	return nil
}

func (tx *pairingTransaction) DeclareSource(source semdriver.Source) error {
	if err := source.Validate(); err != nil {
		return err
	}
	tx.sources = append(tx.sources, source)
	return nil
}

func (tx *pairingTransaction) Commit(context.Context) error {
	if !tx.staged {
		return errors.New("runtime: no batch is staged")
	}
	tx.session.sources = append(tx.session.sources, tx.sources...)
	return nil
}

func TestPairingSessionRefusesUnstagedCommit(t *testing.T) {
	ctx := context.Background()
	session := &pairingSession{}
	staged, err := session.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := staged.Stage(semreg.PublicationBatch{}); err != nil {
		t.Fatal(err)
	}
	if err := staged.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	unstaged, err := session.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := unstaged.Commit(ctx); err == nil || err.Error() != "runtime: no batch is staged" {
		t.Fatalf("unstaged commit: %v", err)
	}
}

func TestPairingValueCallersLogFailureOnce(t *testing.T) {
	world := newPairingWorld(t, "heating.east")
	ski := strings.Repeat("a", 40)
	world.runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	world.session.beginErr = errors.New("synthetic private certificate, key and address")
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	value, err := eebusraw.NewTypedValueV1("48.5")
	if err != nil {
		t.Fatal(err)
	}
	world.instance.onSource(eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceValue, SKI: ski, Generation: 1, Value: "48.5", Path: "synthetic/notice",
	})
	world.instance.recordRead(eebusraw.FeatureDataGetDataV1{Results: []eebusraw.ReadObservationV1{{
		Target:  eebusraw.FeatureTargetV1{RemoteSKI: ski},
		Runtime: eebusraw.RuntimeBindingV1{ConnectionGeneration: 2}, Value: value,
	}}})
	world.drainPublications(t)

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	paths := []string{"synthetic/notice", "heating.east/" + ski + "/2"}
	if len(lines) != len(paths) {
		t.Fatalf("got %d log entries, want %d", len(lines), len(paths))
	}
	for i, path := range paths {
		var entry map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["level"] != "ERROR" || entry["remote"] != ski || entry["path"] != path || entry["error"] != "*driver.pairingSourceDeclarationError" {
			t.Fatalf("failure log %d: %v", i, entry)
		}
	}
	if strings.Contains(logs.String(), world.session.beginErr.Error()) {
		t.Fatal("failure log exposed private error details")
	}
	world.session.beginErr = nil
	if err := world.instance.publishReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(world.session.sources) != 2 {
		t.Fatalf("retry committed %d sources, want both pending sources", len(world.session.sources))
	}
}

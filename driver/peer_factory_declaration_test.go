package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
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
	if err := instance.recordPairedValue(context.Background(), ski, semdriver.Element{}, producerPriority, 1, "48.5", time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	if len(session.committed) != 0 {
		t.Fatal("unpaired source was declared")
	}
	runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	notice := eebusfacade.RemoteTransportNotice{Kind: eebusfacade.RemoteTransportRemotesChanged}
	runtime.transportNotice(notice)
	if len(session.committed) != 1 || session.committed[0].PathKey != key+"/"+ski+"/1" {
		t.Fatalf("committed declarations: %+v", session.committed)
	}
	record, ok := instance.sourceForSKI(ski)
	if !ok || !record.declared || record.value != "48.5" {
		t.Fatalf("paired source record: %+v", record)
	}
	runtime.transportNotice(notice)
	if len(session.committed) != 1 {
		t.Fatalf("second publishReady repeated the declaration: %+v", session.committed)
	}

	monitoring := &peerMonitoring{}
	if err := monitoring.start(session.Session); err != nil {
		t.Fatal(err)
	}
	defer monitoring.close()
	reading := eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 1,
		Configuration: []eebusfacade.QualifiedConfigurationValue{{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint",
			EntityType: "GridConnectionPointOfPremises", Field: "powerLimitationFactor",
			Generation: 1, ObservedAt: time.Unix(1, 0), Unit: "%", Coefficient: 35, Carrier: "reply",
		}},
	}
	if err := monitoring.source(reading); err != nil {
		t.Fatalf("qualified inbound publication after declaration: %v", err)
	}
	if !monitoring.active[reading.SKI].published {
		t.Fatal("qualified inbound fixture did not publish")
	}
}

func TestPairingValueNoticeDeclaresAfterStartContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const key = "heating.east"
	created, err := New(key, eebusruntime.Config{})
	if err != nil {
		t.Fatal(err)
	}
	instance := created.(*peerInstance)
	ski := strings.Repeat("a", 40)
	runtime := &pairingRuntime{
		snapshot: remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connecting, eebusraw.PairingStateUnpaired, false),
	}
	instance.runtime = runtime
	session := &declarationSession{Session: hostsession.Open(t, Kind, key, NewFactory().Descriptor())}
	if err := instance.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	cancel()
	t.Cleanup(func() { instance.Stop(context.Background()) })

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	runtime.sourceNotice(eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceValue, SKI: ski, Generation: 1, Value: "48.5",
	})
	if len(session.committed) != 1 || session.committed[0].PathKey != key+"/"+ski+"/1" || logs.Len() != 0 {
		t.Fatalf("value notice committed %v and logged %s", session.committed, logs.String())
	}
}

func TestManagedPairingAndMonitoringSerializeTransactions(t *testing.T) {
	ctx := context.Background()
	instance, session, _ := newManagedPeerWithRetainedValue(t)
	monitoringCommit, monitoringReturned := make(chan struct{}), make(chan struct{})
	path := instance.defaultPath(strings.Repeat("a", 40), 1)
	session.beforeCommit = func(sources []semdriver.Source) {
		if len(sources) == 1 && sources[0].PathKey == path {
			<-monitoringReturned
			if instance.monitoring.mu.TryLock() {
				instance.monitoring.mu.Unlock()
				t.Error("paired declaration committed outside the monitoring transaction mutex")
			}
			return
		}
		close(monitoringCommit)
	}
	declarationResult := make(chan error, 1)
	go func() {
		select {
		case <-monitoringCommit:
		case <-monitoringReturned:
		}
		declarationResult <- instance.publishReady(ctx)
	}()
	monitoringErr := instance.monitoring.source(monitoringConfiguration(35))
	close(monitoringReturned)
	if monitoringErr != nil {
		t.Fatalf("monitoring publication: %v", monitoringErr)
	}
	if err := <-declarationResult; err != nil {
		t.Fatalf("paired declaration: %v", err)
	}
	if record, ok := instance.sourceForSKI(strings.Repeat("a", 40)); !ok || !record.declared {
		t.Fatalf("paired source record: %+v", record)
	}
	assertMonitoringCoefficient(t, ctx, session, "35")
}

func TestManagedMonitoringWaitsForDeclarationAndKeepsReadingOrder(t *testing.T) {
	ctx := context.Background()
	instance, session, runtime := newManagedPeerWithRetainedValue(t)
	entered, release := make(chan struct{}), make(chan struct{})
	path := instance.defaultPath(strings.Repeat("a", 40), 1)
	session.beforeCommit = func(sources []semdriver.Source) {
		if len(sources) == 1 && sources[0].PathKey == path {
			close(entered)
			<-release
		}
	}
	declarationResult := make(chan error, 1)
	go func() { declarationResult <- instance.publishReady(ctx) }()
	select {
	case <-entered:
	case err := <-declarationResult:
		t.Fatalf("paired declaration returned before commit: %v", err)
	}
	if instance.monitoring.mu.TryLock() {
		instance.monitoring.mu.Unlock()
		t.Error("declaration did not hold the transaction mutex while committing")
	}

	started, returned := make(chan struct{}), make(chan struct{})
	go func() {
		close(started)
		runtime.sourceNotice(monitoringConfiguration(35))
		close(returned)
	}()
	<-started
	select {
	case <-returned:
		t.Error("monitoring callback returned during the open declaration")
	default:
	}
	close(release)
	if err := <-declarationResult; err != nil {
		t.Errorf("paired declaration: %v", err)
	}
	<-returned
	assertMonitoringCoefficient(t, ctx, session, "35")
	runtime.sourceNotice(monitoringConfiguration(45))
	assertMonitoringCoefficient(t, ctx, session, "45")
}

func newManagedPeerWithRetainedValue(t *testing.T) (*peerInstance, *declarationSession, *pairingRuntime) {
	t.Helper()
	ski := strings.Repeat("a", 40)
	runtime := &pairingRuntime{
		snapshot: remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connecting, eebusraw.PairingStateUnpaired, false),
	}
	instance, session := newManagedPairingPeer(t, runtime)
	if err := instance.recordPairedValue(context.Background(), ski, semdriver.Element{}, producerPriority, 1, "48.5", time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	runtime.snapshot = remoteSnapshot(ski, eebusruntime.ObservedSessionStateV1Connected, eebusraw.PairingStatePaired, true)
	return instance, session, runtime
}

func TestManagedMonitoringCommitsDuringStartup(t *testing.T) {
	ctx := context.Background()
	runtime := &startupPairingRuntime{}
	_, session := newManagedPairingPeer(t, runtime)
	assertMonitoringCoefficient(t, ctx, session, "35")
	runtime.sourceNotice(monitoringConfiguration(25))
	assertMonitoringCoefficient(t, ctx, session, "25")
}

func newManagedPairingPeer(t *testing.T, runtime eebusruntime.Runtime) (*peerInstance, *declarationSession) {
	t.Helper()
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
	instance.runtime = runtime
	session := &declarationSession{Session: hostsession.Open(t, Kind, key, NewFactory().Descriptor())}
	if err := instance.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Stop(ctx) })
	return instance, session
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

type declarationSession struct {
	semdriver.Session
	committed    []semdriver.Source
	begins       int
	beforeCommit func([]semdriver.Source)
}

func (s *declarationSession) Publisher() semdriver.Publisher { return s }

func (s *declarationSession) ResourceIdentity() semdriver.ResourceIdentity {
	return s.Session.(semdriver.ResourceIdentitySession).ResourceIdentity()
}

func (s *declarationSession) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	s.begins++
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
	if source.PathKey == tx.session.rejectedPath {
		return errors.New("synthetic declaration rejection")
	}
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
	world.instance.onSource(context.Background(), eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceValue, SKI: ski, Generation: 1, Value: "48.5", Path: "synthetic/notice",
	})
	world.instance.recordRead(context.Background(), eebusraw.FeatureDataGetDataV1{Results: []eebusraw.ReadObservationV1{{
		Target:  eebusraw.FeatureTargetV1{RemoteSKI: ski},
		Runtime: eebusraw.RuntimeBindingV1{ConnectionGeneration: 2}, Value: value,
	}}})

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

func TestPairingPublicFilesOmitBoundaryTerms(t *testing.T) {
	fragments := []string{"Registry", "Semantic"}
	if got := exportedBoundaryTerms(parseBoundaryFile(t, "package driver\nfunc Native() (semdriver.NativeRegistry, error) { return nil, nil }\n"), fragments); len(got) == 0 {
		t.Fatal("checker accepted an exported signature boundary term")
	}
	if got := exportedBoundaryTerms(parseBoundaryFile(t, "package driver\nfunc hidden() semdriver.SemanticInput { return nil }\n"), fragments); len(got) != 0 {
		t.Fatalf("checker flagged an unexported method: %v", got)
	}
	for _, name := range []string{"peer_factory_pairing.go", "peer_factory_pairing_test.go", "peer_factory_declaration_test.go"} {
		for _, term := range exportedBoundaryTerms(parseBoundaryFile(t, name), fragments) {
			t.Errorf("%s: %s", name, term)
		}
	}
}

func parseBoundaryFile(t *testing.T, name string) *ast.File {
	t.Helper()
	var (
		file *ast.File
		err  error
	)
	if strings.Contains(name, "\n") {
		file, err = parser.ParseFile(token.NewFileSet(), "fixture.go", name, 0)
	} else {
		file, err = parser.ParseFile(token.NewFileSet(), name, nil, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func exportedBoundaryTerms(file *ast.File, fragments []string) []string {
	var found []string
	for _, decl := range file.Decls {
		switch declaration := decl.(type) {
		case *ast.FuncDecl:
			if declaration.Name == nil || !declaration.Name.IsExported() {
				continue
			}
			noteBoundaryTerm(declaration.Name, fragments, &found)
			ast.Inspect(declaration.Type, func(node ast.Node) bool {
				ident, ok := node.(*ast.Ident)
				if ok {
					noteBoundaryTerm(ident, fragments, &found)
				}
				return true
			})
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				switch typed := spec.(type) {
				case *ast.TypeSpec:
					if !typed.Name.IsExported() {
						continue
					}
					noteBoundaryTerm(typed.Name, fragments, &found)
					ast.Inspect(typed.Type, func(node ast.Node) bool {
						ident, ok := node.(*ast.Ident)
						if ok {
							noteBoundaryTerm(ident, fragments, &found)
						}
						return true
					})
				case *ast.ValueSpec:
					for _, name := range typed.Names {
						noteBoundaryTerm(name, fragments, &found)
					}
				}
			}
		}
	}
	return found
}

func noteBoundaryTerm(ident *ast.Ident, fragments []string, found *[]string) {
	if ident == nil || !ident.IsExported() {
		return
	}
	for _, fragment := range fragments {
		if strings.Contains(ident.Name, fragment) {
			*found = append(*found, ident.Name+" contains "+fragment)
			return
		}
	}
}

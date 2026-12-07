// Package driver is the public eeBUS peer factory. A host registers one factory
// and plans one instance per configured key. Each instance keeps its own runtime.
package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/base"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// Kind is the driver kind of every instance this factory plans.
const Kind semdriver.DriverKind = "eebus-inbound"

// Factory plans one eeBUS instance per configured key. Each instance keeps its
// own runtime. Create a factory with NewFactory.
type Factory struct {
	gate    chan struct{}
	planned map[semdriver.InstanceKey]eebusruntime.Config
}

// NewFactory returns the eeBUS driver factory a host registers.
func NewFactory() *Factory {
	return &Factory{gate: make(chan struct{}, 1)}
}

// Descriptor returns the eeBUS inbound family and the driver kind.
func (f *Factory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{
		Families: []catalog.Family{inboundFamily()},
		Kinds:    []semdriver.DriverKind{Kind},
	}
}

// Plan decodes a recognized runtime configuration and returns its instance plan.
// It does not dial or open the runtime. An unrecognized configuration is left
// unplanned and is not an error.
func (f *Factory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return f.plan(config, resolveEEBusInterfaceAddresses)
}

func (f *Factory) plan(config semdriver.Config, resolve eebusInterfaceAddressResolver) ([]semdriver.InstancePlan, error) {
	key := semdriver.InstanceKey(config.Instance)
	if err := key.Validate(); err != nil {
		return nil, err
	}
	if !runtimeOptionsRecognized(config.Options) {
		return nil, nil
	}
	options, err := decodeRuntimeConfig(config.Options)
	if err != nil {
		return nil, err
	}
	if config.Enabled != options.Enabled {
		return nil, errors.New("instance enabled flag does not match runtime configuration")
	}
	decoded, err := options.resolve(resolve)
	if err != nil {
		return nil, err
	}
	if _, err := eebusruntime.New(decoded); err != nil {
		return nil, err
	}
	f.lock()
	if f.planned == nil {
		f.planned = map[semdriver.InstanceKey]eebusruntime.Config{}
	}
	f.planned[key] = detachRuntimeConfig(decoded)
	f.unlock()
	return []semdriver.InstancePlan{{Driver: Kind, Instance: key}}, nil
}

// Construct builds the instance this factory planned for the plan's key.
func (f *Factory) Construct(_ context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if plan.Driver != Kind {
		return nil, errors.New("plan is for another driver")
	}
	f.lock()
	config, ok := f.planned[plan.Instance]
	f.unlock()
	if !ok {
		return nil, errors.New("instance was not planned by this factory")
	}
	return New(plan.Instance, config)
}

// New validates key and config and returns one stopped instance. It does not
// dial or open the runtime.
func New(key semdriver.InstanceKey, config eebusruntime.Config) (semdriver.Instance, error) {
	if err := key.Validate(); err != nil {
		return nil, err
	}
	checked, err := eebusruntime.New(config)
	if err != nil {
		return nil, err
	}
	runtime, admin, err := eebusruntime.NewOperatorRuntimeV1(config)
	if err != nil {
		return nil, err
	}
	_ = checked
	return &peerInstance{key: key, runtime: runtime, admin: admin, config: detachRuntimeConfig(config)}, nil
}

func (f *Factory) lock() { f.gate <- struct{}{} }

func (f *Factory) unlock() { <-f.gate }

type peerInstance struct {
	mu           sync.Mutex
	key          semdriver.InstanceKey
	runtime      eebusruntime.Runtime
	admin        eebusruntime.AdminV1
	config       eebusruntime.Config
	session      semdriver.Session
	started      bool
	fenced       bool
	pairing      pairingState
	monitoring   *peerMonitoring
	publication  *peerPublication
	binding      *eebusruntime.OutputBinding
	output       *base.Output
	outputCancel context.CancelFunc
	outputDone   chan struct{}
}

// outputNodeHolder is a runtime double that presents the output node it owns.
// A real runtime keeps that node unexported and is opened by the binding.
type outputNodeHolder interface {
	OutputNode() (*eebusfacade.OutputNode, error)
}

// A managed session permits one open transaction. Pairing is always queued
// because it reads the native runtime, which may be inside a SHIP callback.
type peerPublication struct {
	mu      sync.Mutex
	pending []func(context.Context)
	active  chan struct{}
	wake    chan struct{}
	ready   chan struct{}
	done    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
}

func newPeerPublication() *peerPublication {
	ctx, cancel := context.WithCancel(context.Background())
	publication := &peerPublication{
		wake: make(chan struct{}, 1), ready: make(chan struct{}), done: make(chan struct{}),
		ctx: ctx, cancel: cancel,
	}
	go publication.run()
	return publication
}

func (publication *peerPublication) submit(work func(context.Context)) {
	if publication == nil {
		return
	}
	publication.mu.Lock()
	if publication.ctx.Err() == nil {
		publication.pending = append(publication.pending, work)
	}
	publication.mu.Unlock()
	publication.signal()
}

func (publication *peerPublication) signal() {
	select {
	case publication.wake <- struct{}{}:
	default:
	}
}

func (publication *peerPublication) run() {
	defer close(publication.done)
	select {
	case <-publication.ready:
	case <-publication.ctx.Done():
		return
	}
	for {
		select {
		case <-publication.ctx.Done():
			return
		case <-publication.wake:
			publication.runPending()
		}
	}
}

func (publication *peerPublication) runPending() {
	publication.mu.Lock()
	if publication.active != nil || len(publication.pending) == 0 || publication.ctx.Err() != nil {
		publication.mu.Unlock()
		return
	}
	publication.active = make(chan struct{})
	pending := publication.pending
	publication.pending = nil
	publication.mu.Unlock()
	defer publication.finish()
	for _, work := range pending {
		if publication.ctx.Err() != nil {
			return
		}
		work(publication.ctx)
	}
}

func (publication *peerPublication) finish() {
	publication.mu.Lock()
	close(publication.active)
	publication.active = nil
	pending := len(publication.pending) != 0
	publication.mu.Unlock()
	if pending {
		publication.signal()
	}
}

func (publication *peerPublication) stop() {
	if publication != nil {
		publication.cancel()
		<-publication.done
		publication.mu.Lock()
		active := publication.active
		publication.pending = nil
		publication.mu.Unlock()
		if active != nil {
			<-active
		}
	}
}

func (publication *peerPublication) monitor(monitoring *peerMonitoring, notice eebusfacade.RemoteSourceNotice) {
	// Startup can retain a notice, and a busy session can queue it. In both
	// cases the caller can reuse its readings as soon as the callback returns.
	notice = copyMonitoringNotice(notice)
	work := func(ctx context.Context) {
		if err := monitoring.source(notice); err != nil && ctx.Err() == nil {
			slog.Error("eeBUS monitoring publication failed")
		}
	}
	publication.mu.Lock()
	if publication.ctx.Err() != nil {
		publication.mu.Unlock()
		return
	}
	if publication.active != nil || len(publication.pending) != 0 {
		publication.pending = append(publication.pending, work)
		publication.mu.Unlock()
		publication.signal()
		return
	}
	// Preserve startup buffering and immediate publication when the session
	// is idle. During contention, the queued notice keeps its arrival order.
	publication.active = make(chan struct{})
	publication.mu.Unlock()
	defer publication.finish()
	work(publication.ctx)
}

func copyMonitoringNotice(notice eebusfacade.RemoteSourceNotice) eebusfacade.RemoteSourceNotice {
	notice.Configuration = slices.Clone(notice.Configuration)
	for i := range notice.Configuration {
		notice.Configuration[i].Entity = slices.Clone(notice.Configuration[i].Entity)
	}
	notice.AggregateEnergy = slices.Clone(notice.AggregateEnergy)
	for i := range notice.AggregateEnergy {
		notice.AggregateEnergy[i].Entity = slices.Clone(notice.AggregateEnergy[i].Entity)
	}
	notice.BatterySOC = slices.Clone(notice.BatterySOC)
	for i := range notice.BatterySOC {
		notice.BatterySOC[i].Entity = slices.Clone(notice.BatterySOC[i].Entity)
	}
	notice.RoomSetpoints = slices.Clone(notice.RoomSetpoints)
	for i := range notice.RoomSetpoints {
		reading := &notice.RoomSetpoints[i]
		reading.Entity = slices.Clone(reading.Entity)
		if reading.Limits != nil {
			limits := *reading.Limits
			if limits.Step != nil {
				step := *limits.Step
				limits.Step = &step
			}
			reading.Limits = &limits
		}
	}
	notice.Commands = slices.Clone(notice.Commands)
	for i := range notice.Commands {
		command := &notice.Commands[i]
		command.Entity = slices.Clone(command.Entity)
		command.Connector = slices.Clone(command.Connector)
		if command.Slot != nil {
			slot := *command.Slot
			command.Slot = &slot
		}
		if command.Current != nil {
			current := *command.Current
			command.Current = &current
		}
	}
	return notice
}

func (instance *peerInstance) submitPublication(work func(context.Context)) {
	instance.mu.Lock()
	publication := instance.publication
	instance.mu.Unlock()
	publication.submit(work)
}

func (instance *peerInstance) schedulePairingReady() {
	instance.submitPublication(func(ctx context.Context) {
		if err := instance.publishReady(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("eeBUS paired source declaration failed")
		}
	})
}

func (instance *peerInstance) transportContext(ctx context.Context, monitoring *peerMonitoring, publication *peerPublication) context.Context {
	ctx = eebusfacade.WithRemoteTransport(ctx, func(notice eebusfacade.RemoteTransportNotice) {
		instance.onTransport(notice.Kind, notice.SKI)
	})
	return eebusfacade.WithRemoteSource(ctx, func(notice eebusfacade.RemoteSourceNotice) {
		if monitoring != nil && (notice.Kind == eebusfacade.RemoteSourceQualifiedReadings || notice.Kind == eebusfacade.RemoteSourceGenerationStopped) {
			publication.monitor(monitoring, notice)
		}
		instance.onSource(notice)
	})
}

func (instance *peerInstance) Start(ctx context.Context, session semdriver.Session) error {
	instance.mu.Lock()
	if instance.fenced {
		instance.mu.Unlock()
		return errors.New("instance withdrawn")
	}
	if instance.started {
		instance.mu.Unlock()
		return errors.New("instance already started")
	}
	instance.mu.Unlock()
	var monitoring *peerMonitoring
	var publication *peerPublication
	if session != nil {
		publication = newPeerPublication()
	}
	if session != nil && instance.config.Enabled {
		monitoring = new(peerMonitoring)
	}
	if err := instance.runtime.Start(instance.transportContext(ctx, monitoring, publication)); err != nil {
		publication.stop()
		monitoring.close()
		return err
	}
	instance.mu.Lock()
	if instance.fenced {
		instance.mu.Unlock()
		publication.stop()
		monitoring.close()
		_ = instance.runtime.Shutdown()
		return errors.New("instance withdrawn")
	}
	if instance.started {
		instance.mu.Unlock()
		publication.stop()
		monitoring.close()
		return errors.New("instance already started")
	}
	instance.monitoring = monitoring
	instance.publication = publication
	instance.session = session
	instance.started = true
	instance.mu.Unlock()
	if session == nil {
		return nil
	}
	if err := instance.registerPairingNamespace(session); err != nil {
		return instance.abortStart(err)
	}
	if monitoring != nil {
		if err := monitoring.start(session); err != nil {
			return instance.abortStart(err)
		}
	}
	if err := instance.startOutput(); err != nil {
		return err
	}
	instance.pairing.mu.Lock()
	hasRetainedValues := len(instance.pairing.records) > 0
	instance.pairing.mu.Unlock()
	if hasRetainedValues {
		instance.schedulePairingReady()
	}
	close(publication.ready)
	return nil
}

func (instance *peerInstance) startOutput() error {
	instance.mu.Lock()
	if instance.fenced || !instance.started || instance.session == nil || !instance.config.Enabled {
		fenced := instance.fenced
		instance.mu.Unlock()
		if fenced {
			return instance.abortStart(errors.New("instance withdrawn"))
		}
		return nil
	}
	session := instance.session
	runtime := instance.runtime
	root := filepath.Clean(strings.TrimSpace(instance.config.StateRoot))
	enabled := instance.config.Enabled
	fallbacks := append([]eebusruntime.OutputPowerLimitFallback(nil), instance.config.OutputPowerLimitFallbacks...)
	instance.mu.Unlock()
	if holder, ok := runtime.(outputNodeHolder); ok {
		node, err := holder.OutputNode()
		if err != nil || node == nil {
			return nil
		}
	}
	outputRoot := filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+"-output-addresses")
	if err := os.MkdirAll(outputRoot, 0o700); err != nil {
		return instance.abortStart(err)
	}
	binding, err := eebusruntime.NewOutputBinding(runtime, outputRoot)
	if err != nil {
		return instance.abortStart(err)
	}
	binding.RetainSession(session, fallbacks)
	output := base.New(binding, enabled, fallbacks)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	instance.mu.Lock()
	if instance.fenced || !instance.started {
		fenced := instance.fenced
		instance.mu.Unlock()
		cancel()
		if fenced {
			return instance.abortStart(errors.New("instance withdrawn"))
		}
		return nil
	}
	instance.binding = binding
	instance.output = output
	instance.outputCancel = cancel
	instance.outputDone = done
	instance.mu.Unlock()
	input := session.SemanticInput()
	operations := session.ScopedOperations()
	go func() {
		defer close(done)
		_ = output.StartOutput(ctx, input, operations)
	}()
	return nil
}

func (instance *peerInstance) abortStart(err error) error {
	instance.mu.Lock()
	monitoring := instance.monitoring
	publication := instance.publication
	instance.publication = nil
	instance.session = nil
	cancel := instance.outputCancel
	done := instance.outputDone
	instance.binding = nil
	instance.output = nil
	instance.outputCancel = nil
	instance.outputDone = nil
	runtime := instance.runtime
	instance.mu.Unlock()
	publication.stop()
	monitoring.close()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if runtime != nil {
		_ = runtime.Shutdown()
	}
	instance.mu.Lock()
	instance.started = false
	instance.mu.Unlock()
	return err
}

func (instance *peerInstance) FenceWithdrawal() {
	instance.mu.Lock()
	monitoring := instance.monitoring
	publication := instance.publication
	instance.fenced = true
	cancel := instance.outputCancel
	done := instance.outputDone
	instance.mu.Unlock()
	publication.stop()
	monitoring.close()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (instance *peerInstance) Stop(context.Context) semdriver.CloseReport {
	instance.mu.Lock()
	monitoring := instance.monitoring
	publication := instance.publication
	instance.publication = nil
	instance.started = false
	instance.session = nil
	cancel := instance.outputCancel
	done := instance.outputDone
	instance.binding = nil
	instance.output = nil
	instance.outputCancel = nil
	instance.outputDone = nil
	runtime := instance.runtime
	instance.mu.Unlock()
	publication.stop()
	monitoring.close()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	err := runtime.Shutdown()
	return semdriver.CloseReport{Confirmed: err == nil, Err: err}
}

func logPairedValueError(ski, path string, err error) {
	reason := fmt.Sprintf("%T", err)
	var registryError *semreg.Error
	if errors.As(err, &registryError) {
		reason = string(registryError.ID)
	}
	slog.Error("eeBUS paired value recording failed", "remote", ski, "path", path, "error", reason)
}

type pairingPublicationEvidence struct {
	Text string `json:"text"`
	Unit string `json:"unit"`
}

func (pairingPublicationEvidence) Validate() error { return nil }

func preparePairingPublication(session semdriver.Session) (semreg.PublicationBatch, error) {
	digest, err := semreg.DigestRecord(pairingPublicationEvidence{Text: "eebus-inbound", Unit: "protocol.eebus"})
	if err != nil {
		return semreg.PublicationBatch{}, err
	}
	descriptor := semreg.SourceDescriptor{
		ProtocolID: "protocol.eebus", ProfileID: "profile.eebus-inbound", ProfileVersion: "1",
		RegistryEvidence: semreg.EvidenceRef{
			Owner: "eebus.inbound", Kind: "native.observation", Contract: "eebus.inbound/v1",
			Digest: digest, Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
		},
		StartedAt: semreg.TimePoint{UnixNanoseconds: "0", ClockID: "clock.utc", UncertaintyNS: "0"},
		State:     semreg.SourceCurrent, Revision: "1",
	}
	return session.Prepare(func(batch *semreg.PublicationBatch) {
		descriptor.SourceID = batch.SourceID
		descriptor.SourceEpochID = batch.SourceEpochID
		batch.SourceUpserts = []semreg.SourceDescriptor{descriptor}
	})
}

func inboundFamily() catalog.Family {
	return catalog.Family{
		FamilyID:    "eebus-inbound",
		Name:        "eeBUS inbound",
		NativeOwner: "Project-Helianthus/helianthus-eebusreg",
		State:       semreg.QualificationQualified,
		Composition: catalog.CompositionNotComposed,
		Reason:      catalog.ReasonDeclaredBySpecification,
		Evidence: []catalog.Evidence{{
			Owner:     "EEBUS Initiative",
			Kind:      catalog.EvidenceKindSpecification,
			Locator:   "SHIP 1.0.1; SPINE 1.3.0; Limitation of Power Consumption V1.0.0; Limitation of Power Production V1.0.0; Monitoring of Grid Connection Point V1.0.0; Monitoring of Power Consumption V1.0.0; EVSE Commissioning and Configuration V1.0.1; EV Commissioning and Configuration V1.0.1; EV Charging Electricity Measurement V1.0.1; EV State of Charge V1.0.0 RC1; HVAC monitoring use cases V1.0.0",
			Statement: "These public revisions declare the eeBUS inbound family. The factory binds that declaration when it accepts an instance configuration. No hardware test is recorded.",
		}},
		Verification: catalog.VerificationNotTestedOnHardware,
	}
}

func runtimeOptionsRecognized(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return false
	}
	for key := range fields {
		if _, ok := runtimeOptionKeys[key]; ok {
			return true
		}
	}
	return false
}

func decodeRuntimeConfig(raw json.RawMessage) (peerRuntimeOptions, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var config peerRuntimeOptions
	if err := decoder.Decode(&config); err != nil {
		return peerRuntimeOptions{}, errors.New("runtime configuration is invalid")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return peerRuntimeOptions{}, errors.New("runtime configuration is invalid")
	}
	return config, nil
}

func detachRuntimeConfig(config eebusruntime.Config) eebusruntime.Config {
	config.Remotes = slices.Clone(config.Remotes)
	if config.MutationLabProfiles != nil {
		profiles := make([]eebusraw.MutationLabProfileV1, len(config.MutationLabProfiles))
		for index, profile := range config.MutationLabProfiles {
			profiles[index] = profile.Clone()
		}
		config.MutationLabProfiles = profiles
	}
	if config.OutputPowerLimitFallbacks != nil {
		config.OutputPowerLimitFallbacks = append([]eebusruntime.OutputPowerLimitFallback(nil), config.OutputPowerLimitFallbacks...)
	}
	config.OutputVehiclePeers = append([]eebusruntime.OutputVehiclePeer(nil), config.OutputVehiclePeers...)
	for index := range config.OutputVehiclePeers {
		config.OutputVehiclePeers[index].RemoteEntity = append([]uint(nil), config.OutputVehiclePeers[index].RemoteEntity...)
	}
	return config
}

var runtimeOptionKeys = map[string]struct{}{
	"StateRoot":                 {},
	"Interface":                 {},
	"ListenAddress":             {},
	"PairingPolicy":             {},
	"Remotes":                   {},
	"MutationLabProfiles":       {},
	"OutputPowerLimitFallbacks": {},
	"OutputVehiclePeers":        {},
	"DiscoveryEnabled":          {},
	"interfaces":                {},
	"subnets":                   {},
	"listen_port":               {},
	"certificate_path":          {},
	"private_key_path":          {},
	"trust_store_path":          {},
	"remote_ski_allowlist":      {},
}

func (instance *peerInstance) readPairingStatus(ctx context.Context) ([]byte, error) {
	snapshot, err := instance.adminSnapshot(ctx, eebusruntime.AdminViewV1Trusted)
	if err != nil {
		return nil, err
	}
	type backoff struct {
		SKI      string    `json:"ski"`
		Deadline time.Time `json:"deadline"`
	}
	status := struct {
		Status   string                        `json:"status"`
		Reason   eebusruntime.AdminErrorCodeV1 `json:"reason,omitempty"`
		Backoffs []backoff                     `json:"backoffs,omitempty"`
	}{Status: snapshot.Status, Reason: snapshot.DegradedCode}
	for _, partner := range snapshot.Trusted {
		if partner.RetryState == "BACKOFF_ACTIVE" {
			status.Backoffs = append(status.Backoffs, backoff{SKI: partner.SKI, Deadline: partner.RetryDeadline})
		}
	}
	return json.Marshal(status)
}

func pairingMemberKey(namespace semdriver.NamespaceID, instance semdriver.InstanceKey, node semdriver.NodeID, local string) semdriver.MemberKey {
	return semdriver.MemberKey{Namespace: namespace, Instance: instance, Node: node, Local: semdriver.MemberID(local)}
}

func pairingMemberSpec(local string) semdriver.MemberSpec {
	return semdriver.MemberSpec{Local: semdriver.MemberID(local), Schema: "eebus.remote", Mode: "read", Scope: "instance"}
}

func pairingMethodSpec(local string) semdriver.MethodSpec {
	return semdriver.MethodSpec{Local: semdriver.MemberID(local), Schema: "eebus.pairing", Scope: "instance"}
}

func normalizeSKI(ski string) string {
	return strings.ToLower(strings.TrimSpace(ski))
}

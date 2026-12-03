package eebusruntime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

// SecondHostPowerHeartbeatObserved reports whether the addressed fixture's
// power-limit machine has processed a peer heartbeat.
func SecondHostPowerHeartbeatObserved(binding *OutputBinding, resource string) bool {
	limit := readOutputNode(binding, func(shipNode) *boundPowerLimit {
		limit, _ := binding.byResource[resource].powerLimit.(*boundPowerLimit)
		return limit
	})
	if limit == nil {
		return false
	}
	limit.mu.Lock()
	defer limit.mu.Unlock()
	// The production callback records the heartbeat while holding this lock.
	return reflect.ValueOf(limit.service).Elem().FieldByName("heartbeatSeen").Bool()
}

const secondHostPowerOwnerKind = "power-limit-fixture"

// SecondHostPowerOwnerFactory publishes deterministic owner records using the
// host's real instance session, including its setting-route admission.
type SecondHostPowerOwnerFactory struct {
	owners map[semdriver.InstanceKey]*secondHostPowerOwner
}

type secondHostPowerOwner struct {
	plant              routerPlant
	setting            *semdriver.SettingRoute
	additionalSettings []semdriver.SettingRoute
	unregister         func()
	executor           secondHostOwnerExecutor
	t                  *testing.T
	deferRoute         bool
	publication        chan secondHostOwnerPublication
}

type secondHostOwnerPublication struct {
	session semdriver.Session
	route   semdriver.SettingRoute
}

func NewSecondHostPowerOwnerFactory(t *testing.T) *SecondHostPowerOwnerFactory {
	t.Helper()
	return &SecondHostPowerOwnerFactory{owners: map[semdriver.InstanceKey]*secondHostPowerOwner{
		"heat-pump": {t: t, plant: publishSecondHostHeatPump(t)},
		"evse":      {t: t, plant: publishRouterEVSE(t, "1")},
		"inverter":  {t: t, deferRoute: true, publication: make(chan secondHostOwnerPublication, 1), plant: publishRouterPV(t, "asset:site:solar", "binding:solar:01", "source-epoch:solar:01", "1")},
	}}
}

type SecondHostPowerDispatch struct {
	Dispatch semdriver.Dispatch
	Deadline time.Time
}

type secondHostOwnerExecutor struct {
	mu         sync.Mutex
	completion routerExec
	peer       []SecondHostPowerDispatch
	refuse     bool
}

func (e *secondHostOwnerExecutor) Execute(ctx context.Context, dispatch semdriver.Dispatch) (semdriver.Completion, error) {
	deadline, _ := ctx.Deadline()
	e.mu.Lock()
	refuse := false
	if dispatch.Request.Timeout > 0 {
		e.peer = append(e.peer, SecondHostPowerDispatch{Dispatch: dispatch, Deadline: deadline})
		refuse, e.refuse = e.refuse, false
	}
	e.mu.Unlock()
	result, err := e.completion.Execute(ctx, dispatch)
	if refuse {
		result.Outcome = operation.OutcomeRejected
		result.Acknowledgement.State = operation.AckRejected
	}
	return result, err
}

func (f *SecondHostPowerOwnerFactory) PeerDispatches(instance semdriver.InstanceKey) []SecondHostPowerDispatch {
	executor := &f.owners[instance].executor
	executor.mu.Lock()
	defer executor.mu.Unlock()
	return append([]SecondHostPowerDispatch(nil), executor.peer...)
}

func (f *SecondHostPowerOwnerFactory) RefuseNextPeerWrite(instance semdriver.InstanceKey) {
	executor := &f.owners[instance].executor
	executor.mu.Lock()
	defer executor.mu.Unlock()
	executor.refuse = true
}

func (f *SecondHostPowerOwnerFactory) Kind() semdriver.DriverKind { return secondHostPowerOwnerKind }

func SecondHostBoundPowerOwner(binding *OutputBinding, resource string) string {
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	limit, _ := binding.byResource[resource].powerLimit.(*boundPowerLimit)
	if limit == nil {
		return ""
	}
	return limit.ownerKey
}

func (f *SecondHostPowerOwnerFactory) Configs() []host.InstanceConfig {
	return []host.InstanceConfig{
		{Kind: secondHostPowerOwnerKind, Instance: "evse", Enabled: true},
		{Kind: secondHostPowerOwnerKind, Instance: "inverter", Enabled: true},
		{Kind: secondHostPowerOwnerKind, Instance: "heat-pump", Enabled: true},
	}
}

func (f *SecondHostPowerOwnerFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{secondHostPowerOwnerKind}}
}

func (f *SecondHostPowerOwnerFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	key := semdriver.InstanceKey(config.Instance)
	if f.owners[key] == nil {
		return nil, fmt.Errorf("unknown power-limit fixture instance %q", config.Instance)
	}
	return []semdriver.InstancePlan{{Driver: secondHostPowerOwnerKind, Instance: key}}, nil
}

func (f *SecondHostPowerOwnerFactory) Construct(_ context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	owner := f.owners[plan.Instance]
	if owner == nil {
		return nil, fmt.Errorf("unknown power-limit fixture plan %q", plan.Instance)
	}
	return owner, nil
}

func (owner *secondHostPowerOwner) Start(ctx context.Context, session semdriver.Session) (startErr error) {
	defer func() {
		if startErr != nil {
			owner.t.Logf("owner startup: %v", startErr)
		}
	}()
	root := session.Native().Root()
	route := routerRoute(owner.plant)
	if owner.setting != nil {
		route = *owner.setting
	}
	route.For.Subject.Bridge = root.Bridge
	route.Owner.For, route.Owner.Producer = route.For, root
	unregister, err := session.RegisterExecutor(route, &owner.executor)
	if err != nil {
		return err
	}
	owner.unregister = unregister
	settings := []semdriver.SettingRoute{route}
	for _, additional := range owner.additionalSettings {
		additional.For.Subject.Bridge = root.Bridge
		additional.Owner.For, additional.Owner.Producer = additional.For, root
		cleanup, err := session.RegisterExecutor(additional, &owner.executor)
		if err != nil {
			return err
		}
		prior := owner.unregister
		owner.unregister = func() { cleanup(); prior() }
		settings = append(settings, additional)
	}
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { startErr = errors.Join(startErr, tx.Abort(context.WithoutCancel(ctx))) }()
	batch := secondHostPowerBatch(owner.plant)
	if owner.deferRoute {
		batch.CapabilityUpserts = nil
	}
	if err := tx.Stage(batch); err != nil {
		return err
	}
	if err := tx.DeclareSource(semdriver.Source{
		For: route.For, Producer: route.Owner.Producer, PathKey: route.Owner.PathKey, Priority: 10,
	}); err != nil {
		return err
	}
	if !owner.deferRoute {
		for _, setting := range settings {
			if err := tx.DeclareSettingRoute(setting); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if owner.deferRoute {
		owner.publication <- secondHostOwnerPublication{session: session, route: route}
	}
	return nil
}

func (f *SecondHostPowerOwnerFactory) PublishDeferredRoute(ctx context.Context, instance semdriver.InstanceKey) (publishErr error) {
	owner := f.owners[instance]
	var publication secondHostOwnerPublication
	select {
	case publication = <-owner.publication:
	case <-ctx.Done():
		return ctx.Err()
	}
	tx, err := publication.session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { publishErr = errors.Join(publishErr, tx.Abort(context.WithoutCancel(ctx))) }()
	if err := tx.Stage(semreg.PublicationBatch{CapabilityUpserts: owner.plant.snapshot.Capabilities}); err != nil {
		return err
	}
	if err := tx.DeclareSettingRoute(publication.route); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func publishSecondHostHeatPump(t *testing.T) routerPlant {
	t.Helper()
	plant := routerPlant{
		asset: "asset:site:heat-pump", binding: "binding:heat-pump", source: "source:heat-pump",
		epoch: "source-epoch:heat-pump", generation: "1", service: "service:heat-pump", capability: "cap:heat-pump",
		resource: "resource:heat-pump:01", pack: "helianthus.pack.energy_management",
		operation: "energy.operation.set_consumption_limit", argument: "energy.limit.consumption_active_power", dimension: "energy.dimension.subject",
	}
	kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(plant.asset), routerCatalog(t), thermal.New(), energymanagement.New())
	if err != nil {
		t.Fatal(err)
	}
	batch := routerBatch(plant.asset, plant.source, plant.epoch, plant.generation, "1", "0")
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(plant.source, plant.epoch)}
	batch.ResourceUpserts = []semreg.Resource{routerResource(plant.resource, "resource.terminal_unit", "heat-pump", "", true)}
	batch.BindingUpserts = []semreg.NativeBinding{routerBinding(plant.asset, plant.binding, plant.source, plant.epoch, plant.generation)}
	resource := semreg.ResourceID(plant.resource)
	batch.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: semreg.AssetID(plant.asset), BindingID: semreg.NativeBindingID(plant.binding), State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{routerEvidence("heat-pump-link")}, Revision: "1", Resource: &resource,
	}}
	const acType = "thermal.configuration.ac_type"
	classification := routerMeasuredFact("candidate:heat-pump-type", acType, "thermal.dimension.terminal_unit", plant.resource,
		"1", "unit.watt", plant.binding, plant.source, plant.epoch, plant.generation)
	classification.Key.PackID = "helianthus.pack.thermal"
	classification.Value = &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
		Namespace: acType, Token: "thermal.configuration.ac_type.heat_pump_inverter", Known: true,
	}}
	batch.FactUpserts = []semreg.FactCandidate{classification}
	batch.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: semreg.ServiceInstanceID(plant.service), AssetID: semreg.AssetID(plant.asset),
		Definition: routerRef(plant.pack, "energy.service.subject"), BindingID: semreg.NativeBindingID(plant.binding),
		SourceEpochID: semreg.SourceEpochID(plant.epoch), DriverGeneration: semreg.Uint64(plant.generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &resource,
	}}
	batch.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: semreg.CapabilityInstanceID(plant.capability), AssetID: semreg.AssetID(plant.asset),
		ServiceInstance: semreg.ServiceInstanceID(plant.service), Definition: routerRef(plant.pack, "energy.capability.set_consumption_limit"),
		BindingID: semreg.NativeBindingID(plant.binding), SourceEpochID: semreg.SourceEpochID(plant.epoch), DriverGeneration: semreg.Uint64(plant.generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1",
		Constraints: []semreg.TypedField{}, ActivationEvidence: []semreg.EvidenceRef{routerEvidence("heat-pump-capability")},
	}}
	plant.snapshot = routerApply(t, kernel, batch)
	return plant
}

func secondHostPowerBatch(plant routerPlant) semreg.PublicationBatch {
	snapshot := plant.snapshot
	batch := semreg.PublicationBatch{
		BindingUpserts: snapshot.Bindings, IdentityLinkUpserts: snapshot.IdentityLinks,
		ResourceUpserts: snapshot.Resources, RelationUpserts: snapshot.Relations,
		ServiceUpserts: snapshot.Services, CapabilityUpserts: snapshot.Capabilities,
	}
	if plant.pack == "helianthus.pack.evse" {
		relation := routerConnectorRelation("resource:station:01", "resource:evse:01")
		relation.Definition = routerRef(plant.pack, "evse.relation.asset_evse")
		batch.RelationUpserts = append([]semreg.RelationInstance{relation}, batch.RelationUpserts...)
	}
	for _, source := range snapshot.Sources {
		if string(source.SourceID) == plant.source {
			batch.SourceUpserts = append(batch.SourceUpserts, source)
		}
	}
	now := semreg.TimePoint{UnixNanoseconds: semreg.Int64(fmt.Sprint(time.Now().UnixNano())), ClockID: "clock.utc", UncertaintyNS: "0"}
	for _, fact := range snapshot.Facts {
		for _, candidate := range fact.Candidates {
			candidate.Times.ReceiptMonotonic = semreg.MonotonicPoint{}
			candidate.Times.EvaluateMonotonic = semreg.MonotonicPoint{}
			candidate.Times.ReceivedAt, candidate.Times.EvaluatedAt = now, now
			batch.FactUpserts = append(batch.FactUpserts, candidate)
		}
	}
	return batch
}

func (*secondHostPowerOwner) FenceWithdrawal() {}

func (owner *secondHostPowerOwner) Stop(context.Context) semdriver.CloseReport {
	if owner.unregister != nil {
		owner.unregister()
	}
	return semdriver.CloseReport{Confirmed: true}
}

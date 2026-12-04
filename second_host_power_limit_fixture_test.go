package eebusruntime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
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
		relation.Definition = semreg.PackElement(routerRef(plant.pack, "evse.relation.asset_evse"))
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

func NewSecondHostBatteryOwnerFactory(t *testing.T, coupled bool) *SecondHostPowerOwnerFactory {
	t.Helper()
	plant := routerPlant{
		asset: "asset:hybrid", binding: "binding:storage-interface", source: "source:storage-interface",
		epoch: "epoch:storage-interface", generation: "1", service: "service:storage-interface", capability: "capability:dc-power",
		resource: "resource:storage-interface", pack: "helianthus.pack.storage", operation: "storage.operation.set_dc_power",
		argument: "storage.setpoint.dc_power", dimension: "storage.dimension.interface",
	}
	route := routerRoute(plant)
	route.For.Key.PackVersion = "1.1.0"
	route.Owner.For = route.For
	route.Operation.Pack.Version, route.Operation.Version = "1.1.0", "1.1.0"
	kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(plant.asset), routerCatalog(t), pv.New(), storage.New())
	if err != nil {
		t.Fatal(err)
	}
	plant.snapshot = routerApply(t, kernel, secondHostBatteryBatch(plant, route, coupled))
	return &SecondHostPowerOwnerFactory{owners: map[semdriver.InstanceKey]*secondHostPowerOwner{
		"storage-interface": {t: t, plant: plant, setting: &route},
	}}
}

func secondHostBatteryBatch(plant routerPlant, route semdriver.SettingRoute, coupled bool) semreg.PublicationBatch {
	const inverter, array, bank, system = "resource:hybrid-inverter", "resource:hybrid-array", "resource:hybrid-battery", "resource:hybrid-pv"
	batch := routerBatch(plant.asset, plant.source, plant.epoch, plant.generation, "1", "0")
	interfaceID := semreg.ResourceID(plant.resource)
	pvSystem := routerResource(system, "resource.pv_system", "pv", "", true)
	pvSystem.Anchor.Class = semreg.AnchorFunction
	pvArray := routerResource(array, "resource.pv_array", "array", "", true)
	pvArray.Anchor.Class = semreg.AnchorFunction
	inverterRow := routerResource(inverter, "resource.inverter", "inverter", "", true)
	batch.ResourceUpserts = []semreg.Resource{
		pvArray,
		routerResource(bank, "resource.battery", "bank", "", true),
		inverterRow, pvSystem,
		routerResource(plant.resource, "resource.storage_interface", "interface", inverter, false),
	}
	makeRelation := func(ref semreg.ElementRef, from, to string) semreg.RelationInstance {
		return semreg.RelationInstance{
			Definition: ref, From: semreg.ResourceID(from), To: semreg.ResourceID(to),
			State: semreg.LinkQualified, Revision: "1", BasisClass: semreg.RelationConfiguration,
			Basis: []semreg.EvidenceRef{routerEvidence("qualified-attachment:" + to)}, Origin: inverterRow.Origin,
		}
	}
	storageRef := semreg.CoreElement("relation.storage_coupling", "1.0.0")
	batch.RelationUpserts = []semreg.RelationInstance{
		makeRelation(semreg.PackElement(routerRef("helianthus.pack.pv", "pv.relation.inverter_array")), inverter, array),
		makeRelation(semreg.PackElement(routerRef("helianthus.pack.pv", "pv.relation.system_inverter")), system, inverter),
		makeRelation(storageRef, inverter, bank),
	}
	if coupled {
		batch.RelationUpserts = append(batch.RelationUpserts, makeRelation(storageRef, inverter, plant.resource))
	}
	slices.SortFunc(batch.RelationUpserts, func(a, b semreg.RelationInstance) int {
		if c := cmp.Compare(a.Definition.ID, b.Definition.ID); c != 0 {
			return c
		}
		return cmp.Compare(a.To, b.To)
	})
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(plant.source, plant.epoch)}
	batch.BindingUpserts = []semreg.NativeBinding{routerBinding(plant.asset, plant.binding, plant.source, plant.epoch, plant.generation)}
	batch.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: semreg.AssetID(plant.asset), BindingID: route.Route.BindingID, State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{routerEvidence("storage-interface-binding")}, Revision: "1", Resource: &interfaceID,
	}}
	batch.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: route.Route.ServiceInstance, AssetID: semreg.AssetID(plant.asset),
		Definition: semreg.DefinitionRef{Pack: route.Operation.Pack, ID: "storage.service.interface", Version: route.Operation.Version},
		BindingID:  route.Route.BindingID, SourceEpochID: route.Route.SourceEpochID, DriverGeneration: route.Route.DriverGeneration,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &interfaceID,
	}}
	batch.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: route.Route.CapabilityInstance, AssetID: semreg.AssetID(plant.asset), ServiceInstance: route.Route.ServiceInstance,
		Definition: semreg.DefinitionRef{Pack: route.Operation.Pack, ID: "storage.capability.set_dc_power", Version: route.Operation.Version},
		BindingID:  route.Route.BindingID, SourceEpochID: route.Route.SourceEpochID, DriverGeneration: route.Route.DriverGeneration,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1",
		Constraints:        []semreg.TypedField{routerQuantity(plant.argument, "-149", "unit.watt")},
		ActivationEvidence: []semreg.EvidenceRef{routerEvidence("DC setpoint capability")},
	}}
	return batch
}

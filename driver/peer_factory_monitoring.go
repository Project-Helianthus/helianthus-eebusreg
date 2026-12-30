package driver

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type peerMonitoring struct {
	mu        sync.Mutex
	publisher *inbound.Publisher
	session   semdriver.Session
	active    map[string]peerMonitoringGeneration
	pairings  map[peerPairing]bool // true after the trust of that pairing was revoked
	admitted  map[string][32]byte  // the pairing that the publisher holds for each peer
	pending   []eebusfacade.RemoteSourceNotice
	closed    bool
	links     peerLinks
	places    map[string]int
	pointsMu  sync.Mutex // guards the assignment of points, which heldPoints reads without mu
	points    *retainedPoints

	identityFailed atomic.Bool
}

type peerMonitoringGeneration struct {
	generation      uint64
	published       bool
	retired         bool
	lineageRequired bool
	revoking        bool // the withdrawal of the revoked peer is not published yet
}

type peerPairing struct {
	ski     string
	lineage [32]byte
}

func (monitoring *peerMonitoring) start(session semdriver.Session) error {
	identified, ok := session.(semdriver.ResourceIdentitySession)
	if !ok || identified.ResourceIdentity() == nil {
		monitoring.close()
		return nil
	}
	scope := identified.ResourceIdentity().Scope()
	publisher, err := inbound.New(inbound.Scope{
		Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge),
	})
	if err != nil {
		return err
	}
	monitoring.mu.Lock()
	defer monitoring.mu.Unlock()
	if monitoring.closed {
		return nil
	}
	monitoring.publisher = publisher
	monitoring.session = session
	monitoring.active = make(map[string]peerMonitoringGeneration)
	monitoring.pairings = make(map[peerPairing]bool)
	monitoring.admitted = make(map[string][32]byte)
	monitoring.pointsMu.Lock()
	monitoring.points = newRetainedPoints(session, monitoring.places)
	monitoring.pointsMu.Unlock()
	monitoring.startLinks(session)
	monitoring.replayPending()
	return nil
}

func (monitoring *peerMonitoring) replayPending() {
	pending := monitoring.pending
	monitoring.pending = nil
	// A queued stop already ended the connection, even if semantic replay has
	// yet to publish its readings. Keep the receipt and expose it as stale.
	stopped := make(map[string]uint64)
	for _, notice := range pending {
		if notice.Kind == eebusfacade.RemoteSourceGenerationStopped {
			peer := normalizeSKI(notice.SKI)
			stopped[peer] = max(stopped[peer], notice.Generation)
		}
	}
	for _, notice := range pending {
		if err := monitoring.apply(notice, notice.Generation <= stopped[normalizeSKI(notice.SKI)]); err != nil {
			slog.Error("eeBUS monitoring publication failed")
		}
	}
}

// heldPoints returns the retained points without mu. The publication of another
// peer can hold mu for long, and the points of a peer that ended must not stay
// fresh for that time.
func (monitoring *peerMonitoring) heldPoints() *retainedPoints {
	monitoring.pointsMu.Lock()
	defer monitoring.pointsMu.Unlock()
	return monitoring.points
}

func (monitoring *peerMonitoring) close() {
	if monitoring == nil {
		return
	}
	monitoring.heldPoints().close()
	monitoring.mu.Lock()
	defer monitoring.mu.Unlock()
	monitoring.stopLinks()
	monitoring.points.close()
	monitoring.session = nil
	monitoring.publisher = nil
	monitoring.active = nil
	monitoring.pairings = nil
	monitoring.admitted = nil
	monitoring.pending = nil
	monitoring.closed = true
}

func (monitoring *peerMonitoring) source(notice eebusfacade.RemoteSourceNotice) error {
	if monitoring == nil || (notice.Kind != eebusfacade.RemoteSourceQualifiedReadings && notice.Kind != eebusfacade.RemoteSourceGenerationStopped) {
		return nil
	}
	if notice.Kind == eebusfacade.RemoteSourceGenerationStopped {
		monitoring.heldPoints().stop(notice.SKI, notice.Generation)
	}
	monitoring.mu.Lock()
	defer monitoring.mu.Unlock()
	if monitoring.closed {
		return nil
	}
	if monitoring.session == nil {
		monitoring.pending = append(monitoring.pending, notice)
		return nil
	}
	return monitoring.apply(notice, false)
}

// apply updates the retained points before it publishes, because a publication
// can stall.
func (monitoring *peerMonitoring) apply(notice eebusfacade.RemoteSourceNotice, stale bool) error {
	current := monitoring.active[notice.SKI]
	if notice.Generation == 0 || notice.Generation < current.generation ||
		(notice.Generation == current.generation && current.retired) {
		return monitoring.repeatRevocation(notice.SKI)
	}
	if notice.Kind == eebusfacade.RemoteSourceGenerationStopped {
		monitoring.points.stop(notice.SKI, notice.Generation)
		unrevoked := monitoring.repeatRevocation(notice.SKI)
		current = monitoring.active[notice.SKI]
		if unrevoked != nil {
			current.generation = notice.Generation
			monitoring.active[notice.SKI] = current
			return unrevoked
		}
		if current.published || current.lineageRequired {
			if err := monitoring.recordIdentity(monitoring.publisher.StopGeneration(context.Background(), monitoring.session, notice.SKI, current.generation)); err != nil {
				return err
			}
		}
		monitoring.active[notice.SKI] = peerMonitoringGeneration{generation: notice.Generation, retired: true, lineageRequired: current.lineageRequired}
		return nil
	}
	remote := configurationRemote(notice.SKI, notice.Generation, notice.Configuration)
	remote.Manufacturer, remote.Serial = notice.Manufacturer, notice.Serial
	appendAggregateEnergy(&remote, notice.AggregateEnergy)
	appendBatterySOC(&remote, notice.BatterySOC)
	appendRoomSetpoints(&remote, notice.RoomSetpoints)
	appendHeating(&remote, notice)
	appendMonitored(&remote, notice)
	appendInboundCommandEntities(&remote, notice.Commands)
	remote.Ready = len(remote.Entities) != 0 || len(remote.Readings) != 0
	lineage := peerPairing{notice.SKI, notice.PairingLineage}
	paired := notice.PairingLineage != ([32]byte{})
	if paired && monitoring.pairings[lineage] {
		return monitoring.repeatRevocation(notice.SKI)
	}
	// The publisher refuses another pairing than the one it holds.
	if held, holds := monitoring.admitted[notice.SKI]; paired && (!holds || held == notice.PairingLineage) {
		monitoring.pairings[lineage] = false
		monitoring.points.hold(remote, stale)
	}
	// A connection without a pairing or readings can be the only sign that trust
	// ended. Its generation can be newer than the one that was published.
	if !paired && !remote.Ready {
		monitoring.points.unpair(notice.SKI, notice.Generation)
	}
	if err := monitoring.repeatRevocation(notice.SKI); err != nil {
		return err
	}
	current = monitoring.active[notice.SKI]
	if !remote.Ready && !current.published && current.lineageRequired && notice.Generation == current.generation {
		monitoring.points.hold(remote, stale)
		return nil
	}
	if paired {
		pairing := eebusfacade.InboundPairing{SKI: notice.SKI, Generation: notice.Generation, Lineage: notice.PairingLineage}
		ctx := pairing.Context(context.Background(), notice.Commands, notice.Settings...)
		if err := monitoring.recordIdentity(monitoring.publisher.Apply(ctx, monitoring.session, []inbound.Remote{remote})); err != nil {
			return err
		}
		if pairing.Admitted {
			monitoring.admitted[notice.SKI] = notice.PairingLineage
			monitoring.active[notice.SKI] = peerMonitoringGeneration{
				generation: notice.Generation, lineageRequired: true,
				published: remote.Ready || (current.published && current.generation == notice.Generation),
			}
		}
		return nil
	}
	ctx := eebusfacade.WithInboundCommands(context.Background(), notice.SKI, notice.Generation, notice.Commands, notice.Settings...)
	if current.lineageRequired && (remote.Ready || notice.Generation != current.generation) {
		return nil
	}
	monitoring.points.hold(remote, stale)
	if current.published && current.generation < notice.Generation {
		if err := monitoring.recordIdentity(monitoring.publisher.StopGeneration(ctx, monitoring.session, notice.SKI, current.generation)); err != nil {
			return err
		}
		current = peerMonitoringGeneration{generation: notice.Generation}
		monitoring.active[notice.SKI] = current
	}
	if !remote.Ready {
		if current.generation != notice.Generation || !current.published {
			current.generation = notice.Generation
			monitoring.active[notice.SKI] = current
			return nil
		}
	}
	if err := monitoring.recordIdentity(monitoring.publisher.Apply(ctx, monitoring.session, []inbound.Remote{remote})); err != nil {
		return err
	}
	monitoring.active[notice.SKI] = peerMonitoringGeneration{generation: notice.Generation, published: true, lineageRequired: current.lineageRequired}
	return nil
}

func (monitoring *peerMonitoring) revoke(ctx context.Context, ski string) error {
	if monitoring == nil {
		return nil
	}
	monitoring.heldPoints().withdraw(ski)
	monitoring.mu.Lock()
	defer monitoring.mu.Unlock()
	if monitoring.session == nil {
		return nil
	}
	// A notice that waited for mu can have added values since.
	monitoring.points.withdraw(ski)
	delete(monitoring.admitted, ski)
	for pairing := range monitoring.pairings {
		if pairing.ski == ski {
			monitoring.pairings[pairing] = true
		}
	}
	return monitoring.publishRevocation(ctx, ski)
}

// repeatRevocation publishes a withdrawal that failed before. The publisher
// refuses each later pairing until it has that withdrawal.
func (monitoring *peerMonitoring) repeatRevocation(ski string) error {
	if !monitoring.active[ski].revoking {
		return nil
	}
	return monitoring.publishRevocation(context.Background(), ski)
}

// publishRevocation withdraws a revoked peer from the semantic publication. The
// next notice of the peer repeats a withdrawal that failed.
func (monitoring *peerMonitoring) publishRevocation(ctx context.Context, ski string) error {
	err := monitoring.recordIdentity(monitoring.publisher.Revoke(ctx, monitoring.session, ski))
	monitoring.active[ski] = peerMonitoringGeneration{
		generation: monitoring.active[ski].generation, retired: true, lineageRequired: true, revoking: err != nil,
	}
	return err
}

func configurationRemote(ski string, generation uint64, values []eebusfacade.QualifiedConfigurationValue) inbound.Remote {
	remote := inbound.Remote{SKI: ski, Generation: generation, Ready: true}
	entities := make(map[string]int)
	for _, value := range values {
		if value.Generation != generation || value.ObservedAt.IsZero() || len(value.Entity) == 0 || value.Device == "" ||
			(remote.Device != "" && remote.Device != value.Device) {
			continue
		}
		remote.Device = value.Device
		address := fmt.Sprint(value.Entity)
		index, exists := entities[address]
		if !exists {
			index = len(remote.Entities)
			entities[address] = index
			remote.Entities = append(remote.Entities, inbound.Entity{Type: value.EntityType, Actor: value.Actor, Address: value.Entity})
		}
		entity := &remote.Entities[index]
		rank := ""
		if value.EntityType == "CEM" && value.Actor == "GridConnectionPoint" {
			rank = "relayed"
		}
		entity.Readings = append(entity.Readings, inbound.Reading{
			Field: value.Field, Text: fmt.Sprintf("%de%d", value.Coefficient, value.Scale), Unit: value.Unit,
			Carrier: value.Carrier, Rank: rank, Generation: generation, ObservedUnix: value.ObservedAt.UnixNano(),
			Feature: fmt.Sprintf("device_configuration/%d/key/%d", value.Feature, value.Key),
		})
	}
	return remote
}

func appendInboundCommandEntities(remote *inbound.Remote, commands []eebusfacade.QualifiedInboundCommand) {
	for _, command := range commands {
		if remote.Device != "" && remote.Device != command.Device {
			continue
		}
		remote.Device = command.Device
		appendCommandEntity(remote, command.Entity, command.EntityType)
		appendCommandEntity(remote, command.Connector, "EVSE")
	}
}

func appendCommandEntity(remote *inbound.Remote, address []uint64, kind string) {
	for _, entity := range remote.Entities {
		if slices.Equal(entity.Address, address) {
			return
		}
	}
	remote.Entities = append(remote.Entities, inbound.Entity{Type: kind, Address: address})
}

func appendBatterySOC(remote *inbound.Remote, values []eebusfacade.QualifiedBatterySOC) {
	for _, value := range values {
		if value.Generation != remote.Generation || value.Device == "" || len(value.Entity) == 0 || value.ObservedAt.IsZero() ||
			(remote.Device != "" && remote.Device != value.Device) {
			continue
		}
		remote.Device = value.Device
		index := slices.IndexFunc(remote.Entities, func(entity inbound.Entity) bool {
			return slices.Equal(entity.Address, value.Entity)
		})
		if index == -1 {
			index = len(remote.Entities)
			remote.Entities = append(remote.Entities, inbound.Entity{Type: "Battery", Actor: "Battery", Address: value.Entity})
		}
		entity := &remote.Entities[index]
		if entity.Type != "Battery" || entity.Actor != "Battery" {
			continue
		}
		entity.Readings = append(entity.Readings, inbound.Reading{
			Field: "stateOfCharge", Text: fmt.Sprintf("%de%d", value.Coefficient, value.Scale), Unit: "pct",
			Carrier: value.Carrier, Generation: value.Generation, ObservedUnix: value.ObservedAt.UnixNano(),
			WithdrawOnStop: true, WithdrawOnAbsence: true,
			Feature: fmt.Sprintf("ski/%s/measurement/%d/value/%d", remote.SKI, value.Feature, value.Measurement),
		})
	}
}

func appendHeating(remote *inbound.Remote, notice eebusfacade.RemoteSourceNotice) {
	for _, value := range notice.Heating {
		if value.Generation != remote.Generation || value.Device == "" || len(value.Entity) == 0 || value.ObservedAt.IsZero() ||
			(remote.Device != "" && remote.Device != value.Device) {
			continue
		}
		remote.Device = value.Device
		switch value.Field {
		case "brand_name":
			remote.Brand = value.Text
			continue
		case "vendor_name":
			remote.Vendor = value.Text
			continue
		}
		reading := inbound.Reading{
			Field: value.Field, Text: value.Text, Unit: value.Unit, Carrier: value.Carrier, Generation: value.Generation,
			ObservedUnix: value.ObservedAt.UnixNano(), WithdrawOnStop: true, WithdrawOnAbsence: true,
			Feature: fmt.Sprintf("ski/%s/feature/%d/selector/%d", remote.SKI, value.Feature, value.Selector),
		}
		if value.Field == "one_time_dhw" {
			remote.Readings = append(remote.Readings, reading)
			continue
		}
		index := slices.IndexFunc(remote.Entities, func(entity inbound.Entity) bool {
			return slices.Equal(entity.Address, value.Entity)
		})
		if index == -1 {
			index = len(remote.Entities)
			remote.Entities = append(remote.Entities, inbound.Entity{Type: value.EntityType, Address: value.Entity})
		}
		entity := &remote.Entities[index]
		if entity.Type != value.EntityType {
			continue
		}
		if value.Field == "name" {
			entity.Name = value.Text
			continue
		}
		entity.Readings = append(entity.Readings, reading)
	}
}

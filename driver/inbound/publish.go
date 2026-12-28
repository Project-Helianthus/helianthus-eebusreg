package inbound

import (
	"context"
	"errors"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// Publisher turns paired remote observations into SemReg publications for one instance.
type Publisher struct {
	scope    Scope
	pass     chan struct{} // holds one token: one publication pass runs at a time
	world    *world
	nodes    map[string]driver.NodeRef
	locals   map[string]struct{}
	members  map[string]struct{}
	methods  map[string]struct{}
	commands map[string]func(kind, operation, feature, entity, value string) error
	cancels  []func()
	shown    *world
	linking  *linkPlan
	kept     continuity

	declared  map[string]routeDeclaration
	published map[semreg.CapabilityInstanceID]publishedCapability
	revisions map[semreg.CapabilityInstanceID]uint64
}

// New returns a publisher for one instance. Installation, instance and bridge are required.
func New(scope Scope) (*Publisher, error) {
	if scope.Installation == "" || scope.Instance == "" || scope.Bridge == "" {
		return nil, errors.New("inbound: installation, instance and bridge are required")
	}
	return &Publisher{scope: scope, pass: make(chan struct{}, 1), world: freshWorld(), shown: freshWorld()}, nil
}

// Apply publishes the remotes. A remote that is not ready keeps its last accepted
// values and marks those facts unavailable. Discovery order does not change identities.
func (p *Publisher) Apply(ctx context.Context, session driver.Session, remotes []Remote) (Result, error) {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	if source, ok := ctx.(inboundPairingSource); ok {
		ski, generation, lineage, admitted := source.InboundPairing()
		if admitted == nil {
			return Result{}, nil
		}
		*admitted = false
		if len(remotes) != 1 || remotes[0].SKI != ski || remotes[0].Generation != generation {
			return Result{}, nil
		}
		observation := pairedRemote{remote: remotes[0], lineage: lineage}
		result, accepted, err := observation.ApplyPaired(ctx, session, p)
		*admitted = accepted
		return result, err
	}
	return p.apply(ctx, session, remotes, nil)
}

// The managed source supplies pairing provenance for a single publication.
type inboundPairingSource interface {
	InboundPairing() (ski string, generation uint64, lineage [32]byte, admitted *bool)
}

type pairedRemote struct {
	remote  Remote
	lineage [32]byte
}

// ApplyPaired admits an observation using the peer's authorized pairing lineage.
// It requires a nonempty SKI and a nonzero SHIP generation and lineage. While
// paired, the lineage must match and the generation must be at least the
// admitted generation.
// After Revoke, admission requires a lineage that has never been retired for
// this SKI and a newer generation. Stopped generations are rejected.
//
// The admission flag is false for a rejection or publication error.
// It is true for an accepted observation, including a handoff that
// publishes no readings when the remote is not ready. After admission,
// an update without lineage must be not-ready and at the admitted generation.
func (observation pairedRemote) ApplyPaired(ctx context.Context, session driver.Session, p *Publisher) (Result, bool, error) {
	remote, lineage := observation.remote, observation.lineage
	current := p.world.pairings[remote.SKI]
	_, revoked := p.world.revoked[remote.SKI]
	_, retired := p.world.retiredPairings[peerLineage{remote.SKI, lineage}]
	_, stopped := p.world.stopped[remote.SKI][remote.Generation]
	if remote.SKI == "" || remote.Generation == 0 || lineage == ([32]byte{}) || retired || stopped ||
		remote.Generation < current.generation ||
		(revoked && remote.Generation == current.generation) ||
		(!revoked && current.generation != 0 && current.lineage != lineage) {
		return Result{}, false, nil
	}

	paired := pairedGeneration{lineage: lineage, generation: remote.Generation}
	if !remote.Ready && (current.generation == 0 || revoked) {
		delete(p.world.revoked, remote.SKI)
		p.world.pairings[remote.SKI] = paired
		return Result{}, true, nil
	}

	var remotes []Remote
	if remote.Ready || remote.Generation == current.generation {
		remotes = []Remote{remote}
	}
	result, err := p.apply(ctx, session, remotes, func(next *world) {
		if !revoked && current.generation != 0 && current.generation < remote.Generation {
			next.stop(remote.SKI, current.generation)
			next.dropScopedCommands(remote.SKI, current.generation)
		}
		delete(next.revoked, remote.SKI)
		next.pairings[remote.SKI] = paired
	})
	return result, err == nil, err
}

func (p *Publisher) apply(ctx context.Context, session driver.Session, remotes []Remote, prepare func(*world)) (Result, error) {
	admitted := make([]Remote, 0, len(remotes))
	result, err := p.publish(ctx, session, func(next *world) error {
		if prepare != nil {
			prepare(next)
		}
		for _, remote := range remotes {
			_, revoked := next.revoked[remote.SKI]
			current := next.pairings[remote.SKI]
			if revoked || (prepare == nil && current.generation != 0 && (remote.Ready || remote.Generation != current.generation)) {
				continue
			}
			admitted = append(admitted, remote)
			if !remote.Ready {
				next.dropScopedCommands(remote.SKI, remote.Generation)
			}
		}
		if source, ok := ctx.(inboundSettingSource); ok {
			next.offerSettings(source, admitted)
		}
		if err := next.ingest(admitted); err != nil {
			return err
		}
		if source, ok := ctx.(inboundCommandSource); ok {
			for _, remote := range admitted {
				if !remote.Ready || remote.Generation == 0 || remote.Device == "" {
					continue
				}
				var commands []scopedCommand
				source.VisitInboundCommands(remote.SKI, remote.Device, remote.Generation,
					func(operation, feature string, entity, connector []uint64, phase string, series uint64, slot *uint64, observed int64,
						current, minimum, maximum *semreg.Quantity, execute func(context.Context, []semreg.TypedField) (bool, *uint)) {
						commands = append(commands, scopedCommand{operation, feature, entity, connector, phase, series, observed, slot, current, minimum, maximum, execute})
					})
				next.admitScopedCommands(remote, commands)
			}
		}
		return nil
	})
	if err == nil {
		p.remember(admitted)
	}
	return result, err
}

// The managed source supplies qualified commands for this publication without adding
// native command metadata to the public Remote contract.
type inboundCommandSource interface {
	VisitInboundCommands(ski, device string, generation uint64, visit func(
		operation, feature string, entity, connector []uint64, phase string, series uint64, slot *uint64, observed int64,
		current, minimum, maximum *semreg.Quantity, execute func(context.Context, []semreg.TypedField) (bool, *uint)))
}

type inboundSettingSource interface {
	VisitInboundSettings(ski, device string, generation uint64, visit func(
		operation, field string, entity []uint64, modes []string, minimum, maximum, step string,
		execute func(context.Context, string) (bool, *uint)))
}

// StopGeneration keeps the sources last updated at that generation, with their
// last value, and marks them stale. A later observation of that generation is ignored.
func (p *Publisher) StopGeneration(ctx context.Context, session driver.Session, ski string, generation uint64) (Result, error) {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	return p.publish(ctx, session, func(next *world) error {
		next.stop(ski, generation)
		next.dropScopedCommands(ski, generation)
		return nil
	})
}

// Revoke withdraws the sources of one remote. Sources of any other remote stay.
func (p *Publisher) Revoke(ctx context.Context, session driver.Session, ski string) (Result, error) {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	delete(p.commands, ski)
	return p.publish(ctx, session, func(next *world) error {
		next.revoke(ski)
		return nil
	})
}

func (p *Publisher) publish(ctx context.Context, session driver.Session, mutate func(*world) error) (Result, error) {
	identity, err := resourceIdentity(session)
	if err != nil {
		return Result{}, err
	}
	previous := p.shown.links()
	next := p.world.clone()
	if err := mutate(next); err != nil {
		return Result{}, err
	}
	next.settleFactRevisions(p.world)
	shown := next
	if omitted := next.omittedSlots(p.linking.linkedUnits(session)); len(omitted) > 0 {
		shown = next.without(omitted)
	}
	shown.curveWithdrawals = nil
	for _, prior := range p.shown.commands {
		if prior.operation == withdrawCurveSlot && !slices.ContainsFunc(shown.commands, func(command commandRoute) bool {
			return command.path == prior.path
		}) {
			shown.curveWithdrawals = append(shown.curveWithdrawals, factCandidateID(p.scope, prior.path))
		}
	}
	slices.Sort(shown.curveWithdrawals)
	shown.keepWithdrawals(previous)
	if err := next.allocate(identity, p.scope); err != nil {
		return Result{}, err
	}
	if shown != next {
		shown.ids = next.idsOf(shown.nodes)
	}
	result, err := shown.view(p.scope)
	if err != nil {
		return Result{}, err
	}
	p.kept.load(ctx, session)
	if err := stage(ctx, session, p, next, shown, &result); err != nil {
		return Result{}, err
	}
	p.kept.commit()
	if shown != next {
		next.indexTargets()
	}
	p.world, p.shown = next, shown
	p.syncLinks(ctx, session)
	return result, nil
}

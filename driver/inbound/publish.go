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
	members  map[string]struct{}
	methods  map[string]struct{}
	commands map[string]func(kind, operation, feature, entity, value string) error
	cancels  []func()
}

// New returns a publisher for one instance. Installation, instance and bridge are required.
func New(scope Scope) (*Publisher, error) {
	if scope.Installation == "" || scope.Instance == "" || scope.Bridge == "" {
		return nil, errors.New("inbound: installation, instance and bridge are required")
	}
	return &Publisher{scope: scope, pass: make(chan struct{}, 1), world: freshWorld()}, nil
}

// Apply publishes the remotes. A remote that is not ready keeps its last accepted
// values and marks those facts unavailable. Discovery order does not change identities.
func (p *Publisher) Apply(ctx context.Context, session driver.Session, remotes []Remote) (Result, error) {
	p.pass <- struct{}{}
	defer func() { <-p.pass }()
	p.remember(remotes)
	return p.publish(ctx, session, func(next *world) error {
		for _, remote := range remotes {
			if !remote.Ready {
				next.dropScopedCommands(remote.SKI, remote.Generation)
			}
		}
		if err := next.ingest(remotes); err != nil {
			return err
		}
		if source, ok := ctx.(inboundCommandSource); ok {
			for _, remote := range remotes {
				if !remote.Ready || remote.Generation == 0 || remote.Device == "" {
					continue
				}
				var commands []scopedCommand
				source.VisitInboundCommands(remote.SKI, remote.Device, remote.Generation,
					func(operation, feature string, entity, connector []uint64, phase string, series uint64, slot *uint64, observed int64,
						current *semreg.Quantity, execute func(context.Context, []semreg.TypedField) bool) {
						commands = append(commands, scopedCommand{operation, feature, entity, connector, phase, series, observed, slot, current, execute})
					})
				next.admitScopedCommands(remote, commands)
			}
		}
		return nil
	})
}

// The managed source supplies qualified commands for this publication without adding
// native command metadata to the public Remote contract.
type inboundCommandSource interface {
	VisitInboundCommands(ski, device string, generation uint64, visit func(
		operation, feature string, entity, connector []uint64, phase string, series uint64, slot *uint64, observed int64,
		current *semreg.Quantity, execute func(context.Context, []semreg.TypedField) bool))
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
	previous := p.world.links()
	next := p.world.clone()
	if err := mutate(next); err != nil {
		return Result{}, err
	}
	next.curveWithdrawals = nil
	for _, prior := range p.world.commands {
		if prior.operation == withdrawCurveSlot && !slices.ContainsFunc(next.commands, func(command commandRoute) bool {
			return command.path == prior.path
		}) {
			next.curveWithdrawals = append(next.curveWithdrawals, factCandidateID(p.scope, prior.path))
		}
	}
	slices.Sort(next.curveWithdrawals)
	next.keepWithdrawals(previous)
	result, err := next.view(p.scope)
	if err != nil {
		return Result{}, err
	}
	if err := stage(ctx, session, p, next, &result); err != nil {
		return Result{}, err
	}
	p.world = next
	return result, nil
}

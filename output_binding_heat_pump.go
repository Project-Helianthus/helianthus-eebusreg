package eebusruntime

import (
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/heating"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type heatPumpLimitWrite = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

type heatPumpLimitFeed interface {
	HeatPumpLimitFor(string) (operations.Capture, heatPumpLimitWrite)
}

func (b *OutputBinding) serveHeatPump(resource string, overlapping bool) error {
	node, ok := b.node.(*eebusfacade.OutputNode)
	if !ok {
		return nil
	}
	entity := b.byResource[resource]
	entity.render = func() error {
		owner := struct {
			Snapshot       semreg.Snapshot
			Resource       string
			PeerWrite      func(semreg.Snapshot, string, semreg.DefinitionRef, []semreg.TypedField, string, string) (bool, string)
			PeerLimitWrite func(semreg.DefinitionRef, []semreg.TypedField, string, string, time.Time) bool
		}{Resource: resource}
		if feed, ok := b.operations.(heatPumpLimitFeed); ok && !overlapping {
			capture, write := feed.HeatPumpLimitFor(resource)
			owner.Snapshot = capture.Snapshot
			if write != nil {
				owner.PeerLimitWrite = func(ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string, deadline time.Time) bool {
					outcome, err := write(ref, args, operations.Budget{Absolute: deadline, Timeout: time.Until(deadline)}, actor, scenario)
					return err == nil && outcome.Reply == operations.ReplyACK
				}
			}
		}
		loss, err := heating.Serve(node, entity.address, nil, owner)
		b.recordGaps(resource, loss)
		return err
	}
	b.byResource[resource] = entity
	return entity.render()
}

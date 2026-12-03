package eebusruntime

import (
	"errors"
	"slices"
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

// MonitoringLoss returns the missing elements, scenarios and server features
// recorded when the binding last applied the resource's use cases.
func (b *OutputBinding) MonitoringLoss(resourceID string) []string {
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	if b.liveNodeLocked() == nil {
		return nil
	}
	return slices.Clone(b.gaps[resourceID])
}

func (b *OutputBinding) recordGaps(resourceID string, loss []string) {
	if len(loss) == 0 {
		return
	}
	if b.gaps == nil {
		b.gaps = map[string][]string{}
	}
	b.gaps[resourceID] = append([]string(nil), loss...)
}

type heatingTemperatureFact = struct {
	Element   string
	Value     semreg.Value
	Assertion semreg.AssertionKind
}

func publishesHeatingTemperature(family string) bool {
	return family == "room" || family == "dhw" || family == "outdoor temperature"
}

func (b *OutputBinding) serveHeatingTemperature(result LensResult) error {
	update := slices.Clone(result.Facts)
	for _, element := range result.MissingElements {
		update = append(update, LensFact{Element: element})
	}
	entity := b.byResource[result.ResourceID]
	entity.heatingFacts = retainScopedFacts(entity.heatingFacts, update)
	completion := entity.observeDHWOverrun(result)
	facts := make([]heatingTemperatureFact, 0, len(entity.heatingFacts))
	for _, item := range entity.heatingFacts {
		facts = append(facts, heatingTemperatureFact{
			Element: item.Element, Value: lensFactValue(item),
			Assertion: semreg.AssertionKind(item.Quality.Assertion),
		})
	}
	render := func(notifyCompletion bool) error {
		loss, err := heating.ServeTemperature(b.node, entity.address, facts)
		if result.Family == "room" || result.Family == "dhw" {
			modeLoss, modeErr := heating.ServeSystemFunctionModes(b.node, entity.address, facts, notifyCompletion)
			loss = append(loss, modeLoss...)
			err = errors.Join(err, modeErr)
		}
		delete(b.gaps, result.ResourceID)
		b.recordGaps(result.ResourceID, loss)
		return err
	}
	entity.render = func() error { return render(false) }
	b.byResource[result.ResourceID] = entity
	return render(completion)
}

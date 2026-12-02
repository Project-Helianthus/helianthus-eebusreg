package eebusruntime

import (
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/heating"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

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
	facts := make([]heatingTemperatureFact, 0, len(entity.heatingFacts))
	for _, item := range entity.heatingFacts {
		facts = append(facts, heatingTemperatureFact{
			Element: item.Element, Value: lensFactValue(item),
			Assertion: semreg.AssertionKind(item.Quality.Assertion),
		})
	}
	entity.render = func() error {
		loss, err := heating.ServeTemperature(b.node, entity.address, facts)
		delete(b.gaps, result.ResourceID)
		b.recordGaps(result.ResourceID, loss)
		return err
	}
	b.byResource[result.ResourceID] = entity
	return entity.render()
}

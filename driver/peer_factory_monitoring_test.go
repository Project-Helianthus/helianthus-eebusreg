package driver

import (
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestGridCurtailmentSourcePreservesNativeCarrierAndRank(t *testing.T) {
	for _, test := range []struct{ entity, rank string }{
		{entity: "GridConnectionPointOfPremises"},
		{entity: "CEM", rank: "relayed"},
	} {
		source := eebusfacade.QualifiedConfigurationValue{
			Device: "test-grid-device", Entity: []uint64{3}, Actor: "GridConnectionPoint", EntityType: test.entity,
			Field: "powerLimitationFactor", Generation: 1, ObservedAt: time.Unix(1, 0), Unit: "%",
		}
		native := configurationRemote("fixture", 1, []eebusfacade.QualifiedConfigurationValue{source})
		if len(native.Entities) != 1 || native.Entities[0].Type != test.entity || native.Entities[0].Readings[0].Rank != test.rank {
			t.Fatalf("configuration provenance = %+v, want %s and rank %q", native.Entities, test.entity, test.rank)
		}
	}
}

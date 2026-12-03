package eebusruntime

import (
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type roomHeatingModeWrite = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)

func (b *OutputBinding) roomHeatingModeWrite(result LensResult) roomHeatingModeWrite {
	if result.Family != "room" || result.Overlapping || !hasCurrentRoomHeatingModes(result.Facts) {
		return nil
	}
	feed, ok := b.operations.(interface {
		RoomHeatingModeFor(string) roomHeatingModeWrite
	})
	if !ok {
		return nil
	}
	return feed.RoomHeatingModeFor(result.ResourceID)
}

func hasCurrentRoomHeatingModes(facts []LensFact) bool {
	var observed, supported int
	for _, item := range facts {
		if item.Quality.Freshness != "fresh" {
			continue
		}
		switch item.Element {
		case "thermal.room.mode_zone":
			if item.Quality.Assertion == "observed" {
				observed++
			}
		case "thermal.room.mode_zone_supported":
			supported++
		}
	}
	return observed == 1 && supported == 1
}

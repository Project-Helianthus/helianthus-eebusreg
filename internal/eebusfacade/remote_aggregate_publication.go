package eebusfacade

import (
	"slices"
	"time"
)

// QualifiedAggregateEnergy is a current system measurement with a native AC direction witness.
type QualifiedAggregateEnergy struct {
	Device     string
	Entity     []uint64
	EntityType string
	Actor      string
	Field      string
	Unit       string
	ObservedAt time.Time
	Carrier    string
	Direction  AggregateDirection
}

func (remote *remoteRetainedRemote) qualifiedAggregateEnergy(session uint64) []QualifiedAggregateEnergy {
	var out []QualifiedAggregateEnergy
	for _, slot := range remoteSortedKeys(remote.entities) {
		entity := remote.entities[slot]
		if entity.entityType != "BatterySystem" && entity.entityType != "PVSystem" {
			continue
		}
		for _, name := range remoteSortedKeys(entity.announcements) {
			announcement := entity.announcements[name]
			if announcement.announced.session != session || string(announcement.actor) != entity.entityType {
				continue
			}
			for _, reading := range entity.observations(name, announcement, session, true) {
				if reading.Direction == nil || reading.Direction.PositiveDirection != "consume" ||
					reading.Unit != "Wh" || reading.Updated.IsZero() {
					continue
				}
				out = append(out, QualifiedAggregateEnergy{
					Device: remote.deviceAddress, Entity: slices.Clone(entity.address), EntityType: entity.entityType,
					Actor: string(announcement.actor), Field: reading.Name, Unit: reading.Unit,
					ObservedAt: reading.Updated, Carrier: reading.Source, Direction: *reading.Direction,
				})
			}
		}
	}
	return out
}

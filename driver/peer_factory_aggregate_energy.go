package driver

import (
	"fmt"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func appendAggregateEnergy(remote *inbound.Remote, values []eebusfacade.QualifiedAggregateEnergy) {
	for _, value := range values {
		direction := value.Direction
		if direction.Session != remote.Generation || direction.PositiveDirection != "consume" ||
			value.Device == "" || value.ObservedAt.IsZero() || len(value.Entity) == 0 {
			continue
		}
		if remote.Device != "" && remote.Device != value.Device {
			continue
		}
		remote.Device = value.Device
		index := slices.IndexFunc(remote.Entities, func(entity inbound.Entity) bool {
			return slices.Equal(entity.Address, value.Entity)
		})
		if index == -1 {
			index = len(remote.Entities)
			remote.Entities = append(remote.Entities, inbound.Entity{
				Type: value.EntityType, Actor: value.Actor, Address: value.Entity,
			})
		}
		entity := &remote.Entities[index]
		if entity.Type != value.EntityType || entity.Actor != value.Actor {
			continue
		}
		entity.Readings = append(entity.Readings, inbound.Reading{
			Field: value.Field, Text: fmt.Sprintf("%de%d", direction.Coefficient, direction.Scale), Unit: value.Unit,
			Carrier: value.Carrier, Generation: direction.Session, ObservedUnix: value.ObservedAt.UnixNano(),
			Feature: fmt.Sprintf("measurement/%d/value/%d/electrical_connection/%d/connection/%d/parameter/%d",
				direction.MeasurementFeature, direction.MeasurementID, direction.ElectricalFeature, direction.ConnectionID, direction.ParameterID),
			EnergyDirection: direction.PositiveDirection,
		})
	}
}

package driver

import (
	"fmt"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func appendRoomSetpoints(remote *inbound.Remote, values []eebusfacade.QualifiedRoomSetpoint) {
	counts := make(map[string]int)
	for _, value := range values {
		if validRoomSetpointOrigin(remote, value) {
			counts[fmt.Sprint(value.Entity)]++
		}
	}
	for _, value := range values {
		if !validRoomSetpointOrigin(remote, value) || counts[fmt.Sprint(value.Entity)] != 1 {
			continue
		}
		index := slices.IndexFunc(remote.Entities, func(entity inbound.Entity) bool {
			return slices.Equal(entity.Address, value.Entity)
		})
		if index < 0 {
			index = len(remote.Entities)
			remote.Entities = append(remote.Entities, inbound.Entity{Type: "HVACRoom", Address: slices.Clone(value.Entity)})
		}
		entity := &remote.Entities[index]
		if entity.Type != "HVACRoom" {
			continue
		}
		remote.Device = value.Device
		entity.Readings = append(entity.Readings, inbound.Reading{
			Field: "room_temperature_setpoint", Text: fmt.Sprintf("%de%d", value.Value.Coefficient, value.Value.Scale), Unit: "degC",
			Carrier: value.Carrier, Generation: value.Generation, ObservedUnix: value.ObservedAt.UnixNano(),
			Feature: fmt.Sprintf("setpoint/%d/key/%d", value.Feature, value.Selector), Writable: value.Limits != nil,
		})
	}
}

func validRoomSetpointOrigin(remote *inbound.Remote, value eebusfacade.QualifiedRoomSetpoint) bool {
	return value.Generation == remote.Generation && value.Generation != 0 &&
		value.Device != "" && (remote.Device == "" || remote.Device == value.Device) && len(value.Entity) != 0 &&
		!value.ObservedAt.IsZero() && (value.Carrier == "notify" || value.Carrier == "reply")
}

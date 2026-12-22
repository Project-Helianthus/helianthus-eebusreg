package driver

import (
	"fmt"
	"slices"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func appendRoomSetpoints(remote *inbound.Remote, values []eebusfacade.QualifiedRoomSetpoint) {
	type roomObservation struct {
		index     int
		conflict  bool
		duplicate bool
	}
	rooms := make(map[string]roomObservation)
	for i, value := range values {
		if !validRoomSetpointOrigin(remote, value) {
			continue
		}
		address := fmt.Sprint(value.Entity)
		room, exists := rooms[address]
		if !exists {
			rooms[address] = roomObservation{index: i}
			continue
		}
		first := values[room.index]
		room.duplicate = true
		room.conflict = room.conflict || first.Device != value.Device || first.Feature != value.Feature ||
			first.Selector != value.Selector || first.Value != value.Value || first.Carrier != value.Carrier ||
			!first.ObservedAt.Equal(value.ObservedAt)
		rooms[address] = room
	}
	for i, value := range values {
		room, exists := rooms[fmt.Sprint(value.Entity)]
		if !exists || room.index != i || room.conflict || !validRoomSetpointOrigin(remote, value) {
			continue
		}
		if room.duplicate {
			value.Limits = nil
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
		reading := inbound.Reading{
			Field: "room_temperature_setpoint", Text: roomSetpointDecimal(value.Value), Unit: "degC",
			Carrier: value.Carrier, Generation: value.Generation, ObservedUnix: value.ObservedAt.UnixNano(), WithdrawOnStop: true,
			Feature: fmt.Sprintf("setpoint/%d/key/%d", value.Feature, value.Selector), Writable: value.Limits != nil,
		}
		if limits := value.Limits; limits != nil {
			reading.RoomSetpointLimits.Minimum = roomSetpointDecimal(limits.Minimum)
			reading.RoomSetpointLimits.Maximum = roomSetpointDecimal(limits.Maximum)
			if limits.Step != nil {
				reading.RoomSetpointLimits.Step = roomSetpointDecimal(*limits.Step)
			}
		}
		entity.Readings = append(entity.Readings, reading)
	}
}

func roomSetpointDecimal(value eebusfacade.NativeSetpointNumber) string {
	return fmt.Sprintf("%de%d", value.Coefficient, value.Scale)
}

func validRoomSetpointOrigin(remote *inbound.Remote, value eebusfacade.QualifiedRoomSetpoint) bool {
	return value.Generation == remote.Generation && value.Generation != 0 &&
		value.Device != "" && (remote.Device == "" || remote.Device == value.Device) && len(value.Entity) != 0 &&
		!value.ObservedAt.IsZero() && (value.Carrier == "notify" || value.Carrier == "reply")
}

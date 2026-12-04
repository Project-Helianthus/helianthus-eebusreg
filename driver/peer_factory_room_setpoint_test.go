package driver

import (
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func roomSetpointFixture() eebusfacade.QualifiedRoomSetpoint {
	return eebusfacade.QualifiedRoomSetpoint{
		Device: "test-device", Entity: []uint64{7, 3}, Feature: 9, Selector: 11,
		Generation: 4, ObservedAt: time.Unix(1, 0), Carrier: "notify",
		Value: eebusfacade.NativeSetpointNumber{Coefficient: 215, Scale: -1},
		Limits: &eebusfacade.RoomSetpointLimits{
			Minimum: eebusfacade.NativeSetpointNumber{Coefficient: 16},
			Maximum: eebusfacade.NativeSetpointNumber{Coefficient: 28},
			Step:    &eebusfacade.NativeSetpointNumber{Coefficient: 5, Scale: -1},
		},
	}
}

func TestRoomSetpointDriverMapping(t *testing.T) {
	value := roomSetpointFixture()
	remote := inbound.Remote{Device: value.Device, SKI: "synthetic-peer", Generation: 4, Ready: true}
	stale := value
	stale.Generation--
	foreign := value
	foreign.Device = "other-device"
	second := value
	second.Entity = []uint64{7, 4}
	second.Feature, second.Selector, second.Limits = 10, 12, nil
	appendRoomSetpoints(&remote, []eebusfacade.QualifiedRoomSetpoint{stale, foreign, value, second})
	if remote.Device != value.Device || remote.SKI != "synthetic-peer" || len(remote.Entities) != 2 {
		t.Fatalf("wrong remote cut: %+v", remote)
	}
	for i, fixture := range []eebusfacade.QualifiedRoomSetpoint{value, second} {
		entity := remote.Entities[i]
		if entity.Type != "HVACRoom" || !slices.Equal(entity.Address, fixture.Entity) || len(entity.Readings) != 1 {
			t.Fatalf("wrong room origin: %+v", entity)
		}
		reading := entity.Readings[0]
		if reading.Field != "room_temperature_setpoint" || reading.Text != "215e-1" || reading.Unit != "degC" ||
			reading.Feature != []string{"setpoint/9/key/11", "setpoint/10/key/12"}[i] ||
			reading.ObservedUnix != fixture.ObservedAt.UnixNano() || reading.Carrier != fixture.Carrier ||
			reading.Generation != fixture.Generation || reading.Writable != (fixture.Limits != nil) {
			t.Fatalf("wrong inbound reading: %+v", reading)
		}
	}
	remote.Entities = nil
	ambiguous := value
	ambiguous.Feature++
	appendRoomSetpoints(&remote, []eebusfacade.QualifiedRoomSetpoint{value, ambiguous})
	if len(remote.Entities) != 0 {
		t.Fatalf("ambiguous room published: %+v", remote)
	}
}

func TestRoomSetpointDriverRetainsObservationWithConflictingLimits(t *testing.T) {
	value := roomSetpointFixture()
	conflicting := value
	limits := *value.Limits
	limits.Maximum.Coefficient++
	conflicting.Limits = &limits
	remote := inbound.Remote{Device: value.Device, SKI: "synthetic-peer", Generation: 4, Ready: true}

	appendRoomSetpoints(&remote, []eebusfacade.QualifiedRoomSetpoint{value, conflicting})

	if len(remote.Entities) != 1 || len(remote.Entities[0].Readings) != 1 {
		t.Fatalf("expected one retained observation, got %+v", remote.Entities)
	}
	reading := remote.Entities[0].Readings[0]
	if reading.Text != "215e-1" || reading.Feature != "setpoint/9/key/11" ||
		reading.ObservedUnix != value.ObservedAt.UnixNano() || reading.Writable ||
		reading.RoomSetpointLimits.Minimum != "" || reading.RoomSetpointLimits.Maximum != "" ||
		reading.RoomSetpointLimits.Step != "" {
		t.Fatalf("expected the original observation without write limits, got %+v", reading)
	}
}

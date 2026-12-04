package inbound

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestRoomSetpointRetainsReadingWithoutQualifiedLimits(t *testing.T) {
	for _, name := range []string{"missing bound", "ambiguous bounds", "nonpositive step"} {
		t.Run(name, func(t *testing.T) {
			remote := writableRoom(6, "setpoint/9/key/11", 4)
			readings := remote.Entities[0].Readings
			readings[0].RoomSetpointLimits.Minimum = "15"
			readings[0].RoomSetpointLimits.Maximum = "25"
			switch name {
			case "missing bound":
				readings[0].RoomSetpointLimits.Maximum = ""
			case "ambiguous bounds":
				duplicate := readings[0]
				duplicate.RoomSetpointLimits.Maximum = "27"
				remote.Entities[0].Readings = append(readings, duplicate)
			case "nonpositive step":
				readings[0].RoomSetpointLimits.Step = "0"
			}
			result, _ := publish(t, heatingScope("instance.room"), remote)
			requireFact(t, result, "resource.room", "thermal.room.setpoint_temperature_setpoint", "20")
			if routeCount(result, roomSetpointOperation) != 0 {
				t.Fatalf("unqualified room limits produced a route: %+v", result.Routes)
			}
		})
	}
}

func TestRoomSetpointExecutorRefusesReplacedSelector(t *testing.T) {
	ctx := context.Background()
	publisher, err := New(heatingScope("instance.room"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	remote := writableRoom(6, "setpoint/9/key/11", 4)
	reading := &remote.Entities[0].Readings[0]
	reading.RoomSetpointLimits.Minimum = "15"
	reading.RoomSetpointLimits.Maximum = "25"
	sends := 0
	remote.Command = func(string, string, string, string, string) error {
		sends++
		return nil
	}
	result, err := publisher.Apply(ctx, session, []Remote{remote})
	if err != nil {
		t.Fatal(err)
	}
	original := onlyRoute(t, result, roomSetpointOperation)
	executor := executorFor(t, session, original)
	reading.Feature = "setpoint/9/key/12"
	result, err = publisher.Apply(ctx, session, []Remote{remote})
	if err != nil {
		t.Fatal(err)
	}
	replacement := onlyRoute(t, result, roomSetpointOperation)
	if original.Route.BindingID == replacement.Route.BindingID {
		t.Fatal("replacement selector kept the original binding")
	}
	completion, err := executor.Execute(ctx, dispatchFor(original, quantityValue("29465", -2, "unit.kelvin")))
	if err != nil || completion.Dispatch == nil || completion.Dispatch.Delivery != operation.DeliveryNotSent || sends != 0 {
		t.Fatalf("old executor completion = %+v, error = %v, sends = %d", completion, err, sends)
	}
}

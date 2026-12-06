package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestGridReadDistinguishesStaleFacts(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfGridConnectionPoint, 2, "power", "W", "51")
	fresh := Project(in)
	in.Stale = true
	stale := Project(in)
	if len(fresh.Facts) != 1 || len(stale.Facts) != 1 {
		t.Fatalf("missing facts: fresh %+v, stale %+v", fresh.Facts, stale.Facts)
	}
	if fresh.Facts[0].Freshness != semreg.FreshnessFresh || stale.Facts[0].Freshness != semreg.FreshnessStale ||
		*fresh.Facts[0].Value.Quantity != *stale.Facts[0].Value.Quantity {
		t.Fatalf("fact freshness lost: fresh %+v, stale %+v", fresh.Facts, stale.Facts)
	}
}

func TestReadDoesNotInventNumericBounds(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfGridConnectionPoint, 5, "currentPerPhase", "A", "-2")
	in.Phase = "a"
	expectQuantity(t, in, "resource.phase", "infrastructure.ac.current", "unit.ampere", "-2", 0)

	in = numeric(model.UseCaseNameTypeEVStateOfCharge, 4, "travelRange", "m", "-1")
	expectQuantity(t, in, "resource.vehicle", "evse.vehicle.travel_range", "unit.metre", "-1", 0)

	in = numeric(model.UseCaseNameTypeEVStateOfCharge, 3, "stateOfHealth", "%", "101")
	expectQuantity(t, in, "resource.vehicle", "evse.vehicle.state_of_health", "unit.ratio", "101", -2)
	in.Number = &semreg.Decimal{Coefficient: "-1"}
	expectQuantity(t, in, "resource.vehicle", "evse.vehicle.state_of_health", "unit.ratio", "-1", -2)
}

func TestEVChargeStateDoesNotUseEVSEOperatingStates(t *testing.T) {
	in := Observation{UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenario: 7, Name: "chargeState", Paired: true}
	for _, state := range []string{"normalOperation", "standby"} {
		in.Text = pointer(state)
		if got := Project(in); len(got.Facts) != 0 || got.EndSession || got.Native.Text != in.Text {
			t.Errorf("%s produced %+v", state, got)
		}
	}
}

func TestEVConnectionFlagDoesNotEndSession(t *testing.T) {
	in := Observation{
		UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenario: 1,
		Name: "connected", Boolean: pointer(false), Paired: true,
	}
	got := Project(in)
	expectSymbol(t, got, "evse.status.connection", "disconnected")
	if got.EndSession {
		t.Fatalf("connection flag ended the session: %+v", got)
	}
}

func TestUnpairedReadRetainsOnlyConnectionState(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfGridConnectionPoint, 2, "power", "W", "51")
	in.Paired = false
	in.ConnectionState = "queued"
	in.Source = "synthetic-source"
	got := Project(in)
	if got.Native != (Observation{ConnectionState: "queued"}) || len(got.Facts) != 0 || got.EndSession {
		t.Fatalf("unpaired projection = %+v", got)
	}
}

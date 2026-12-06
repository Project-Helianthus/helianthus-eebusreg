package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestGridFeedInRetainsSignedEvidence(t *testing.T) {
	in := Observation{
		UseCase:  model.UseCaseNameTypeMonitoringOfGridConnectionPoint,
		Scenario: 3, Name: "energyFeedIn", Unit: "Wh", Paired: true,
		Number:    &semreg.Decimal{Coefficient: "-2"},
		Direction: model.EnergyDirectionTypeConsume,
	}
	got := Project(in)
	if len(got.Facts) != 1 || got.Facts[0].Element != "infrastructure.energy.export" ||
		got.Facts[0].Resource != "resource.meter" ||
		got.Facts[0].Value.Quantity == nil ||
		*got.Facts[0].Value.Quantity != (semreg.Quantity{Number: semreg.Decimal{Coefficient: "72", Exponent10: 2}, Unit: "unit.joule"}) ||
		got.Native.Number == nil || got.Native.Number.Coefficient != "-2" {
		t.Fatalf("feed-in = %+v", got)
	}
	in.Number = &semreg.Decimal{Coefficient: "2"}
	got = Project(in)
	if len(got.Facts) != 0 || got.Native.Number == nil || *got.Native.Number != *in.Number {
		t.Fatalf("positive feed-in = %+v", got)
	}
}

func TestGridLinePairUsesBothElectricalPhases(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfGridConnectionPoint, 6, "voltagePerPhase", "V", "401")
	for pair, want := range map[model.ElectricalConnectionPhaseNameType][2]model.ElectricalConnectionPhaseNameType{
		"ab": {"a", "b"}, "bc": {"b", "c"}, "ac": {"c", "a"},
	} {
		in.Phase = pair
		expectQuantity(t, in, "resource.line_pair", "infrastructure.ac.voltage_line_line", "unit.volt", "401", 0)
		if got := Project(in).Facts[0].Phases; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("%s phases = %v, want %v", pair, got, want)
		}
	}
	in.Phase = "b"
	expectQuantity(t, in, "resource.phase", "infrastructure.ac.voltage", "unit.volt", "401", 0)
}

func TestGridUnknownAndUnpairedReadings(t *testing.T) {
	in := numeric(model.UseCaseNameTypeMonitoringOfGridConnectionPoint, 3, "energyFeedIn", "Wh", "2")
	if got := Project(in); len(got.Facts) != 0 || got.Native.Number == nil {
		t.Fatalf("positive production counter = %+v", got)
	}
	in.Number = nil
	if got := Project(in); len(got.Facts) != 0 {
		t.Fatalf("absent counter = %+v", got)
	}
	in.Paired = false
	in.Number = &semreg.Decimal{Coefficient: "-2"}
	if got := Project(in); len(got.Facts) != 0 || got.Native.Number != nil {
		t.Fatalf("unpaired counter = %+v", got)
	}
}

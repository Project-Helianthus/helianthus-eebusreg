package base

import (
	"context"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestThermalReclassificationReasonMatchesPublishedResources(t *testing.T) {
	for _, incomplete := range []struct {
		name         string
		completeness graph.Completeness
		gaps         []graph.NotIncludedAsset
	}{
		{"partial cut", graph.CutPartial, nil},
		{"complete cut with omission", graph.CutComplete, oneGap("asset:other", graph.NotIncludedSourceUnavailable)},
	} {
		t.Run(incomplete.name, func(t *testing.T) {
			stage := newThermalStage(t)
			t.Cleanup(stage.output.dropState)
			generator := thermalSnapshot(t, stage.feed.catalog, generatorSubject, []thermalReading{reading(generatorFlow, "31315", -2, "unit.kelvin")})
			apply := func(completeness graph.Completeness, gaps []graph.NotIncludedAsset, readings ...thermalReading) {
				t.Helper()
				terminal := thermalSnapshot(t, stage.feed.catalog, terminalSubject, readings)
				cut := stage.feed.publishSnapshots(t, completeness, gaps, generator, terminal)
				if err := stage.output.applyCut(context.Background(), stage.feed, cut, stage.session, false); err != nil {
					t.Fatal(err)
				}
			}
			require := func(step, terminalKind string, withdrawal bool) {
				t.Helper()
				wantIDs := []string{generatorSubject.id}
				wantTypes := []string{"CEM", "TemperatureSensor"}
				if terminalKind != "" {
					wantIDs = append(wantIDs, terminalSubject.id)
					wantTypes = append(wantTypes, terminalKind)
				}
				if got := stage.binding.EntityTypes(); !slices.Equal(got, wantTypes) {
					t.Errorf("%s: node advertises %v, want %v", step, got, wantTypes)
				}
				reason := stage.output.Reason()
				var announced, withdrawn, retained []string
				for _, line := range reason.Resources {
					if line.ResourceID == "" {
						t.Errorf("%s: nameless resource line %+v", step, line)
					}
					if line.Announced {
						announced = append(announced, line.ResourceID)
					}
					if line.Withdrawn && slices.Contains(line.Losses, "withdrawn") {
						withdrawn = append(withdrawn, line.ResourceID)
					}
				}
				stage.output.withState(func(state *feedState) {
					for id := range state.applied {
						retained = append(retained, id)
					}
				})
				slices.Sort(announced)
				slices.Sort(retained)
				if reason.Published != len(wantIDs) || !slices.Equal(announced, wantIDs) || !slices.Equal(retained, wantIDs) ||
					stage.binding.EntityPresent(terminalSubject.id) != (terminalKind != "") || !stage.binding.EntityPresent(generatorSubject.id) {
					t.Errorf("%s: reason %+v, retained %v, want published resources %v", step, reason, retained, wantIDs)
				}
				if withdrawal && !slices.Equal(withdrawn, []string{terminalSubject.id}) || !withdrawal && len(withdrawn) != 0 {
					t.Errorf("%s: withdrawal labels %v in %+v", step, withdrawn, reason)
				}
			}

			air := reading(terminalAir, "29515", -2, "unit.kelvin")
			cooling := token(terminalType, "cooling_inverter")
			apply(graph.CutComplete, nil, air, token(terminalType, "heat_pump_inverter"))
			require("initial", "HeatPumpAppliance", false)
			apply(incomplete.completeness, incomplete.gaps, air)
			require("classification omitted", "HeatPumpAppliance", false)
			apply(incomplete.completeness, incomplete.gaps, cooling)
			require("reclassified without a reading", "", true)
			apply(incomplete.completeness, incomplete.gaps, cooling)
			require("same reclassification", "", false)
			apply(graph.CutComplete, nil, air, cooling)
			require("complete cut with a reading", "TemperatureSensor", false)
			apply(incomplete.completeness, incomplete.gaps, cooling)
			require("existing sensor without a reading in an incomplete cut", "TemperatureSensor", false)
			apply(graph.CutComplete, nil, cooling)
			require("complete cut without a reading", "", true)
		})
	}
}

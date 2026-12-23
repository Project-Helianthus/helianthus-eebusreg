package base

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestOutputsGetNoNumberWithoutAStatedDirection(t *testing.T) {
	for _, phase := range []string{"a", "b", "c"} {
		for _, unstated := range []bool{false, true} {
			fact := powerFact("phase-"+phase, phase, "-7", "1.0.0")
			if unstated {
				fact.Candidates[0].Quality.Reasons = []semreg.DefinitionID{"declared_by_specification", semreg.ReasonDirectionUnstated}
			}
			result, _, _ := convertDraft(draft{id: "evse-1", kind: "resource.evse", family: "charger", facts: []graph.LensFact{fact}},
				"", false, true, nil)
			if len(result.Facts) != 1 || result.Facts[0].Element != elementActivePower || result.Facts[0].Phase != phase {
				t.Fatalf("facts = %+v", result.Facts)
			}
			got := result.Facts[0]
			if unstated {
				if got.Value.Kind != "" || got.Value.Coefficient != "" || got.Unit != "" {
					t.Fatalf("unstated value = %+v", got)
				}
			} else if got.Value.Coefficient != "-7" || got.Unit != "unit.watt" {
				t.Fatalf("stated value = %+v", got)
			}
			if fact.Candidates[0].Value.Quantity == nil {
				t.Fatal("source candidate lost its value")
			}
		}
	}
}

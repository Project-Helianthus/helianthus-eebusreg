package charger_test

import (
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestChargerCurrentTakesTheSignOfItsConnectorPhasePower(t *testing.T) {
	binding, _, service := newChargerBinding(t)
	binding.Apply(eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{
			connectorCurrent("first", "a", "11"), connectorPower("first", "a", "-7"),
			connectorCurrent("first", "b", "12"), connectorPower("first", "b", "7"),
			connectorCurrent("second", "a", "13"), connectorPower("second", "a", "7"),
			connectorCurrent("second", "b", "14"),
			connectorCurrent("third", "c", "15"), connectorPower("third", "c", "-7"), connectorPower("third", "c", "8"),
		},
	})
	rows := readRows(t, entityAt(t, service, []spinemodel.AddressEntityType{2}))
	for phase, want := range map[string]string{"a": "-11,13", "b": "12,14", "c": "15"} {
		if got := phaseNumbers(rows, "acCurrent", phase); got != want {
			t.Fatalf("phase %s currents %q, want %q: %+v", phase, got, want, rows)
		}
	}
}

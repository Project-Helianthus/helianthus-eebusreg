package inbound

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestChargingMeasurementUsesPhaseAndSession(t *testing.T) {
	useCase := model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging
	expectQuantity(t, numeric(useCase, 1, "phasesConnected", "", "3"), "resource.connector", "evse.ac.connected_phases", "unit.one", "3", 0)
	amps := numeric(useCase, 1, "currentPerPhase", "A", "13")
	amps.Phase = "b"
	expectQuantity(t, amps, "resource.phase", "evse.ac.current", "unit.ampere", "13", 0)
	power := numeric(useCase, 2, "powerPerPhase", "W", "127")
	power.Phase = "c"
	expectQuantity(t, power, "resource.phase", "evse.ac.active_power", "unit.watt", "127", 0)
	expectQuantity(t, numeric(useCase, 3, "energyCharged", "Wh", "2"), "resource.charging_session", "evse.energy.session", "unit.joule", "72", 2)
}

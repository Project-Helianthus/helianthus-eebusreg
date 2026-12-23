package inbound

import (
	"testing"

	ucapi "github.com/Project-Helianthus/helianthus-eebus-go/usecases/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestEVChargeStateDoesNotInferEVSEFaultOrDisconnect(t *testing.T) {
	in := Observation{UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenario: 7, Name: "chargeState", Paired: true}
	for state, token := range map[ucapi.EVChargeStateType]string{
		ucapi.EVChargeStateTypeActive: "charging", ucapi.EVChargeStateTypeFinished: "complete",
	} {
		in.Text = pointer(string(state))
		got := Project(in)
		expectSymbol(t, got, "evse.status.charging", token)
		if len(got.Facts) != 1 || got.EndSession || got.ChargingReduced {
			t.Fatalf("%s produced %+v", state, got)
		}
	}
	for _, state := range []ucapi.EVChargeStateType{
		ucapi.EVChargeStateTypePaused, ucapi.EVChargeStateTypeError, ucapi.EVChargeStateTypeUnknown,
	} {
		in.Text = pointer(string(state))
		got := Project(in)
		if len(got.Facts) != 0 || got.EndSession || got.ChargingReduced != (state == ucapi.EVChargeStateTypePaused) {
			t.Fatalf("%s produced %+v", state, got)
		}
	}
	in.Text = pointer(string(ucapi.EVChargeStateTypeUnplugged))
	in.Unavailable = true
	if got := Project(in); len(got.Facts) != 0 || got.EndSession {
		t.Fatalf("failed unplugged read produced %+v", got)
	}
	in.Unavailable = false
	if got := Project(in); len(got.Facts) != 0 || !got.EndSession {
		t.Fatalf("successful unplugged read produced %+v", got)
	}
}

func TestVehicleIdentificationPreservesBothNativeArms(t *testing.T) {
	in := Observation{
		UseCase:  model.UseCaseNameTypeEVCommissioningAndConfiguration,
		Scenario: 4, Paired: true,
	}
	for name, value := range map[string]string{
		"identificationEui48": "synthetic-eui48",
		"identificationEui64": "synthetic-eui64",
	} {
		in.Name, in.Text = name, &value
		got := Project(in)
		if len(got.Facts) != 1 || got.Facts[0].Element != "evse.vehicle.identifier" ||
			got.Facts[0].Resource != "resource.vehicle" || got.Facts[0].Value.Text == nil ||
			*got.Facts[0].Value.Text != value || got.Native.Name != name {
			t.Fatalf("%s produced %+v", name, got)
		}
	}
}

func TestCommunicationStandardSymbols(t *testing.T) {
	in := Observation{
		UseCase:  model.UseCaseNameTypeEVCommissioningAndConfiguration,
		Scenario: 2, Name: "communicationStandard", Paired: true,
	}
	for wire, token := range map[string]string{
		"iec61851": "iec_61851", "iso15118-2ed1": "iso_15118_2", "iso15118-2ed2": "iso_15118_20",
	} {
		in.Text = &wire
		expectSymbol(t, Project(in), "evse.session.communication_standard", token)
	}
}

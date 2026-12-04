package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestEVSEOperatingStateRequiresSuccessfulRead(t *testing.T) {
	in := Observation{
		UseCase:  model.UseCaseNameTypeEVSECommissioningAndConfiguration,
		Scenario: 2, Name: "operatingState", Paired: true,
		Text: pointer(string(model.DeviceDiagnosisOperatingStateTypeNormalOperation)),
	}
	expectSymbol(t, Project(in), "evse.status.fault", "clear")
	expectSymbol(t, Project(in), "evse.status.readiness", "ready")
	in.Unavailable = true
	if got := Project(in); len(got.Facts) != 0 {
		t.Fatalf("default state returned with an error = %+v", got)
	}
	in.Unavailable = false
	in.Text = pointer(string(model.DeviceDiagnosisOperatingStateTypeFailure))
	expectSymbol(t, Project(in), "evse.status.fault", "present")
	expectSymbol(t, Project(in), "evse.status.readiness", "not_ready")
}

func TestEVSEOperatingStatePublishesReadinessAndAlarm(t *testing.T) {
	for _, tc := range []struct {
		state           model.DeviceDiagnosisOperatingStateType
		element, symbol string
	}{
		{model.DeviceDiagnosisOperatingStateTypeTemporarilyNotReady, "evse.status.readiness", "not_ready"},
		{model.DeviceDiagnosisOperatingStateTypeOff, "evse.status.readiness", "not_ready"},
		{model.DeviceDiagnosisOperatingStateTypeInAlarm, "evse.status.fault", "present"},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			in := Observation{
				UseCase:  model.UseCaseNameTypeEVSECommissioningAndConfiguration,
				Scenario: 2, Name: "operatingState", Paired: true, Text: pointer(string(tc.state)),
			}
			expectSymbol(t, Project(in), semreg.DefinitionID(tc.element), tc.symbol)
		})
	}
}

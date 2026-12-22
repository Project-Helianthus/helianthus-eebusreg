package inverter

import (
	"testing"

	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestInverterWithdrawnMonitoringRetiresStateInformation(t *testing.T) {
	node, entity := preparedInverter(t, "PVESHybrid")
	for round := 0; round < 2; round++ {
		if _, err := Serve(node, "b", nil); err != nil {
			t.Fatal(err)
		}
		feature := serverFeature(entity, model.FeatureTypeTypeStateInformation)
		if feature == nil || feature.Operations()[model.FunctionTypeStateInformationListData] == nil {
			t.Fatalf("round %d: state information is not served", round)
		}
		if err := node.WithdrawUseCase("b", "Inverter", "monitoringOfInverter"); err != nil {
			t.Fatal(err)
		}
		if serverFeature(entity, model.FeatureTypeTypeStateInformation) != nil {
			t.Fatalf("round %d: state information stays readable", round)
		}
	}
}

package eebusruntime

import (
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type testHeatPumpLimitFeed struct {
	capture operations.Capture
	write   heatPumpLimitWrite
}

func (f *testHeatPumpLimitFeed) HeatPumpLimitFor(string) (operations.Capture, heatPumpLimitWrite) {
	return f.capture, f.write
}

func TestOutputBindingServesOnlyQualifiedHeatPumpLimit(t *testing.T) {
	node, err := eebusfacade.OpenOutputNode(eebusfacade.NewOutputServiceBackend(
		newConfiguredOutputService(t, 4711, "0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := NewOutputBinding(&monitoringNodeRuntime{node: node}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resource := semreg.ResourceID("resource:heat-pump")
	capability := routerRef("helianthus.pack.energy_management", "energy.capability.set_consumption_limit")
	feed := &testHeatPumpLimitFeed{capture: operations.Capture{Snapshot: semreg.Snapshot{
		Services: []semreg.ServiceInstance{{InstanceID: "service:heat-pump", Resource: &resource,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable}},
		Capabilities: []semreg.CapabilityInstance{{Definition: capability, ServiceInstance: "service:heat-pump",
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable}},
	}}}
	feed.write = func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
		t.Fatal("serving discovery invoked the limit owner")
		return operations.Outcome{}, nil
	}
	binding.RetainSession(feed, nil)
	result := LensResult{Family: "heat pump", ResourceID: string(resource), LensAdmitted: true, RuntimeEnabled: true}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("qualified heat pump losses %v", loss)
	}
	address := binding.EntityAddress(result.ResourceID)
	if address == "" || !powerLimitAnnounced(node, address, eebusfacade.PowerLimitKindConsumption) {
		t.Fatal("ordinary binding did not announce the qualified heat-pump LPC")
	}
	feed.write = nil
	if loss := binding.Apply(result); !slices.Contains(loss, "heating consumption-limit operation unknown") {
		t.Fatalf("route withdrawal losses %v", loss)
	}
}

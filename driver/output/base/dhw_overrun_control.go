package base

import (
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const dhwOverrunFact = "thermal.dhw.one_time_overrun"

type dhwOverrunRoute struct {
	resource  string
	operation semreg.DefinitionID
}

var dhwOverrunCapabilities = map[semreg.DefinitionID]semreg.DefinitionID{
	"thermal.dhw.operation_start_one_time_overrun": "thermal.dhw.capability_start_one_time_overrun",
	"thermal.dhw.operation_stop_one_time_overrun":  "thermal.dhw.capability_stop_one_time_overrun",
}

func dhwOverrunRoutes(routes []semdriver.SettingRoute, resources map[string]operations.Capture,
	observations map[string]*eebusfacade.DHWOverrunObservation,
) map[dhwOverrunRoute]int {
	const version = "1.0.0"
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: version}
	current := map[dhwOverrunRoute]int{}
	for _, route := range routes {
		resource := string(route.For.Subject.ID)
		capture, found := resources[resource]
		capability, known := dhwOverrunCapabilities[route.Operation.ID]
		key := route.For.Key
		if !found || !known || route.Operation.Pack != pack || route.Operation.Version != version ||
			key.FactID != dhwOverrunFact || key.PackID != pack.ID || key.PackVersion != version ||
			len(key.Dimensions) != 1 || dimensionText(key, "thermal.dimension.dhw") != resource ||
			route.Validate() != nil {
			continue
		}
		observation := observations[resource]
		if observation == nil || observation.Binding != string(route.Route.BindingID) ||
			observation.Epoch != string(route.Route.SourceEpochID) ||
			observation.Generation != string(route.Route.DriverGeneration) {
			continue
		}
		ref := semreg.DefinitionRef{Pack: pack, ID: capability, Version: version}
		if capture.MatchesSettingRoute(ref, resource, route.Route) {
			current[dhwOverrunRoute{resource, route.Operation.ID}]++
		}
	}
	return current
}

// DHWOverrunWriteFor retains one exact circuit route for the selected loading action.
func (s retainedOutputSession) DHWOverrunWriteFor(resource string, operation semreg.DefinitionID) func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
	current := s.current.Load()
	if current == nil || current.overrunRoutes[dhwOverrunRoute{resource, operation}] != 1 {
		return nil
	}
	_, _, write := s.settingFrom(current, resource)
	if write == nil {
		return nil
	}
	return func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		if ref.ID != operation {
			return operations.Outcome{Reply: operations.ReplyNACK, Reason: "mismatched loading operation"}, nil
		}
		return write(s.ctx, ref, args, budget, actor, scenario)
	}
}

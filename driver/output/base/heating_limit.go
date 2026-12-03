package base

import (
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const energyManagementPack = "helianthus.pack.energy_management"

func heatPumpLimitRoutes(routes []semdriver.SettingRoute, resources map[string]operations.Capture) map[string]int {
	const version = "1.0.0"
	pack := semreg.PackRef{ID: energyManagementPack, Version: version}
	ref := semreg.DefinitionRef{Pack: pack, ID: "energy.operation.set_consumption_limit", Version: version}
	capability := semreg.DefinitionRef{Pack: pack, ID: "energy.capability.set_consumption_limit", Version: version}
	result := map[string]int{}
	for _, route := range routes {
		resource := string(route.For.Subject.ID)
		capture, ok := resources[resource]
		key := route.For.Key
		if !ok || route.Operation != ref || key.FactID != "energy.limit.consumption_active_power" ||
			key.PackID != pack.ID || key.PackVersion != pack.Version {
			continue
		}
		if capture.MatchesSettingRoute(capability, resource, route.Route) {
			result[resource]++
		}
	}
	return result
}

// HeatPumpLimitFor returns the operation port of exactly one current route.
// The writer keeps the same cut and instance context through owner admission.
func (s retainedOutputSession) HeatPumpLimitFor(resource string) (operations.Capture, func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)) {
	current := s.current.Load()
	if current == nil || current.heatPumpLimits[resource] != 1 {
		return operations.Capture{}, nil
	}
	_, capture, write := s.settingFrom(current, resource)
	if write == nil {
		return capture, nil
	}
	return capture, func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		return write(s.ctx, ref, args, budget, actor, scenario)
	}
}

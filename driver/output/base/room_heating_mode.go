package base

import (
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func roomHeatingModeRoutes(routes []semdriver.SettingRoute, resources map[string]operations.Capture) map[string]int {
	const version = "1.0.0"
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: version}
	ref := semreg.DefinitionRef{Pack: pack, ID: "thermal.room.operation_set_zone_mode", Version: version}
	capability := semreg.DefinitionRef{Pack: pack, ID: "thermal.room.capability_set_zone_mode", Version: version}
	current := map[string]int{}
	for _, route := range routes {
		resource := string(route.For.Subject.ID)
		capture, ok := resources[resource]
		key := route.For.Key
		if !ok || route.Operation != ref || key.FactID != "thermal.room.mode_zone" ||
			key.PackID != pack.ID || key.PackVersion != pack.Version ||
			dimensionText(key, "thermal.dimension.room") != resource {
			continue
		}
		if capture.MatchesSettingRoute(capability, resource, route.Route) {
			current[resource]++
		}
	}
	return current
}

// RoomHeatingModeFor retains the exact cut with one qualified room heating mode route.
func (s retainedOutputSession) RoomHeatingModeFor(resource string) func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
	current := s.current.Load()
	if current == nil || current.roomHeatingModes[resource] != 1 {
		return nil
	}
	_, _, write := s.settingAt(resource, current)
	return func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		return write(s.ctx, ref, args, budget, actor, scenario)
	}
}

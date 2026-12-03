package base

import (
	"slices"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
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

func admittedRoomHeatingModes(routes []semdriver.SettingRoute, resources map[string]operations.Capture, results []eebusruntime.LensResult) map[string][]string {
	counts := roomHeatingModeRoutes(routes, resources)
	admitted := map[string][]string{}
	for _, result := range results {
		if result.Family == "room" && result.RuntimeEnabled && result.LensAdmitted &&
			!result.Overlapping && counts[result.ResourceID] == 1 {
			if modes := currentRoomHeatingModes(result.Facts); len(modes) >= 2 {
				admitted[result.ResourceID] = modes
			}
		}
	}
	return admitted
}

func currentRoomHeatingModes(facts []eebusruntime.LensFact) []string {
	var current string
	var choices []string
	var observed, supported int
	for _, item := range facts {
		if item.Quality.Freshness != "fresh" {
			continue
		}
		switch item.Element {
		case "thermal.room.mode_zone":
			if item.Quality.Assertion == "observed" && item.Value.Kind == "symbol" {
				current = item.Value.Symbol
				observed++
			}
		case "thermal.room.mode_zone_supported":
			if item.Value.Kind == "symbols" {
				choices = item.Value.Symbols
				supported++
			}
		}
	}
	if observed != 1 || supported != 1 || !slices.Contains(choices, current) {
		return nil
	}
	var modes []string
	for _, mode := range []string{"auto", "on", "off", "eco"} {
		if slices.Contains(choices, mode) {
			modes = append(modes, mode)
		}
	}
	if !slices.Contains(modes, current) {
		return nil
	}
	return modes
}

// RoomHeatingModeFor retains the exact cut with one qualified room heating mode route.
func (s retainedOutputSession) RoomHeatingModeFor(resource string) func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
	current := s.current.Load()
	if current == nil || len(current.roomHeatingModes[resource]) < 2 {
		return nil
	}
	_, _, write := s.settingAt(resource, current)
	return func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		if len(args) != 1 || args[0].ID != "thermal.room.mode_zone" || args[0].Value.Symbol == nil ||
			!slices.Contains(current.roomHeatingModes[resource], args[0].Value.Symbol.Token) {
			return operations.Outcome{Reply: operations.ReplyNACK, Reason: "room heating mode unsupported"}, nil
		}
		return write(s.ctx, ref, args, budget, actor, scenario)
	}
}

package base

import (
	"slices"
	"strings"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type roomModeKey struct {
	resource string
	element  string
}

var roomModeSettings = map[string]struct {
	family, dimension     string
	operation, capability semreg.DefinitionID
}{
	"thermal.room.mode_zone":         {"room", "thermal.dimension.room", "thermal.room.operation_set_zone_mode", "thermal.room.capability_set_zone_mode"},
	"thermal.room.mode_zone_cooling": {"room", "thermal.dimension.room", "thermal.room.operation_set_zone_cooling_mode", "thermal.room.capability_set_zone_cooling_mode"},
	"thermal.mode.dhw":               {"dhw", "thermal.dimension.dhw", "thermal.operation.set_dhw_mode", "thermal.capability.set_dhw_mode"},
}

type roomModeRoute struct {
	count   int
	choices []semreg.Symbol
}

func roomModeRoutes(routes []semdriver.SettingRoute, resources map[string]operations.Capture) map[roomModeKey]roomModeRoute {
	const version = "1.0.0"
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: version}
	current := map[roomModeKey]roomModeRoute{}
	for _, route := range routes {
		resource := string(route.For.Subject.ID)
		capture, ok := resources[resource]
		key := route.For.Key
		setting, known := roomModeSettings[string(key.FactID)]
		if !ok || !known || key.PackID != pack.ID || key.PackVersion != pack.Version ||
			dimensionText(key, setting.dimension) != resource ||
			route.Operation != (semreg.DefinitionRef{Pack: pack, ID: setting.operation, Version: version}) {
			continue
		}
		capability := semreg.DefinitionRef{Pack: pack, ID: setting.capability, Version: version}
		if !capture.MatchesSettingRoute(capability, resource, route.Route) {
			continue
		}
		index := roomModeKey{resource, string(key.FactID)}
		qualified := current[index]
		qualified.count++
		for _, instance := range capture.Snapshot.Capabilities {
			if instance.InstanceID != route.Route.CapabilityInstance || len(instance.Constraints) != 1 {
				continue
			}
			constraint := instance.Constraints[0]
			if constraint.ID == key.FactID+"_supported" && constraint.Value.Kind == semreg.ValueSymbols {
				qualified.choices = constraint.Value.Symbols
			}
		}
		current[index] = qualified
	}
	return current
}

func admittedRoomModes(routes []semdriver.SettingRoute, resources map[string]operations.Capture, results []eebusruntime.LensResult) map[roomModeKey][]string {
	qualified := roomModeRoutes(routes, resources)
	admitted := map[roomModeKey][]string{}
	for _, result := range results {
		if !result.RuntimeEnabled || !result.LensAdmitted || result.Overlapping {
			continue
		}
		for element, setting := range roomModeSettings {
			if setting.family != result.Family {
				continue
			}
			key := roomModeKey{result.ResourceID, element}
			if route := qualified[key]; route.count == 1 {
				modes := currentRoomModes(result.Facts, element)
				if len(modes) >= 2 && declaredRoomModes(route.choices, element, modes) {
					admitted[key] = modes
				}
			}
		}
	}
	return admitted
}

func declaredRoomModes(choices []semreg.Symbol, element string, modes []string) bool {
	for _, mode := range modes {
		if !slices.ContainsFunc(choices, func(choice semreg.Symbol) bool {
			return choice.Known && string(choice.Namespace) == element+"_supported" &&
				strings.TrimPrefix(choice.Token, string(choice.Namespace)+".") == mode
		}) {
			return false
		}
	}
	return true
}

func currentRoomModes(facts []eebusruntime.LensFact, element string) []string {
	var current string
	var choices []string
	var observed, supported int
	for _, item := range facts {
		if item.Quality.Freshness != "fresh" {
			continue
		}
		switch item.Element {
		case element:
			if item.Quality.Assertion == "observed" && item.Value.Kind == "symbol" {
				current = strings.TrimPrefix(item.Value.Symbol, element+".")
				observed++
			}
		case element + "_supported":
			if item.Value.Kind == "symbols" {
				choices = item.Value.Symbols
				supported++
			}
		}
	}
	if observed != 1 || supported != 1 {
		return nil
	}
	var modes []string
	for _, mode := range []string{"auto", "on", "off", "eco"} {
		if slices.ContainsFunc(choices, func(choice string) bool {
			return strings.TrimPrefix(choice, element+"_supported.") == mode
		}) {
			modes = append(modes, mode)
		}
	}
	if !slices.Contains(modes, current) {
		return nil
	}
	return modes
}

// RoomModeFor retains one qualified room mode route and its current supported choices.
func (s retainedOutputSession) RoomModeFor(resource, element string) func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
	current := s.current.Load()
	key := roomModeKey{resource, element}
	if current == nil || len(current.roomModes[key]) < 2 {
		return nil
	}
	_, _, write := s.settingFrom(current, resource)
	if write == nil {
		return nil
	}
	return func(ref semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, actor, scenario string) (operations.Outcome, error) {
		if len(args) != 1 || args[0].ID != semreg.DefinitionID(element) || args[0].Value.Symbol == nil ||
			!slices.Contains(current.roomModes[key], args[0].Value.Symbol.Token) {
			return operations.Outcome{Reply: operations.ReplyNACK, Reason: "operation mode unsupported"}, nil
		}
		return write(s.ctx, ref, args, budget, actor, scenario)
	}
}

package base

import (
	"context"
	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestRoomHeatingModeRequiresOneCurrentAddressedRoute(t *testing.T) {
	const room = "resource:room-1"
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	snapshot := settingSnapshot(room, "11", "12", "13", "4", pack)
	snapshot.Resources[0].Kind = "resource.room"
	capability := &snapshot.Capabilities[0]
	capability.Definition.ID = "thermal.room.capability_set_zone_mode"
	const choices = "thermal.room.mode_zone_supported"
	capability.Constraints = []semreg.TypedField{{ID: choices, Value: semreg.Value{
		Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
			{Namespace: choices, Token: "off", Known: true}, {Namespace: choices, Token: "on", Known: true},
		},
	}}}
	route := semdriver.SettingRoute{
		For: semdriver.Element{Subject: semdriver.NodeRef{Bridge: "bridge:room", ID: room}, Key: semreg.FactKey{
			PackID: pack.ID, PackVersion: pack.Version, FactID: "thermal.room.mode_zone",
			Dimensions: []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue(room)}},
		}},
		Operation: semreg.DefinitionRef{Pack: pack, ID: "thermal.room.operation_set_zone_mode", Version: "1.0.0"},
		Route: operation.Route{
			CapabilityInstance: capability.InstanceID, ServiceInstance: capability.ServiceInstance,
			BindingID: capability.BindingID, SourceEpochID: capability.SourceEpochID, DriverGeneration: capability.DriverGeneration,
		},
	}
	wrongRoom := route
	wrongRoom.For.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue("resource:room-2")}}
	stale := route
	stale.Route.DriverGeneration = "3"
	cut := semdriver.SemanticCut{Snapshots: []semreg.Snapshot{snapshot}}
	assets := map[string]string{room: string(snapshot.AssetID)}
	observed := eebusruntime.LensQuality{Assertion: "observed", Freshness: "fresh"}
	result := eebusruntime.LensResult{Family: "room", ResourceID: room, RuntimeEnabled: true, LensAdmitted: true, Facts: []eebusruntime.LensFact{
		{Element: "thermal.room.mode_zone", Quality: observed, Value: eebusruntime.LensValue{Kind: "symbol", Symbol: "off"}},
		{Element: "thermal.room.mode_zone_supported", Quality: observed, Value: eebusruntime.LensValue{Kind: "symbols", Symbols: []string{"off", "on"}}},
	}}
	session := retainedOutputSession{retainedSettingSession{newOutputSession(&settingPort{})}, context.Background()}
	for _, test := range []struct {
		name   string
		routes []semdriver.SettingRoute
		want   bool
	}{
		{name: "capability alone"},
		{name: "exact route", routes: []semdriver.SettingRoute{route}, want: true},
		{name: "ambiguous", routes: []semdriver.SettingRoute{route, route}},
		{name: "wrong room dimension", routes: []semdriver.SettingRoute{wrongRoom}},
		{name: "old generation", routes: []semdriver.SettingRoute{stale}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cut.SettingRoutes = test.routes
			session.retain(cut, preparedCut{assets: assets, results: []eebusruntime.LensResult{result}})
			if found := session.RoomModeFor(room, "thermal.room.mode_zone") != nil; found != test.want {
				t.Fatalf("room heating writer present %t, want %t", found, test.want)
			}
		})
	}
}

package base

import (
	"context"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestHeatPumpLimitRequiresOneCurrentRouteForTheSameResource(t *testing.T) {
	const resource = "resource:heat-pump"
	pack := semreg.PackRef{ID: energyManagementPack, Version: "1.0.0"}
	snapshot := settingSnapshot(resource, "11", "12", "13", "4", pack)
	snapshot.Resources[0].Kind = "resource.terminal_unit"
	capability := &snapshot.Capabilities[0]
	capability.Definition.ID = "energy.capability.set_consumption_limit"
	subject := semdriver.NodeRef{Bridge: "bridge:heat-pump", ID: resource}
	route := semdriver.SettingRoute{
		For: semdriver.Element{Subject: subject, Key: semreg.FactKey{
			PackID: pack.ID, PackVersion: pack.Version, FactID: "energy.limit.consumption_active_power",
		}},
		Operation: semreg.DefinitionRef{Pack: pack, ID: "energy.operation.set_consumption_limit", Version: "1.0.0"},
		Route: operation.Route{
			CapabilityInstance: capability.InstanceID, ServiceInstance: capability.ServiceInstance,
			BindingID: capability.BindingID, SourceEpochID: capability.SourceEpochID, DriverGeneration: capability.DriverGeneration,
		},
	}
	wrongResource := route
	wrongResource.For.Subject.ID = "resource:other-heat-pump"
	oldGeneration := route
	oldGeneration.Route.DriverGeneration = "3"
	cut := semdriver.SemanticCut{Snapshots: []semreg.Snapshot{snapshot}}
	assets := map[string]string{resource: string(snapshot.AssetID)}
	session := retainedOutputSession{retainedSettingSession{newOutputSession(&settingPort{})}, context.Background()}
	for _, tc := range []struct {
		name   string
		change func(*semreg.Snapshot)
		routes []semdriver.SettingRoute
		want   bool
	}{
		{name: "capability alone"},
		{name: "matching route", routes: []semdriver.SettingRoute{route}, want: true},
		{name: "two routes", routes: []semdriver.SettingRoute{route, route}},
		{name: "another subject", routes: []semdriver.SettingRoute{wrongResource}},
		{name: "older generation", routes: []semdriver.SettingRoute{oldGeneration}},
		{name: "route selects service on another resource", routes: []semdriver.SettingRoute{route}, change: func(snapshot *semreg.Snapshot) {
			other := semreg.ResourceID("resource:other-heat-pump")
			snapshot.Services[0].Resource = &other
		}},
		{name: "route selects unavailable capability", routes: []semdriver.SettingRoute{route}, change: func(snapshot *semreg.Snapshot) {
			snapshot.Capabilities[0].Availability = ""
		}},
		{name: "route selects unqualified service", routes: []semdriver.SettingRoute{route}, change: func(snapshot *semreg.Snapshot) {
			snapshot.Services[0].Qualification = ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := snapshot
			current.Services = append([]semreg.ServiceInstance(nil), snapshot.Services...)
			current.Capabilities = append([]semreg.CapabilityInstance(nil), snapshot.Capabilities...)
			if tc.change != nil {
				tc.change(&current)
			}
			cut.Snapshots[0] = current
			cut.SettingRoutes = tc.routes
			session.retain(cut, preparedCut{assets: assets})
			capture, write := session.HeatPumpLimitFor(resource)
			if (write != nil) != tc.want || tc.want && capture.Snapshot.AssetID != snapshot.AssetID {
				t.Fatalf("capture asset %q, writer present %t, want writer %t", capture.Snapshot.AssetID, write != nil, tc.want)
			}
		})
	}
	cut.Snapshots[0] = snapshot
	cut.SettingRoutes = []semdriver.SettingRoute{route}
	withoutOperations := retainedOutputSession{retainedSettingSession{newOutputSession(nil)}, context.Background()}
	withoutOperations.retain(cut, preparedCut{assets: assets})
	if _, write := withoutOperations.HeatPumpLimitFor(resource); write != nil {
		t.Fatal("a missing operation writer appeared callable")
	}
}

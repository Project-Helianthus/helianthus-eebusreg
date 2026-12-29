package eebusruntime_test

import (
	"net/netip"
	"slices"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestRejectedTerminalReclassificationKeepsHeatPump(t *testing.T) {
	const resource = "heat-pump"
	marker := eebusruntime.LensResult{
		Family: "terminal unit temperature", ParentResourceID: resource, LensAdmitted: true, RuntimeEnabled: true,
	}
	for name, change := range map[string]func(*eebusruntime.LensResult){
		"basis": func(result *eebusruntime.LensResult) { result.Basis = "name" },
		"prohibited device type": func(result *eebusruntime.LensResult) {
			result.Actor = "Unit"
			result.UseCaseText = "The actor Unit forbids device type EnergyManagementSystem"
		},
	} {
		t.Run(name, func(t *testing.T) {
			binding, node, peer := thermalBindingPeer(t)
			binding.Apply(eebusruntime.LensResult{Family: "heat pump", ResourceID: resource, LensAdmitted: true, RuntimeEnabled: true})
			address := binding.EntityAddress(resource)
			if err := node.AddServerFeature(address, "measurement"); err != nil {
				t.Fatal(err)
			}
			features := binding.ServerFeatures(resource)
			paths := peer.discover(t)["HeatPumpAppliance"]
			if len(features) == 0 || len(paths) != 1 {
				t.Fatalf("heat pump fixture at %q has features %v and paths %v", address, features, paths)
			}
			result := marker
			change(&result)
			binding.Apply(result)
			if !binding.EntityPresent(resource) || binding.EntityAddress(resource) != address ||
				!slices.Equal(binding.ServerFeatures(resource), features) {
				t.Fatalf("rejected result changed the heat pump at %q and its features %v", address, features)
			}
			if got := peer.discover(t)["HeatPumpAppliance"]; len(got) != 1 || !slices.Equal(got[0], paths[0]) {
				t.Fatalf("heat pump paths %v, want %v", got, paths)
			}
			binding.Apply(marker)
			if binding.EntityPresent(resource) || len(peer.discover(t)["HeatPumpAppliance"]) != 0 {
				t.Fatal("an accepted reclassification kept the heat pump")
			}
		})
	}
}

func TestPeerReadsOutdoorTemperatureAfterMixedFacts(t *testing.T) {
	binding, _, peer := thermalBindingPeer(t)
	const outdoorElement = "thermal.measurement.outdoor_air_temperature"
	const actor, useCase = "OutdoorTemperatureSensor", "monitoringOfOutdoorTemperature"
	reading := func(element, kelvin string) eebusruntime.LensFact {
		return eebusruntime.LensFact{
			Element: element, Unit: "unit.kelvin",
			Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: kelvin, Exponent: -2},
			Quality: eebusruntime.LensQuality{Assertion: "observed"},
		}
	}
	result := eebusruntime.LensResult{
		Family: "outdoor temperature", ResourceID: "outdoor", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{reading(outdoorElement, "26815")},
	}
	if losses := binding.Apply(result); len(losses) != 0 {
		t.Fatalf("initial outdoor reading: %v", losses)
	}
	paths := peer.discover(t)["TemperatureSensor"]
	if len(paths) != 1 {
		t.Fatalf("outdoor sensor paths %v", paths)
	}
	address := paths[0]
	wire := peer.discovery(t).server(t, address, "Measurement")
	assertHeatingTemperature(t, peer, wire, -5)

	equipment := reading("thermal.measurement.terminal_unit_air_temperature", "29515")
	result.Facts = []eebusruntime.LensFact{equipment, reading(outdoorElement, "27015")}
	if losses := binding.Apply(result); len(losses) != 0 {
		t.Fatalf("mixed update: %v", losses)
	}
	var described struct {
		Rows []struct {
			Scope     string `json:"scopeType"`
			Commodity string `json:"commodityType"`
			Type      string `json:"measurementType"`
			Unit      string `json:"unit"`
		} `json:"measurementDescriptionData"`
	}
	peer.read(t, wire, "measurementDescriptionListData", &described)
	if len(described.Rows) != 1 || described.Rows[0].Scope != "outsideAirTemperature" ||
		described.Rows[0].Commodity != "air" || described.Rows[0].Type != "temperature" || described.Rows[0].Unit != "degC" {
		t.Errorf("unexpected outdoor description %+v", described.Rows)
	}
	assertHeatingTemperature(t, peer, wire, -3)
	if !heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("outdoor monitoring was withdrawn during the mixed update")
	}

	result.Facts = []eebusruntime.LensFact{equipment}
	result.MissingElements = []string{outdoorElement}
	if losses := binding.Apply(result); !slices.Contains(losses, outdoorElement) || heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatalf("equipment reading masked outdoor withdrawal: %v", losses)
	}
	if got := peer.discover(t)["TemperatureSensor"]; len(got) != 1 || !slices.Equal(got[0], address) {
		t.Fatalf("withdrawing the reading moved the outdoor sensor from %v to %v", address, got)
	}
	for _, row := range peer.discovery(t).FeatureInformation {
		feature := row.Description
		if feature.Type == "Measurement" && feature.Role == "server" && slices.Equal(feature.Address.Entity, address) {
			t.Fatalf("outdoor measurement is still discoverable after withdrawal: %+v", feature)
		}
	}
}

func thermalBindingPeer(t *testing.T) (*eebusruntime.OutputBinding, *eebusfacade.OutputNode, *vehicleReader) {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-thermal", ListenPort: 4711, ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
	}, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.OpenOutputNode(eebusfacade.NewOutputServiceBackend(service))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := eebusruntime.NewOutputBinding(&vehicleOfflineRuntime{node: node}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return binding, node, newVehicleReader(t, service)
}

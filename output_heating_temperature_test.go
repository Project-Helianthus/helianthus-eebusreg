package eebusruntime_test

import (
	"math"
	"net/netip"
	"slices"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestOutputBindingServesAdmittedHeatingTemperatures(t *testing.T) {
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-thermal", ListenPort: 4711,
		ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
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
	peer := newVehicleReader(t, service)
	for _, result := range []eebusruntime.LensResult{
		{Family: "heating circuit", ResourceID: "circuit", LensAdmitted: true, RuntimeEnabled: true},
		{Family: "heating zone", ResourceID: "zone", ParentResourceID: "circuit", LensAdmitted: true, RuntimeEnabled: true},
	} {
		binding.Apply(result)
	}
	for _, test := range []struct {
		family, kind, actor, useCase, parent, element, coefficient string
		want                                                       float64
	}{
		{"room", "HVACRoom", "HVACRoom", "monitoringOfRoomTemperature", "zone", "thermal.room.measurement_air_temperature", "29315", 20},
		{"dhw", "DHWCircuit", "DHWCircuit", "monitoringOfDhwTemperature", "", "thermal.measurement.dhw_temperature", "32315", 50},
		{"outdoor temperature", "TemperatureSensor", "OutdoorTemperatureSensor", "monitoringOfOutdoorTemperature", "", "thermal.measurement.outdoor_air_temperature", "26815", -5},
	} {
		t.Run(test.family, func(t *testing.T) {
			result := eebusruntime.LensResult{
				Family: test.family, ResourceID: test.kind, ParentResourceID: test.parent,
				LensAdmitted: true, RuntimeEnabled: true, ContainsCited: test.parent != "",
			}
			if losses := binding.Apply(result); !slices.Contains(losses, test.element) {
				t.Fatalf("missing temperature losses %v", losses)
			}
			entities := peer.discover(t)[test.kind]
			if len(entities) != 1 {
				t.Fatalf("temperature entity paths %v", entities)
			}
			address := entities[0]
			if heatingUseCaseAvailable(t, peer, address, test.actor, test.useCase) {
				t.Fatal("missing temperature was announced")
			}
			result.Facts = []eebusruntime.LensFact{{
				Element: test.element, Unit: "unit.kelvin",
				Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: test.coefficient, Exponent: -2},
				Quality: eebusruntime.LensQuality{Assertion: "observed"},
			}}
			if losses := binding.Apply(result); len(losses) != 0 {
				t.Fatalf("qualified temperature losses %v", losses)
			}
			if !heatingUseCaseAvailable(t, peer, address, test.actor, test.useCase) {
				t.Fatal("qualified temperature was not announced")
			}
			wire := peer.discovery(t).server(t, address, "Measurement")
			assertHeatingTemperature(t, peer, wire, test.want)
			readings := result.Facts
			result.Facts = nil
			binding.Apply(result)
			assertHeatingTemperature(t, peer, wire, test.want)
			if err := binding.Withdraw(result.ResourceID); err != nil {
				t.Fatal(err)
			}
			if losses := binding.Apply(result); !slices.Contains(losses, test.element) ||
				heatingUseCaseAvailable(t, peer, address, test.actor, test.useCase) {
				t.Fatalf("readmission with no temperature published an old reading: %v", losses)
			}
			result.Facts = readings
			binding.Apply(result)
			result.Facts = nil
			result.MissingElements = []string{test.element}
			if test.family == "room" {
				result.ParentResourceID = ""
				result.ContainsCited = false
				result.RetainParent = true
				unadmitted := result
				unadmitted.ResourceID = "room-without-hierarchy"
				binding.Apply(unadmitted)
				if binding.EntityPresent(unadmitted.ResourceID) {
					t.Fatal("incomplete hierarchy created a new room")
				}
			}
			if losses := binding.Apply(result); !slices.Contains(losses, test.element) || heatingUseCaseAvailable(t, peer, address, test.actor, test.useCase) {
				t.Fatalf("invalidated temperature losses %v, use case still available %v", losses, heatingUseCaseAvailable(t, peer, address, test.actor, test.useCase))
			}
			if got := peer.discover(t)[test.kind]; len(got) != 1 || !slices.Equal(got[0], address) {
				t.Fatalf("temperature invalidation moved entity %v to %v", address, got)
			}
			if test.family == "room" {
				result.Facts = readings
				result.MissingElements = nil
				if losses := binding.Apply(result); len(losses) != 0 || !heatingUseCaseAvailable(t, peer, address, test.actor, test.useCase) {
					t.Fatalf("known reading on retained hierarchy was not announced: %v", losses)
				}
				currentWire := peer.discovery(t).server(t, address, "Measurement")
				assertHeatingTemperature(t, peer, currentWire, test.want)
			}
		})
	}
}

func assertHeatingTemperature(t *testing.T, peer *vehicleReader, wire vehicleWireAddress, want float64) {
	t.Helper()
	var response struct {
		Measurements []struct {
			Value struct {
				Number float64 `json:"number"`
				Scale  int     `json:"scale"`
			} `json:"value"`
			Source string `json:"valueSource"`
		} `json:"measurementData"`
	}
	peer.read(t, wire, "measurementListData", &response)
	if len(response.Measurements) != 1 {
		t.Fatalf("temperature reply %+v", response)
	}
	entry := response.Measurements[0]
	if got := entry.Value.Number * math.Pow10(entry.Value.Scale); got != want || entry.Source != "measuredValue" {
		t.Fatalf("temperature reply %+v, want %v °C measured", entry, want)
	}
}

func heatingUseCaseAvailable(t *testing.T, peer *vehicleReader, address []uint, actor, name string) bool {
	t.Helper()
	_, available := heatingUseCaseScenarios(t, peer, address, actor, name)
	return available
}

func heatingUseCaseScenarios(t *testing.T, peer *vehicleReader, address []uint, actor, name string) ([]uint, bool) {
	t.Helper()
	var response struct {
		UseCases []struct {
			Address vehicleWireAddress `json:"address"`
			Actor   string             `json:"actor"`
			Support []struct {
				Name      string `json:"useCaseName"`
				Available bool   `json:"useCaseAvailable"`
				Scenarios []uint `json:"scenarioSupport"`
			} `json:"useCaseSupport"`
		} `json:"useCaseInformation"`
	}
	peer.read(t, vehicleNodeManagement(), "nodeManagementUseCaseData", &response)
	for _, entry := range response.UseCases {
		if entry.Actor != actor || !slices.Equal(entry.Address.Entity, address) {
			continue
		}
		for _, supported := range entry.Support {
			if supported.Name == name && supported.Available {
				return supported.Scenarios, true
			}
		}
	}
	return nil, false
}

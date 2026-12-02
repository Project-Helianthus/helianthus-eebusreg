package eebusruntime_test

import (
	"math"
	"net/netip"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestOutputBindingServesAdmittedPVString(t *testing.T) {
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-pv-string", ListenPort: 4711,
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
	binding.Apply(eebusruntime.LensResult{Family: "pv", ResourceID: "plant", RuntimeEnabled: true, LensAdmitted: true})
	binding.Apply(eebusruntime.LensResult{Family: "inverter", ResourceID: "inverter", ParentResourceID: "plant", ContainsCited: true, RuntimeEnabled: true, LensAdmitted: true})
	result := eebusruntime.LensResult{Family: "pv string", ResourceID: "string", ParentResourceID: "inverter",
		ContainsCited: true, RuntimeEnabled: true, LensAdmitted: true}
	current := pvStringFact("pv.string.current", "unit.ampere", "12", 0)
	result.Facts = []eebusruntime.LensFact{pvStringFact("pv.string.power", "unit.watt", "6", 2), pvStringFact("pv.string.voltage", "unit.volt", "5", 1)}
	binding.Apply(result)
	peer := newVehicleReader(t, service)
	paths := peer.discover(t)["PVString"]
	if len(paths) != 1 || len(paths[0]) != 3 {
		t.Fatalf("PV String paths %v", paths)
	}
	address := paths[0]
	const actor, useCase = "PVString", "monitoringOfPvString"
	if heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("PV string announced before its current was known")
	}
	result.Facts = []eebusruntime.LensFact{current}
	losses := binding.Apply(result)
	if !heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatalf("qualified PV string was not announced: %v / %v", losses, binding.MonitoringLoss(result.ResourceID))
	}
	readPVStringValues(t, peer, address)
	result.Facts = nil
	binding.Apply(result)
	readPVStringValues(t, peer, address)
	result.MissingElements = []string{current.Element}
	result.RetainParent = true
	result.ParentResourceID = ""
	result.ContainsCited = false
	binding.Apply(result)
	if heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("PV string still available after current invalidation")
	}
	result.MissingElements = nil
	negativeCurrent := current
	negativeCurrent.Value.Coefficient = "-12"
	result.Facts = []eebusruntime.LensFact{negativeCurrent}
	binding.Apply(result)
	if heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("negative SemReg string magnitude qualified the native reading")
	}
	result.Facts = []eebusruntime.LensFact{current}
	binding.Apply(result)
	readPVStringValues(t, peer, address)

	result.RetainParent = false
	binding.Apply(result)
	if heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("PV string was still available after its inverter relation was withdrawn")
	}
	result.InputDimension = true
	result.ResourceID = "input"
	result.ParentResourceID = "inverter"
	result.ContainsCited = true
	binding.Apply(result)
	if binding.EntityPresent("input") {
		t.Fatal("a DC input created a PV String")
	}
}

func pvStringFact(element, unit, coefficient string, exponent int32) eebusruntime.LensFact {
	return eebusruntime.LensFact{Element: element, Unit: unit,
		Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: coefficient, Exponent: exponent},
		Quality: eebusruntime.LensQuality{Assertion: "observed"}}
}

func readPVStringValues(t *testing.T, peer *vehicleReader, address []uint) {
	t.Helper()
	wire := peer.discovery(t).server(t, address, "Measurement")
	var response struct {
		Measurements []struct {
			ID    uint `json:"measurementId"`
			Value struct {
				Number float64 `json:"number"`
				Scale  int     `json:"scale"`
			} `json:"value"`
			Source string `json:"valueSource"`
		} `json:"measurementData"`
	}
	peer.read(t, wire, "measurementListData", &response)
	want := map[uint]float64{1: -600, 2: -12, 3: 50}
	if len(response.Measurements) != len(want) {
		t.Fatalf("PV String measurements %+v", response.Measurements)
	}
	for _, reading := range response.Measurements {
		value, ok := want[reading.ID]
		if !ok || reading.Source != "measuredValue" || reading.Value.Number*math.Pow10(reading.Value.Scale) != value {
			t.Fatalf("PV String reading %+v, want measured %v", reading, value)
		}
		delete(want, reading.ID)
	}
}

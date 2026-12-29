package eebusruntime_test

import (
	"encoding/json"
	"maps"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestOutputBindingServesAdmittedPVString(t *testing.T) {
	binding, peer := newPVStringFixture(t)
	result := eebusruntime.LensResult{Family: "pv string", ResourceID: "string", ParentResourceID: "inverter",
		ContainsCited: true, RuntimeEnabled: true, LensAdmitted: true}
	current := pvStringFact("pv.string.current", "unit.ampere", "12", 0)
	result.Facts = []eebusruntime.LensFact{pvStringFact("pv.string.power", "unit.watt", "6", 2), pvStringFact("pv.string.voltage", "unit.volt", "5", 1)}
	binding.Apply(result)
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

func newPVStringFixture(t *testing.T) (*eebusruntime.OutputBinding, *vehicleReader) {
	t.Helper()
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
	return binding, newVehicleReader(t, service)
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

func TestPVStringPeerSelectsAdvertisedReads(t *testing.T) {
	binding, peer := newPVStringFixture(t)
	inverter := peer.discover(t)["Inverter"][0]
	before := advertisedFunctions(t, peer, inverter)
	apply := func(resource string, facts []eebusruntime.LensFact, missing ...string) {
		binding.Apply(eebusruntime.LensResult{Family: "pv string", ResourceID: resource, ParentResourceID: "inverter",
			ContainsCited: true, RuntimeEnabled: true, LensAdmitted: true, Facts: facts, MissingElements: missing})
	}
	apply("east", []eebusruntime.LensFact{
		pvStringFact("pv.string.power", "unit.watt", "61", 1), pvStringFact("pv.string.current", "unit.ampere", "13", 0),
		pvStringFact("pv.string.voltage", "unit.volt", "47", 0), pvStringFact("pv.dc.energy", "unit.joule", "72", 5),
	})
	apply("west", []eebusruntime.LensFact{
		pvStringFact("pv.string.power", "unit.watt", "92", 1), pvStringFact("pv.string.current", "unit.ampere", "8", 0),
		pvStringFact("pv.string.voltage", "unit.volt", "115", 0), pvStringFact("pv.dc.energy", "unit.joule", "36", 5),
	})
	// The negative control lacks its voltage, so it is an entity without readings.
	apply("unqualified", []eebusruntime.LensFact{
		pvStringFact("pv.string.power", "unit.watt", "77", 0), pvStringFact("pv.string.current", "unit.ampere", "7", 0),
	})

	paths := peer.discover(t)["PVString"]
	if len(paths) != 3 || slices.ContainsFunc(paths, func(path []uint) bool { return !slices.Equal(path[:len(path)-1], inverter) }) {
		t.Fatalf("PV strings %v under inverter %v", paths, inverter)
	}
	east, west, unqualified := paths[0], paths[1], paths[2]
	eastWant := map[string]pvStringReading{
		"dcPower": pvStringMeasured("W", -610), "dcCurrent": pvStringMeasured("A", -13),
		"dcVoltage": pvStringMeasured("V", 47), "dcEnergy": pvStringMeasured("Wh", -2000),
	}
	westWant := map[string]pvStringReading{
		"dcPower": pvStringMeasured("W", -920), "dcCurrent": pvStringMeasured("A", -8),
		"dcVoltage": pvStringMeasured("V", 115), "dcEnergy": pvStringMeasured("Wh", -1000),
	}
	assertPVStringReadings(t, peer, east, eastWant)
	assertPVStringReadings(t, peer, west, westWant)
	if got := advertisedFunctions(t, peer, unqualified); len(got) != 0 {
		t.Fatalf("string without a voltage advertises %v", got)
	}
	if after := advertisedFunctions(t, peer, inverter); len(before) == 0 || !reflect.DeepEqual(before, after) {
		t.Fatalf("inverter functions changed from %v to %v", before, after)
	}
	assertPVStringRejectsWrite(t, peer, west)
	assertPVStringReadings(t, peer, west, westWant)

	apply("east", nil, "pv.dc.energy")
	eastWant["dcEnergy"] = pvStringReading{unit: "Wh", state: "error"}
	assertPVStringReadings(t, peer, east, eastWant)
	assertPVStringReadings(t, peer, west, westWant)

	old := advertisedFunctions(t, peer, east)
	apply("east", nil, "pv.string.current")
	assertPVStringSilent(t, peer, east, old)
	assertPVStringReadings(t, peer, west, westWant)

	apply("east", []eebusruntime.LensFact{pvStringFact("pv.string.current", "unit.ampere", "14", 0)})
	eastWant["dcCurrent"] = pvStringMeasured("A", -14)
	assertPVStringReadings(t, peer, east, eastWant)

	old = advertisedFunctions(t, peer, east)
	if err := binding.Withdraw("east"); err != nil {
		t.Fatal(err)
	}
	if paths := peer.discover(t)["PVString"]; len(paths) != 2 || slices.ContainsFunc(paths, func(path []uint) bool { return slices.Equal(path, east) }) {
		t.Fatalf("PV strings after withdrawal of %v: %v", east, paths)
	}
	assertPVStringSilent(t, peer, east, old)
	assertPVStringReadings(t, peer, west, westWant)
}

var pvStringFunctions = []string{
	"electricalConnectionDescriptionListData", "electricalConnectionParameterDescriptionListData",
	"measurementDescriptionListData", "measurementListData",
}

type advertisedFunction struct {
	server      vehicleWireAddress
	read, write bool
}

func advertisedFunctions(t *testing.T, peer *vehicleReader, address []uint) map[string]advertisedFunction {
	t.Helper()
	var discovery struct {
		FeatureInformation []struct {
			Description struct {
				Role      string             `json:"role"`
				Address   vehicleWireAddress `json:"featureAddress"`
				Functions []struct {
					Name       string `json:"function"`
					Operations struct {
						Read  *struct{} `json:"read"`
						Write *struct{} `json:"write"`
					} `json:"possibleOperations"`
				} `json:"supportedFunction"`
			} `json:"description"`
		} `json:"featureInformation"`
	}
	peer.read(t, vehicleNodeManagement(), "nodeManagementDetailedDiscoveryData", &discovery)
	functions := map[string]advertisedFunction{}
	for _, row := range discovery.FeatureInformation {
		if row.Description.Role != "server" || !slices.Equal(row.Description.Address.Entity, address) {
			continue
		}
		for _, function := range row.Description.Functions {
			functions[function.Name] = advertisedFunction{row.Description.Address, function.Operations.Read != nil, function.Operations.Write != nil}
		}
	}
	return functions
}

func advertisedNames(functions map[string]advertisedFunction) []string {
	names := make([]string, 0, len(functions))
	for name := range functions {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

type pvStringReading struct {
	unit, state, source string
	value               float64
}

func pvStringMeasured(unit string, value float64) pvStringReading {
	return pvStringReading{unit: unit, state: "normal", source: "measuredValue", value: value}
}

func assertPVStringReadings(t *testing.T, peer *vehicleReader, address []uint, want map[string]pvStringReading) {
	t.Helper()
	functions := advertisedFunctions(t, peer, address)
	if names := advertisedNames(functions); !slices.Equal(names, pvStringFunctions) {
		t.Fatalf("PV string at %v advertises %v, want %v", address, names, pvStringFunctions)
	}
	var response struct {
		Descriptions []struct {
			ID    uint   `json:"measurementId"`
			Scope string `json:"scopeType"`
			Unit  string `json:"unit"`
		} `json:"measurementDescriptionData"`
		Measurements []struct {
			ID    uint `json:"measurementId"`
			Value *struct {
				Number float64 `json:"number"`
				Scale  int     `json:"scale"`
			} `json:"value"`
			State  string `json:"valueState"`
			Source string `json:"valueSource"`
		} `json:"measurementData"`
		Connections []struct {
			ID     uint   `json:"electricalConnectionId"`
			Supply string `json:"powerSupplyType"`
		} `json:"electricalConnectionDescriptionData"`
		Parameters []struct {
			Connection  uint   `json:"electricalConnectionId"`
			Measurement uint   `json:"measurementId"`
			Scope       string `json:"scopeType"`
		} `json:"electricalConnectionParameterDescriptionData"`
	}
	for name, function := range functions {
		if !function.read || function.write {
			t.Fatalf("PV string at %v advertises %s as %+v", address, name, function)
		}
		peer.read(t, function.server, name, &response)
	}
	if len(response.Connections) != 1 || response.Connections[0].Supply != "dc" {
		t.Fatalf("PV string connections at %v: %+v", address, response.Connections)
	}
	got := map[string]pvStringReading{}
	for _, description := range response.Descriptions {
		if !slices.ContainsFunc(response.Parameters, func(row struct {
			Connection  uint   `json:"electricalConnectionId"`
			Measurement uint   `json:"measurementId"`
			Scope       string `json:"scopeType"`
		}) bool {
			return row.Connection == response.Connections[0].ID && row.Measurement == description.ID && row.Scope == description.Scope
		}) {
			t.Errorf("PV string at %v has no electrical parameter for %+v", address, description)
		}
		for _, row := range response.Measurements {
			if row.ID != description.ID {
				continue
			}
			reading := pvStringReading{unit: description.Unit, state: row.State, source: row.Source}
			if row.Value != nil {
				reading.value = row.Value.Number * math.Pow10(row.Value.Scale)
			}
			got[description.Scope] = reading
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("PV string at %v reads %+v, want %+v", address, got, want)
	}
}

func assertPVStringSilent(t *testing.T, peer *vehicleReader, address []uint, old map[string]advertisedFunction) {
	t.Helper()
	if got := advertisedFunctions(t, peer, address); len(got) != 0 {
		t.Fatalf("withdrawn PV string at %v still advertises %v", address, got)
	}
	if len(old) != len(pvStringFunctions) {
		t.Fatalf("no earlier addresses to read at %v: %v", address, old)
	}
	source := vehicleNodeManagement()
	source.Device = "synthetic-peer"
	for name, function := range old {
		peer.reply = nil
		request := peer.settingRequest(t, source, function.server, "read", name, struct{}{})
		if err := sendFamilySetting(t, peer, request, familyPhaseTimeout); err == nil || peer.reply != nil {
			t.Fatalf("withdrawn PV string at %v answered %s: %s", address, name, peer.reply)
		}
	}
}

func assertPVStringRejectsWrite(t *testing.T, peer *vehicleReader, address []uint) {
	t.Helper()
	source := vehicleNodeManagement()
	source.Device = "synthetic-peer"
	server := advertisedFunctions(t, peer, address)["measurementListData"].server
	request := peer.settingRequest(t, source, server, "write", "measurementListData", map[string]any{
		"measurementData": []any{map[string]any{"measurementId": 1, "value": map[string]int{"number": 5, "scale": 0}}},
	}, json.RawMessage(`[{"cmdControl":{"partial":{}}}]`))
	if err := sendFamilySetting(t, peer, request, familyPhaseTimeout); err == nil || !strings.Contains(err.Error(), "write is not allowed on this function") {
		t.Fatalf("measurement write result %v", err)
	}
}

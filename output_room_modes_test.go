package eebusruntime_test

import (
	"net/netip"
	"slices"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
)

func TestOutputBindingServesRoomModesIndependently(t *testing.T) {
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-room-mode", ListenPort: 4711, ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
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
	binding.Apply(eebusruntime.LensResult{Family: "heating circuit", ResourceID: "circuit", LensAdmitted: true, RuntimeEnabled: true})
	heating := "thermal.room.mode_zone"
	cooling := "thermal.room.mode_zone_cooling"
	heat := roomModeFacts(heating, "off", "auto", "off")
	cool := roomModeFacts(cooling, "eco", "eco", "on")
	result := eebusruntime.LensResult{
		Family: "room", ResourceID: "room", ParentResourceID: "circuit",
		LensAdmitted: true, RuntimeEnabled: true, ContainsCited: true,
		Facts: append(slices.Clone(heat), cool[0]),
	}
	if losses := binding.Apply(result); !slices.Contains(losses, cooling+"_supported") {
		t.Fatalf("expected a missing cooling list: %v", losses)
	}
	entities := peer.discover(t)["HVACRoom"]
	if len(entities) != 1 {
		t.Fatalf("room addresses %v", entities)
	}
	address := entities[0]
	const heatCase = "monitoringOfRoomHeatingSystemFunction"
	const coolCase = "monitoringOfRoomCoolingSystemFunction"
	active := func(name string) bool { return heatingUseCaseAvailable(t, peer, address, "HVACRoom", name) }
	if !active(heatCase) || active(coolCase) {
		t.Fatal("only heating should be initially available")
	}

	result.Facts = cool[1:]
	binding.Apply(result)
	wire := peer.discovery(t).server(t, address, "HVAC")
	if !active(heatCase) || !active(coolCase) ||
		active("configurationOfRoomHeatingSystemFunction") || active("configurationOfRoomCoolingSystemFunction") {
		t.Fatal("both monitoring cases and no write case must be announced")
	}
	assertRoomModeRelations(t, peer, wire, [][]uint{{1, 3}, {6, 8}})
	assertCurrentRoomModes(t, peer, wire, []uint{3, 8})
	writeReadOnlyHVACMode(t, peer, wire, 2, 6)
	assertCurrentRoomModes(t, peer, wire, []uint{3, 8})
	result.ParentResourceID = ""
	result.ContainsCited = false
	result.RetainParent = true
	result.Facts = nil
	result.MissingElements = []string{heating}
	binding.Apply(result)
	if active(heatCase) || !active(coolCase) {
		t.Fatal("withdrawing heating affected cooling")
	}
	assertRoomModeRelations(t, peer, wire, [][]uint{{6, 8}})
	result.MissingElements = nil
	result.Facts = heat[:1]
	binding.Apply(result)
	if !active(heatCase) || !active(coolCase) {
		t.Fatal("heating did not recover independently")
	}
	assertRoomModeRelations(t, peer, wire, [][]uint{{1, 3}, {6, 8}})
	result.Facts = nil
	result.MissingElements = []string{heating, cooling}
	binding.Apply(result)
	if active(heatCase) || active(coolCase) {
		t.Fatal("neither function should be announced after complete mode loss")
	}
	for _, feature := range peer.discovery(t).FeatureInformation {
		desc := feature.Description
		if desc.Type == "HVAC" && desc.Role == "server" && slices.Equal(desc.Address.Entity, address) {
			t.Fatal("HVAC feature still visible after removing its last use case")
		}
	}
}

func roomModeFacts(element, current string, supported ...string) []eebusruntime.LensFact {
	values := make([]string, len(supported))
	for index, token := range supported {
		values[index] = element + "_supported." + token
	}
	return []eebusruntime.LensFact{
		{Element: element, Value: eebusruntime.LensValue{Kind: "symbol", Symbol: element + "." + current}},
		{Element: element + "_supported", Value: eebusruntime.LensValue{Kind: "symbols", Symbols: values}},
	}
}

func assertRoomModeRelations(t *testing.T, peer *vehicleReader, wire vehicleWireAddress, expected [][]uint) {
	t.Helper()
	var response struct {
		Relations []struct {
			ID  uint   `json:"systemFunctionId"`
			IDs []uint `json:"operationModeId"`
		} `json:"hvacSystemFunctionOperationModeRelationData"`
	}
	peer.read(t, wire, "hvacSystemFunctionOperationModeRelationListData", &response)
	if len(response.Relations) != len(expected) {
		t.Fatalf("room relations: %+v", response)
	}
	for i, relation := range response.Relations {
		if !slices.Equal(relation.IDs, expected[i]) || relation.ID != (expected[i][0]-1)/4+1 {
			t.Fatalf("room relations: %+v", response)
		}
	}
}

func assertCurrentRoomModes(t *testing.T, peer *vehicleReader, wire vehicleWireAddress, expected []uint) {
	t.Helper()
	var response struct {
		Functions []struct {
			ID         uint `json:"systemFunctionId"`
			Mode       uint `json:"currentOperationModeId"`
			Changeable bool `json:"isOperationModeIdChangeable"`
		} `json:"hvacSystemFunctionData"`
	}
	peer.read(t, wire, "hvacSystemFunctionListData", &response)
	if len(response.Functions) != len(expected) {
		t.Fatalf("room current modes: %+v", response)
	}
	for i, function := range response.Functions {
		if function.Mode != expected[i] || function.ID != (expected[i]-1)/4+1 || function.Changeable {
			t.Fatalf("room current modes: %+v", response)
		}
	}
}

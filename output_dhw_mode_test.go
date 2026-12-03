package eebusruntime_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
)

func TestOutputBindingServesQualifiedDHWModeReadOnly(t *testing.T) {
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-dhw-mode", ListenPort: 4711, ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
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
	mode := eebusruntime.LensFact{Element: "thermal.mode.dhw", Value: eebusruntime.LensValue{Kind: "symbol", Symbol: "thermal.mode.dhw.on"}}
	supported := eebusruntime.LensFact{Element: "thermal.mode.dhw_supported", Value: eebusruntime.LensValue{Kind: "symbols", Symbols: []string{"thermal.mode.dhw_supported.on"}}}
	result := eebusruntime.LensResult{Family: "dhw", ResourceID: "circuit", LensAdmitted: true, RuntimeEnabled: true}
	result.Facts = []eebusruntime.LensFact{mode, supported}
	if losses := binding.Apply(result); !slices.Contains(losses, supported.Element) {
		t.Fatalf("single supported mode losses: %v", losses)
	}
	entities := peer.discover(t)["DHWCircuit"]
	if len(entities) != 1 {
		t.Fatalf("DHW entity paths %v", entities)
	}
	address := entities[0]
	const actor = "DHWCircuit"
	const useCase = "monitoringOfDhwSystemFunction"
	if heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("DHW mode announced without two supported modes")
	}
	supported.Value.Symbols = []string{"thermal.mode.dhw_supported.on", "thermal.mode.dhw_supported.off"}
	result.Facts = []eebusruntime.LensFact{supported}
	binding.Apply(result)
	if !heatingUseCaseAvailable(t, peer, address, actor, useCase) ||
		heatingUseCaseAvailable(t, peer, address, actor, "configurationOfDhwSystemFunction") {
		t.Fatal("DHW mode must announce only monitoring")
	}
	wire := peer.discovery(t).server(t, address, "HVAC")
	var response struct {
		Functions []struct {
			ID         uint `json:"systemFunctionId"`
			Mode       uint `json:"currentOperationModeId"`
			Changeable bool `json:"isOperationModeIdChangeable"`
		} `json:"hvacSystemFunctionData"`
	}
	peer.read(t, wire, "hvacSystemFunctionListData", &response)
	if len(response.Functions) != 1 || response.Functions[0].ID != 1 || response.Functions[0].Mode != 2 || response.Functions[0].Changeable {
		t.Fatalf("DHW native reply: %+v", response)
	}
	var relations struct {
		Relations []struct {
			ID    uint   `json:"systemFunctionId"`
			Modes []uint `json:"operationModeId"`
		} `json:"hvacSystemFunctionOperationModeRelationData"`
	}
	peer.read(t, wire, "hvacSystemFunctionOperationModeRelationListData", &relations)
	if len(relations.Relations) != 1 || relations.Relations[0].ID != 1 || !slices.Equal(relations.Relations[0].Modes, []uint{2, 3}) {
		t.Fatalf("DHW native mode relations: %+v", relations)
	}
	writeReadOnlyHVACMode(t, peer, wire, 1, 3)
	peer.read(t, wire, "hvacSystemFunctionListData", &response)
	if len(response.Functions) != 1 || response.Functions[0].Mode != 2 {
		t.Fatalf("peer write changed the read-only mode: %+v", response)
	}
	result.Facts = nil
	binding.Apply(result)
	if !heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("partial omission withdrew the mode")
	}
	result.MissingElements = []string{supported.Element}
	if losses := binding.Apply(result); !slices.Contains(losses, supported.Element) || heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatalf("unsupported mode set remained exposed: %v", losses)
	}
	result.MissingElements = nil
	result.Facts = []eebusruntime.LensFact{supported}
	binding.Apply(result)
	if !heatingUseCaseAvailable(t, peer, address, actor, useCase) {
		t.Fatal("DHW mode did not recover")
	}

}

func writeReadOnlyHVACMode(t *testing.T, peer *vehicleReader, destination vehicleWireAddress, function, mode uint) {
	t.Helper()
	peer.counter++
	source := vehicleNodeManagement()
	source.Device = "synthetic-peer"
	request, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": map[string]any{
			"addressSource": source, "addressDestination": destination,
			"msgCounter": peer.counter, "cmdClassifier": "write", "ackRequest": true,
		},
		"payload": map[string]any{"cmd": []map[string]any{{
			"function": "hvacSystemFunctionListData",
			"hvacSystemFunctionListData": map[string]any{"hvacSystemFunctionData": []map[string]uint{{
				"systemFunctionId": function, "currentOperationModeId": mode,
			}}},
		}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	peer.reply, peer.err = nil, nil
	peer.receiver.HandleShipPayloadMessage(request)
	if peer.err == nil {
		t.Fatal("read-only HVAC mode write did not return a native rejection")
	}
}

func TestManagedDHWModeWithdrawalPreservesMonitoringAndTemperature(t *testing.T) {
	input := dhwTemperatureSetpointInput()
	owner := roomModeOwner{requests: make(chan roomModeRequest, 4)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	circuits := peer.discover(t)["DHWCircuit"]
	if len(circuits) != 2 {
		t.Fatalf("managed output DHW circuits: %v", circuits)
	}
	const actor = "DHWCircuit"
	const configuration = "configurationOfDhwSystemFunction"
	const monitoring = "monitoringOfDhwSystemFunction"
	for _, circuit := range circuits {
		scenarios, available := heatingUseCaseScenarios(t, peer, circuit, actor, configuration)
		if !available || !slices.Equal(scenarios, []uint{1}) {
			t.Fatalf("DHW mode scenario unavailable: %v", scenarios)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hvac := peer.discovery(t).server(t, circuits[0], "HVAC")
	write := offlinepeer.RoomHeatingModeClient(t, service.LocalDevice(), hvac.Entity, hvac.Feature)
	if result := write(ctx, 1, 1); result != offlinepeer.Accepted {
		t.Fatalf("qualified DHW mode write refused: %d", result)
	}
	select {
	case <-owner.requests:
	case <-ctx.Done():
		t.Fatal("addressed write never reached the setting owner")
	}
	var observed struct {
		Functions []struct {
			Mode uint `json:"currentOperationModeId"`
		} `json:"hvacSystemFunctionData"`
	}
	peer.read(t, hvac, "hvacSystemFunctionListData", &observed)
	if len(observed.Functions) != 1 || observed.Functions[0].Mode != 2 {
		t.Fatalf("acknowledgment replaced the observed DHW mode: %+v", observed)
	}
	input.advance(t, "withdraw-mode")
	if heatingUseCaseAvailable(t, peer, circuits[0], actor, configuration) ||
		!heatingUseCaseAvailable(t, peer, circuits[1], actor, configuration) ||
		!heatingUseCaseAvailable(t, peer, circuits[0], actor, monitoring) ||
		!heatingUseCaseAvailable(t, peer, circuits[0], actor, "configurationOfDhwTemperature") {
		t.Fatal("circuit-local mode owner loss disturbed independent DHW publication")
	}
	writeReadOnlyHVACMode(t, peer, peer.discovery(t).server(t, circuits[0], "HVAC"), 1, 1)
	if len(owner.requests) != 0 {
		t.Fatal("withdrawn mode reached a setting owner")
	}
}

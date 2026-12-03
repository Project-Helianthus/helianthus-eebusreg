package eebusruntime_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestManagedDHWTemperatureSetpointsKeepCircuitAndNativeAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
	const configuration = "configurationOfDhwTemperature"
	const monitoring = "monitoringOfDhwSystemFunction"
	var firstWrite func(context.Context, uint, int64, bool) int
	for index, circuit := range []string{"circuit-a", "circuit-b"} {
		raw := circuits[index]
		if scenarios, ok := heatingUseCaseScenarios(t, peer, raw, actor, configuration); !ok || !slices.Equal(scenarios, []uint{1}) {
			t.Fatalf("circuit %s did not advertise CDT: %v (%t)", circuit, scenarios, ok)
		}
		address := peer.discovery(t).server(t, raw, "Setpoint")
		deadline := make(chan time.Time, 3)
		write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), address.Entity, address.Feature, func(expiry time.Time) { deadline <- expiry })
		if index == 0 {
			firstWrite = write
		}
		if result := write(ctx, 2, 22, true); result != offlinepeer.Accepted {
			t.Fatalf("circuit %s request result: %d", circuit, result)
		}
		select {
		case call := <-owner.requests:
			assertDHWSetpointCall(t, call, circuit)
			select {
			case nativeDeadline := <-deadline:
				if !nativeDeadline.Equal(call.deadline) {
					t.Fatalf("circuit %s deadline changed from %s to %s", circuit, nativeDeadline, call.deadline)
				}
			case <-ctx.Done():
				t.Fatal("native approval deadline unavailable")
			}
		case <-ctx.Done():
			t.Fatalf("circuit %s write did not reach its owner: %v", circuit, ctx.Err())
		}
		if result := write(ctx, 99, 22, true); result == offlinepeer.Accepted {
			t.Fatalf("circuit %s accepted unknown setpoint ID", circuit)
		}
		var observed offlinepeer.SetpointListData
		peer.read(t, address, "setpointListData", &observed)
		if len(observed.SetpointData) != 2 {
			t.Fatalf("circuit %s setpoints: %+v", circuit, observed)
		}
		for _, record := range observed.SetpointData {
			if *record.SetpointId == 2 && (*record.Value.Number != 21 || *record.Value.Scale != 0) {
				t.Fatalf("acknowledgement changed the observed circuit %s setpoint: %+v", circuit, record.Value)
			}
		}
		measurementID := uint(1)
		if index == 0 {
			measurementID = readDHWTemperatureMeasurementID(t, peer, raw)
		} else if heatingUseCaseAvailable(t, peer, raw, actor, "monitoringOfDhwTemperature") {
			t.Fatal("circuit without measured temperature advertised MDT")
		}
		assertDHWSetpointDescription(t, peer, address, measurementID)
		hvac := peer.discovery(t).server(t, raw, "HVAC")
		var relations offlinepeer.HVACSetpointRelationListData
		peer.read(t, hvac, "hvacSystemFunctionSetpointRelationListData", &relations)
		if len(relations.HvacSystemFunctionSetpointRelationData) != 2 {
			t.Fatalf("circuit %s native relation: %+v", circuit, relations)
		}
	}
	input.advance(t, "withdraw")
	if heatingUseCaseAvailable(t, peer, circuits[0], actor, configuration) ||
		!heatingUseCaseAvailable(t, peer, circuits[1], actor, configuration) ||
		!heatingUseCaseAvailable(t, peer, circuits[0], actor, monitoring) {
		t.Fatal("circuit-local owner loss did not preserve independent DHW publication")
	}
	if result := firstWrite(ctx, 2, 22, true); result == offlinepeer.Accepted {
		t.Fatal("withdrawn native selector still accepted writes")
	}
	if len(owner.requests) != 0 {
		t.Fatal("unknown or withdrawn setpoint reached a setting owner")
	}
}

func assertDHWSetpointCall(t *testing.T, call roomModeRequest, circuit string) {
	t.Helper()
	r := call.request
	if r.AssetID != semreg.AssetID("asset:"+circuit) || r.BindingID != semreg.NativeBindingID("binding:"+circuit) ||
		r.Operation.ID != "thermal.dhw.operation_set_temperature_setpoint" || r.Timeout <= 0 ||
		len(r.Arguments) != 2 || r.Arguments[0].ID != "thermal.dhw.key_temperature_setpoint" ||
		r.Arguments[0].Value.Quantity == nil || r.Arguments[0].Value.Quantity.Number.Coefficient != "2" ||
		r.Arguments[1].ID != "thermal.dhw.setpoint_temperature_value" || r.Arguments[1].Value.Quantity == nil ||
		r.Arguments[1].Value.Quantity.Number != (semreg.Decimal{Coefficient: "29515", Exponent10: -2}) {
		t.Fatalf("wrong addressed owner call for %s: %+v", circuit, call)
	}
}

func readDHWTemperatureMeasurementID(t *testing.T, peer *vehicleReader, circuit []uint) uint {
	t.Helper()
	address := peer.discovery(t).server(t, circuit, "Measurement")
	var response struct {
		Records []struct {
			MeasurementID uint   `json:"measurementId"`
			Scope         string `json:"scopeType"`
		} `json:"measurementDescriptionData"`
	}
	peer.read(t, address, "measurementDescriptionListData", &response)
	if len(response.Records) != 1 || response.Records[0].Scope != "dhwTemperature" {
		t.Fatalf("unexpected DHW measurement description: %+v", response)
	}
	return response.Records[0].MeasurementID
}

func assertDHWSetpointDescription(t *testing.T, peer *vehicleReader, address vehicleWireAddress, measurementID uint) {
	t.Helper()
	var response struct {
		Records []struct {
			MeasurementID uint   `json:"measurementId"`
			Scope         string `json:"scopeType"`
		} `json:"setpointDescriptionData"`
	}
	peer.read(t, address, "setpointDescriptionListData", &response)
	if len(response.Records) != 2 {
		t.Fatalf("setpoint description records: %+v", response)
	}
	for _, record := range response.Records {
		if record.MeasurementID != measurementID || record.Scope != "dhwTemperature" {
			t.Fatalf("unexpected DHW setpoint description: %+v", record)
		}
	}
}

func dhwTemperatureSetpointInput() *vehicleCutInput {
	input := &vehicleCutInput{
		pages: map[semreg.Digest]graph.LensResult{}, commits: map[semreg.Digest]semdriver.SemanticCut{},
		next: make(chan semdriver.SemanticCut), resume: make(chan struct{}),
	}
	for _, name := range []semreg.Digest{"bare", "withdraw", "withdraw-mode"} {
		ref := graph.CutRef{CutID: name, Completeness: graph.CutComplete}
		page := graph.LensResult{Cut: ref}
		cut := semdriver.SemanticCut{Ref: ref}
		for index, circuit := range []string{"circuit-a", "circuit-b"} {
			snapshot, modeRoute := roomModeFixture(circuit)
			snapshot.Resources[0].Kind = "resource.domestic_hot_water"
			facts, settings, capability := roomSetpointFixture(circuit, index, "temperature")
			modeFacts := dhwSetpointModeFacts(circuit)
			modeCapability := snapshot.Capabilities[0]
			modeCapability.Definition.ID = "thermal.capability.set_dhw_mode"
			modeCapability.Constraints = []semreg.TypedField{{ID: modeFacts[1].Key.FactID, Value: *modeFacts[1].Candidates[0].Value}}
			modeRoute.For.Key.FactID = modeFacts[0].Key.FactID
			modeRoute.For.Key.Dimensions = modeFacts[0].Key.Dimensions
			modeRoute.Operation.ID = "thermal.operation.set_dhw_mode"
			modeRoute.Owner.For = modeRoute.For
			snapshot.Capabilities = []semreg.CapabilityInstance{capability, modeCapability}
			page.Resources = append(page.Resources, graph.LensResource{AssetID: snapshot.AssetID, Resource: snapshot.Resources[0]})
			page.Facts = append(page.Facts, facts...)
			page.Facts = append(page.Facts, modeFacts...)
			if name != "withdraw-mode" || index != 0 {
				cut.SettingRoutes = append(cut.SettingRoutes, modeRoute)
			}
			if index == 0 {
				value := roomSetpointQuantity("32315", -2, "unit.kelvin")
				measurement := vehicleFact("thermal.measurement.dhw_temperature", "", &value)
				measurement.Subject, measurement.AssetID = snapshot.Resources[0].ResourceID, snapshot.AssetID
				measurement.Key.Dimensions = []semreg.Dimension{{
					ID: "thermal.dimension.dhw", Value: semreg.Value{Kind: semreg.ValueText, Text: &circuit},
				}}
				page.Facts = append(page.Facts, measurement)
			}
			cut.Snapshots = append(cut.Snapshots, snapshot)
			if name != "withdraw" || index != 0 {
				cut.SettingRoutes = append(cut.SettingRoutes, settings...)
			}
		}
		input.pages[name], input.commits[name] = page, cut
	}
	return input
}

func dhwSetpointModeFacts(circuit string) []graph.LensFact {
	const mode = "thermal.mode.dhw"
	const supported = mode + "_supported"
	facts := []graph.LensFact{
		vehicleFact(mode, "", &semreg.Value{Kind: semreg.ValueSymbol,
			Symbol: &semreg.Symbol{Namespace: mode, Token: "on", Known: true}}),
		vehicleFact(supported, "", &semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
			{Namespace: supported, Token: "auto", Known: true}, {Namespace: supported, Token: "on", Known: true},
		}}),
	}
	for i := range facts {
		facts[i].Subject, facts[i].AssetID = semreg.ResourceID(circuit), semreg.AssetID("asset:"+circuit)
		facts[i].Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.dhw", Value: semreg.Value{Kind: semreg.ValueText, Text: &circuit}}}
	}
	return facts
}

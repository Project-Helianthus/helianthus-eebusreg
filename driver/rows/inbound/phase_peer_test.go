package inbound

import (
	"encoding/json"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipmocks "github.com/Project-Helianthus/helianthus-ship-go/mocks"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type peerPayloads chan []byte

func (p peerPayloads) writer(t *testing.T) shipapi.ShipConnectionDataWriterInterface {
	t.Helper()
	writer := shipmocks.NewShipConnectionDataWriterInterface(t)
	writer.EXPECT().WriteShipMessageWithPayload("mock.Anything").Run(func(message []byte) {
		p <- append([]byte(nil), message...)
	}).Return().Maybe()
	return writer
}

func drainPeerPayloads(t *testing.T, toEV, toCEM peerPayloads, ev, cem shipapi.ShipConnectionDataReaderInterface) []model.CmdType {
	t.Helper()
	var writes []model.CmdType
	for {
		select {
		case message := <-toEV:
			var frame model.Datagram
			if err := json.Unmarshal(message, &frame); err != nil {
				t.Fatal(err)
			}
			if equalPointer(frame.Datagram.Header.CmdClassifier, model.CmdClassifierTypeWrite) {
				writes = append(writes, frame.Datagram.Payload.Cmd...)
			}
			ev.HandleShipPayloadMessage(message)
		case message := <-toCEM:
			cem.HandleShipPayloadMessage(message)
		default:
			return writes
		}
	}
}

func TestPhaseCommandsAcrossPeer(t *testing.T) {
	const limits = model.FunctionTypeLoadControlLimitListData
	const descriptions = model.FunctionTypeLoadControlLimitDescriptionListData
	const parameters = model.FunctionTypeElectricalConnectionParameterDescriptionListData
	const phase = model.ElectricalConnectionPhaseNameTypeA
	routes := []struct {
		operation, argument semreg.DefinitionID
		useCase             model.UseCaseNameType
		id                  model.LoadControlLimitIdType
		category            model.LoadControlCategoryType
		scope               model.ScopeTypeType
	}{
		{"evse.operation.set_allocated_current_phase", "evse.limit.allocated_current_phase",
			model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment, 1, "obligation", "overloadProtection"},
		{"evse.operation.set_recommended_current_phase", "evse.limit.recommended_current_phase",
			model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging, 2, "recommendation", "selfConsumption"},
	}

	cem := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", model.DeviceTypeTypeEnergyManagementSystem, "")
	ev := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-ev", model.DeviceTypeTypeChargingStation, "")
	addr := []model.AddressEntityType{1}
	cemEntity := spine.NewEntityLocal(cem, model.EntityTypeTypeCEM, addr, 0)
	evEntity := spine.NewEntityLocal(ev, model.EntityTypeTypeEV, addr, 0)
	client := spine.NewFeatureLocal(1, cemEntity, model.FeatureTypeTypeLoadControl, model.RoleTypeClient)
	circuitClient := spine.NewFeatureLocal(2, cemEntity, model.FeatureTypeTypeElectricalConnection, model.RoleTypeClient)
	server := spine.NewFeatureLocal(1, evEntity, model.FeatureTypeTypeLoadControl, model.RoleTypeServer)
	circuit := spine.NewFeatureLocal(2, evEntity, model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	server.AddFunctionType(limits, true, true)
	server.AddFunctionType(descriptions, true, false)
	circuit.AddFunctionType(parameters, true, false)
	cemEntity.AddFeature(client)
	cemEntity.AddFeature(circuitClient)
	evEntity.AddFeature(server)
	evEntity.AddFeature(circuit)
	cem.AddEntity(cemEntity)
	ev.AddEntity(evEntity)

	var catalog model.LoadControlLimitDescriptionListDataType
	var initial model.LoadControlLimitListDataType
	for _, route := range routes {
		catalog.LoadControlLimitDescriptionData = append(catalog.LoadControlLimitDescriptionData, model.LoadControlLimitDescriptionDataType{
			LimitId: &route.id, LimitType: pointer(model.LoadControlLimitTypeTypeMaxValueLimit),
			LimitCategory: &route.category, ScopeType: &route.scope, Unit: pointer(model.UnitOfMeasurementTypeA),
			MeasurementId: pointer(model.MeasurementIdType(5)),
		})
		initial.LoadControlLimitData = append(initial.LoadControlLimitData, model.LoadControlLimitDataType{
			LimitId: &route.id, IsLimitChangeable: pointer(true), IsLimitActive: pointer(false), Value: model.NewScaledNumberType(float64(route.id)),
		})
	}
	server.SetData(descriptions, &catalog)
	server.SetData(limits, &initial)
	circuit.SetData(parameters, &model.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []model.ElectricalConnectionParameterDescriptionDataType{{
			ParameterId: pointer(model.ElectricalConnectionParameterIdType(1)), MeasurementId: pointer(model.MeasurementIdType(5)),
			AcMeasuredPhases: pointer(phase),
		}},
	})

	toEV, toCEM := make(peerPayloads, 32), make(peerPayloads, 32)
	cemReceiver := cem.SetupRemoteDevice("synthetic-ev", toEV.writer(t))
	evReceiver := ev.SetupRemoteDevice("synthetic-cem", toCEM.writer(t))
	t.Cleanup(func() {
		cem.RemoveRemoteDevice("synthetic-ev")
		ev.RemoveRemoteDevice("synthetic-cem")
	})
	pump := func() []model.CmdType { return drainPeerPayloads(t, toEV, toCEM, evReceiver, cemReceiver) }
	pump()
	remote := cem.RemoteDeviceForSki("synthetic-ev").Entity(addr)
	if remote == nil {
		t.Fatal("EV entity missing from discovery")
	}
	target := remote.FeatureOfTypeAndRole(model.FeatureTypeTypeLoadControl, model.RoleTypeServer)
	remoteCircuit := remote.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer)
	if target == nil || remoteCircuit == nil {
		t.Fatal("EV features missing from discovery")
	}
	if _, err := client.BindToRemote(target.Address()); err != nil {
		t.Fatal(err)
	}
	pump()
	if got := ev.BindingManager().BindingsOnFeature(*server.Address()); len(got) != 1 {
		t.Fatalf("peer binding count = %d", len(got))
	}
	if _, err := client.RequestRemoteData(descriptions, nil, nil, target); err != nil {
		t.Fatal(err)
	}
	if _, err := circuitClient.RequestRemoteData(parameters, nil, nil, remoteCircuit); err != nil {
		t.Fatal(err)
	}
	pump()
	observedDescriptions, ok := target.DataCopy(descriptions).(*model.LoadControlLimitDescriptionListDataType)
	observedParameters, paramsOK := remoteCircuit.DataCopy(parameters).(*model.ElectricalConnectionParameterDescriptionListDataType)
	if !ok || observedDescriptions == nil || !paramsOK || observedParameters == nil ||
		len(observedParameters.ElectricalConnectionParameterDescriptionData) != 1 {
		t.Fatal("EV did not return phase and limit descriptions")
	}
	parameter := observedParameters.ElectricalConnectionParameterDescriptionData[0]

	for _, route := range routes {
		row, ok := SelectCommand(route.operation, true, route.useCase, []uint{1}, route.argument)
		if !ok || row.Feature != model.FeatureTypeTypeLoadControl || row.Function != limits {
			t.Fatalf("%s route = %+v, admitted %v", route.operation, row, ok)
		}
		var matches []model.LoadControlLimitIdType
		for _, description := range observedDescriptions.LoadControlLimitDescriptionData {
			if row.MatchesPhaseLimit(description, parameter, phase) {
				matches = append(matches, *description.LimitId)
			}
		}
		if len(matches) != 1 || matches[0] != route.id {
			t.Fatalf("%s matched limits %v, want %d", route.operation, matches, route.id)
		}
		value := model.NewScaledNumberType(9.5)
		for _, payload := range []*model.ScaledNumberType{value, nil} {
			active := payload != nil
			if _, err := remote.Device().Sender().Write(client.Address(), target.Address(), PhaseLimitWrite(matches[0], payload)); err != nil {
				t.Fatal(err)
			}
			writes := pump()
			if len(writes) != 1 || !equalPointer(writes[0].Function, limits) || writes[0].LoadControlLimitListData == nil ||
				len(writes[0].LoadControlLimitListData.LoadControlLimitData) != 1 {
				t.Fatalf("unexpected writes: %+v", writes)
			}
			sent := writes[0].LoadControlLimitListData.LoadControlLimitData[0]
			if !equalPointer(sent.LimitId, route.id) || !equalPointer(sent.IsLimitActive, active) ||
				(active && (sent.Value == nil || sent.Value.GetValue() != 9.5)) || (!active && sent.Value != nil) {
				t.Fatalf("incorrect native command: %+v", sent)
			}
			if _, err := client.RequestRemoteData(limits, nil, nil, target); err != nil {
				t.Fatal(err)
			}
			pump()
			observed, ok := target.DataCopy(limits).(*model.LoadControlLimitListDataType)
			if !ok || observed == nil {
				t.Fatal("peer readback missing")
			}
			readback, ok := ReadPhaseLimit(*observed, route.id)
			if !ok || !equalPointer(readback.IsLimitActive, active) ||
				(active && (readback.Value == nil || readback.Value.GetValue() != 9.5)) {
				t.Fatalf("incorrect readback: %+v, found %v", readback, ok)
			}
			sibling, found := ReadPhaseLimit(*observed, 3-route.id)
			if !found || !equalPointer(sibling.IsLimitActive, false) {
				t.Fatalf("sibling limit changed: %+v, found %v", sibling, found)
			}
		}
	}
}

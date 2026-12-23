package eebusfacade_test

import (
	"fmt"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func pairedCharger(got *monitoredSite, station, vehicle []uint, amps, watts, connectedPhases int64) {
	stated := uint(connectedPhases)
	connection := connected("")
	connection.ElectricalConnectionDescriptionData[0].AcConnectedPhases = &stated
	got.peer.Send(vehicle, reply, descriptions(current(1), power(2, model.ScopeTypeTypeACPower), energy(3, model.ScopeTypeTypeCharge)))
	got.peer.Send(vehicle, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 1, 2))
	got.peer.Send(vehicle, reply, connection)
	got.peer.Send(vehicle, reply, values(1, amps, 2, watts, 3, watts/2))
	operating := model.DeviceDiagnosisOperatingStateTypeNormalOperation
	got.peer.Send(vehicle, reply, &model.DeviceDiagnosisStateDataType{OperatingState: &operating})
	identifier, kind := model.IdentificationIdType(1), model.IdentificationTypeTypeEui48
	name := model.IdentificationValueType(fmt.Sprintf("synthetic-vehicle-%d", amps))
	got.peer.Send(vehicle, reply, &model.IdentificationListDataType{IdentificationData: []model.IdentificationDataType{
		{IdentificationId: &identifier, IdentificationType: &kind, IdentificationValue: &name},
	}})
	parameter, scope := model.ElectricalConnectionParameterIdType(7), model.ScopeTypeTypeACPowerTotal
	link := model.ElectricalConnectionIdType(1)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []model.ElectricalConnectionParameterDescriptionDataType{
			{ElectricalConnectionId: &link, ParameterId: &parameter, ScopeType: &scope},
		},
	})
	lowest, highest := model.NumberType(1400), model.NumberType(amps*1000)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionPermittedValueSetListDataType{
		ElectricalConnectionPermittedValueSetData: []model.ElectricalConnectionPermittedValueSetDataType{{
			ElectricalConnectionId: &link, ParameterId: &parameter,
			PermittedValueSet: []model.ScaledNumberSetType{{Range: []model.ScaledNumberRangeType{{
				Min: &model.ScaledNumberType{Number: &lowest}, Max: &model.ScaledNumberType{Number: &highest},
			}}}},
		}},
	})
}

func TestPairedTwoChargersKeepTheirOwnVehicle(t *testing.T) {
	got := openMonitoredSite(t)
	first, second := []uint{1}, []uint{2}
	firstVehicle, secondVehicle := []uint{1, 1}, []uint{2, 1}
	var supports []eebusfacade.MonitoredSupportForTest
	for _, pair := range [][2][]uint{{first, firstVehicle}, {second, secondVehicle}} {
		got.peer.Add(model.EntityTypeTypeEVSE, pair[0]...)
		got.peer.Add(model.EntityTypeTypeEV, pair[1]...)
		supports = append(supports,
			eebusfacade.MonitoredSupportForTest{Entity: pair[0], Actor: model.UseCaseActorTypeEVSE,
				UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 2},
			eebusfacade.MonitoredSupportForTest{Entity: pair[1], Actor: model.UseCaseActorTypeEV,
				UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
			eebusfacade.MonitoredSupportForTest{Entity: pair[1], Actor: model.UseCaseActorTypeEV,
				UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
		)
	}
	got.peer.Announce(supports...)
	pairedCharger(got, first, firstVehicle, 16, 3600, 3)
	pairedCharger(got, second, secondVehicle, 10, 2300, 1)
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected", "connected"},
		"connector evse.ac.connected_phases":   {"1 one", "3 one"},
		"phase evse.ac.current":                {"16 ampere", "1e1 ampere"},
		"phase evse.ac.active_power":           {"23e2 watt", "36e2 watt"},
		"charging_session evse.energy.session": {"414e4 joule", "648e4 joule"},
		"connector evse.status.charging":       {"charging", "charging"},
		"connector evse.status.state":          {"plugged_in_charging", "plugged_in_charging"},
		"vehicle evse.vehicle.identifier":      {"synthetic-vehicle-10", "synthetic-vehicle-16"},
		"vehicle evse.vehicle.maximum_power":   {"16e3 watt", "1e4 watt"},
	})

	got.peer.Remove(secondVehicle...)
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected", "disconnected"},
		"phase evse.ac.current":                {"16 ampere"},
		"charging_session evse.energy.session": {"648e4 joule"},
	})

	got.peer.Remove(firstVehicle...)
	got.require(map[string][]string{
		"connector evse.status.connection": {"disconnected", "disconnected"},
	})
	got.disconnect()
	if facts := got.read(); len(facts) != 0 {
		t.Fatalf("facts after disconnect = %q", facts)
	}
}

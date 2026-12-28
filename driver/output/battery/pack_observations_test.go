package battery

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestServePackObservations(t *testing.T) {
	node := preparedBattery(t, "ElectricalStorage")
	if err := node.AddBatteryPack("d"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := node.RemoveEntity("d"); err != nil {
			t.Error(err)
		}
	})
	facts := []fact{
		{Element: "storage.state.soc", Value: quantity("64", -2, ratio), Assertion: semreg.AssertionObserved},
		{Element: "storage.pack.power", Value: quantity("-49", 1, watt), Assertion: semreg.AssertionInferred},
		{Element: "storage.pack.current", Value: quantity("-95", -1, "unit.ampere"), Assertion: semreg.AssertionObserved},
		{Element: "storage.pack.voltage", Assertion: semreg.AssertionObserved},
	}
	losses, err := Serve(node, "d", "resource.battery_pack", facts)
	if err != nil || !slices.Equal(losses, []string{"storage.pack.voltage"}) {
		t.Fatalf("pack losses %v, error %v", losses, err)
	}
	if node.HasUseCaseSupport("d", "Battery", "monitoringOfBattery") {
		t.Fatal("pack observations announced Monitoring of Battery")
	}
	if got := node.ObservedServerFeatures("d"); !slices.Equal(got, []string{"ElectricalConnection", "Measurement"}) {
		t.Fatalf("pack features %v", got)
	}

	_, entity := resolveEntity(node, "d")
	for _, feature := range entity.Features() {
		for function, operations := range feature.Operations() {
			if operations.Write() {
				t.Errorf("pack function %s accepts a write", function)
			}
		}
	}
	peer := remotePeer(serverFeature(entity, "Measurement"), model.EntityTypeTypeCEM)
	peer.read(t, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}})
	descriptions := peer.reply.MeasurementDescriptionListData.MeasurementDescriptionData
	peer.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
	values := peer.reply.MeasurementListData.MeasurementData
	want := []struct {
		scope  model.ScopeTypeType
		unit   model.UnitOfMeasurementType
		source model.MeasurementValueSourceType
		value  float64
	}{
		{"stateOfCharge", "pct", "calculatedValue", 64},
		{"dcPower", "W", "calculatedValue", -490},
		{"dcCurrent", "A", "measuredValue", -9.5},
		{"dcVoltage", "V", "", 0},
	}
	if len(descriptions) != len(want) || len(values) != len(want) {
		t.Fatalf("pack points %+v, values %+v", descriptions, values)
	}
	for index, row := range want {
		description, value := descriptions[index], values[index]
		if *description.ScopeType != row.scope || *description.Unit != row.unit || *description.MeasurementId != *value.MeasurementId ||
			description.Description == nil || *description.Description != "battery pack" {
			t.Fatalf("pack point %d: %+v", index, description)
		}
		if row.source == "" {
			if value.Value != nil || value.ValueState == nil || *value.ValueState != "error" {
				t.Fatalf("unknown %s was published as %+v", row.scope, value)
			}
			continue
		}
		if value.Value == nil || value.Value.GetValue() != row.value || value.ValueSource == nil || *value.ValueSource != row.source {
			t.Fatalf("%s value %+v, want %g", row.scope, value, row.value)
		}
	}

	electrical := remotePeer(serverFeature(entity, "ElectricalConnection"), model.EntityTypeTypeCEM)
	electrical.read(t, model.CmdType{ElectricalConnectionDescriptionListData: &model.ElectricalConnectionDescriptionListDataType{}})
	connections := electrical.reply.ElectricalConnectionDescriptionListData.ElectricalConnectionDescriptionData
	if len(connections) != 1 || *connections[0].PowerSupplyType != "dc" || *connections[0].PositiveEnergyDirection != "consume" {
		t.Fatalf("pack connection %+v", connections)
	}
	electrical.read(t, model.CmdType{ElectricalConnectionCharacteristicListData: &model.ElectricalConnectionCharacteristicListDataType{}})
	if got := electrical.reply.ElectricalConnectionCharacteristicListData; got != nil && len(got.ElectricalConnectionCharacteristicData) != 0 {
		t.Fatalf("pack claims nominal characteristics %+v", got)
	}

	if _, err := Serve(node, "c", "resource.battery", facts[:1]); err != nil {
		t.Fatal(err)
	}
	_, monitored := resolveEntity(node, "c")
	battery := remotePeer(serverFeature(monitored, "Measurement"), model.EntityTypeTypeCEM)
	battery.read(t, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}})
	if got := battery.reply.MeasurementDescriptionListData.MeasurementDescriptionData; len(got) != 1 || got[0].Description != nil {
		t.Fatalf("battery measurement was labelled as a pack: %+v", got)
	}
}

func TestServePackRejectsAnotherPlace(t *testing.T) {
	for _, tc := range []struct{ name, kind, address, parent, resource string }{
		{"battery under an inverter", "Battery", "c", "b", "resource.battery_pack"},
		{"inverter", "Inverter", "d", "", "resource.battery_pack"},
		{"missing entity", "", "e", "", "resource.battery_pack"},
		{"battery announced without servers", "Battery", "d", "", "resource.battery_pack"},
		{"pack as battery", "Battery", "d", "", "resource.battery"},
		{"module", "Battery", "d", "", "resource.battery_module"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := preparedBattery(t, "PVESHybrid")
			if tc.kind != "" {
				if err := node.AddEntity(tc.kind, tc.address, tc.parent); err != nil {
					t.Fatal(err)
				}
			}
			facts := []fact{{Element: "storage.pack.current", Value: quantity("3", 0, "unit.ampere")}}
			if _, err := Serve(node, tc.address, tc.resource, facts); err == nil {
				t.Fatal("pack observation was served")
			}
			if got := node.ObservedServerFeatures(tc.address); len(got) != 0 {
				t.Fatalf("rejected observation left features %v", got)
			}
		})
	}
}

package battery

import (
	"errors"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestServePackObservations(t *testing.T) {
	node := preparedBattery(t, "ElectricalStorage")
	pack, err := node.PrepareBatteryPack("d")
	if err != nil {
		t.Fatal(err)
	}
	if err := node.AddBatteryPack("d", pack); err != nil {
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

// refusingEntity rejects every write of one function.
type refusingEntity struct {
	spineapi.EntityLocalInterface
	function model.FunctionType
}

type refusingFeature struct {
	spineapi.FeatureLocalInterface
	function model.FunctionType
}

func (entity refusingEntity) FeatureOfTypeAndRole(kind model.FeatureTypeType, role model.RoleType) spineapi.FeatureLocalInterface {
	return refusingFeature{entity.EntityLocalInterface.FeatureOfTypeAndRole(kind, role), entity.function}
}

func (feature refusingFeature) UpdateData(function model.FunctionType, data any, partial, deleted *model.FilterType) *model.ErrorType {
	if function == feature.function {
		return model.NewErrorTypeFromString("synthetic write failure")
	}
	return feature.FeatureLocalInterface.UpdateData(function, data, partial, deleted)
}

func (feature refusingFeature) StoreData(function model.FunctionType, data any) *model.ErrorType {
	if function == feature.function {
		return model.NewErrorTypeFromString("synthetic write failure")
	}
	return feature.FeatureLocalInterface.(interface {
		StoreData(model.FunctionType, any) *model.ErrorType
	}).StoreData(function, data)
}

// A prepared pack holds its readings before the node knows it, and a reading
// that cannot be stored leaves neither an entity nor a value behind.
func TestServePreparedPack(t *testing.T) {
	node := preparedBattery(t, "ElectricalStorage")
	facts := []fact{{Element: "storage.pack.current", Value: quantity("3", 0, "unit.ampere"), Assertion: semreg.AssertionObserved}}
	for _, function := range []model.FunctionType{
		model.FunctionTypeElectricalConnectionDescriptionListData, model.FunctionTypeElectricalConnectionParameterDescriptionListData,
		model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData,
	} {
		pack, err := node.PrepareBatteryPack("d")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Serve(refusingEntity{pack, function}, "d", "resource.battery_pack", facts); err == nil {
			t.Fatalf("a refused %s was reported as served", function)
		}
		if node.EntityOnDevice("d") {
			t.Fatalf("a refused %s left the pack on the device", function)
		}
	}
	pack, err := node.PrepareBatteryPack("d")
	if err != nil {
		t.Fatal(err)
	}
	server := serverFeature(pack, "Measurement")
	if got := localData[model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData); len(got.MeasurementData) != 0 {
		t.Fatalf("a new pack holds readings %+v", got)
	}
	if losses, err := Serve(pack, "d", "resource.battery_pack", facts); err != nil || len(losses) != 0 {
		t.Fatalf("prepared pack losses %v, error %v", losses, err)
	}
	if _, err := Serve(pack, "d", "resource.battery", facts); err == nil {
		t.Fatal("a prepared pack was served as a battery")
	}
	if node.EntityOnDevice("d") {
		t.Fatal("serving a prepared pack added it")
	}
	got := localData[model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData).MeasurementData
	if len(got) != 1 || got[0].Value == nil || got[0].Value.GetValue() != 3 {
		t.Fatalf("prepared readings %+v", got)
	}
}

// notifiedCopy merges each notification into the peer's own copy of the server,
// as the receiving stack does, and never reads again.
type notifiedCopy struct {
	spineapi.SenderInterface
	server   spineapi.FeatureRemoteInterface
	received []*model.CmdData
}

func (peer *notifiedCopy) Notify(_, _ *model.FeatureAddressType, command model.CmdType) (*model.MsgCounterType, error) {
	data, err := command.Data()
	if err != nil {
		return nil, err
	}
	peer.received = append(peer.received, data)
	partial, deleted := command.ExtractFilter()
	if _, failure := peer.server.UpdateData(true, *data.Function, data.Value, partial, deleted); failure != nil {
		return nil, errors.New(failure.String())
	}
	return nil, nil
}

// The copy of a subscribed peer follows a current that is withdrawn and then
// restored, and keeps the voltage that did not change.
func TestServeWithdrawalAndRecoveryReachSubscribedCopy(t *testing.T) {
	const function = model.FunctionTypeMeasurementListData
	for _, tc := range []struct{ kind, address string }{{"resource.battery_pack", "d"}, {"resource.battery", "c"}} {
		t.Run(tc.kind, func(t *testing.T) {
			node := preparedBattery(t, "ElectricalStorage")
			pack, err := node.PrepareBatteryPack("d")
			if err != nil {
				t.Fatal(err)
			}
			if err := node.AddBatteryPack("d", pack); err != nil {
				t.Fatal(err)
			}
			known := fact{Element: "storage.pack.current", Value: quantity("7", 0, "unit.ampere"), Assertion: semreg.AssertionObserved}
			voltage := fact{Element: "storage.pack.voltage", Value: quantity("51", 0, "unit.volt"), Assertion: semreg.AssertionObserved}
			if _, err := Serve(node, tc.address, tc.kind, []fact{known, voltage}); err != nil {
				t.Fatal(err)
			}
			_, entity := resolveEntity(node, tc.address)
			server := serverFeature(entity, model.FeatureTypeTypeMeasurement)

			peer := &notifiedCopy{}
			device := spine.NewDeviceRemote(server.Device(), "synthetic-subscriber", peer)
			remote := spine.NewEntityRemote(device, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
			device.AddEntity(remote)
			client := spine.NewFeatureRemote(1, remote, server.Type(), model.RoleTypeClient)
			remote.AddFeature(client)
			peer.server = spine.NewFeatureRemote(2, remote, server.Type(), model.RoleTypeServer)
			if _, failure := peer.server.UpdateData(true, function, server.DataCopy(function), nil, nil); failure != nil {
				t.Fatal(failure)
			}
			manager := server.Device().SubscriptionManager()
			if err := manager.AddSubscription(device, model.SubscriptionManagementRequestCallType{
				ClientAddress: client.Address(), ServerAddress: server.Address(), ServerFeatureType: ptr(server.Type()),
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(device) })

			for index, step := range []struct {
				name    string
				current fact
			}{{"withdrawn", fact{Element: known.Element}}, {"restored", known}} {
				if _, err := Serve(node, tc.address, tc.kind, []fact{step.current, voltage}); err != nil {
					t.Fatal(err)
				}
				if len(peer.received) != index+1 || *peer.received[index].Function != function {
					t.Fatalf("%s: %d notifications, want %d of the measurements", step.name, len(peer.received), index+1)
				}
				rows := peer.server.DataCopy(function).(*model.MeasurementListDataType).MeasurementData
				if len(rows) != 2 || rows[1].Value == nil || rows[1].Value.GetValue() != 51 || rows[1].ValueState != nil {
					t.Fatalf("%s: the voltage did not survive in %+v", step.name, rows)
				}
				current := rows[0]
				if step.name == "withdrawn" {
					if current.Value != nil || current.ValueState == nil || *current.ValueState != model.MeasurementValueStateTypeError {
						t.Fatalf("withdrawn current is held as value %v, state %v", current.Value, current.ValueState)
					}
				} else if current.Value == nil || current.Value.GetValue() != 7 || current.ValueState != nil {
					t.Fatalf("restored current is held as value %v, state %v", current.Value, current.ValueState)
				}
			}
		})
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

package heating

import (
	"reflect"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestPeerReadsEquipmentTemperatureOnItsSensor(t *testing.T) {
	for _, tc := range []struct {
		name, element string
		scope         model.ScopeTypeType
		commodity     model.CommodityTypeType
	}{
		{"terminal unit", "thermal.measurement.terminal_unit_air_temperature", "", "air"},
		{"heat generator", "thermal.measurement.heat_generator_flow_temperature", "flowTemperature", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := preparedNode(t)
			serve := func(value semreg.Value, assertion semreg.AssertionKind) []string {
				t.Helper()
				losses, err := ServeTemperature(node, "f", []fact{{Element: tc.element, Value: value, Assertion: assertion}})
				if err != nil {
					t.Fatal(err)
				}
				return losses
			}
			watt := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Unit: "unit.watt", Number: semreg.Decimal{Coefficient: "29515", Exponent10: -2}}}
			for name, value := range map[string]semreg.Value{"absent": {}, "wrong unit": watt} {
				if losses := serve(value, semreg.AssertionObserved); !slices.Equal(losses, []string{tc.element}) {
					t.Fatalf("%s value losses %v", name, losses)
				}
				if len(node.ServerFeatures("f")) != 0 {
					t.Fatalf("%s value created %v", name, node.ServerFeatures("f"))
				}
			}

			if losses := serve(temperature("31315", -2), semreg.AssertionObserved); len(losses) != 0 {
				t.Fatalf("losses %v", losses)
			}
			if features := node.ServerFeatures("f"); !slices.Equal(features, []string{"measurement"}) {
				t.Fatalf("server features %v", features)
			}
			peer := featurePeer(t, node, "f", model.FeatureTypeTypeMeasurement)
			peer.read(t, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}})
			want := model.MeasurementDescriptionDataType{MeasurementId: ptr(model.MeasurementIdType(1)),
				MeasurementType: ptr(model.MeasurementTypeTypeTemperature), Unit: ptr(model.UnitOfMeasurementTypedegC)}
			if tc.scope != "" {
				want.ScopeType = ptr(tc.scope)
			}
			if tc.commodity != "" {
				want.CommodityType = ptr(tc.commodity)
			}
			if got := peer.reply.MeasurementDescriptionListData.MeasurementDescriptionData; !reflect.DeepEqual(got, []model.MeasurementDescriptionDataType{want}) {
				t.Fatalf("description %+v, want %+v", got, want)
			}
			read := func() model.MeasurementDataType {
				t.Helper()
				peer.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
				rows := peer.reply.MeasurementListData.MeasurementData
				if len(rows) != 1 {
					t.Fatalf("measurement rows %+v", rows)
				}
				return rows[0]
			}
			if row := read(); row.Value == nil || row.Value.GetValue() != 40 || *row.ValueSource != model.MeasurementValueSourceTypeMeasuredValue ||
				*row.ValueState != model.MeasurementValueStateTypeNormal {
				t.Fatalf("observed row %+v", row)
			}
			serve(temperature("31415", -2), semreg.AssertionInferred)
			if row := read(); row.Value == nil || row.Value.GetValue() != 41 || *row.ValueSource != model.MeasurementValueSourceTypeCalculatedValue {
				t.Fatalf("inferred row %+v", row)
			}

			peer.bind(t)
			written := model.MeasurementDataType{MeasurementId: ptr(model.MeasurementIdType(1)), Value: model.NewScaledNumberType(5)}
			if err := peer.command(model.CmdClassifierTypeWrite, model.CmdType{MeasurementListData: &model.MeasurementListDataType{MeasurementData: []model.MeasurementDataType{written}}}); err == nil {
				t.Fatal("a peer write of the reading was admitted")
			}
			if row := read(); row.Value == nil || row.Value.GetValue() != 41 {
				t.Fatalf("peer write changed the reading to %+v", row)
			}

			if losses := serve(semreg.Value{}, ""); !slices.Equal(losses, []string{tc.element}) {
				t.Fatalf("withdrawal losses %v", losses)
			}
			if row := read(); row.Value != nil || *row.ValueState != model.MeasurementValueStateTypeError {
				t.Fatalf("withdrawn row %+v", row)
			}

			entity := outputEntity(node, "f")
			management := remotePeer(entity.Device().NodeManagement(), model.EntityTypeTypeCEM)
			management.read(t, model.CmdType{NodeManagementUseCaseData: &model.NodeManagementUseCaseDataType{}})
			if data := management.reply.NodeManagementUseCaseData; data != nil {
				for _, item := range data.UseCaseInformation {
					if item.Address != nil && slices.Equal(item.Address.Entity, entity.Address().Entity) {
						t.Fatalf("equipment temperature announced %+v", item)
					}
				}
			}
			for _, address := range []string{"b", "c", "g"} {
				if features := node.ServerFeatures(address); len(features) != 0 {
					t.Fatalf("reading reached entity %s: %v", address, features)
				}
			}
		})
	}
}

func TestSubscribedPeerLearnsEquipmentSensorMeasurement(t *testing.T) {
	for _, element := range []string{
		"thermal.measurement.terminal_unit_air_temperature", "thermal.measurement.heat_generator_flow_temperature",
	} {
		t.Run(element, func(t *testing.T) {
			node := preparedNode(t)
			local := outputEntity(node, "f").Device()
			peer := remotePeer(local.NodeManagement(), model.EntityTypeTypeCEM)
			manager := local.SubscriptionManager()
			if err := manager.AddSubscription(peer.device, model.SubscriptionManagementRequestCallType{
				ClientAddress: peer.client.Address(), ServerAddress: peer.server.Address(), ServerFeatureType: ptr(peer.server.Type()),
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(peer.device) })

			// The mirror is the peer's view, built from notifications alone.
			mirror := spine.NewDeviceRemote(local, "synthetic-output", peer.peerSender)
			mirror.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
				DeviceAddress: &model.DeviceAddressType{Device: local.Address()},
			})
			// announced holds the feature count of each entity the peer sees as new.
			var announced []int
			follow := func() int {
				t.Helper()
				updates := 0
				for _, cmd := range peer.notifications {
					data := cmd.NodeManagementDetailedDiscoveryData
					if data == nil {
						continue
					}
					updates++
					for _, entity := range data.EntityInformation {
						if *entity.Description.LastStateChange == model.NetworkManagementStateChangeTypeRemoved {
							mirror.RemoveEntityByAddress(entity.Description.EntityAddress.Entity)
							continue
						}
						added, err := mirror.AddEntityAndFeatures(false, data)
						if err != nil {
							t.Fatal(err)
						}
						for _, entity := range added {
							announced = append(announced, len(entity.Features()))
						}
					}
				}
				peer.notifications = nil
				return updates
			}
			serve := func(value semreg.Value) {
				t.Helper()
				if _, err := ServeTemperature(node, "h", []fact{{Element: element, Value: value, Assertion: semreg.AssertionObserved}}); err != nil {
					t.Fatal(err)
				}
			}

			if err := node.AddEntity("TemperatureSensor", "h", ""); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := node.RemoveEntity("h"); err != nil {
					t.Error(err)
				}
			})
			serve(semreg.Value{})
			follow()
			serve(temperature("31315", -2))
			follow()
			if !slices.Equal(announced, []int{0, 1}) {
				t.Fatalf("feature counts of the announced sensor %v", announced)
			}
			sensor := outputEntity(node, "h")
			remote := mirror.Entity(sensor.Address().Entity)
			if remote == nil || remote.EntityType() != model.EntityTypeTypeTemperatureSensor {
				t.Fatalf("subscribed peer sees sensor %v", remote)
			}
			measurement := remote.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
			if measurement == nil {
				t.Fatal("subscribed peer did not learn the measurement")
			}
			requireReadableMeasurement(t, measurement.Operations())
			reader := remotePeer(local.FeatureByAddress(measurement.Address()), model.EntityTypeTypeCEM)
			reader.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
			if rows := reader.reply.MeasurementListData.MeasurementData; len(rows) != 1 || rows[0].Value == nil || rows[0].Value.GetValue() != 40 {
				t.Fatalf("reading at the learned address %+v", rows)
			}

			for _, value := range []semreg.Value{temperature("31415", -2), {}, temperature("31515", -2)} {
				serve(value)
				if updates := follow(); updates != 0 {
					t.Fatalf("a later reading sent %d discovery updates", updates)
				}
			}
		})
	}
}

func requireReadableMeasurement(t *testing.T, operations map[model.FunctionType]spineapi.OperationsInterface) {
	t.Helper()
	for _, function := range []model.FunctionType{
		model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData,
	} {
		if access := operations[function]; access == nil || !access.Read() || access.Write() {
			t.Fatalf("%s is declared as %+v, want read only", function, access)
		}
	}
}

func TestServedTemperatureDeclaresItsReadableFunctions(t *testing.T) {
	for _, tc := range []struct{ address, element string }{
		{"e", "thermal.measurement.dhw_temperature"},
		{"f", "thermal.measurement.outdoor_air_temperature"},
		{"f", "thermal.measurement.terminal_unit_air_temperature"},
		{"f", "thermal.measurement.heat_generator_flow_temperature"},
	} {
		t.Run(tc.element, func(t *testing.T) {
			node := preparedNode(t)
			if _, err := ServeTemperature(node, tc.address, []fact{{
				Element: tc.element, Value: temperature("29515", -2), Assertion: semreg.AssertionObserved,
			}}); err != nil {
				t.Fatal(err)
			}
			requireReadableMeasurement(t, serverFeature(outputEntity(node, tc.address), model.FeatureTypeTypeMeasurement).Operations())
		})
	}
}

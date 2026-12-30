package heating

import (
	"reflect"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestSubscribedEquipmentTemperatureTracksInvalidation(t *testing.T) {
	const function = model.FunctionTypeMeasurementListData
	for _, element := range []string{
		"thermal.measurement.terminal_unit_air_temperature",
		"thermal.measurement.heat_generator_flow_temperature",
	} {
		t.Run(element, func(t *testing.T) {
			node := preparedNode(t)
			serve := func(value semreg.Value) {
				t.Helper()
				if _, err := ServeTemperature(node, "f", []fact{{Element: element, Value: value}}); err != nil {
					t.Fatal(err)
				}
			}
			serve(temperature("29315", -2))
			server := serverFeature(outputEntity(node, "f"), model.FeatureTypeTypeMeasurement)
			peer := remotePeer(server, model.EntityTypeTypeCEM)
			mirror := spine.NewFeatureRemote(2, peer.client.Entity(), server.Type(), model.RoleTypeServer)
			others := []model.MeasurementDataType{
				{MeasurementId: ptr(model.MeasurementIdType(2)), ValueType: ptr(model.MeasurementValueTypeTypeValue),
					Value: model.NewScaledNumberType(55), ValueState: ptr(model.MeasurementValueStateTypeNormal)},
				{MeasurementId: ptr(model.MeasurementIdType(1)), ValueType: ptr(model.MeasurementValueTypeTypeAverageValue),
					Value: model.NewScaledNumberType(23), ValueState: ptr(model.MeasurementValueStateTypeNormal)},
			}
			initial := server.DataCopy(function).(*model.MeasurementListDataType)
			initial.MeasurementData = append(initial.MeasurementData, others...)
			server.SetData(function, initial)
			const descriptionFunction = model.FunctionTypeMeasurementDescriptionListData
			otherDescription := model.MeasurementDescriptionDataType{
				MeasurementId: ptr(model.MeasurementIdType(2)), MeasurementType: ptr(model.MeasurementTypeTypeTemperature), Unit: ptr(celsius),
			}
			descriptions := server.DataCopy(descriptionFunction).(*model.MeasurementDescriptionListDataType)
			descriptions.MeasurementDescriptionData = append(descriptions.MeasurementDescriptionData, otherDescription)
			server.SetData(descriptionFunction, descriptions)
			read := func() *model.MeasurementListDataType {
				t.Helper()
				peer.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
				return peer.reply.MeasurementListData
			}
			if _, err := mirror.UpdateData(true, function, read(), nil, nil); err != nil {
				t.Fatal(err)
			}
			manager := server.Device().SubscriptionManager()
			if err := manager.AddSubscription(peer.device, model.SubscriptionManagementRequestCallType{
				ClientAddress: peer.client.Address(), ServerAddress: server.Address(), ServerFeatureType: ptr(server.Type()),
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(peer.device) })

			for _, step := range []struct {
				name  string
				value semreg.Value
				want  *model.ScaledNumberType
				state model.MeasurementValueStateType
			}{
				{"invalidated", semreg.Value{}, nil, model.MeasurementValueStateTypeError},
				{"restored", temperature("29415", -2), model.NewScaledNumberType(21), model.MeasurementValueStateTypeNormal},
				{"updated", temperature("29515", -2), model.NewScaledNumberType(22), model.MeasurementValueStateTypeNormal},
			} {
				serve(step.value)
				notices := slices.DeleteFunc(slices.Clone(peer.notifications), func(cmd model.CmdType) bool { return cmd.MeasurementListData == nil })
				if len(notices) != 1 {
					t.Fatalf("%s: subscriber received %d measurement notifications before a fresh read", step.name, len(notices))
				}
				notice := notices[0]
				if notice.Function == nil || *notice.Function != function {
					t.Fatalf("%s: unexpected notification function %v", step.name, notice.Function)
				}
				partial, deleted := notice.ExtractFilter()
				if _, err := mirror.UpdateData(true, function, notice.MeasurementListData, partial, deleted); err != nil {
					t.Fatal(err)
				}
				fresh := read()
				if cached := mirror.DataCopy(function); !reflect.DeepEqual(cached, fresh) {
					t.Fatalf("%s: subscribed copy %+v, fresh read %+v", step.name, cached, fresh)
				}
				rows := fresh.MeasurementData
				for _, other := range others {
					if len(rows) != 3 || !slices.ContainsFunc(rows, func(row model.MeasurementDataType) bool { return reflect.DeepEqual(row, other) }) {
						t.Errorf("%s: unrelated measurement missing or changed in %+v", step.name, rows)
					}
				}
				if !slices.ContainsFunc(rows, func(row model.MeasurementDataType) bool {
					return row.MeasurementId != nil && *row.MeasurementId == 1 && row.ValueType != nil &&
						*row.ValueType == model.MeasurementValueTypeTypeValue && row.ValueState != nil &&
						*row.ValueState == step.state && reflect.DeepEqual(row.Value, step.want)
				}) {
					t.Fatalf("%s: unexpected temperature in %+v", step.name, rows)
				}
				peer.read(t, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}})
				if rows := peer.reply.MeasurementDescriptionListData.MeasurementDescriptionData; len(rows) != 2 ||
					!slices.ContainsFunc(rows, func(row model.MeasurementDescriptionDataType) bool { return reflect.DeepEqual(row, otherDescription) }) {
					t.Errorf("%s: unrelated measurement description missing or changed in %+v", step.name, rows)
				}
				peer.notifications = nil
				serve(step.value)
				if len(peer.notifications) != 0 {
					t.Fatalf("%s: unchanged value sent %d notifications", step.name, len(peer.notifications))
				}
			}
		})
	}
}

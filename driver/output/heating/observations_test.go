package heating

import (
	"reflect"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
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

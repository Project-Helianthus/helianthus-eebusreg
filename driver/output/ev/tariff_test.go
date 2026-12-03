package ev

import (
	"context"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestTariffWriteConvertsPerEnergyIncentives(t *testing.T) {
	for _, test := range []struct {
		kind  model.IncentiveTypeType
		field string
		unit  semreg.DefinitionID
		wire  *model.ScaledNumberType
		want  semreg.Decimal
	}{
		{model.IncentiveTypeTypeAbsoluteCost, "absolute_cost_per_energy", "unit.currency_per_joule", scaledNumber(1, 0), semreg.Decimal{Coefficient: "277777777777778", Exponent10: -18}},
		{model.IncentiveTypeTypeCo2Emission, "carbon_intensity", "unit.kilogram_per_joule", scaledNumber(1, 0), semreg.Decimal{Coefficient: "277777777777778", Exponent10: -18}},
		{model.IncentiveTypeTypeAbsoluteCost, "absolute_cost_per_energy", "unit.currency_per_joule", scaledNumber(1234, 0), semreg.Decimal{Coefficient: "342777777777777778", Exponent10: -18}},
		{model.IncentiveTypeTypeAbsoluteCost, "absolute_cost_per_energy", "unit.currency_per_joule", scaledNumber(9, 0), semreg.Decimal{Coefficient: "25", Exponent10: -4}},
		{model.IncentiveTypeTypeAbsoluteCost, "absolute_cost_per_energy", "unit.currency_per_joule", scaledNumber(-18, -16), semreg.Decimal{Coefficient: "-1", Exponent10: -18}},
		{model.IncentiveTypeTypeAbsoluteCost, "absolute_cost_per_energy", "unit.currency_per_joule", scaledNumber(-1, -17), semreg.Decimal{Coefficient: "0"}},
	} {
		t.Run(test.field+"/"+test.want.Coefficient, func(t *testing.T) {
			_, vehicle := preparedVehicle(t)
			key := tariffKey{tariff: 1, tier: 2, boundary: 3, incentive: 4}
			var rule incentiveRow
			for _, row := range incentives {
				if row.wire == test.kind {
					rule = row
				}
			}
			feature := &tariffFeature{
				FeatureLocalInterface: spine.NewFeatureLocal(vehicle.NextFeatureId(), vehicle, model.FeatureTypeTypeIncentiveTable, model.RoleTypeServer),
				entity:                vehicle,
				descriptions:          map[tariffKey]incentiveRow{key: rule},
				writable:              map[uint]bool{1: true},
			}
			feature.AddFunctionType(tariffValues, true, true)
			vehicle.AddFeature(feature)
			readback := &model.IncentiveTableDataType{}
			if err := writeData(feature, tariffValues, readback); err != nil {
				t.Fatal(err)
			}
			wantArgs := append(key.arguments(), coordinationField("key.time_table", unsignedValue(5)),
				coordinationField("key.time_slot", unsignedValue(6)),
				coordinationField("tariff.slot_start", secondsValue(0)), coordinationField("tariff.slot_end", secondsValue(60_000_000_000)),
				coordinationField("tariff.lower_power", wireQuantity(scaledNumber(0, 0), "unit.watt")),
				coordinationField("tariff."+test.field, semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: test.want, Unit: test.unit}}),
				coordinationField("tariff.values_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}))
			calls := 0
			feature.owner.Write = func(_ context.Context, operation semreg.DefinitionRef, args []semreg.TypedField, _ operations.Budget, actor, scenario string) (operations.Outcome, error) {
				calls++
				if operation != evDefinition("evse.operation.change_vehicle_incentives") || actor != "CEM" || scenario != "CEVC-sc3" || !reflect.DeepEqual(args, wantArgs) {
					t.Fatalf("owner call %s %s %s got %+v, want %+v", operation.ID, actor, scenario, args, wantArgs)
				}
				return operations.Outcome{Reply: operations.ReplyACK}, nil
			}
			address, peer := bindCoordinationReplay(t, vehicle, feature, model.FeatureTypeTypeIncentiveTable, &readingPeer{})
			announceCoordinationPeer(t, peer, coordinationAnnouncement(address, model.UseCaseActorTypeCEM, 3))
			client := peer.FeatureByAddress(address)
			message := &spineapi.Message{DeviceRemote: peer, EntityRemote: client.Entity(), FeatureRemote: client, Cmd: model.CmdType{
				IncentiveTableData: &model.IncentiveTableDataType{IncentiveTable: []model.IncentiveTableType{{
					Tariff: &model.TariffDataType{TariffId: ptr(model.TariffIdType(1))},
					IncentiveSlot: []model.IncentiveTableIncentiveSlotType{{
						TimeInterval: &model.TimeTableDataType{TimeTableId: ptr(model.TimeTableIdType(5)), TimeSlotId: ptr(model.TimeSlotIdType(6)),
							StartTime: &model.AbsoluteOrRecurringTimeType{Relative: ptr(model.DurationType("PT0S"))},
							EndTime:   &model.AbsoluteOrRecurringTimeType{Relative: ptr(model.DurationType("PT1M"))}},
						Tier: []model.IncentiveTableTierType{{
							Tier:      &model.TierDataType{TierId: ptr(model.TierIdType(2))},
							Boundary:  []model.TierBoundaryDataType{{BoundaryId: ptr(model.TierBoundaryIdType(3)), LowerBoundaryValue: scaledNumber(0, 0)}},
							Incentive: []model.IncentiveDataType{{IncentiveId: ptr(model.IncentiveIdType(4)), Value: test.wire}},
						}},
					}},
				}}},
			}}
			result := feature.writeValues(message)
			if result.ErrorNumber != model.ErrorNumberTypeNoError || calls != 1 {
				t.Fatalf("write returned %s and invoked owner %d times", result.String(), calls)
			}
			if !reflect.DeepEqual(message.Cmd.IncentiveTableData, readback) {
				t.Fatalf("write replaced committed readback with %+v", message.Cmd.IncentiveTableData)
			}
		})
	}
}

func TestTariffReadbackFitsWireCoefficient(t *testing.T) {
	const unit = "unit.currency_per_joule"
	value := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: "342777777777777778", Exponent10: -18}, Unit: unit,
	}}
	row := incentiveRow{unit: unit, ratio: 3600}
	if got, want := wireIncentive(value, row), scaledNumber(1234000000000000001, -15); !reflect.DeepEqual(got, want) {
		t.Fatalf("tariff readback = %+v, want %d at scale %d", got, *want.Number, *want.Scale)
	}
}

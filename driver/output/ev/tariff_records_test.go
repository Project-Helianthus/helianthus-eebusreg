package ev

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestUnnumberedTariffRetainsUnobservedNativeFields(t *testing.T) {
	feature := tariffFeature{descriptions: map[tariffKey]incentiveRow{
		{tariff: 2, tier: 1, boundary: 1, incentive: 1}: incentives[1],
	}}
	slot := model.IncentiveTableIncentiveSlotType{
		TimeInterval: &model.TimeTableDataType{
			StartTime: &model.AbsoluteOrRecurringTimeType{Relative: model.NewDurationType(5 * time.Minute)},
		},
		Tier: []model.IncentiveTableTierType{{
			Boundary:  []model.TierBoundaryDataType{{LowerBoundaryValue: scaledNumber(0, 0)}},
			Incentive: []model.IncentiveDataType{{Value: scaledNumber(35, 0)}},
		}},
	}
	record, ok := feature.unnumberedInterval(2, slot)
	if !ok || len(record) != 2 || record[0].ID != coordinationField("tariff.slot_start", secondsValue(0)).ID {
		t.Fatalf("unexpected interval record: %+v", record)
	}
	tiers := *record[1].Value.Records
	if len(tiers) != 1 || len(tiers[0]) != 2 {
		t.Fatalf("unnumbered tier gained an identity: %+v", tiers)
	}
	boundaries := *tiers[0][0].Value.Records
	values := *tiers[0][1].Value.Records
	if len(boundaries) != 1 || len(boundaries[0]) != 1 || len(values) != 1 || len(values[0]) != 1 ||
		values[0][0].Value.Quantity == nil || values[0][0].Value.Quantity.Number.Coefficient != "35" ||
		values[0][0].Value.Quantity.Number.Exponent10 != -2 {
		t.Fatalf("unexpected boundaries and incentive: %+v, %+v", boundaries, values)
	}
	published, ok := publishedTariffIntervals([]semreg.FieldRecord{record}, 2, feature.descriptions)
	if !ok || len(published) != 1 || published[0].TimeInterval == nil ||
		published[0].TimeInterval.TimeTableId != nil || published[0].TimeInterval.TimeSlotId != nil ||
		published[0].TimeInterval.EndTime != nil || published[0].Tier[0].Tier != nil ||
		published[0].Tier[0].Boundary[0].BoundaryId != nil || published[0].Tier[0].Incentive[0].IncentiveId != nil ||
		number(published[0].Tier[0].Incentive[0].Value) != 35 {
		t.Fatalf("publication changed native shape: %+v", published)
	}

	slot.TimeInterval.TimeSlotId = ptr(model.TimeSlotIdType(0))
	if _, ok := feature.unnumberedInterval(2, slot); ok {
		t.Fatal("accepted explicit numbering in an unnumbered tariff list")
	}
	slot.TimeInterval.TimeSlotId = nil
	if _, ok := feature.unnumberedInterval(3, slot); ok {
		t.Fatal("invented a tariff description for a different tariff")
	}
}

func TestTariffAdvertisementUsesCurrentOwnerSlotScope(t *testing.T) {
	_, vehicle := preparedVehicle(t)
	resource := semreg.ResourceID("vehicle")
	instance := semreg.ServiceInstanceID("service:vehicle")
	capture := operations.Capture{Snapshot: semreg.Snapshot{
		Services: []semreg.ServiceInstance{{
			InstanceID: instance, Resource: &resource,
			Availability: semreg.AvailabilityAvailable, Qualification: semreg.QualificationQualified,
		}},
	}}
	for _, capability := range []string{"read.vehicle_tariff_description", incentiveOperation, "read.vehicle_incentives"} {
		capture.Snapshot.Capabilities = append(capture.Snapshot.Capabilities, semreg.CapabilityInstance{
			Definition: evDefinition("evse.capability." + capability), ServiceInstance: instance,
			Availability: semreg.AvailabilityAvailable, Qualification: semreg.QualificationQualified,
		})
	}
	capture.Snapshot.Capabilities[1].Constraints = []semreg.TypedField{coordinationField("tariff.slot_ids_supported", semreg.Value{
		Kind: semreg.ValueBoolean, Boolean: ptr(false),
	})}
	present := coordinationField("tariff.description_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)})
	facts := []fact{{
		Element: string(present.ID), Value: present.Value, Assertion: semreg.AssertionObserved,
		Key: &semreg.FactKey{Dimensions: []semreg.Dimension{
			{ID: "evse.dimension.coordination_tariff", Value: unsignedValue(2)},
			{ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("vehicle")}},
		}},
	}}
	routes := routes{Owner: string(resource), Settings: map[string]setting{string(resource): {Capture: capture}}}
	if err := publishTariff(vehicle, facts, routes, map[scenarioKey]bool{}); err != nil {
		t.Fatal(err)
	}
	output := readFeature(t, vehicle, model.FeatureTypeTypeIncentiveTable, model.CmdType{IncentiveTableDescriptionData: &model.IncentiveTableDescriptionDataType{}})
	if output.IncentiveTableDescriptionData == nil || len(output.IncentiveTableDescriptionData.IncentiveTableDescription) != 1 {
		t.Fatalf("no native tariff description: %+v", output)
	}
	desc := output.IncentiveTableDescriptionData.IncentiveTableDescription[0].TariffDescription
	if desc.SlotIdSupport == nil || *desc.SlotIdSupport {
		t.Fatalf("native advertisement discarded explicit unnumbered scope: %+v", desc)
	}
	testTariffAggregateCut(t, vehicle, routes, facts[0])

}

func testTariffAggregateCut(t *testing.T, vehicle spineapi.EntityLocalInterface, routes routes, description fact) {
	t.Helper()
	appendFact := func(name string, value semreg.Value, selectors ...semreg.Dimension) fact {
		source := description
		source.Element, source.Value = coordination+name, value
		key := *source.Key
		key.Dimensions = append(append([]semreg.Dimension(nil), key.Dimensions...), selectors...)
		source.Key = &key
		return source
	}
	desc := map[string]semreg.Value{}
	for _, field := range []semreg.TypedField{
		tariffSymbol("tier_kind", "dynamic_cost"), tariffSymbol("boundary_kind", "power"), tariffSymbol("incentive_kind", "relative_cost"),
	} {
		desc[string(field.ID)[len(coordination):]] = field.Value
	}
	body, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	builder := tariffFeature{descriptions: map[tariffKey]incentiveRow{
		{tariff: 2, tier: 1, boundary: 1, incentive: 1}: incentives[1],
	}}
	interval, ok := builder.unnumberedInterval(2, model.IncentiveTableIncentiveSlotType{
		Tier: []model.IncentiveTableTierType{{
			Boundary:  []model.TierBoundaryDataType{{LowerBoundaryValue: scaledNumber(0, 0)}},
			Incentive: []model.IncentiveDataType{{Value: scaledNumber(35, 0)}},
		}},
	})
	if !ok {
		t.Fatal("invalid source tariff fixture")
	}
	facts := []fact{
		description,
		appendFact("tariff.description_record", semreg.Value{Kind: semreg.ValueText, Text: ptr(string(body))},
			semreg.Dimension{ID: "evse.dimension.coordination_tier", Value: unsignedValue(1)},
			semreg.Dimension{ID: "evse.dimension.coordination_boundary", Value: unsignedValue(1)},
			semreg.Dimension{ID: "evse.dimension.coordination_incentive", Value: unsignedValue(1)}),
		appendFact("tariff.values_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}),
		appendFact("tariff.interval_records", recordField("tariff.interval_records", []semreg.FieldRecord{interval}).Value),
	}
	if err := publishTariff(vehicle, facts, routes, map[scenarioKey]bool{}); err != nil {
		t.Fatal(err)
	}
	output := readFeature(t, vehicle, model.FeatureTypeTypeIncentiveTable, model.CmdType{IncentiveTableData: &model.IncentiveTableDataType{}})
	if output.IncentiveTableData == nil || len(output.IncentiveTableData.IncentiveTable) != 1 ||
		len(output.IncentiveTableData.IncentiveTable[0].IncentiveSlot) != 1 {
		t.Fatalf("no native tariff aggregate: %+v", output)
	}
	slot := output.IncentiveTableData.IncentiveTable[0].IncentiveSlot[0]
	if slot.TimeInterval != nil || len(slot.Tier) != 1 || slot.Tier[0].Tier != nil ||
		len(slot.Tier[0].Incentive) != 1 || number(slot.Tier[0].Incentive[0].Value) != 35 {
		t.Fatalf("native read changed the committed unnumbered tariff: %+v", slot)
	}
}

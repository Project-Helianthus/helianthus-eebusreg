package charger_test

import (
	"slices"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	stationCharged    = "evse.energy.station_lifetime_charged"
	stationDischarged = "evse.energy.station_lifetime_discharged"
)

func stationLens(facts ...eebusruntime.LensFact) eebusruntime.LensResult {
	return eebusruntime.LensResult{Family: "charger", ResourceID: "station", LensAdmitted: true, RuntimeEnabled: true, Facts: facts}
}

func TestStationLifetimeEnergyIsServedWithoutConnectors(t *testing.T) {
	binding, node, service := newChargerBinding(t)
	lens := stationLens(
		lensQuantity(stationCharged, "", "72", 5, "unit.joule"),
		lensQuantity(stationDischarged, "", "36", 5, "unit.joule"),
	)
	if loss := binding.Apply(lens); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	charged := wantRow{scope: "acEnergyConsumed", measure: "energy", unit: "Wh", number: 2000, acType: "real"}
	discharged := wantRow{scope: "acEnergyProduced", measure: "energy", unit: "Wh", number: -1000, acType: "real"}
	assertRows(t, entity, []wantRow{charged, discharged})
	assertMeasurementDiscoverable(t, entity)
	management, err := spine.LocalFeatureDataCopyOfType[*spinemodel.NodeManagementUseCaseDataType](entity.Device().NodeManagement(), spinemodel.FunctionTypeNodeManagementUseCaseData)
	if err != nil {
		t.Fatal(err)
	}
	assertSupport(t, management, entity, spinemodel.UseCaseActorTypeMonitoredUnit, spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, "1.0.0", []spinemodel.UseCaseScenarioSupportType{2})
	if gaps := binding.MonitoringLoss("station"); !slices.Contains(gaps, "total active power") {
		t.Fatalf("a station without a power reading reports no missing total: %v", gaps)
	}

	lens.Facts = lens.Facts[1:]
	binding.Apply(lens)
	assertRows(t, entity, []wantRow{discharged})

	lens.Facts = nil
	binding.Apply(lens)
	if node.HasUseCaseSupport("a", spinemodel.UseCaseActorTypeMonitoredUnit, spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption) ||
		slices.Contains(node.ServerFeatures("a"), "measurement") {
		t.Fatal("a station without observations still serves measurements")
	}
}

func TestStationServesOnlyItsOwnLifetimeCounters(t *testing.T) {
	for _, row := range []struct {
		name    string
		fact    eebusruntime.LensFact
		missing []string
	}{
		{name: "session energy", fact: lensQuantity("evse.energy.session", "", "36", 5, "unit.joule")},
		{name: "configured current", fact: lensQuantity("evse.limit.configured_current", "", "16", 0, "unit.ampere")},
		{name: "allocated current", fact: lensQuantity("evse.limit.allocated_current", "a", "16", 0, "unit.ampere")},
		{name: "unit", fact: lensQuantity(stationCharged, "", "36", 5, "unit.watt")},
		{name: "discharged below zero", fact: lensQuantity(stationDischarged, "", "-36", 5, "unit.joule")},
		{name: "missing", fact: lensQuantity(stationCharged, "", "36", 5, "unit.joule"), missing: []string{stationCharged}},
	} {
		t.Run(row.name, func(t *testing.T) {
			binding, node, _ := newChargerBinding(t)
			lens := stationLens(row.fact)
			lens.MissingElements = row.missing
			binding.Apply(lens)
			if slices.Contains(node.ServerFeatures("a"), "measurement") {
				t.Fatal("the fact became a measurement")
			}
		})
	}
}

func TestStationNamesACounterThatDoesNotFit(t *testing.T) {
	for _, element := range []string{stationCharged, stationDischarged} {
		for exponent, lost := range map[int32]bool{1 << 20: true, 2: false} {
			binding, _, _ := newChargerBinding(t)
			binding.Apply(stationLens(lensQuantity(element, "", "36", exponent, "unit.joule")))
			if gaps := binding.MonitoringLoss("station"); slices.Contains(gaps, element) != lost {
				t.Fatalf("%s with exponent %d reports %v, want it named %t", element, exponent, gaps, lost)
			}
		}
	}
}

func assertMeasurementDiscoverable(t *testing.T, entity spineapi.EntityLocalInterface) {
	t.Helper()
	for kind, functions := range map[spinemodel.FeatureTypeType][]spinemodel.FunctionType{
		spinemodel.FeatureTypeTypeMeasurement: {
			spinemodel.FunctionTypeMeasurementDescriptionListData, spinemodel.FunctionTypeMeasurementListData,
		},
		spinemodel.FeatureTypeTypeElectricalConnection: {
			spinemodel.FunctionTypeElectricalConnectionDescriptionListData, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData,
		},
	} {
		declared := entity.FeatureOfTypeAndRole(kind, spinemodel.RoleTypeServer).Information().Description.SupportedFunction
		for _, function := range functions {
			if !slices.ContainsFunc(declared, func(entry spinemodel.FunctionPropertyType) bool {
				return *entry.Function == function && entry.PossibleOperations.Read != nil && entry.PossibleOperations.Write == nil
			}) {
				t.Fatalf("%s does not offer %s for reading", kind, function)
			}
		}
	}
}

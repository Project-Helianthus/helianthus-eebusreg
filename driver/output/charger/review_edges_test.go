package charger_test

import (
	"errors"
	"net/netip"
	"reflect"
	"sort"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/charger"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestChargerOutputPartialCutDropsCachedTotal(t *testing.T) {
	// A subscriber caches a reported total and a phase. The next cut withholds
	// the total and keeps the phase. The subscriber cache must match a fresh
	// read: descriptions, values and electrical parameters omit the total.
	binding, _, service := newChargerBinding(t)
	total := lensQuantity("evse.ac.total_active_power", "", "9000", 0, "unit.watt")
	phase := lensQuantity("evse.ac.active_power", "a", "15", 0, "unit.watt")
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{total, phase},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	measurement := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("measurement features are absent")
	}
	totalID, ok := descriptionID(t, measurement, "acPowerTotal")
	if !ok {
		t.Fatal("total was not published")
	}
	sender := &cacheSender{}
	remote := spine.NewDeviceRemote(service.LocalDevice(), "subscriber-fixture", sender)
	sender.remote = remote
	client := spine.NewEntityRemote(remote, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1})
	remote.AddEntity(client)
	remoteMeasurement := spine.NewFeatureRemote(client.NextFeatureId(), client, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeClient)
	remoteElectrical := spine.NewFeatureRemote(client.NextFeatureId(), client, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeClient)
	client.AddFeature(remoteMeasurement)
	client.AddFeature(remoteElectrical)
	seedRemote(t, remoteMeasurement, measurement, spinemodel.FunctionTypeMeasurementDescriptionListData)
	seedRemote(t, remoteMeasurement, measurement, spinemodel.FunctionTypeMeasurementListData)
	seedRemote(t, remoteElectrical, electrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	subscribeFeature(t, service.LocalDevice(), remote, measurement, remoteMeasurement)
	subscribeFeature(t, service.LocalDevice(), remote, electrical, remoteElectrical)

	result.Facts = []eebusruntime.LensFact{phase}
	result.MemberSum = nil
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("partial apply loss %v", loss)
	}
	if sender.failed != "" {
		t.Fatal(sender.failed)
	}
	assertCacheMatchesRead(t, measurement, remoteMeasurement, spinemodel.FunctionTypeMeasurementDescriptionListData, descriptionIDs)
	assertCacheMatchesRead(t, measurement, remoteMeasurement, spinemodel.FunctionTypeMeasurementListData, valueIDs)
	assertCacheMatchesRead(t, electrical, remoteElectrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, parameterIDs)
	if _, still := descriptionID(t, measurement, "acPowerTotal"); still {
		t.Fatal("fresh read still has the total")
	}
	if idSetHas(descriptionIDs(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementDescriptionListData)), totalID) ||
		idSetHas(valueIDs(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData)), totalID) ||
		idSetHas(parameterIDs(remoteElectrical.DataCopy(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)), totalID) {
		t.Fatal("subscriber cache kept the withheld total")
	}
	if !hasRow(readRows(t, entity), wantRow{scope: "acPower", measure: "power", unit: "W", number: 15, acType: "real", variant: "rms", phase: "a", reference: "neutral"}) {
		t.Fatal("phase was not kept")
	}
}

func TestChargerOutputFrequencyOnlyAdvertisesFrequency(t *testing.T) {
	// A cold frequency-only cut advertises only the frequency scenario.
	// A power read has no row. Every advertised scenario has a row.
	binding, _, service := newChargerBinding(t)
	if loss := binding.Apply(eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{lensQuantity("evse.ac.frequency", "", "50", 0, "unit.hertz")},
	}); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	assertSupport(t, nodeUseCases(t, entity), entity, spinemodel.UseCaseActorTypeMonitoredUnit, spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, "1.0.0", []spinemodel.UseCaseScenarioSupportType{5})
	rows := readRows(t, entity)
	if !hasRow(rows, wantRow{scope: "acFrequency", measure: "frequency", unit: "Hz", number: 50}) {
		t.Fatalf("frequency %+v", rows)
	}
	if rowScope(rows, "acPower") || rowScope(rows, "acPowerTotal") || rowScope(rows, "acCurrent") || rowScope(rows, "acVoltage") || rowScope(rows, "acEnergyConsumed") || rowScope(rows, "acEnergyProduced") {
		t.Fatalf("frequency-only read %+v", rows)
	}
}

func TestChargerOutputCommissioningScenarioTracksClassification(t *testing.T) {
	// Scenario 1 is advertised only when the EVSE has device classification.
	// Without that feature the advertisement is scenario 2 alone.
	binding, node, service := newChargerBinding(t)
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{lensSymbol("evse.status.fault", "clear")},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	assertSupport(t, nodeUseCases(t, entity), entity, spinemodel.UseCaseActorTypeEVSE, spinemodel.UseCaseNameTypeEVSECommissioningAndConfiguration, "1.0.1", []spinemodel.UseCaseScenarioSupportType{2})
	if entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceClassification, spinemodel.RoleTypeServer) != nil {
		t.Fatal("device classification was present")
	}
	if _, err := node.AddServerFeatures("a", []string{"device classification"}); err != nil {
		t.Fatal(err)
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("second apply loss %v", loss)
	}
	assertSupport(t, nodeUseCases(t, entity), entity, spinemodel.UseCaseActorTypeEVSE, spinemodel.UseCaseNameTypeEVSECommissioningAndConfiguration, "1.0.1", []spinemodel.UseCaseScenarioSupportType{1, 2})
	if entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceClassification, spinemodel.RoleTypeServer) == nil {
		t.Fatal("device classification is absent")
	}
}

func TestChargerOutputMeasurementIdentity(t *testing.T) {
	// Identity fields are element, phase and connector. The number is not part of the key.
	// The second cut gives each identity the other reading of its pair and reverses that pair,
	// so an ordinal fallback cannot keep the id with the first fact.
	// connector: left and right keep their measurement ids. Dropping the connector makes the id follow the first fact.
	// phase: phase a and phase b keep their ids. Dropping the phase makes the id follow the first fact.
	// element: voltage and power on one connector and phase keep their ids. Dropping the element makes the id follow the first fact.
	left := connectorCurrent("left", "a", "11")
	right := connectorCurrent("right", "a", "17")
	phaseA := connectorCurrent("phasepair", "a", "4")
	phaseB := connectorCurrent("phasepair", "b", "8")
	elementVoltage := connectorVoltage("elementpair", "a", "30")
	elementPower := connectorPower("elementpair", "a", "20")
	binding, _, service := newChargerBinding(t)
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{left, right, phaseA, phaseB, elementVoltage, elementPower},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	before := identityRows(t, entity)
	leftID := idByNumber(t, before, "acCurrent", "a", 11)
	rightID := idByNumber(t, before, "acCurrent", "a", 17)
	phaseAID := idByNumber(t, before, "acCurrent", "a", 4)
	phaseBID := idByNumber(t, before, "acCurrent", "b", 8)
	voltageID := idByNumber(t, before, "acVoltage", "a", 30)
	powerID := idByNumber(t, before, "acPower", "a", 20)

	result.Facts = []eebusruntime.LensFact{
		connectorCurrent("right", "a", "11"),
		connectorCurrent("left", "a", "17"),
		connectorCurrent("phasepair", "b", "4"),
		connectorCurrent("phasepair", "a", "8"),
		connectorPower("elementpair", "a", "30"),
		connectorVoltage("elementpair", "a", "20"),
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("swap loss %v", loss)
	}
	after := identityRows(t, entity)
	if got := rowByID(t, after, leftID); got.number != 17 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("left connector id followed the first fact: %+v", got)
	}
	if got := rowByID(t, after, rightID); got.number != 11 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("right connector id followed the first fact: %+v", got)
	}
	if got := rowByID(t, after, phaseAID); got.number != 8 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("phase-a id followed the first fact: %+v", got)
	}
	if got := rowByID(t, after, phaseBID); got.number != 4 || got.scope != "acCurrent" || got.phase != "b" {
		t.Fatalf("phase-b id followed the first fact: %+v", got)
	}
	if got := rowByID(t, after, voltageID); got.number != 20 || got.scope != "acVoltage" || got.phase != "a" {
		t.Fatalf("voltage id followed the first fact: %+v", got)
	}
	if got := rowByID(t, after, powerID); got.number != 30 || got.scope != "acPower" || got.phase != "a" {
		t.Fatalf("power id followed the first fact: %+v", got)
	}
}

func TestChargerOutputSameConnectorPhaseCurrents(t *testing.T) {
	// 11 A and 17 A on one connector and phase are both served.
	// Reversing the facts must not change the values peers read.
	// Two equal readings on that connector stay one row.
	// 11 A, 11 A and 17 A stay the two distinct readings.
	// Changing 11 A to 12 A keeps both measurement ids.
	// A lone 11 A keeps its id when 17 A appears, and subscribers are not
	// told to delete that id.
	currents := []eebusruntime.LensFact{
		connectorCurrent("shared", "a", "11"),
		connectorCurrent("shared", "a", "17"),
	}
	for _, reverse := range []bool{false, true} {
		facts := append([]eebusruntime.LensFact{}, currents...)
		if reverse {
			facts[0], facts[1] = facts[1], facts[0]
		}
		binding, _, service := newChargerBinding(t)
		if loss := binding.Apply(eebusruntime.LensResult{
			Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
			Facts: facts,
		}); len(loss) != 0 {
			t.Fatalf("apply loss %v", loss)
		}
		rows := readRows(t, entityAt(t, service, []spinemodel.AddressEntityType{2}))
		if phaseNumbers(rows, "acCurrent", "a") != "11,17" {
			t.Fatalf("reverse %v currents %+v", reverse, rows)
		}
	}
	same := []eebusruntime.LensFact{
		connectorCurrent("shared", "a", "11"),
		connectorCurrent("shared", "a", "11"),
	}
	binding, _, service := newChargerBinding(t)
	if loss := binding.Apply(eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: same,
	}); len(loss) != 0 {
		t.Fatalf("equal apply loss %v", loss)
	}
	rows := readRows(t, entityAt(t, service, []spinemodel.AddressEntityType{2}))
	if phaseNumbers(rows, "acCurrent", "a") != "11" {
		t.Fatalf("equal currents %+v", rows)
	}

	repeated := []eebusruntime.LensFact{
		connectorCurrent("shared", "a", "11"),
		connectorCurrent("shared", "a", "11"),
		connectorCurrent("shared", "a", "17"),
	}
	binding, _, service = newChargerBinding(t)
	if loss := binding.Apply(eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: repeated,
	}); len(loss) != 0 {
		t.Fatalf("repeated apply loss %v", loss)
	}
	rows = readRows(t, entityAt(t, service, []spinemodel.AddressEntityType{2}))
	if phaseNumbers(rows, "acCurrent", "a") != "11,17" {
		t.Fatalf("repeated currents %+v", rows)
	}

	binding, _, service = newChargerBinding(t)
	changed := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{
			connectorCurrent("shared", "a", "11"),
			connectorCurrent("shared", "a", "17"),
		},
	}
	if loss := binding.Apply(changed); len(loss) != 0 {
		t.Fatalf("identity apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	before := identityRows(t, entity)
	changedID := idByNumber(t, before, "acCurrent", "a", 11)
	keptID := idByNumber(t, before, "acCurrent", "a", 17)
	changed.Facts = []eebusruntime.LensFact{
		connectorCurrent("shared", "a", "12"),
		connectorCurrent("shared", "a", "17"),
	}
	if loss := binding.Apply(changed); len(loss) != 0 {
		t.Fatalf("changed apply loss %v", loss)
	}
	after := identityRows(t, entity)
	if got := rowByID(t, after, changedID); got.number != 12 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("changed current took a new id %+v", got)
	}
	if got := rowByID(t, after, keptID); got.number != 17 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("unchanged current moved %+v", got)
	}

	binding, _, service = newChargerBinding(t)
	grown := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{connectorCurrent("shared", "a", "11")},
	}
	if loss := binding.Apply(grown); len(loss) != 0 {
		t.Fatalf("single apply loss %v", loss)
	}
	entity = entityAt(t, service, []spinemodel.AddressEntityType{2})
	originalID := idByNumber(t, identityRows(t, entity), "acCurrent", "a", 11)
	measurement := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("measurement features are absent")
	}
	recorder := &deleteRecorder{}
	remote, _, _ := subscribeRemote(t, service.LocalDevice(), recorder, "subscriber-grown", measurement, electrical)
	recorder.remote = remote
	grown.Facts = []eebusruntime.LensFact{
		connectorCurrent("shared", "a", "11"),
		connectorCurrent("shared", "a", "17"),
	}
	if loss := binding.Apply(grown); len(loss) != 0 {
		t.Fatalf("grown apply loss %v", loss)
	}
	grownRows := identityRows(t, entity)
	if got := rowByID(t, grownRows, originalID); got.number != 11 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("original current was replaced %+v", got)
	}
	if idByNumber(t, grownRows, "acCurrent", "a", 17) == originalID {
		t.Fatal("second current reused the original measurement id")
	}
	if idSetHas(recorder.deleted, originalID) {
		t.Fatal("subscribers were told to delete the current the cut still contains")
	}
	if phaseNumbers(readRows(t, entity), "acCurrent", "a") != "11,17" {
		t.Fatalf("grown currents %+v", readRows(t, entity))
	}
}

func TestChargerOutputUntaggedReadingKeepsMeasurementID(t *testing.T) {
	// An untagged 11 A phase reading keeps its measurement id when a later cut
	// places a tagged 17 A reading first and the same untagged 11 A second.
	// The tagged value must not force a new key for the untagged row.
	binding, _, service := newChargerBinding(t)
	untagged := lensQuantity("evse.ac.current", "a", "11", 0, "unit.ampere")
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{untagged},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	untaggedID := idByNumber(t, identityRows(t, entity), "acCurrent", "a", 11)

	tagged := connectorCurrent("bay-1", "a", "17")
	result.Facts = []eebusruntime.LensFact{tagged, untagged}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("tagged apply loss %v", loss)
	}
	after := identityRows(t, entity)
	if got := rowByID(t, after, untaggedID); got.number != 11 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("untagged id moved to the tagged connector: %+v", got)
	}
	if idByNumber(t, after, "acCurrent", "a", 17) == untaggedID {
		t.Fatal("tagged reading took the untagged measurement id")
	}
	if phaseNumbers(readRows(t, entity), "acCurrent", "a") != "11,17" {
		t.Fatalf("phase currents %+v", readRows(t, entity))
	}
}

func TestChargerOutputReplacedNodeReleasesPublication(t *testing.T) {
	// Replacing the runtime node releases the previous node from the publication
	// map. Repeating the replacement leaves only the current node of this
	// binding and a second node that was not replaced.
	parameter := reflect.TypeOf(charger.PublicationHas).In(0)
	if parameter.Kind() == reflect.Pointer {
		parameter = parameter.Elem()
	}
	if parameter.PkgPath() == "github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade" {
		t.Fatal("PublicationHas names an internal node type")
	}
	held := &chargerRuntime{}
	binding, current := newSwappableBinding(t, held)
	otherBinding, other := newSwappableBinding(t, &chargerRuntime{})
	publishFrequency(t, binding)
	publishFrequency(t, otherBinding)
	if !charger.PublicationHas(current) || !charger.PublicationHas(other) {
		t.Fatal("published nodes are absent")
	}
	seen := map[*eebusfacade.OutputNode]struct{}{current: {}, other: {}}
	for step := 0; step < 8; step++ {
		next := openChargerNode(t)
		seen[next] = struct{}{}
		previous := current
		held.node = next
		publishFrequency(t, binding)
		if charger.PublicationHas(previous) {
			t.Fatalf("replaced node at step %d is still published", step)
		}
		if !charger.PublicationHas(next) || !charger.PublicationHas(other) {
			t.Fatalf("live nodes missing at step %d", step)
		}
		present := 0
		for node := range seen {
			if charger.PublicationHas(node) {
				present++
			}
		}
		if present != 2 {
			t.Fatalf("published nodes from this test = %d, want 2", present)
		}
		current = next
	}
}

func TestChargerOutputConnectorSuffixIsDistinct(t *testing.T) {
	// Connector bay carries 11 A and 17 A beside connector bay/0 carrying 23 A.
	// The second bay reading takes the /0 suffix. Without connector escaping that
	// suffix spells connector bay/0, and one of the three currents is dropped.
	// Reversing the facts does not drop one.
	base := []eebusruntime.LensFact{
		connectorCurrent("bay", "a", "11"),
		connectorCurrent("bay", "a", "17"),
		connectorCurrent("bay/0", "a", "23"),
	}
	for _, reverse := range []bool{false, true} {
		facts := append([]eebusruntime.LensFact{}, base...)
		if reverse {
			for left, right := 0, len(facts)-1; left < right; left, right = left+1, right-1 {
				facts[left], facts[right] = facts[right], facts[left]
			}
		}
		binding, _, service := newChargerBinding(t)
		if loss := binding.Apply(eebusruntime.LensResult{
			Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
			Facts: facts,
		}); len(loss) != 0 {
			t.Fatalf("reverse %v apply loss %v", reverse, loss)
		}
		rows := readRows(t, entityAt(t, service, []spinemodel.AddressEntityType{2}))
		if phaseNumbers(rows, "acCurrent", "a") != "11,17,23" {
			t.Fatalf("reverse %v currents %+v", reverse, rows)
		}
	}
}

func TestChargerOutputFailedTotalDeleteIsRetried(t *testing.T) {
	// The sender fails once on the total's delete while the subscription stays
	// active. The publication row stays, and the same phase-only cut removes
	// the subscriber's stale total.
	binding, _, service := newChargerBinding(t)
	total := lensQuantity("evse.ac.total_active_power", "", "9000", 0, "unit.watt")
	phase := lensQuantity("evse.ac.active_power", "a", "15", 0, "unit.watt")
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{total, phase},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	measurement := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("measurement features are absent")
	}
	totalID, ok := descriptionID(t, measurement, "acPowerTotal")
	if !ok {
		t.Fatal("total was not published")
	}
	sender := &failOnceTotalDeleteSender{total: totalID}
	remote := spine.NewDeviceRemote(service.LocalDevice(), "subscriber-fixture", sender)
	sender.remote = remote
	client := spine.NewEntityRemote(remote, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1})
	remote.AddEntity(client)
	remoteMeasurement := spine.NewFeatureRemote(client.NextFeatureId(), client, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeClient)
	remoteElectrical := spine.NewFeatureRemote(client.NextFeatureId(), client, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeClient)
	client.AddFeature(remoteMeasurement)
	client.AddFeature(remoteElectrical)
	seedRemote(t, remoteMeasurement, measurement, spinemodel.FunctionTypeMeasurementDescriptionListData)
	seedRemote(t, remoteMeasurement, measurement, spinemodel.FunctionTypeMeasurementListData)
	seedRemote(t, remoteElectrical, electrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	subscribeFeature(t, service.LocalDevice(), remote, measurement, remoteMeasurement)
	subscribeFeature(t, service.LocalDevice(), remote, electrical, remoteElectrical)
	subscriptions := len(service.LocalDevice().SubscriptionManager().SubscriptionsOnFeature(*measurement.Address()))
	if subscriptions == 0 {
		t.Fatal("measurement subscription is absent")
	}

	result.Facts = []eebusruntime.LensFact{phase}
	result.MemberSum = nil
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("partial apply loss %v", loss)
	}
	if !sender.failedOnce {
		t.Fatal("delete notify did not fail")
	}
	if !chargerHas(binding.MonitoringLoss("bay"), "measurement") {
		t.Fatalf("failed delete was discarded, loss %v", binding.MonitoringLoss("bay"))
	}
	if !idSetHas(descriptionIDs(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementDescriptionListData)), totalID) {
		t.Fatal("failed delete removed the subscriber total")
	}
	if len(service.LocalDevice().SubscriptionManager().SubscriptionsOnFeature(*measurement.Address())) != subscriptions {
		t.Fatal("subscription did not stay active")
	}

	result.Facts = []eebusruntime.LensFact{total, phase}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("restore loss %v", loss)
	}
	restoredMeasurement := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	restoredElectrical := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if restoredMeasurement == nil || restoredElectrical == nil || !reflect.DeepEqual(restoredMeasurement.Address(), measurement.Address()) || !reflect.DeepEqual(restoredElectrical.Address(), electrical.Address()) {
		t.Fatal("restore replaced the measurement feature")
	}
	if got, ok := descriptionID(t, restoredMeasurement, "acPowerTotal"); !ok || got != totalID {
		t.Fatalf("restored description id = %v present %v", got, ok)
	}
	if got := rowByID(t, identityRows(t, entity), totalID); got.number != 9000 || got.scope != "acPowerTotal" {
		t.Fatalf("restored total %+v", got)
	}
	if !idSetHas(parameterIDs(localFeatureData(t, restoredElectrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)), totalID) {
		t.Fatal("restored total parameter is absent")
	}

	result.Facts = []eebusruntime.LensFact{phase}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("retry apply loss %v", loss)
	}
	if sender.failed != "" {
		t.Fatal(sender.failed)
	}
	assertCacheMatchesRead(t, measurement, remoteMeasurement, spinemodel.FunctionTypeMeasurementDescriptionListData, descriptionIDs)
	assertCacheMatchesRead(t, measurement, remoteMeasurement, spinemodel.FunctionTypeMeasurementListData, valueIDs)
	assertCacheMatchesRead(t, electrical, remoteElectrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, parameterIDs)
	if idSetHas(descriptionIDs(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementDescriptionListData)), totalID) ||
		idSetHas(valueIDs(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData)), totalID) ||
		idSetHas(parameterIDs(remoteElectrical.DataCopy(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)), totalID) {
		t.Fatal("retry left the subscriber total")
	}
	if len(service.LocalDevice().SubscriptionManager().SubscriptionsOnFeature(*measurement.Address())) != subscriptions {
		t.Fatal("retry dropped the subscription")
	}
	if !hasRow(readRows(t, entity), wantRow{scope: "acPower", measure: "power", unit: "W", number: 15, acType: "real", variant: "rms", phase: "a", reference: "neutral"}) {
		t.Fatal("phase was not kept")
	}
}

func TestChargerOutputPendingDeleteDoesNotReuseMeasurementID(t *testing.T) {
	// Frequency is measurement 0 and phase power is measurement 1. The next
	// cut keeps frequency, replaces power with current, and the first delete
	// of measurement 1 fails. Current must not take that pending measurement
	// id or its electrical parameter id. Bringing power back while current
	// stays keeps distinct parameter ids in the local table and in the
	// subscriber cache. Repeating the current cut deletes the power id, leaves
	// the current id in place, and does not tell the subscriber to delete the
	// current.
	binding, _, service := newChargerBinding(t)
	frequency := lensQuantity("evse.ac.frequency", "", "50", 0, "unit.hertz")
	power := lensQuantity("evse.ac.active_power", "a", "15", 0, "unit.watt")
	current := lensQuantity("evse.ac.current", "a", "6", 0, "unit.ampere")
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{frequency, power},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	measurement := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("measurement features are absent")
	}
	frequencyID, ok := descriptionID(t, measurement, "acFrequency")
	if !ok || frequencyID != 0 {
		t.Fatalf("frequency id = %d present %v", frequencyID, ok)
	}
	powerID, ok := descriptionID(t, measurement, "acPower")
	if !ok || powerID != 1 {
		t.Fatalf("power id = %d present %v", powerID, ok)
	}
	sender := &pendingDeleteSender{pending: powerID}
	remote, remoteMeasurement, remoteElectrical := subscribeRemote(t, service.LocalDevice(), sender, "subscriber-pending", measurement, electrical)
	sender.remote = remote

	result.Facts = []eebusruntime.LensFact{frequency, current}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("replace loss %v", loss)
	}
	if !sender.failedOnce {
		t.Fatal("delete notify did not fail")
	}
	if !chargerHas(binding.MonitoringLoss("bay"), "measurement") {
		t.Fatalf("failed delete was discarded, loss %v", binding.MonitoringLoss("bay"))
	}
	measurement = entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical = entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("measurement features were replaced")
	}
	if got, still := descriptionID(t, measurement, "acFrequency"); !still || got != frequencyID {
		t.Fatalf("frequency id changed to %d present %v", got, still)
	}
	if _, still := descriptionID(t, measurement, "acPower"); still {
		t.Fatal("fresh read still has phase power")
	}
	currentID, ok := descriptionID(t, measurement, "acCurrent")
	if !ok {
		t.Fatal("current was not published")
	}
	if currentID == powerID || currentID == frequencyID {
		t.Fatalf("current reused a reserved id %d", currentID)
	}
	if got := rowByID(t, identityRows(t, entity), currentID); got.number != 6 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("current row %+v", got)
	}

	result.Facts = []eebusruntime.LensFact{frequency, current, power}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("restore power loss %v", loss)
	}
	measurement = entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical = entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("restore replaced the measurement features")
	}
	if got, still := descriptionID(t, measurement, "acPower"); !still || got != powerID {
		t.Fatalf("restored power id %d present %v", got, still)
	}
	if got, still := descriptionID(t, measurement, "acCurrent"); !still || got != currentID {
		t.Fatalf("restore recreated current as %d present %v", got, still)
	}
	localParameters := localFeatureData(t, electrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	cachedParameters := remoteElectrical.DataCopy(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	powerParameter := parameterIDFor(t, localParameters, powerID)
	currentParameter := parameterIDFor(t, localParameters, currentID)
	if powerParameter == currentParameter {
		t.Fatalf("power and current share parameter %d", powerParameter)
	}
	if got := parameterIDFor(t, cachedParameters, powerID); got != powerParameter {
		t.Fatalf("subscriber power parameter %d local %d", got, powerParameter)
	}
	if got := parameterIDFor(t, cachedParameters, currentID); got != currentParameter {
		t.Fatalf("subscriber current parameter %d local %d", got, currentParameter)
	}

	result.Facts = []eebusruntime.LensFact{frequency, current}
	marked := len(sender.deleted)
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("repeat loss %v", loss)
	}
	if sender.failed != "" {
		t.Fatal(sender.failed)
	}
	if chargerHas(binding.MonitoringLoss("bay"), "measurement") {
		t.Fatalf("retry still reports the delete, loss %v", binding.MonitoringLoss("bay"))
	}
	if got, still := descriptionID(t, measurement, "acCurrent"); !still || got != currentID {
		t.Fatalf("repeat recreated current as %d present %v", got, still)
	}
	if got := rowByID(t, identityRows(t, entity), currentID); got.number != 6 || got.scope != "acCurrent" || got.phase != "a" {
		t.Fatalf("repeat current row %+v", got)
	}
	if got, still := descriptionID(t, measurement, "acFrequency"); !still || got != frequencyID {
		t.Fatalf("repeat frequency id %d present %v", got, still)
	}
	deletedPower := false
	for _, id := range sender.deleted[marked:] {
		if id == currentID {
			t.Fatalf("repeat deleted the current measurement %d in %v", currentID, sender.deleted[marked:])
		}
		if id == powerID {
			deletedPower = true
		}
	}
	if !deletedPower {
		t.Fatalf("repeat did not delete pending power %d, deletes %v", powerID, sender.deleted[marked:])
	}
	for _, cached := range []struct {
		name string
		data any
		ids  func(any) []spinemodel.MeasurementIdType
	}{
		{"description", remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementDescriptionListData), descriptionIDs},
		{"value", remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData), valueIDs},
		{"parameter", remoteElectrical.DataCopy(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData), parameterIDs},
	} {
		if !idSetHas(cached.ids(cached.data), currentID) {
			t.Fatalf("subscriber lost the current %s", cached.name)
		}
		if idSetHas(cached.ids(cached.data), powerID) {
			t.Fatalf("subscriber kept the power %s", cached.name)
		}
	}
	if number, present := measurementNumber(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData), currentID); !present || number != 6 {
		t.Fatalf("subscriber current %d present %v", number, present)
	}
	if number, present := measurementNumber(remoteMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData), frequencyID); !present || number != 50 {
		t.Fatalf("subscriber frequency %d present %v", number, present)
	}
}

func TestChargerOutputLaterSubscriberDropsWithheldTotal(t *testing.T) {
	// Two subscribers cache power and frequency. The first sender fails every
	// notify. The later subscriber still drops the withheld power rows. The
	// fresh read and that later cache take the new frequency, scenario 1 is
	// withdrawn with the power rows, and the failed delete stays reported.
	// The operating state still moves to failure on that cut.
	binding, _, service := newChargerBinding(t)
	total := lensQuantity("evse.ac.total_active_power", "", "9000", 0, "unit.watt")
	phase := lensQuantity("evse.ac.active_power", "a", "15", 0, "unit.watt")
	frequency := lensQuantity("evse.ac.frequency", "", "50", 0, "unit.hertz")
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{total, phase, frequency, lensSymbol("evse.status.fault", "clear")},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	measurement := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	electrical := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
	if measurement == nil || electrical == nil {
		t.Fatal("measurement features are absent")
	}
	totalID, ok := descriptionID(t, measurement, "acPowerTotal")
	if !ok {
		t.Fatal("total was not published")
	}
	frequencyID, ok := descriptionID(t, measurement, "acFrequency")
	if !ok {
		t.Fatal("frequency was not published")
	}
	assertSupport(t, nodeUseCases(t, entity), entity, spinemodel.UseCaseActorTypeMonitoredUnit, spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, "1.0.0", []spinemodel.UseCaseScenarioSupportType{1, 5})
	state := diagnosisState(t, entity)
	if state.OperatingState == nil || *state.OperatingState != spinemodel.DeviceDiagnosisOperatingStateTypeNormalOperation {
		t.Fatalf("operating state %v", state.OperatingState)
	}
	local := service.LocalDevice()
	failed := &failingSender{}
	subscribeRemote(t, local, failed, "subscriber-failed", measurement, electrical)
	healthy := &cacheSender{}
	healthyRemote, healthyMeasurement, healthyElectrical := subscribeRemote(t, local, healthy, "subscriber-healthy", measurement, electrical)
	healthy.remote = healthyRemote
	if subscribed := len(local.SubscriptionManager().SubscriptionsOnFeature(*measurement.Address())); subscribed != 2 {
		t.Fatalf("measurement subscribers = %d", subscribed)
	}

	result.Facts = []eebusruntime.LensFact{
		lensQuantity("evse.ac.frequency", "", "60", 0, "unit.hertz"),
		lensSymbol("evse.status.fault", "present"),
	}
	result.MemberSum = nil
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("partial apply loss %v", loss)
	}
	if healthy.failed != "" {
		t.Fatal(healthy.failed)
	}
	if !chargerHas(binding.MonitoringLoss("bay"), "measurement") {
		t.Fatalf("failed delete was discarded, loss %v", binding.MonitoringLoss("bay"))
	}
	measurement = entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	if measurement == nil {
		t.Fatal("measurement feature is absent")
	}
	if _, still := descriptionID(t, measurement, "acPowerTotal"); still {
		t.Fatal("fresh read still has the total")
	}
	fresh := localFeatureData(t, measurement, spinemodel.FunctionTypeMeasurementListData)
	cached := healthyMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData)
	if number, present := measurementNumber(fresh, frequencyID); !present || number != 60 {
		t.Fatalf("fresh frequency %d present %v", number, present)
	}
	if number, present := measurementNumber(cached, frequencyID); !present || number != 60 {
		t.Fatalf("healthy frequency %d present %v", number, present)
	}
	if idSetHas(descriptionIDs(healthyMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementDescriptionListData)), totalID) ||
		idSetHas(valueIDs(healthyMeasurement.DataCopy(spinemodel.FunctionTypeMeasurementListData)), totalID) ||
		idSetHas(parameterIDs(healthyElectrical.DataCopy(spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)), totalID) {
		t.Fatal("later subscriber kept the withheld total")
	}
	assertSupport(t, nodeUseCases(t, entity), entity, spinemodel.UseCaseActorTypeMonitoredUnit, spinemodel.UseCaseNameTypeMonitoringOfPowerConsumption, "1.0.0", []spinemodel.UseCaseScenarioSupportType{5})
	state = diagnosisState(t, entity)
	if state.OperatingState == nil || *state.OperatingState != spinemodel.DeviceDiagnosisOperatingStateTypeFailure {
		t.Fatalf("operating state stayed %v", state.OperatingState)
	}
}

func TestChargerOutputLookupFailureKeepsPublication(t *testing.T) {
	// A node lookup that fails once, then returns the same live node, must not
	// drop that node's publication cache. The next phase-only cut removes the
	// total and does not add a second phase row.
	binding, runtime, service := newChargerBindingRuntime(t)
	total := lensQuantity("evse.ac.total_active_power", "", "9000", 0, "unit.watt")
	phase := lensQuantity("evse.ac.active_power", "a", "15", 0, "unit.watt")
	result := eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{total, phase},
	}
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
	entity := entityAt(t, service, []spinemodel.AddressEntityType{2})
	phaseID := idByNumber(t, identityRows(t, entity), "acPower", "a", 15)
	if !charger.PublicationHas(runtime.node) {
		t.Fatal("published node is absent")
	}
	runtime.failLookup = 1
	if loss := binding.Apply(result); len(loss) != 1 || loss[0] != "existing_node" {
		t.Fatalf("lookup loss %v", loss)
	}
	if !charger.PublicationHas(runtime.node) {
		t.Fatal("lookup failure released the live node")
	}
	result.Facts = []eebusruntime.LensFact{phase}
	result.MemberSum = nil
	if loss := binding.Apply(result); len(loss) != 0 {
		t.Fatalf("phase-only loss %v", loss)
	}
	after := identityRows(t, entity)
	if got := rowByID(t, after, phaseID); got.number != 15 || got.scope != "acPower" || got.phase != "a" {
		t.Fatalf("phase row replaced %+v", got)
	}
	powers := 0
	for _, row := range after {
		if row.scope == "acPowerTotal" {
			t.Fatalf("stale total remained %+v", after)
		}
		if row.scope == "acPower" && row.phase == "a" {
			powers++
		}
	}
	if powers != 1 {
		t.Fatalf("phase rows %+v", after)
	}
}

func connectorCurrent(connector, phase, coefficient string) eebusruntime.LensFact {
	fact := lensQuantity("evse.ac.current", phase, coefficient, 0, "unit.ampere")
	fact.Connector = connector
	return fact
}

func connectorPower(connector, phase, coefficient string) eebusruntime.LensFact {
	fact := lensQuantity("evse.ac.active_power", phase, coefficient, 0, "unit.watt")
	fact.Connector = connector
	return fact
}

func connectorVoltage(connector, phase, coefficient string) eebusruntime.LensFact {
	fact := lensQuantity("evse.ac.voltage", phase, coefficient, 0, "unit.volt")
	fact.Connector = connector
	return fact
}

type identityRow struct {
	id           spinemodel.MeasurementIdType
	scope, phase string
	number       int64
}

func identityRows(t *testing.T, entity spineapi.EntityLocalInterface) []identityRow {
	t.Helper()
	descriptions := featureData[*spinemodel.MeasurementDescriptionListDataType](t, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.FunctionTypeMeasurementDescriptionListData)
	parameters := featureData[*spinemodel.ElectricalConnectionParameterDescriptionListDataType](t, entity, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	values := featureData[*spinemodel.MeasurementListDataType](t, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.FunctionTypeMeasurementListData)
	phaseOf := map[spinemodel.MeasurementIdType]string{}
	for _, parameter := range parameters.ElectricalConnectionParameterDescriptionData {
		if parameter.MeasurementId == nil {
			continue
		}
		phaseOf[*parameter.MeasurementId] = textOf(parameter.AcMeasuredPhases)
	}
	numberOf := map[spinemodel.MeasurementIdType]int64{}
	for _, value := range values.MeasurementData {
		if value.MeasurementId == nil || value.Value == nil || value.Value.Number == nil {
			continue
		}
		numberOf[*value.MeasurementId] = int64(*value.Value.Number)
	}
	rows := make([]identityRow, 0, len(descriptions.MeasurementDescriptionData))
	for _, description := range descriptions.MeasurementDescriptionData {
		if description.MeasurementId == nil {
			t.Fatal("description without an id")
		}
		id := *description.MeasurementId
		number, ok := numberOf[id]
		if !ok {
			t.Fatalf("value missing for %d", id)
		}
		rows = append(rows, identityRow{id: id, scope: textOf(description.ScopeType), phase: phaseOf[id], number: number})
	}
	return rows
}

func idByNumber(t *testing.T, rows []identityRow, scope, phase string, number int64) spinemodel.MeasurementIdType {
	t.Helper()
	var found spinemodel.MeasurementIdType
	count := 0
	for _, row := range rows {
		if row.scope == scope && row.phase == phase && row.number == number {
			found = row.id
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%s %s %d matches %d in %+v", scope, phase, number, count, rows)
	}
	return found
}

func rowByID(t *testing.T, rows []identityRow, id spinemodel.MeasurementIdType) identityRow {
	t.Helper()
	for _, row := range rows {
		if row.id == id {
			return row
		}
	}
	t.Fatalf("measurement %d is absent in %+v", id, rows)
	return identityRow{}
}

func publishFrequency(t *testing.T, binding *eebusruntime.OutputBinding) {
	t.Helper()
	if loss := binding.Apply(eebusruntime.LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{lensQuantity("evse.ac.frequency", "", "50", 0, "unit.hertz")},
	}); len(loss) != 0 {
		t.Fatalf("apply loss %v", loss)
	}
}

func newSwappableBinding(t *testing.T, runtime *chargerRuntime) (*eebusruntime.OutputBinding, *eebusfacade.OutputNode) {
	t.Helper()
	if runtime.node == nil {
		runtime.node = openChargerNode(t)
	}
	binding, err := eebusruntime.NewOutputBinding(runtime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return binding, runtime.node
}

func openChargerNode(t *testing.T) *eebusfacade.OutputNode {
	t.Helper()
	port := chargerListenPort
	chargerListenPort++
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface:     "fixture-interface",
		ListenPort:    port,
		ListenAddress: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)),
	}, chargerNodeToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Shutdown() })
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func nodeUseCases(t *testing.T, entity spineapi.EntityLocalInterface) *spinemodel.NodeManagementUseCaseDataType {
	t.Helper()
	device := entity.Device()
	if device == nil || device.NodeManagement() == nil {
		t.Fatal("node management is absent")
	}
	data, err := spine.LocalFeatureDataCopyOfType[*spinemodel.NodeManagementUseCaseDataType](device.NodeManagement(), spinemodel.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		t.Fatal(err)
	}
	return data
}

type cacheSender struct {
	remote *spine.DeviceRemote
	failed string
}

func (s *cacheSender) ProcessResponseForMsgCounterReference(*spinemodel.MsgCounterType) {}

func (s *cacheSender) Request(spinemodel.CmdClassifierType, *spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType, bool, []spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	return nil, nil
}

func (s *cacheSender) ResultSuccess(*spinemodel.HeaderType, *spinemodel.FeatureAddressType) error {
	return nil
}

func (s *cacheSender) ResultError(*spinemodel.HeaderType, *spinemodel.FeatureAddressType, *spinemodel.ErrorType) error {
	return nil
}

func (s *cacheSender) Reply(*spinemodel.HeaderType, *spinemodel.FeatureAddressType, spinemodel.CmdType) error {
	return nil
}

func (s *cacheSender) Subscribe(*spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType, spinemodel.FeatureTypeType) (*spinemodel.MsgCounterType, error) {
	return nil, nil
}

func (s *cacheSender) Unsubscribe(*spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType) (*spinemodel.MsgCounterType, error) {
	return nil, nil
}

func (s *cacheSender) Bind(*spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType, spinemodel.FeatureTypeType) (*spinemodel.MsgCounterType, error) {
	return nil, nil
}

func (s *cacheSender) Unbind(*spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType) (*spinemodel.MsgCounterType, error) {
	return nil, nil
}

type failingSender struct {
	cacheSender
}

type deleteRecorder struct {
	cacheSender
	deleted []spinemodel.MeasurementIdType
}

func (s *deleteRecorder) Notify(senderAddress, destination *spinemodel.FeatureAddressType, cmd spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	if id, ok := rowDeleteID(cmd); ok {
		s.deleted = append(s.deleted, id)
	}
	return s.cacheSender.Notify(senderAddress, destination, cmd)
}

func rowDeleteID(cmd spinemodel.CmdType) (spinemodel.MeasurementIdType, bool) {
	_, deleted := cmd.ExtractFilter()
	if deleted == nil {
		return 0, false
	}
	data, err := deleted.Data()
	if err != nil || data == nil || data.Elements != nil {
		return 0, false
	}
	return selectorMeasurementID(deleted)
}

func measurementNumber(data any, id spinemodel.MeasurementIdType) (int64, bool) {
	list, _ := data.(*spinemodel.MeasurementListDataType)
	if list == nil {
		return 0, false
	}
	for _, item := range list.MeasurementData {
		if item.MeasurementId == nil || *item.MeasurementId != id || item.Value == nil || item.Value.Number == nil {
			continue
		}
		return int64(*item.Value.Number), true
	}
	return 0, false
}

func (s *failingSender) Notify(*spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType, spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	return nil, errors.New("send failed")
}

type pendingDeleteSender struct {
	cacheSender
	pending    spinemodel.MeasurementIdType
	failedOnce bool
	deleted    []spinemodel.MeasurementIdType
}

func (s *pendingDeleteSender) Notify(senderAddress, destination *spinemodel.FeatureAddressType, cmd spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	if id, ok := rowDeleteID(cmd); ok {
		s.deleted = append(s.deleted, id)
		if !s.failedOnce && id == s.pending {
			s.failedOnce = true
			return nil, errors.New("delete notify failed")
		}
	}
	return s.cacheSender.Notify(senderAddress, destination, cmd)
}

type failOnceTotalDeleteSender struct {
	cacheSender
	total      spinemodel.MeasurementIdType
	failedOnce bool
}

func (s *failOnceTotalDeleteSender) Notify(senderAddress, destination *spinemodel.FeatureAddressType, cmd spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	if !s.failedOnce {
		if _, deleted := cmd.ExtractFilter(); deleted != nil {
			if id, ok := selectorMeasurementID(deleted); ok && id == s.total {
				s.failedOnce = true
				return nil, errors.New("delete notify failed")
			}
		}
	}
	return s.cacheSender.Notify(senderAddress, destination, cmd)
}

func selectorMeasurementID(filter *spinemodel.FilterType) (spinemodel.MeasurementIdType, bool) {
	if filter == nil {
		return 0, false
	}
	data, err := filter.Data()
	if err != nil || data == nil || data.Selector == nil {
		return 0, false
	}
	value := reflect.ValueOf(data.Selector)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return 0, false
	}
	field := value.Elem().FieldByName("MeasurementId")
	if !field.IsValid() || field.Kind() != reflect.Ptr || field.IsNil() {
		return 0, false
	}
	id, ok := field.Elem().Interface().(spinemodel.MeasurementIdType)
	return id, ok
}

func (s *cacheSender) Notify(_, destination *spinemodel.FeatureAddressType, cmd spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	if s.remote == nil || destination == nil {
		s.failed = "notify without a subscriber"
		return nil, errors.New(s.failed)
	}
	feature := s.remote.FeatureByAddress(destination)
	if feature == nil {
		s.failed = "notify destination is absent"
		return nil, errors.New(s.failed)
	}
	data, err := cmd.Data()
	if err != nil || data.Function == nil {
		s.failed = "notify data is absent"
		return nil, errors.New(s.failed)
	}
	partial, deleted := cmd.ExtractFilter()
	if _, updateErr := feature.UpdateData(true, *data.Function, data.Value, partial, deleted); updateErr != nil {
		s.failed = updateErr.String()
		return nil, errors.New(s.failed)
	}
	return nil, nil
}

func (s *cacheSender) Write(*spinemodel.FeatureAddressType, *spinemodel.FeatureAddressType, spinemodel.CmdType) (*spinemodel.MsgCounterType, error) {
	return nil, nil
}

func (s *cacheSender) DatagramForMsgCounter(spinemodel.MsgCounterType) (spinemodel.DatagramType, error) {
	return spinemodel.DatagramType{}, nil
}

func seedRemote(t *testing.T, remote spineapi.FeatureRemoteInterface, local spineapi.FeatureLocalInterface, function spinemodel.FunctionType) {
	t.Helper()
	data, err := spine.LocalFeatureDataCopyOfType[any](local, function)
	if err != nil || data == nil {
		t.Fatalf("seed %s: %v", function, err)
	}
	if _, updateErr := remote.UpdateData(true, function, data, nil, nil); updateErr != nil {
		t.Fatalf("seed %s: %s", function, updateErr.String())
	}
}

func subscribeRemote(t *testing.T, local spineapi.DeviceLocalInterface, sender spineapi.SenderInterface, ski string, measurement, electrical spineapi.FeatureLocalInterface) (*spine.DeviceRemote, spineapi.FeatureRemoteInterface, spineapi.FeatureRemoteInterface) {
	t.Helper()
	remote := spine.NewDeviceRemote(local, ski, sender)
	client := spine.NewEntityRemote(remote, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1})
	remote.AddEntity(client)
	remoteMeasurement := spine.NewFeatureRemote(client.NextFeatureId(), client, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeClient)
	remoteElectrical := spine.NewFeatureRemote(client.NextFeatureId(), client, spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeClient)
	client.AddFeature(remoteMeasurement)
	client.AddFeature(remoteElectrical)
	seedRemote(t, remoteMeasurement, measurement, spinemodel.FunctionTypeMeasurementDescriptionListData)
	seedRemote(t, remoteMeasurement, measurement, spinemodel.FunctionTypeMeasurementListData)
	seedRemote(t, remoteElectrical, electrical, spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData)
	subscribeFeature(t, local, remote, measurement, remoteMeasurement)
	subscribeFeature(t, local, remote, electrical, remoteElectrical)
	return remote, remoteMeasurement, remoteElectrical
}

func subscribeFeature(t *testing.T, local spineapi.DeviceLocalInterface, remote *spine.DeviceRemote, server spineapi.FeatureLocalInterface, client spineapi.FeatureRemoteInterface) {
	t.Helper()
	kind := server.Type()
	if err := local.SubscriptionManager().AddSubscription(remote, spinemodel.SubscriptionManagementRequestCallType{
		ClientAddress:     client.Address(),
		ServerAddress:     server.Address(),
		ServerFeatureType: &kind,
	}); err != nil {
		t.Fatal(err)
	}
}

func localFeatureData(t *testing.T, feature spineapi.FeatureLocalInterface, function spinemodel.FunctionType) any {
	t.Helper()
	data, err := spine.LocalFeatureDataCopyOfType[any](feature, function)
	if err != nil || data == nil {
		t.Fatal(err)
	}
	return data
}

func descriptionID(t *testing.T, feature spineapi.FeatureLocalInterface, scope string) (spinemodel.MeasurementIdType, bool) {
	t.Helper()
	list, err := spine.LocalFeatureDataCopyOfType[*spinemodel.MeasurementDescriptionListDataType](feature, spinemodel.FunctionTypeMeasurementDescriptionListData)
	if err != nil || list == nil {
		t.Fatal(err)
	}
	for _, item := range list.MeasurementDescriptionData {
		if item.MeasurementId != nil && textOf(item.ScopeType) == scope {
			return *item.MeasurementId, true
		}
	}
	return 0, false
}

func assertCacheMatchesRead(t *testing.T, local spineapi.FeatureLocalInterface, remote spineapi.FeatureRemoteInterface, function spinemodel.FunctionType, ids func(any) []spinemodel.MeasurementIdType) {
	t.Helper()
	fresh, err := spine.LocalFeatureDataCopyOfType[any](local, function)
	if err != nil || fresh == nil {
		t.Fatal(err)
	}
	cached := remote.DataCopy(function)
	if !reflect.DeepEqual(ids(fresh), ids(cached)) {
		t.Fatalf("%s fresh %v cache %v", function, ids(fresh), ids(cached))
	}
}

func descriptionIDs(data any) []spinemodel.MeasurementIdType {
	list, _ := data.(*spinemodel.MeasurementDescriptionListDataType)
	if list == nil {
		return nil
	}
	return sortedIDs(list.MeasurementDescriptionData, func(item spinemodel.MeasurementDescriptionDataType) (spinemodel.MeasurementIdType, bool) {
		if item.MeasurementId == nil {
			return 0, false
		}
		return *item.MeasurementId, true
	})
}

func valueIDs(data any) []spinemodel.MeasurementIdType {
	list, _ := data.(*spinemodel.MeasurementListDataType)
	if list == nil {
		return nil
	}
	return sortedIDs(list.MeasurementData, func(item spinemodel.MeasurementDataType) (spinemodel.MeasurementIdType, bool) {
		if item.MeasurementId == nil {
			return 0, false
		}
		return *item.MeasurementId, true
	})
}

func parameterIDFor(t *testing.T, data any, measurement spinemodel.MeasurementIdType) spinemodel.ElectricalConnectionParameterIdType {
	t.Helper()
	list, _ := data.(*spinemodel.ElectricalConnectionParameterDescriptionListDataType)
	if list == nil {
		t.Fatal("parameter list is absent")
	}
	var found spinemodel.ElectricalConnectionParameterIdType
	count := 0
	for _, item := range list.ElectricalConnectionParameterDescriptionData {
		if item.MeasurementId == nil || *item.MeasurementId != measurement || item.ParameterId == nil {
			continue
		}
		found = *item.ParameterId
		count++
	}
	if count != 1 {
		t.Fatalf("measurement %d has %d parameters", measurement, count)
	}
	return found
}

func parameterIDs(data any) []spinemodel.MeasurementIdType {
	list, _ := data.(*spinemodel.ElectricalConnectionParameterDescriptionListDataType)
	if list == nil {
		return nil
	}
	return sortedIDs(list.ElectricalConnectionParameterDescriptionData, func(item spinemodel.ElectricalConnectionParameterDescriptionDataType) (spinemodel.MeasurementIdType, bool) {
		if item.MeasurementId == nil {
			return 0, false
		}
		return *item.MeasurementId, true
	})
}

func sortedIDs[T any](items []T, idOf func(T) (spinemodel.MeasurementIdType, bool)) []spinemodel.MeasurementIdType {
	ids := make([]spinemodel.MeasurementIdType, 0, len(items))
	for _, item := range items {
		id, ok := idOf(item)
		if ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func idSetHas(ids []spinemodel.MeasurementIdType, want spinemodel.MeasurementIdType) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

var _ spineapi.SenderInterface = (*cacheSender)(nil)

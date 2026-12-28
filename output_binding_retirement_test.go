package eebusruntime_test

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/offlinepeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	retiredTemperature = "pv.temperature.inverter"
	retiredFrequency   = "pv.ac.frequency"
	retiredImport      = "infrastructure.energy.import"
	retiredExport      = "infrastructure.energy.export"
	retiredMode        = "thermal.mode.dhw"
	retiredHotWater    = "thermal.measurement.dhw_temperature"
)

func TestStoppedObservationLeavesTheServedPeerOutput(t *testing.T) {
	kelvin := func(coefficient string) semreg.Value { return roomSetpointQuantity(coefficient, -2, "unit.kelvin") }
	inverterFact := func(element string, value semreg.Value) graph.LensFact {
		return retirementFact(element, "pv.dimension.inverter", "device", value)
	}
	meterFact := func(element, coefficient string, exponent int32) graph.LensFact {
		return retirementFact(element, "infrastructure.dimension.meter", "device", roomSetpointQuantity(coefficient, exponent, "unit.joule"))
	}
	frequency := inverterFact(retiredFrequency, roomSetpointQuantity("5", 1, "unit.hertz"))
	withdrawnFrequency := frequency
	withdrawnFrequency.Candidates = nil
	hotWater := retirementFact(retiredHotWater, "thermal.dimension.dhw", "device", kelvin("32315"))
	auto, on := 1.0, 2.0
	for _, tc := range []struct {
		name, kind, element          string
		first, stopped, replacement  []graph.LensFact
		reading, sibling             func(*testing.T, *vehicleReader) *float64
		want, replaced, siblingValue float64
	}{
		{
			name: "inverter temperature", kind: "resource.inverter", element: retiredTemperature,
			first:       []graph.LensFact{inverterFact(retiredTemperature, kelvin("29865")), frequency},
			stopped:     []graph.LensFact{frequency},
			replacement: []graph.LensFact{inverterFact(retiredTemperature, kelvin("30325")), frequency},
			reading:     servedMeasurement("Inverter", "componentTemperature"), sibling: servedMeasurement("Inverter", "acFrequency"),
			want: 25.5, replaced: 30.1, siblingValue: 50,
		},
		{
			name: "meter import", kind: "resource.meter", element: retiredImport,
			first:       []graph.LensFact{meterFact(retiredImport, "2355552", 3), meterFact(retiredExport, "36", 5)},
			stopped:     []graph.LensFact{meterFact(retiredExport, "36", 5)},
			replacement: []graph.LensFact{meterFact(retiredImport, "72", 5), meterFact(retiredExport, "36", 5)},
			reading:     servedMeasurement("SubMeterElectricity", "acEnergyConsumed"), sibling: servedMeasurement("SubMeterElectricity", "acEnergyProduced"),
			want: 654320, replaced: 2000, siblingValue: -1000,
		},
		{
			name: "hot water mode", kind: "resource.domestic_hot_water", element: retiredMode,
			first:       append(retirementModeFacts("device", "auto"), hotWater),
			stopped:     []graph.LensFact{hotWater},
			replacement: append(retirementModeFacts("device", "on"), hotWater),
			reading:     servedHotWaterMode, sibling: servedMeasurement("DHWCircuit", "dhwTemperature"),
			want: auto, replaced: on, siblingValue: 50,
		},
		{
			name: "inverter control", kind: "resource.inverter", element: retiredFrequency,
			first:       []graph.LensFact{frequency, inverterFact(retiredTemperature, kelvin("29865"))},
			stopped:     []graph.LensFact{withdrawnFrequency, inverterFact(retiredTemperature, kelvin("29865"))},
			replacement: []graph.LensFact{inverterFact(retiredFrequency, roomSetpointQuantity("51", 0, "unit.hertz")), inverterFact(retiredTemperature, kelvin("29865"))},
			reading:     servedMeasurement("Inverter", "acFrequency"), sibling: servedMeasurement("Inverter", "componentTemperature"),
			want: 50, replaced: 51, siblingValue: 25.5,
		},
	} {
		for _, cut := range []struct {
			name         string
			completeness graph.Completeness
			omitted      []semreg.AssetID
		}{
			{"complete", graph.CutComplete, nil},
			{"unrelated asset omitted", graph.CutComplete, []semreg.AssetID{"asset-unrelated"}},
			{"partial", graph.CutPartial, []semreg.AssetID{"asset-unrelated"}},
		} {
			t.Run(tc.name+"/"+cut.name, func(t *testing.T) {
				resources := map[string]string{"device": tc.kind}
				input := retirementInput(
					retirementCut{name: "bare", completeness: graph.CutComplete, resources: resources, facts: tc.first},
					retirementCut{name: "unreachable", completeness: cut.completeness, resources: resources, omitted: []semreg.AssetID{"asset-device"}},
					retirementCut{name: "stopped", completeness: cut.completeness, resources: resources, omitted: cut.omitted, facts: tc.stopped},
					retirementCut{name: "replaced", completeness: cut.completeness, resources: resources, omitted: cut.omitted, facts: tc.replacement},
				)
				service, _ := startOutputWithOperations(t, input, nil)
				input.settled(t)
				peer := newVehicleReader(t, service)
				require := func(step string, want *float64) {
					t.Helper()
					if got := tc.reading(t, peer); !sameReading(got, want) {
						t.Errorf("%s: peer read %s, want %s", step, readingText(got), readingText(want))
					}
					if got := tc.sibling(t, peer); !sameReading(got, &tc.siblingValue) {
						t.Errorf("%s: peer read sibling %s, want %v", step, readingText(got), tc.siblingValue)
					}
				}
				require("published", &tc.want)
				input.advance(t, "unreachable")
				require("unavailable capture", &tc.want)
				input.requireNoCurrentFact(t, "stopped", tc.element)
				input.advance(t, "stopped")
				require("withdrawn", nil)
				input.advance(t, "unreachable")
				require("unavailable capture after withdrawal", nil)
				input.advance(t, "replaced")
				require("replaced", &tc.replaced)
			})
		}
	}
}

func TestRetiredAddressNeverServesTheReplacement(t *testing.T) {
	temperature := func(resource, coefficient string) graph.LensFact {
		return retirementFact(retiredTemperature, "pv.dimension.inverter", resource, roomSetpointQuantity(coefficient, -2, "unit.kelvin"))
	}
	before := map[string]string{"old": "resource.inverter", "sibling": "resource.inverter"}
	after := map[string]string{"new": "resource.inverter", "sibling": "resource.inverter"}
	for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
		t.Run(string(completeness), func(t *testing.T) {
			ended := retirementCut{name: "ended", completeness: completeness, resources: map[string]string{"sibling": "resource.inverter"},
				facts: []graph.LensFact{temperature("sibling", "30325")}, emptied: []string{"old"}}
			input := retirementInput(
				retirementCut{name: "bare", completeness: graph.CutComplete, resources: before,
					facts: []graph.LensFact{temperature("old", "29865"), temperature("sibling", "30325")}},
				ended,
				retirementCut{name: "replaced", completeness: completeness, resources: after, emptied: []string{"old"},
					facts: []graph.LensFact{temperature("new", "29415"), temperature("sibling", "30325")}},
			)
			service, _ := startOutputWithOperations(t, input, nil)
			input.settled(t)
			peer := newVehicleReader(t, service)
			values := func() map[uint]float64 {
				t.Helper()
				served := map[uint]float64{}
				for _, entity := range peer.discover(t)["Inverter"] {
					address := peer.discovery(t).server(t, entity, "Measurement")
					if value := readMeasurement(t, peer, address, "componentTemperature"); value != nil {
						served[entity[0]] = *value
					}
				}
				return served
			}
			published := values()
			var old, sibling uint
			for entity, value := range published {
				if math.Abs(value-25.5) < 1e-9 {
					old = entity
				} else {
					sibling = entity
				}
			}
			if len(published) != 2 || old == 0 || !sameReading(ptrTo(published[sibling]), ptrTo(30.1)) {
				t.Fatalf("published inverter temperatures %v", published)
			}
			address := peer.discovery(t).server(t, []uint{old}, "Measurement")
			for _, step := range []struct {
				name  semreg.Digest
				count int
			}{{"ended", 1}, {"replaced", 2}} {
				input.advance(t, step.name)
				if raw, err := peerReadResult(t, peer, address, "measurementListData"); err == nil {
					t.Errorf("%s: retired address answered %s", step.name, raw)
				}
				served := values()
				if _, present := served[old]; present || len(served) != step.count || !sameReading(ptrTo(served[sibling]), ptrTo(30.1)) {
					t.Errorf("%s: served inverter temperatures %v", step.name, served)
				}
			}
		})
	}
}

func TestUnavailablePhaseLeavesTheOtherPhase(t *testing.T) {
	for _, tc := range []struct {
		name         string
		current      string
		phaseB       float64
		otherOmitted bool
	}{
		{name: "other phase measured", current: "9", phaseB: 9},
		{name: "other phase omitted", phaseB: 8, otherOmitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := newVehicleCutInput()
			ref := graph.CutRef{CutID: "phase", Completeness: graph.CutPartial}
			page, energy := input.pages["admitted"], input.energyPages["admitted"]
			unavailable := subjectFact("phase-1", vehicleQuantity("evse.ac.current", "phase-1", "7", 0, "unit.ampere"))
			unavailable.Candidates = nil
			energy.Facts = []graph.LensFact{unavailable}
			if tc.otherOmitted {
				ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-phase-2", Reason: graph.NotIncludedSourceUnavailable}}
				energy.Resources = slices.DeleteFunc(slices.Clone(energy.Resources), func(row graph.LensResource) bool { return row.AssetID == "asset-phase-2" })
				energy.Relations = slices.DeleteFunc(slices.Clone(energy.Relations), func(row graph.LensRelation) bool { return row.To == "phase-2" })
			} else {
				session := subjectFact("session-a", vehicleQuantity("evse.energy.session", "", "72", 5, "unit.joule"))
				session.Candidates = nil
				energy.Facts = append(energy.Facts, session, subjectFact("phase-2", vehicleQuantity("evse.ac.current", "phase-2", tc.current, 0, "unit.ampere")))
			}
			page.Cut, energy.Cut = ref, ref
			input.pages["phase"], input.energyPages["phase"] = page, energy

			service, _ := startVehicleOutput(t, input)
			input.settled(t)
			peer := newVehicleReader(t, service)
			input.advance(t, "admitted")
			address := peer.discover(t)["EV"][0]
			assertVehiclePeerValues(t, peer, address, 7)
			input.advance(t, "phase")
			var values struct {
				Rows []struct {
					Value *struct {
						Number float64 `json:"number"`
						Scale  int     `json:"scale"`
					} `json:"value"`
				} `json:"measurementData"`
			}
			peer.read(t, peer.discovery(t).server(t, address, "Measurement"), "measurementListData", &values)
			if len(values.Rows) != 5 {
				t.Fatalf("EV measurements %+v", values)
			}
			if values.Rows[1].Value != nil {
				t.Errorf("unavailable phase still serves %+v", *values.Rows[1].Value)
			}
			if b := values.Rows[2].Value; b == nil || b.Number*math.Pow10(b.Scale) != tc.phaseB {
				t.Errorf("other phase serves %+v, want %v", b, tc.phaseB)
			}
			if session := values.Rows[4].Value; (session != nil) != tc.otherOmitted {
				t.Errorf("session energy serves %+v, want a value: %v", session, tc.otherOmitted)
			}
		})
	}
}

func TestEndedChargerTakesItsVehicleWithIt(t *testing.T) {
	input := newVehicleCutInput()
	charger := semreg.Resource{ResourceID: "bay-a", Kind: "resource.evse", State: semreg.ResourceCurrent}
	input.snapshots = map[semreg.Digest][]semreg.Snapshot{
		"admitted": {{AssetID: "asset-bay-a", Resources: []semreg.Resource{charger}}},
		"ended":    {{AssetID: "asset-bay-a"}},
	}
	ref := graph.CutRef{CutID: "ended", Completeness: graph.CutPartial,
		NotIncluded: []graph.NotIncludedAsset{{AssetID: "asset-vehicle", Reason: graph.NotIncludedSourceUnavailable}}}
	page := graph.LensResult{Cut: ref}
	for _, row := range input.pages["bare"].Resources {
		if row.Resource.ResourceID != charger.ResourceID {
			page.Resources = append(page.Resources, row)
		}
	}
	input.pages["ended"], input.energyPages["ended"] = page, graph.LensResult{Cut: ref}

	service, output := startVehicleOutput(t, input)
	input.settled(t)
	peer := newVehicleReader(t, service)
	input.advance(t, "admitted")
	before := peer.discover(t)
	vehicle := before["EV"][0]
	measurement := peer.discovery(t).server(t, vehicle, "Measurement")

	input.advance(t, "ended")
	after := peer.discover(t)
	if len(after["EV"]) != 0 || len(after["EVSE"]) != 1 || slices.Equal(after["EVSE"][0], vehicle[:1]) || len(after["SubMeterElectricity"]) != 1 {
		t.Errorf("entities after the charger ended: %v", after)
	}
	if raw, err := peerReadResult(t, peer, measurement, "measurementListData"); err == nil {
		t.Errorf("vehicle below the ended charger answered %s", raw)
	}
	if line := vehicleResourceLine(output.Reason()); !line.Withdrawn || line.Announced {
		t.Errorf("vehicle withdrawal reason: %+v", line)
	}

	input.advance(t, "admitted")
	if got := peer.discover(t)["EV"]; len(got) != 1 || !slices.Equal(got[0], vehicle) {
		t.Fatalf("returned vehicle entities %v, want %v", got, vehicle)
	}
	assertVehiclePeerValues(t, peer, vehicle, 7)
}

func TestEndedRoomTemperatureKeepsTheManagedSetpoints(t *testing.T) {
	t.Run("fact gone", func(t *testing.T) { endRoomTemperatureWithManagedSetpoints(t, false) })
	t.Run("fact reported unavailable", func(t *testing.T) { endRoomTemperatureWithManagedSetpoints(t, true) })
}

func endRoomTemperatureWithManagedSetpoints(t *testing.T, reported bool) {
	t.Helper()
	const temperature, monitoring = "thermal.room.measurement_air_temperature", "monitoringOfRoomTemperature"
	input := roomHeatingSetpointInput()
	page, cut := input.pages["bare"], input.commits["bare"]
	for index := range page.Facts {
		if page.Facts[index].Subject == "room-a" {
			page.Facts[index].AssetID = "asset:settings-a"
		}
	}
	page.Relations[0].AssetID = "asset:link-a"
	for _, snapshot := range cut.Snapshots {
		// The setpoint fixture reports the mode "auto", so the capability declares it.
		choices := &snapshot.Capabilities[0].Constraints[0].Value
		choices.Symbols = append([]semreg.Symbol{{Namespace: fixtureRoomMode + "_supported", Token: "auto", Known: true}}, choices.Symbols...)
	}
	stopped := graph.LensResult{Resources: page.Resources, Relations: page.Relations[1:], Facts: slices.Clone(page.Facts),
		Cut: graph.CutRef{CutID: "stopped", Completeness: graph.CutPartial, NotIncluded: []graph.NotIncludedAsset{
			{AssetID: "asset:link-a", Reason: graph.NotIncludedSourceUnavailable}, {AssetID: "asset:settings-a", Reason: graph.NotIncludedSourceUnavailable},
		}}}
	stopped.Facts = slices.DeleteFunc(stopped.Facts, func(fact graph.LensFact) bool { return fact.Subject == "room-a" })
	stoppedCut := semdriver.SemanticCut{Ref: stopped.Cut, Snapshots: slices.Clone(cut.Snapshots)}
	for _, route := range cut.SettingRoutes {
		if route.For.Subject.ID != "room-a" {
			stoppedCut.SettingRoutes = append(stoppedCut.SettingRoutes, route)
		}
	}
	for index, room := range []string{"room-a", "room-b"} {
		fact := retirementFact(temperature, "thermal.dimension.room", room, roomSetpointQuantity("29415", -2, "unit.kelvin"))
		fact.AssetID = semreg.AssetID("asset:" + room)
		envelope := semreg.FactEnvelope{AssetID: fact.AssetID, Key: fact.Key, Candidates: fact.Candidates}
		page.Facts = append(page.Facts, fact)
		cut.Snapshots[index].Facts = append(cut.Snapshots[index].Facts, envelope)
		if room == "room-b" {
			stopped.Facts = append(stopped.Facts, fact)
			stoppedCut.Snapshots[index].Facts = append(stoppedCut.Snapshots[index].Facts, envelope)
		} else if reported {
			fact.Candidates = nil
			stopped.Facts = append(stopped.Facts, fact)
		}
	}
	input.pages["bare"], input.commits["bare"] = page, cut
	input.pages["stopped"], input.commits["stopped"] = stopped, stoppedCut
	owner := roomModeOwner{requests: make(chan roomModeRequest, 1)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	setpoint := peer.discovery(t).server(t, rooms[0], "Setpoint")
	hvac := peer.discovery(t).server(t, rooms[0], "HVAC")
	measurements := []vehicleWireAddress{
		peer.discovery(t).server(t, rooms[0], "Measurement"), peer.discovery(t).server(t, rooms[1], "Measurement"),
	}
	type served struct{ setpoints, relations, modes json.RawMessage }
	read := func() (result served) {
		t.Helper()
		for _, row := range []struct {
			address  vehicleWireAddress
			function string
			into     *json.RawMessage
		}{
			{setpoint, "setpointListData", &result.setpoints},
			{hvac, "hvacSystemFunctionSetpointRelationListData", &result.relations},
			{hvac, "hvacSystemFunctionListData", &result.modes},
		} {
			raw, err := peerReadResult(t, peer, row.address, row.function)
			if err != nil || len(raw) == 0 {
				t.Fatalf("read %s: %s, %v", row.function, raw, err)
			}
			*row.into = raw
		}
		return result
	}
	require := func(step string, want *float64) {
		t.Helper()
		for index, value := range []*float64{want, ptrTo(21)} {
			if value == nil {
				// The Measurement server leaves with its only use case.
				if raw, err := peerReadResult(t, peer, measurements[index], "measurementListData"); err == nil {
					t.Errorf("%s: room %d still answers %s", step, index, raw)
				}
			} else if got := readMeasurement(t, peer, peer.discovery(t).server(t, rooms[index], "Measurement"), "roomAirTemperature"); !sameReading(got, value) {
				t.Errorf("%s: room %d temperature %s, want %s", step, index, readingText(got), readingText(value))
			}
			if announced := heatingUseCaseAvailable(t, peer, rooms[index], "HVACRoom", monitoring); announced != (value != nil) {
				t.Errorf("%s: room %d announces its temperature: %v", step, index, announced)
			}
			for _, name := range []string{fixtureHeatingConfig, "monitoringOfRoomHeatingSystemFunction", "configurationOfRoomHeatingSystemFunction"} {
				if !heatingUseCaseAvailable(t, peer, rooms[index], "HVACRoom", name) {
					t.Errorf("%s: room %d no longer announces %s", step, index, name)
				}
			}
		}
	}
	require("published", ptrTo(21))
	before := read()
	input.advance(t, "stopped")
	require("stopped", nil)
	if after := read(); !reflect.DeepEqual(after, before) {
		t.Errorf("room settings changed from %s to %s", before, after)
	}
	write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), setpoint.Entity, setpoint.Feature, func(time.Time) {})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if result := write(ctx, 2, 22, true); result == offlinepeer.Accepted || len(owner.requests) != 0 {
		t.Errorf("write without a current setpoint source answered %d and reached %d owners", result, len(owner.requests))
	}
	input.advance(t, "bare")
	require("measured again", ptrTo(21))
}

type retirementCut struct {
	name         semreg.Digest
	completeness graph.Completeness
	resources    map[string]string
	emptied      []string
	omitted      []semreg.AssetID
	facts        []graph.LensFact
}

func retirementInput(cuts ...retirementCut) *vehicleCutInput {
	input := &vehicleCutInput{
		pages: map[semreg.Digest]graph.LensResult{}, commits: map[semreg.Digest]semdriver.SemanticCut{},
		next: make(chan semdriver.SemanticCut), resume: make(chan struct{}),
	}
	for _, step := range cuts {
		ref := graph.CutRef{CutID: step.name, Completeness: step.completeness}
		for _, asset := range step.omitted {
			ref.NotIncluded = append(ref.NotIncluded, graph.NotIncludedAsset{AssetID: asset, Reason: graph.NotIncludedSourceUnavailable})
		}
		page := graph.LensResult{Cut: ref, Facts: step.facts}
		cut := semdriver.SemanticCut{Ref: ref}
		for _, id := range step.emptied {
			cut.Snapshots = append(cut.Snapshots, semreg.Snapshot{AssetID: semreg.AssetID("asset-" + id)})
		}
		for id, kind := range step.resources {
			resource := semreg.Resource{ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind), State: semreg.ResourceCurrent}
			asset := semreg.AssetID("asset-" + id)
			if slices.Contains(step.omitted, asset) {
				continue
			}
			page.Resources = append(page.Resources, graph.LensResource{AssetID: asset, Resource: resource})
			snapshot := semreg.Snapshot{AssetID: asset, Resources: []semreg.Resource{resource}}
			for _, fact := range step.facts {
				if fact.AssetID == asset {
					snapshot.Facts = append(snapshot.Facts, semreg.FactEnvelope{AssetID: asset, Key: fact.Key, Candidates: fact.Candidates})
				}
			}
			cut.Snapshots = append(cut.Snapshots, snapshot)
		}
		input.pages[step.name], input.commits[step.name] = page, cut
	}
	return input
}

func (i *vehicleCutInput) requireNoCurrentFact(t *testing.T, name semreg.Digest, element string) {
	t.Helper()
	captured := false
	for _, snapshot := range i.commits[name].Snapshots {
		captured = captured || snapshot.AssetID == "asset-device"
		for _, fact := range snapshot.Facts {
			if string(fact.Key.FactID) == element && len(fact.Candidates) != 0 {
				t.Fatalf("snapshot of %s in cut %s still holds %s", snapshot.AssetID, name, element)
			}
		}
	}
	if !captured {
		t.Fatalf("cut %s did not capture the source", name)
	}
	for _, fact := range i.pages[name].Facts {
		if string(fact.Key.FactID) == element && len(fact.Candidates) != 0 {
			t.Fatalf("lens of cut %s still holds %s", name, element)
		}
	}
}

func retirementFact(element, dimension, resource string, value semreg.Value) graph.LensFact {
	fact := vehicleFact(element, "", &value)
	fact.Subject, fact.AssetID = semreg.ResourceID(resource), semreg.AssetID("asset-"+resource)
	fact.Key.Dimensions = []semreg.Dimension{{ID: semreg.DefinitionID(dimension),
		Value: semreg.Value{Kind: semreg.ValueText, Text: &resource}}}
	return fact
}

func retirementModeFacts(resource, mode string) []graph.LensFact {
	facts := dhwSetpointModeFacts(resource)
	facts[0].Candidates[0].Value.Symbol.Token = mode
	for index := range facts {
		facts[index].AssetID = semreg.AssetID("asset-" + resource)
	}
	return facts
}

func servedMeasurement(entity, scope string) func(*testing.T, *vehicleReader) *float64 {
	return func(t *testing.T, peer *vehicleReader) *float64 {
		t.Helper()
		return readMeasurement(t, peer, peer.discovery(t).server(t, peer.discover(t)[entity][0], "Measurement"), scope)
	}
}

func readMeasurement(t *testing.T, peer *vehicleReader, address vehicleWireAddress, scope string) *float64 {
	t.Helper()
	var descriptions struct {
		Rows []struct {
			ID    uint   `json:"measurementId"`
			Scope string `json:"scopeType"`
		} `json:"measurementDescriptionData"`
	}
	peer.read(t, address, "measurementDescriptionListData", &descriptions)
	var values struct {
		Rows []struct {
			ID     uint   `json:"measurementId"`
			State  string `json:"valueState"`
			Source string `json:"valueSource"`
			Value  *struct {
				Number float64 `json:"number"`
				Scale  int     `json:"scale"`
			} `json:"value"`
		} `json:"measurementData"`
	}
	peer.read(t, address, "measurementListData", &values)
	for _, description := range descriptions.Rows {
		for _, row := range values.Rows {
			if description.Scope != scope || row.ID != description.ID {
				continue
			}
			if row.Value == nil {
				if row.State != "error" || row.Source != "" {
					t.Errorf("unavailable %s has state %q and source %q", scope, row.State, row.Source)
				}
				return nil
			}
			if row.State != "normal" {
				t.Errorf("current %s has state %q", scope, row.State)
			}
			return ptrTo(row.Value.Number * math.Pow10(row.Value.Scale))
		}
	}
	t.Fatalf("no %s measurement at %v", scope, address)
	return nil
}

func servedHotWaterMode(t *testing.T, peer *vehicleReader) *float64 {
	t.Helper()
	circuit := peer.discover(t)["DHWCircuit"][0]
	announced := heatingUseCaseAvailable(t, peer, circuit, "DHWCircuit", "monitoringOfDhwSystemFunction")
	for feature := uint(1); feature < 16; feature++ {
		raw, err := peerReadResult(t, peer, vehicleWireAddress{Entity: circuit, Feature: feature}, "hvacSystemFunctionListData")
		if err != nil || len(raw) == 0 {
			continue
		}
		var data struct {
			Functions []struct {
				Mode *float64 `json:"currentOperationModeId"`
			} `json:"hvacSystemFunctionData"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		if len(data.Functions) != 0 && data.Functions[0].Mode != nil {
			if !announced {
				t.Error("hot water mode is served without its use case")
			}
			return data.Functions[0].Mode
		}
	}
	if announced {
		t.Error("hot water mode use case is announced without a mode")
	}
	return nil
}

func peerReadResult(t *testing.T, peer *vehicleReader, destination vehicleWireAddress, function string) (json.RawMessage, error) {
	t.Helper()
	peer.counter++
	source := vehicleNodeManagement()
	source.Device = "synthetic-peer"
	request, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": map[string]any{
			"addressSource": source, "addressDestination": destination,
			"msgCounter": peer.counter, "cmdClassifier": "read",
		},
		"payload": map[string]any{"cmd": []map[string]any{{function: struct{}{}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	peer.reply, peer.err = nil, nil
	peer.receiver.HandleShipPayloadMessage(request)
	if peer.err != nil {
		return nil, peer.err
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(peer.reply, &reply); err != nil {
		t.Fatalf("decode %s reply %q: %v", function, peer.reply, err)
	}
	return reply[function], nil
}

func sameReading(got, want *float64) bool {
	if got == nil || want == nil {
		return got == want
	}
	return math.Abs(*got-*want) < 1e-9
}

func readingText(value *float64) string {
	if value == nil {
		return "no value"
	}
	raw, _ := json.Marshal(*value)
	return string(raw)
}

func ptrTo(value float64) *float64 { return &value }

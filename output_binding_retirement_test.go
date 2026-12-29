package eebusruntime_test

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/base"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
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
			first:       []graph.LensFact{retirementMeterFact(retiredImport, "2355552", 3), retirementMeterFact(retiredExport, "36", 5)},
			stopped:     []graph.LensFact{retirementMeterFact(retiredExport, "36", 5)},
			replacement: []graph.LensFact{retirementMeterFact(retiredImport, "72", 5), retirementMeterFact(retiredExport, "36", 5)},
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

func TestServedTemperatureFollowsTheAssetThatSuppliedIt(t *testing.T) {
	const first, second = semreg.AssetID("asset-a"), semreg.AssetID("asset-b")
	temperature := func(asset semreg.AssetID, coefficient string) graph.LensFact {
		fact := retirementFact(retiredTemperature, "pv.dimension.inverter", "device", roomSetpointQuantity(coefficient, -2, "unit.kelvin"))
		fact.AssetID = asset
		return fact
	}
	frequency := retirementFact(retiredFrequency, "pv.dimension.inverter", "device", roomSetpointQuantity("5", 1, "unit.hertz"))
	fromFirst, fromSecond := temperature(first, "29865"), temperature(second, "30325")
	unavailable := fromSecond
	unavailable.Candidates = nil
	both := []semreg.AssetID{first, second}
	type step struct {
		name     semreg.Digest
		captured []semreg.AssetID
		omitted  []semreg.AssetID
		facts    []graph.LensFact
		want     *float64
	}
	published := step{"published", both, nil, []graph.LensFact{fromFirst, fromSecond}, ptrTo(25.5)}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"selected source ended", []step{published,
			{"other omitted", both[:1], both[1:], nil, nil},
			{"both omitted", nil, both, nil, nil},
			{"measured again", both, nil, []graph.LensFact{fromFirst, fromSecond}, ptrTo(25.5)}}},
		{"selected source omitted", []step{published,
			{"other ended", both[1:], both[:1], nil, ptrTo(25.5)},
			{"other unavailable", both[1:], both[:1], []graph.LensFact{unavailable}, ptrTo(25.5)},
			{"selected ended", both[:1], both[1:], nil, nil}}},
		{"other source selected", []step{published,
			{"other shown", both[1:], both[:1], []graph.LensFact{fromSecond}, ptrTo(30.1)},
			{"first ended", both[:1], both[1:], nil, ptrTo(30.1)},
			{"other ended", both[1:], both[:1], nil, nil}}},
	} {
		for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
			t.Run(tc.name+"/"+string(completeness), func(t *testing.T) {
				var cuts []retirementCut
				for index, step := range tc.steps {
					cut := retirementCut{name: step.name, completeness: completeness, resources: map[string]string{"device": "resource.inverter"},
						sources: step.captured, omitted: step.omitted, facts: append([]graph.LensFact{frequency}, step.facts...)}
					if index == 0 {
						cut.name, cut.completeness = "bare", graph.CutComplete
					}
					cuts = append(cuts, cut)
				}
				input := retirementInput(cuts...)
				service, _ := startOutputWithOperations(t, input, nil)
				input.settled(t)
				peer := newVehicleReader(t, service)
				for index, step := range tc.steps {
					if index != 0 {
						input.advance(t, step.name)
					}
					if got := servedMeasurement("Inverter", "componentTemperature")(t, peer); !sameReading(got, step.want) {
						t.Errorf("%s: peer read %s, want %s", step.name, readingText(got), readingText(step.want))
					}
					if got := servedMeasurement("Inverter", "acFrequency")(t, peer); !sameReading(got, ptrTo(50)) {
						t.Errorf("%s: peer read frequency %s", step.name, readingText(got))
					}
				}
			})
		}
	}
}

func TestSeparateSourceEndsItsReadingWhileTheResourceIsOmitted(t *testing.T) {
	const separate = semreg.AssetID("asset-separate")
	from := func(facts ...graph.LensFact) []graph.LensFact {
		for index := range facts {
			facts[index].AssetID = separate
		}
		return facts
	}
	kelvin := func(coefficient string) semreg.Value { return roomSetpointQuantity(coefficient, -2, "unit.kelvin") }
	inverterFact := func(element string, value semreg.Value) graph.LensFact {
		return retirementFact(element, "pv.dimension.inverter", "device", value)
	}
	for _, tc := range []struct {
		name, kind                   string
		sibling                      graph.LensFact
		first, replacement           []graph.LensFact
		reading, siblingReading      func(*testing.T, *vehicleReader) *float64
		want, replaced, siblingValue float64
	}{
		{"hot water mode", "resource.domestic_hot_water", retirementFact(retiredHotWater, "thermal.dimension.dhw", "device", kelvin("32315")),
			from(retirementModeFacts("device", "auto")...), from(retirementModeFacts("device", "on")...),
			servedHotWaterMode, servedMeasurement("DHWCircuit", "dhwTemperature"), 1, 2, 50},
		{"inverter temperature", "resource.inverter", inverterFact(retiredFrequency, roomSetpointQuantity("5", 1, "unit.hertz")),
			from(inverterFact(retiredTemperature, kelvin("29865"))), from(inverterFact(retiredTemperature, kelvin("30325"))),
			servedMeasurement("Inverter", "componentTemperature"), servedMeasurement("Inverter", "acFrequency"), 25.5, 30.1, 50},
		{"meter import", "resource.meter", retirementMeterFact(retiredExport, "36", 5),
			from(retirementMeterFact(retiredImport, "36", 5)), from(retirementMeterFact(retiredImport, "72", 5)),
			servedMeasurement("SubMeterElectricity", "acEnergyConsumed"), servedMeasurement("SubMeterElectricity", "acEnergyProduced"), 1000, 2000, -1000},
	} {
		for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
			t.Run(tc.name+"/"+string(completeness), func(t *testing.T) {
				resources := map[string]string{"device": tc.kind}
				device, sources := []semreg.AssetID{"asset-device"}, []semreg.AssetID{separate}
				input := retirementInput(
					retirementCut{name: "bare", completeness: graph.CutComplete, resources: resources, sources: sources, facts: append([]graph.LensFact{tc.sibling}, tc.first...)},
					retirementCut{name: "nothing captured", completeness: completeness, resources: resources, omitted: append(device, sources...)},
					retirementCut{name: "still held", completeness: completeness, resources: resources, omitted: device, sources: sources, facts: tc.first},
					retirementCut{name: "ended", completeness: completeness, resources: resources, omitted: device, sources: sources},
					retirementCut{name: "replaced", completeness: completeness, resources: resources, sources: sources, facts: append([]graph.LensFact{tc.sibling}, tc.replacement...)},
				)
				service, _ := startOutputWithOperations(t, input, nil)
				input.settled(t)
				peer := newVehicleReader(t, service)
				entities := peer.discover(t)
				for index, step := range []struct {
					name semreg.Digest
					want *float64
				}{{"bare", &tc.want}, {"nothing captured", &tc.want}, {"still held", &tc.want}, {"ended", nil}, {"nothing captured", nil}, {"replaced", &tc.replaced}} {
					if index != 0 {
						input.advance(t, step.name)
					}
					if got := tc.reading(t, peer); !sameReading(got, step.want) {
						t.Errorf("%s: peer read %s, want %s", step.name, readingText(got), readingText(step.want))
					}
					if got := tc.siblingReading(t, peer); !sameReading(got, &tc.siblingValue) {
						t.Errorf("%s: peer read sibling %s, want %v", step.name, readingText(got), tc.siblingValue)
					}
					if got := peer.discover(t); !reflect.DeepEqual(got, entities) {
						t.Errorf("%s: entities %v, want %v", step.name, got, entities)
					}
				}
			})
		}
	}
}

func TestInverterReadingsOnlyRequiresAdmission(t *testing.T) {
	temperature := retirementFact(retiredTemperature, "pv.dimension.inverter", "device", roomSetpointQuantity("29865", -2, "unit.kelvin"))
	for _, tc := range []struct {
		name              string
		admitted, enabled bool
	}{
		{name: "lens rejected", enabled: true},
		{name: "runtime disabled", admitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := retirementInput(retirementCut{name: "bare", completeness: graph.CutComplete,
				resources: map[string]string{"device": "resource.inverter"}, facts: []graph.LensFact{temperature}})
			started := startVehicleInstance(t, input, nil, nil, nil)
			input.settled(t)
			peer := newVehicleReader(t, started.service)
			read := servedMeasurement("Inverter", "componentTemperature")
			if got := read(t, peer); !sameReading(got, ptrTo(25.5)) {
				t.Fatalf("published temperature %s", readingText(got))
			}
			for _, value := range []eebusruntime.LensValue{{}, {Kind: "quantity", Coefficient: "30325", Exponent: -2}} {
				started.binding.Apply(eebusruntime.LensResult{Family: "inverter", ResourceID: "device", ReadingsOnly: true,
					LensAdmitted: tc.admitted, RuntimeEnabled: tc.enabled,
					Facts: []eebusruntime.LensFact{{Element: retiredTemperature, Value: value, Unit: "unit.kelvin"}}})
				if got := read(t, peer); !sameReading(got, ptrTo(25.5)) {
					t.Errorf("rejected update with value kind %q changed temperature to %s", value.Kind, readingText(got))
				}
			}
		})
	}
}

func TestEndedTemperatureOfAnOmittedInverterKeepsItsProductionLimit(t *testing.T) {
	const resource, separate = "resource:inverter:plant", semreg.AssetID("asset-separate")
	for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
		t.Run(string(completeness), func(t *testing.T) {
			binding, fallbacks, cuts, peerWrite := eebusruntime.NewPowerLimitHostFixture(t)
			plant := cuts[0].Snapshots[0]
			temperature := func(subject string, asset semreg.AssetID, coefficient string) graph.LensFact {
				fact := retirementFact(retiredTemperature, "pv.dimension.inverter", subject, roomSetpointQuantity(coefficient, -2, "unit.kelvin"))
				fact.AssetID = asset
				return fact
			}
			first, sibling := temperature(resource, separate, "29865"), temperature("sibling", "asset-sibling", "30325")
			envelope := func(fact graph.LensFact) []semreg.FactEnvelope {
				return []semreg.FactEnvelope{{AssetID: fact.AssetID, Key: fact.Key, Candidates: fact.Candidates}}
			}
			input := retirementInput()
			add := func(name semreg.Digest, captured, controlled, measured bool) {
				ref := graph.CutRef{CutID: name, Completeness: completeness}
				omitted := semreg.AssetID("asset-unrelated")
				if !captured {
					omitted = plant.AssetID
				}
				if name == "bare" {
					ref.Completeness = graph.CutComplete
				} else {
					ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: omitted, Reason: graph.NotIncludedSourceUnavailable}}
				}
				other := semreg.Resource{ResourceID: "sibling", Kind: "resource.inverter", State: semreg.ResourceCurrent}
				page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{{AssetID: "asset-sibling", Resource: other}}, Facts: []graph.LensFact{sibling}}
				source := semreg.Snapshot{AssetID: separate}
				cut := semdriver.SemanticCut{Ref: ref, SettingRoutes: cuts[0].SettingRoutes,
					Snapshots: []semreg.Snapshot{{AssetID: "asset-sibling", Resources: []semreg.Resource{other}, Facts: envelope(sibling)}}}
				if measured {
					page.Facts = append(page.Facts, first)
					source.Facts = envelope(first)
				}
				if captured {
					snapshot := plant
					if !controlled {
						snapshot.Capabilities = nil
					}
					for _, row := range snapshot.Resources {
						page.Resources = append(page.Resources, graph.LensResource{AssetID: snapshot.AssetID, Resource: row})
					}
					page.Services, page.Capabilities = snapshot.Services, snapshot.Capabilities
					cut.Snapshots = append(cut.Snapshots, snapshot)
				}
				cut.Snapshots = append(cut.Snapshots, source)
				input.pages[name], input.commits[name] = page, cut
			}
			add("bare", true, true, true)
			add("ended", false, false, false)
			add("again", true, true, true)
			add("withdrawn", true, false, true)

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- base.New(binding, true, fallbacks).StartOutput(ctx, input, &expiryHostPort{calls: make(chan expiryHostCall, 8)})
			}()
			defer func() {
				cancel()
				<-done
			}()
			input.settled(t)
			if !peerWrite(resource)() {
				t.Fatal("owner did not accept the production limit")
			}
			node := vehicleFixtureField(binding, "node").Interface()
			peer := newVehicleReader(t, vehicleFixtureField(node, "service").Interface().(*eebusservicebridge.Service))
			limitOf := func() any { return boundProductionLimit(binding, resource) }
			limit := limitOf()
			if limit == nil {
				t.Fatal("inverter has no production limit")
			}
			address := retirementEntity(t, peer, 25.5)
			other := retirementEntity(t, peer, 30.1)
			state := func() map[string]string {
				t.Helper()
				functions := map[string]string{}
				for feature, function := range map[string]string{
					"LoadControl": "loadControlLimitListData", "DeviceConfiguration": "deviceConfigurationKeyValueListData", "ElectricalConnection": "electricalConnectionCharacteristicListData",
				} {
					raw, err := peerReadResult(t, peer, peer.discovery(t).server(t, address, feature), function)
					if err != nil {
						t.Fatalf("read %s: %v", function, err)
					}
					functions[function] = string(raw)
				}
				raw, err := peerReadResult(t, peer, vehicleNodeManagement(), "nodeManagementUseCaseData")
				if err != nil {
					t.Fatal(err)
				}
				functions["use cases"] = string(raw)
				return functions
			}
			measurement := func(entity []uint) *float64 {
				return readMeasurement(t, peer, peer.discovery(t).server(t, entity, "Measurement"), "componentTemperature")
			}
			before := state()

			input.advance(t, "ended")
			if got := measurement(address); got != nil {
				t.Errorf("ended temperature still served %s", readingText(got))
			}
			if got := measurement(other); !sameReading(got, ptrTo(30.1)) {
				t.Errorf("sibling serves %s", readingText(got))
			}
			if got := state(); !reflect.DeepEqual(got, before) {
				t.Errorf("limit state changed from %v to %v", before, got)
			}
			if limitOf() != limit || vehicleFixtureField(limit, "ctx").Interface().(context.Context).Err() != nil {
				t.Error("production limit or its timer ended with the temperature")
			}

			input.advance(t, "again")
			if got := measurement(address); !sameReading(got, ptrTo(25.5)) || limitOf() == nil {
				t.Errorf("returned inverter serves %s, limit %v", readingText(got), limitOf())
			}
			if got := state(); !reflect.DeepEqual(got, before) {
				t.Errorf("returned limit state changed from %v to %v", before, got)
			}

			input.advance(t, "withdrawn")
			if got := measurement(address); !sameReading(got, ptrTo(25.5)) || limitOf() != nil ||
				heatingUseCaseAvailable(t, peer, address, "ControllableSystem", "limitationOfPowerProduction") {
				t.Errorf("withdrawn control: temperature %s, limit %v", readingText(got), limitOf())
			}
		})
	}
}

// boundProductionLimit is the limit machine that the binding holds for resource.
func boundProductionLimit(binding *eebusruntime.OutputBinding, resource string) any {
	entity := vehicleFixtureField(binding, "byResource").MapIndex(reflect.ValueOf(resource))
	limit := entity.FieldByName("powerLimit")
	if limit.IsNil() {
		return nil
	}
	return reflect.NewAt(limit.Elem().Type().Elem(), limit.Elem().UnsafePointer()).Interface()
}

func retirementEntity(t *testing.T, peer *vehicleReader, temperature float64) []uint {
	t.Helper()
	for _, entity := range peer.discover(t)["Inverter"] {
		if sameReading(readMeasurement(t, peer, peer.discovery(t).server(t, entity, "Measurement"), "componentTemperature"), &temperature) {
			return entity
		}
	}
	t.Fatalf("no inverter serves %v", temperature)
	return nil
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

func TestRoomSettingsStayReadableWithoutTheirRoute(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		measured, reported, withdrawn bool
		move                          bool
	}{
		{name: "temperature gone, settings omitted"},
		{name: "temperature reported unavailable, settings omitted", reported: true},
		{name: "temperature measured, settings omitted", measured: true, reported: true},
		{name: "temperature gone, settings withdrawn", withdrawn: true},
		{name: "zone moves while the room and settings are omitted", move: true},
	} {
		t.Run(tc.name, func(t *testing.T) { stopRoomSettings(t, tc.measured, tc.reported, tc.withdrawn, tc.move) })
	}
}

func stopRoomSettings(t *testing.T, measured, reported, withdrawn, move bool) {
	t.Helper()
	const temperature, settings = "thermal.room.measurement_air_temperature", semreg.AssetID("asset:settings-a")
	input := roomHeatingSetpointInput()
	page, cut := input.pages["bare"], input.commits["bare"]
	source := semreg.Snapshot{AssetID: settings}
	for index := range page.Facts {
		if fact := &page.Facts[index]; fact.Subject == "room-a" {
			fact.AssetID = settings
			source.Facts = append(source.Facts, semreg.FactEnvelope{AssetID: settings, Key: fact.Key, Candidates: fact.Candidates})
		}
	}
	page.Relations[0].AssetID = "asset:link-a"
	if move {
		page.Resources = append(page.Resources,
			graph.LensResource{AssetID: "asset:other-circuit", Resource: semreg.Resource{ResourceID: "other-circuit", Kind: "resource.thermal_circuit", State: semreg.ResourceCurrent}},
			graph.LensResource{AssetID: "asset:zone", Resource: semreg.Resource{ResourceID: "zone", Kind: "resource.zone", State: semreg.ResourceCurrent}})
		parent := page.Relations[0]
		parent.Definition.ID, parent.From = "thermal.relation.zone_room", "zone"
		zone := parent
		zone.Definition.ID, zone.From, zone.To, zone.AssetID = "thermal.relation.circuit_zone", "heat-circuit", "zone", "asset:zone"
		page.Relations = append([]graph.LensRelation{parent}, page.Relations[1:]...)
		page.Relations = append(page.Relations, zone)
	}
	for _, snapshot := range cut.Snapshots {
		// The setpoint fixture reports the mode "auto", so the capability declares it.
		choices := &snapshot.Capabilities[0].Constraints[0].Value
		choices.Symbols = append([]semreg.Symbol{{Namespace: fixtureRoomMode + "_supported", Token: "auto", Known: true}}, choices.Symbols...)
	}
	stopped := graph.LensResult{Resources: page.Resources, Relations: page.Relations[1:], Facts: slices.Clone(page.Facts),
		Cut: graph.CutRef{CutID: "stopped", Completeness: graph.CutPartial, NotIncluded: []graph.NotIncludedAsset{
			{AssetID: "asset:link-a", Reason: graph.NotIncludedSourceUnavailable},
		}}}
	stoppedCut := semdriver.SemanticCut{Snapshots: slices.Clone(cut.Snapshots)}
	if withdrawn {
		stoppedCut.Snapshots = append(stoppedCut.Snapshots, semreg.Snapshot{AssetID: settings})
	} else {
		stopped.Cut.NotIncluded = append(stopped.Cut.NotIncluded, graph.NotIncludedAsset{AssetID: settings, Reason: graph.NotIncludedSourceUnavailable})
	}
	stoppedCut.Ref = stopped.Cut
	stopped.Facts = slices.DeleteFunc(stopped.Facts, func(fact graph.LensFact) bool { return fact.Subject == "room-a" })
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
		if room == "room-b" || measured {
			stoppedCut.Snapshots[index].Facts = append(stoppedCut.Snapshots[index].Facts, envelope)
		} else {
			fact.Candidates = nil
		}
		if room == "room-b" || reported {
			stopped.Facts = append(stopped.Facts, fact)
		}
	}
	cut.Snapshots = append(cut.Snapshots, source)
	input.pages["bare"], input.commits["bare"] = page, cut
	input.pages["stopped"], input.commits["stopped"] = stopped, stoppedCut
	if move {
		moved, movedCut := stopped, stoppedCut
		moved.Cut.CutID = "moved"
		moved.Cut.NotIncluded = append(slices.Clone(stopped.Cut.NotIncluded),
			graph.NotIncludedAsset{AssetID: "asset:room-a", Reason: graph.NotIncludedSourceUnavailable})
		moved.Resources = slices.DeleteFunc(slices.Clone(stopped.Resources), func(resource graph.LensResource) bool { return resource.AssetID == "asset:room-a" })
		moved.Relations = slices.Clone(stopped.Relations)
		moved.Relations[len(moved.Relations)-1].From = "other-circuit"
		movedCut.Ref = moved.Cut
		movedCut.Snapshots = slices.DeleteFunc(slices.Clone(stoppedCut.Snapshots), func(snapshot semreg.Snapshot) bool { return snapshot.AssetID == "asset:room-a" })
		input.pages["moved"], input.commits["moved"] = moved, movedCut
	}
	owner := roomModeOwner{requests: make(chan roomModeRequest, 1)}
	service, _ := startOutputWithOperations(t, input, owner)
	input.settled(t)
	peer := newVehicleReader(t, service)
	rooms := peer.discover(t)["HVACRoom"]
	if len(rooms) != 2 {
		t.Fatalf("managed output rooms: %v", rooms)
	}
	if move && len(rooms[0]) < len(rooms[1]) {
		rooms[0], rooms[1] = rooms[1], rooms[0]
	}
	setpoint, hvac := peer.discovery(t).server(t, rooms[0], "Setpoint"), peer.discovery(t).server(t, rooms[0], "HVAC")
	measurement := peer.discovery(t).server(t, rooms[0], "Measurement")
	values := func(address vehicleWireAddress) json.RawMessage {
		t.Helper()
		raw, err := peerReadResult(t, peer, address, "setpointListData")
		if err != nil || len(raw) == 0 {
			t.Fatalf("read setpoints: %s, %v", raw, err)
		}
		return raw
	}
	mode := func() (current uint, changeable bool) {
		t.Helper()
		var data struct {
			Rows []struct {
				Mode       uint `json:"currentOperationModeId"`
				Changeable bool `json:"isOperationModeIdChangeable"`
			} `json:"hvacSystemFunctionData"`
		}
		peer.read(t, hvac, "hvacSystemFunctionListData", &data)
		if len(data.Rows) != 1 {
			t.Fatalf("room modes %+v", data)
		}
		return data.Rows[0].Mode, data.Rows[0].Changeable
	}
	type roomState struct{ measured, monitored, configured bool }
	require := func(step string, first roomState) {
		t.Helper()
		for index, want := range []roomState{first, {true, true, true}} {
			if want.measured {
				got := readMeasurement(t, peer, peer.discovery(t).server(t, rooms[index], "Measurement"), "roomAirTemperature")
				if !sameReading(got, ptrTo(21)) {
					t.Errorf("%s: room %d temperature %s", step, index, readingText(got))
				}
			} else if raw, err := peerReadResult(t, peer, measurement, "measurementListData"); err == nil {
				// The Measurement server leaves with its only use case.
				t.Errorf("%s: room %d still answers %s", step, index, raw)
			}
			for name, announced := range map[string]bool{
				"monitoringOfRoomTemperature":              want.measured,
				"monitoringOfRoomHeatingSystemFunction":    want.monitored,
				fixtureHeatingConfig:                       want.configured,
				"configurationOfRoomHeatingSystemFunction": want.configured,
			} {
				if got := heatingUseCaseAvailable(t, peer, rooms[index], "HVACRoom", name); got != announced {
					t.Errorf("%s: room %d announces %s: %v, want %v", step, index, name, got, announced)
				}
			}
			if got := setpointWriteOffered(t, peer, rooms[index]); got != want.configured {
				t.Errorf("%s: room %d offers a setpoint write: %v", step, index, got)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	requireWrite := func(step string, index int, room string) {
		t.Helper()
		address := peer.discovery(t).server(t, rooms[index], "Setpoint")
		write := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), address.Entity, address.Feature, nil)
		if result := write(ctx, 2, 22, true); result != offlinepeer.Accepted {
			t.Fatalf("%s: %s write answered %d", step, room, result)
		}
		assertRoomHeatingSetpointRequest(t, <-owner.requests, room)
	}
	require("published", roomState{true, true, true})
	requireWrite("published", 0, "room-a")
	stale := offlinepeer.RoomSetpointClient(t, service.LocalDevice(), setpoint.Entity, setpoint.Feature, nil)
	heldValues := values(setpoint)
	heldMode, changeable := mode()
	if !changeable {
		t.Fatal("published mode is not changeable")
	}

	input.advance(t, "stopped")
	require("stopped", roomState{measured: measured, monitored: !withdrawn})
	if withdrawn {
		if raw, err := peerReadResult(t, peer, setpoint, "setpointListData"); err == nil {
			t.Errorf("withdrawn setpoints still answer %s", raw)
		}
	} else {
		if got := values(setpoint); !reflect.DeepEqual(got, heldValues) {
			t.Errorf("held setpoints changed from %s to %s", heldValues, got)
		}
		if got, changeable := mode(); got != heldMode || changeable {
			t.Errorf("held mode %d, changeable %v, want %d", got, changeable, heldMode)
		}
	}
	if result := stale(ctx, 2, 22, true); result == offlinepeer.Accepted || len(owner.requests) != 0 {
		t.Errorf("write without a route answered %d and reached %d owners", result, len(owner.requests))
	}
	requireWrite("stopped", 1, "room-b")

	if move {
		before := values(setpoint)
		input.advance(t, "moved")
		movedRooms := peer.discover(t)["HVACRoom"]
		if len(movedRooms) != 2 || slices.ContainsFunc(movedRooms, func(address []uint) bool { return slices.Equal(address, rooms[0]) }) {
			t.Fatalf("rooms after zone move %v, original room %v", movedRooms, rooms[0])
		}
		for _, address := range movedRooms {
			if slices.Equal(address, rooms[1]) {
				continue
			}
			movedSetpoint := peer.discovery(t).server(t, address, "Setpoint")
			if got := values(movedSetpoint); !reflect.DeepEqual(got, before) {
				t.Errorf("moved setpoints changed from %s to %s", before, got)
			}
			if setpointWriteOffered(t, peer, address) || heatingUseCaseAvailable(t, peer, address, "HVACRoom", fixtureHeatingConfig) {
				t.Error("moved room still offers setpoint configuration")
			}
		}
		if raw, err := peerReadResult(t, peer, setpoint, "setpointListData"); err == nil {
			t.Errorf("old room address still answers %s", raw)
		}
		requireWrite("moved", 1, "room-b")
	}
	input.advance(t, "bare")
	require("available again", roomState{true, true, true})
	requireWrite("available again", 0, "room-a")
}

// setpointWriteOffered reports whether discovery offers the setpoint write of an entity.
func setpointWriteOffered(t *testing.T, peer *vehicleReader, entity []uint) bool {
	t.Helper()
	var discovery struct {
		Features []struct {
			Description struct {
				Type    string             `json:"featureType"`
				Address vehicleWireAddress `json:"featureAddress"`
				Offered []struct {
					Function   string `json:"function"`
					Operations struct {
						Write json.RawMessage `json:"write"`
					} `json:"possibleOperations"`
				} `json:"supportedFunction"`
			} `json:"description"`
		} `json:"featureInformation"`
	}
	peer.read(t, vehicleNodeManagement(), "nodeManagementDetailedDiscoveryData", &discovery)
	for _, feature := range discovery.Features {
		if feature.Description.Type != "Setpoint" || !slices.Equal(feature.Description.Address.Entity, entity) {
			continue
		}
		for _, offered := range feature.Description.Offered {
			if offered.Function == "setpointListData" {
				return len(offered.Operations.Write) != 0
			}
		}
	}
	return false
}

type retirementCut struct {
	name         semreg.Digest
	completeness graph.Completeness
	resources    map[string]string
	emptied      []string
	sources      []semreg.AssetID // captured assets that hold no resource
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
		page := graph.LensResult{Cut: ref}
		cut := semdriver.SemanticCut{Ref: ref}
		for _, id := range step.emptied {
			cut.Snapshots = append(cut.Snapshots, semreg.Snapshot{AssetID: semreg.AssetID("asset-" + id)})
		}
		factsOf := func(asset semreg.AssetID) (held []semreg.FactEnvelope) {
			for _, fact := range step.facts {
				if fact.AssetID == asset {
					held = append(held, semreg.FactEnvelope{AssetID: asset, Key: fact.Key, Candidates: fact.Candidates})
				}
			}
			return held
		}
		for _, asset := range step.sources {
			cut.Snapshots = append(cut.Snapshots, semreg.Snapshot{AssetID: asset, Facts: factsOf(asset)})
		}
		for id, kind := range step.resources {
			resource := semreg.Resource{ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind), State: semreg.ResourceCurrent}
			asset := semreg.AssetID("asset-" + id)
			if slices.Contains(step.omitted, asset) {
				continue
			}
			page.Resources = append(page.Resources, graph.LensResource{AssetID: asset, Resource: resource})
			cut.Snapshots = append(cut.Snapshots, semreg.Snapshot{AssetID: asset, Resources: []semreg.Resource{resource}, Facts: factsOf(asset)})
			// The lens gives the facts of the resources it reaches.
			for _, fact := range step.facts {
				if fact.Subject == resource.ResourceID {
					page.Facts = append(page.Facts, fact)
				}
			}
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

func retirementMeterFact(element, coefficient string, exponent int32) graph.LensFact {
	fact := retirementFact(element, "infrastructure.dimension.meter", "device", roomSetpointQuantity(coefficient, exponent, "unit.joule"))
	pack := semreg.PackRef{ID: "helianthus.pack.infrastructure", Version: "1.0.0"}
	fact.Definition.Pack, fact.Definition.Version = pack, pack.Version
	fact.Key.PackID, fact.Key.PackVersion = pack.ID, pack.Version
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

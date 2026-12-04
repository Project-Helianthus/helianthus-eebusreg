package base

import (
	"context"
	"slices"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestRoomScalarRequiresFreshQualifiedUniqueOwner(t *testing.T) {
	const room = "resource:room-1"
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	for _, test := range []struct {
		name   string
		change func(*semreg.FactCandidate, *semdriver.SettingRoute)
		second bool
	}{
		{name: "exact source"},
		{name: "stale observation", change: func(fact *semreg.FactCandidate, _ *semdriver.SettingRoute) {
			fact.Quality.Freshness = semreg.FreshnessStale
		}},
		{name: "unqualified observation", change: func(fact *semreg.FactCandidate, _ *semdriver.SettingRoute) {
			fact.Quality.Qualification = semreg.QualificationCandidate
		}},
		{name: "binding", change: func(fact *semreg.FactCandidate, _ *semdriver.SettingRoute) {
			id := semreg.NativeBindingID("binding:elsewhere")
			fact.BindingID = &id
		}},
		{name: "source", change: func(fact *semreg.FactCandidate, _ *semdriver.SettingRoute) {
			id := semreg.SourceID("source:elsewhere")
			fact.Origin.SourceID = &id
		}},
		{name: "source epoch", change: func(fact *semreg.FactCandidate, _ *semdriver.SettingRoute) {
			id := semreg.SourceEpochID("epoch:elsewhere")
			fact.SourceEpochID = &id
		}},
		{name: "older generation", change: func(fact *semreg.FactCandidate, _ *semdriver.SettingRoute) {
			generation := semreg.Uint64("3")
			fact.DriverGeneration = &generation
		}},
		{name: "conflicting owners", second: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := settingSnapshot(room, "11", "12", "13", "4", pack)
			capability := snapshot.Capabilities[0]
			source := semreg.SourceID("source:room")
			subject := semdriver.NodeRef{Bridge: "bridge:room", ID: room}
			key := semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: roomScalarElement,
				Dimensions: []semreg.Dimension{{ID: "thermal.dimension.room", Value: textValue(room)}},
			}
			element := semdriver.Element{Subject: subject, Key: key}
			route := semdriver.SettingRoute{
				For: element, Owner: semdriver.SourceRef{For: element, Producer: subject, PathKey: "primary"},
				Operation: semreg.DefinitionRef{Pack: pack, ID: "thermal.room.operation_set_temperature", Version: pack.Version},
				Route: operation.Route{
					CapabilityInstance: capability.InstanceID, ServiceInstance: capability.ServiceInstance,
					BindingID: capability.BindingID, SourceID: source, SourceEpochID: capability.SourceEpochID, DriverGeneration: capability.DriverGeneration,
				},
			}
			fact := semreg.FactCandidate{
				Key: key, BindingID: &capability.BindingID, SourceEpochID: &capability.SourceEpochID,
				DriverGeneration: &capability.DriverGeneration, Origin: semreg.OriginRef{SourceID: &source},
				Value: quantityPointer("293", 0, "unit.kelvin"),
				Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Promotion: semreg.PromotionPromoted,
					Qualification: semreg.QualificationQualified, Validity: semreg.ValidityGood,
					Freshness: semreg.FreshnessFresh, Availability: semreg.AvailabilityAvailable},
			}
			if test.change != nil {
				test.change(&fact, &route)
			}
			routes := []semdriver.SettingRoute{route}
			if test.second {
				other := route
				other.Owner.PathKey = "other"
				other.Owner.Producer.ID = "resource:other"
				routes = append(routes, other)
			}
			lens := graph.LensFact{Subject: room, Key: key, Definition: semreg.DefinitionRef{Pack: pack, ID: key.FactID, Version: pack.Version},
				Candidates: []semreg.FactCandidate{fact}}
			results := []eebusruntime.LensResult{{ResourceID: room, Family: "room", RuntimeEnabled: true, LensAdmitted: true}}
			captures := map[string]operations.Capture{room: {Snapshot: snapshot}}
			actual := admittedRoomScalars(routes, captures, results, map[string][]graph.LensFact{room: {lens}})
			setpoint, attempted := actual[room]
			want := test.change == nil && !test.second
			if !attempted || (setpoint != nil) != want {
				t.Fatalf("scalar observation present=%t, attempted=%t, expected admitted=%t", setpoint != nil, attempted, want)
			}
			if want && (setpoint.Route != route.Route || setpoint.Owner.Producer != subject || setpoint.Owner.PathKey != "primary") {
				t.Fatalf("captured the wrong scalar owner: %+v", setpoint)
			}
		})
	}
}

func TestOutputCutReconcilesInverterParent(t *testing.T) {
	node := openFeedNode(t, 4782, feedTokenB)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	session := newOutputSession(nil)
	initial := identityCut("cut-root", false)
	script := newFeedScript(initial.ref)
	apply := func(page graph.LensResult) {
		t.Helper()
		script.setLens(page.Cut, lensHierarchy, page)
		script.setLens(page.Cut, lensComposition, page)
		if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: page.Cut}, session, false); err != nil {
			t.Fatal(err)
		}
	}
	apply(initial.page)
	inverter := binding.EntityAddress("inv-east")
	child := binding.EntityAddress("string-east")
	if inverter == "" || child == "" || binding.ParentAddress("inv-east") != "" || !node.NestedUnder(child, inverter) {
		t.Fatal("initial cut did not publish a root inverter with its string")
	}

	// The string is absent from the partial cut. It still needs to move with
	// the inverter because the full SPINE address includes its ancestors.
	nested := initial.page
	nested.Cut = cutRef("cut-nested", graph.CutPartial)
	nested.Cut.NotIncluded = oneGap("asset-string-east", graph.NotIncludedSourceUnavailable)
	nested.Resources = append(append([]graph.LensResource(nil), initial.page.Resources...), lensResource("pv-system", "resource.pv_system", "asset-pv"))
	nested.Relations = append(append([]graph.LensRelation(nil), initial.page.Relations...),
		qualifiedRelation("pv.relation.system_inverter", "pv-system", "inv-east", "asset-pv", graph.CoreGroups))
	apply(nested)
	parent := binding.EntityAddress("pv-system")
	if parent == "" || binding.ParentAddress("inv-east") != parent ||
		!node.NestedUnder(inverter, parent) || !node.NestedUnder(child, inverter) || !node.NestedUnder(child, parent) {
		t.Errorf("partial cut did not move the inverter and its string under PV")
	}

	detached := initial.page
	detached.Cut = cutRef("cut-root-again", graph.CutComplete)
	detached.Resources = nested.Resources
	apply(detached)
	if binding.ParentAddress("inv-east") != "" || node.NestedUnder(inverter, parent) ||
		node.NestedUnder(child, parent) || !node.NestedUnder(child, inverter) {
		t.Error("removing the relation did not restore the root inverter and its string")
	}
	if binding.EntityAddress("inv-east") != inverter || binding.EntityAddress("string-east") != child {
		t.Fatal("changing the parent reallocated a stored address")
	}
}

func TestOutputCutRetainsFamilyHierarchy(t *testing.T) {
	ref := cutRef("family-hierarchy", graph.CutPartial)
	ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-omitted", Reason: graph.NotIncludedSourceUnavailable}}
	outdoor := powerFact("outdoor-system", "a", "283", "1.0.0")
	outdoor.Definition.ID = "thermal.measurement.outdoor_air_temperature"
	outdoor.Key.FactID = outdoor.Definition.ID
	outdoor.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.system", Value: textValue("outdoor-system")}}
	outdoor.Candidates[0].Value = quantityPointer("283", 0, "unit.kelvin")
	stringEnergy := powerFact("pv-string", "a", "7200", "1.0.0")
	stringEnergy.Definition.ID = "pv.dc.energy"
	stringEnergy.Key.FactID = stringEnergy.Definition.ID
	stringEnergy.Key.Dimensions = []semreg.Dimension{{ID: "pv.dimension.string", Value: textValue("pv-string")}}
	stringEnergy.Candidates[0].Value = quantityPointer("7200", 0, "unit.joule")
	inputPower := powerFact("pv-string", "a", "700", "1.0.0")
	inputPower.Definition.ID = "pv.dc.power"
	inputPower.Key.FactID = inputPower.Definition.ID
	inputPower.Key.Dimensions = []semreg.Dimension{{ID: "pv.dimension.input", Value: textValue("dc-input")}}

	acType := func(id, token string) graph.LensFact {
		fact := powerFact(id, "a", "0", "1.0.0")
		fact.Definition.ID = "thermal.configuration.ac_type"
		fact.Key.FactID = fact.Definition.ID
		fact.Key.Dimensions = []semreg.Dimension{{ID: "thermal.dimension.terminal_unit", Value: textValue(id)}}
		fact.Candidates[0].Value = &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
			Namespace: fact.Definition.ID, Token: token, Known: true,
		}}
		return fact
	}

	page := graph.LensResult{
		Cut: ref,
		Resources: []graph.LensResource{
			lensResource("pv-string", "resource.pv_string", "asset-pv-string"),
			lensResource("pv-inverter", "resource.inverter", "asset-inverter"),
			lensResource("pv-system", "resource.pv_system", "asset-pv"),
			lensResource("storage-battery", "resource.battery", "asset-battery"),
			lensResource("storage-inverter", "resource.inverter", "asset-storage-inverter"),
			lensResource("storage-system", "resource.storage_system", "asset-storage"),
			lensResource("unknown-inverter", "resource.inverter", "asset-unknown-inverter"),
			lensResource("omitted-inverter", "resource.inverter", "asset-omitted-inverter"),
			lensResource("omitted-system", "resource.pv_system", "asset-omitted"),
			lensResource("other-system", "resource.system", "asset-other"),
			lensResource("dhw", "resource.domestic_hot_water", "asset-dhw"),
			lensResource("outdoor-system", "resource.thermal_system", "asset-outdoor-system"),
			lensResource("other-thermal", "resource.thermal_system", "asset-thermal"),
			lensResource("heat-pump", "resource.terminal_unit", "asset-heat-pump"),
			lensResource("cooling-unit", "resource.terminal_unit", "asset-cooling"),
			lensResource("untyped-generator", "resource.heat_generator", "asset-generator"),
		},
		Relations: []graph.LensRelation{
			qualifiedRelation("pv.relation.system_inverter", "pv-system", "pv-inverter", "asset-pv", graph.CoreGroups),
			containsRelation("pv-inverter", "pv-string", "asset-inverter"),
			containsRelation("storage-system", "storage-inverter", "asset-storage"),
			containsRelation("storage-inverter", "storage-battery", "asset-storage-inverter"),
			containsRelation("other-system", "unknown-inverter", "asset-other"),
			containsRelation("omitted-system", "omitted-inverter", "asset-omitted"),
		},
		Facts: []graph.LensFact{outdoor, stringEnergy, inputPower},
	}
	script := newFeedScript(ref)
	script.setLens(ref, lensHierarchy, page)
	script.setLens(ref, lensComposition, page)
	script.setLens(ref, "lens.thermal", graph.LensResult{Cut: ref, Facts: []graph.LensFact{
		acType("heat-pump", "thermal.configuration.ac_type.heat_pump_inverter"),
		acType("cooling-unit", "thermal.configuration.ac_type.cooling_inverter"),
	}})
	prepared := mustPrepare(t, script, ref, true)
	thermalEntries := map[semreg.ResourceID]bool{}
	for _, request := range script.Requests() {
		if request.Lens == lensThermal {
			if request.Entry.Kind != graph.EntryResource || request.Depth != 0 {
				t.Fatalf("thermal classification request was not scoped to one resource: %+v", request)
			}
			thermalEntries[request.Entry.Resource] = true
		}
	}
	if len(thermalEntries) != 2 || !thermalEntries["heat-pump"] || !thermalEntries["cooling-unit"] {
		t.Fatalf("thermal classification requests = %v", thermalEntries)
	}
	for _, tc := range []struct{ id, family, parent string }{
		{"pv-system", "pv", ""},
		{"pv-inverter", "inverter", "pv-system"},
		{"pv-string", "pv string", "pv-inverter"},
		{"storage-system", "electrical storage", ""},
		{"storage-inverter", "inverter", "storage-system"},
		{"storage-battery", "battery", "storage-inverter"},
		{"unknown-inverter", "inverter", ""},
		{"omitted-inverter", "inverter", ""},
		{"dhw", "dhw", ""},
		{"outdoor-system", "outdoor temperature", ""},
		{"heat-pump", "heat pump", ""},
	} {
		got, ok := resultByID(prepared.results, tc.id)
		if !ok || got.Family != tc.family || got.ParentResourceID != tc.parent || got.ContainsCited != (tc.parent != "") {
			t.Errorf("%s family %q, parent %q, cited %t", tc.id, got.Family, got.ParentResourceID, got.ContainsCited)
		}
	}
	node := openFeedNode(t, 4781, feedTokenB)
	binding := newFeedBinding(t, t.TempDir(), node)
	run := startFeed(t, binding, true, script)
	for _, pair := range [][2]string{{"pv-inverter", "pv-system"}, {"pv-string", "pv-inverter"},
		{"storage-inverter", "storage-system"}, {"storage-battery", "storage-inverter"}} {
		child := waitAddress(t, binding, pair[0])
		parent := waitAddress(t, binding, pair[1])
		if binding.ParentAddress(pair[0]) != parent || !node.NestedUnder(child, parent) {
			t.Errorf("%s was not placed under %s", pair[0], pair[1])
		}
	}
	for _, id := range []string{"dhw", "outdoor-system", "heat-pump", "unknown-inverter", "omitted-inverter"} {
		waitAddress(t, binding, id)
		if binding.ParentAddress(id) != "" {
			t.Errorf("%s received a parent", id)
		}
	}
	for _, kind := range []string{"PV", "ElectricalStorage", "DHWCircuit", "TemperatureSensor", "HeatPumpAppliance"} {
		if !hasText(node.EntityTypes(), kind) {
			t.Errorf("missing %s in %v", kind, node.EntityTypes())
		}
	}
	run.stop()

	for _, id := range []string{"omitted-system", "other-system", "other-thermal", "cooling-unit", "untyped-generator"} {
		if _, present := resultByID(prepared.results, id); present {
			t.Errorf("%s was projected as an output entity", id)
		}
	}
	pvString, _ := resultByID(prepared.results, "pv-string")
	if pvString.InputDimension || len(pvString.Facts) != 1 || pvString.Facts[0].Element != "pv.dc.energy" {
		t.Errorf("string facts %+v", pvString)
	}
	outdoorResult, _ := resultByID(prepared.results, "outdoor-system")
	if len(outdoorResult.Facts) != 1 || outdoorResult.Facts[0].Element != string(outdoor.Definition.ID) {
		t.Errorf("outdoor facts %+v", outdoorResult.Facts)
	}
}

func TestVehicleCoordinationCutKeepsTypedSelectors(t *testing.T) {
	const element = "evse.coordination.peer.timestamp"
	vehicle := "vehicle"
	role := "energy_guard"
	time := semreg.TimePoint{UnixNanoseconds: "1000000000", ClockID: "clock.utc", UncertaintyNS: "0"}
	fact := powerFact(vehicle, "a", "0", "1.0.0")
	fact.Definition = semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}, ID: element, Version: "1.0.0"}
	fact.Key = semreg.FactKey{PackID: fact.Definition.Pack.ID, PackVersion: fact.Definition.Pack.Version, FactID: element,
		Dimensions: []semreg.Dimension{
			{ID: "evse.dimension.coordination_peer_role", Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "evse.dimension.coordination_peer_role", Token: role, Known: true}}},
			{ID: "evse.dimension.vehicle", Value: textValue(vehicle)},
		}}
	fact.Candidates[0].Value = &semreg.Value{Kind: semreg.ValueTime, Time: &time}
	invalidPack, invalidVersion, invalidID, invalidVehicle := fact, fact, fact, fact
	invalidPack.Key.PackID = "helianthus.pack.thermal"
	invalidVersion.Key.PackVersion = "2.0.0"
	invalidID.Key.FactID = "evse.coordination.peer.counter"
	invalidVehicle.Key.Dimensions = slices.Clone(fact.Key.Dimensions)
	invalidVehicle.Key.Dimensions[1].Value = textValue("another-vehicle")
	otherDefinitionID, otherDefinitionVersion, otherDefinitionPack, otherDefinitionPackVersion, otherSubject := fact, fact, fact, fact, fact
	otherDefinitionID.Definition.ID = "evse.coordination.peer.counter"
	otherDefinitionVersion.Definition.Version = "2.0.0"
	otherDefinitionPack.Definition.Pack.ID = "helianthus.pack.thermal"
	otherDefinitionPackVersion.Definition.Pack.Version = "2.0.0"
	otherSubject.Subject = "another-vehicle"
	ref := cutRef("vehicle-coordination", graph.CutPartial)
	page := graph.LensResult{
		Cut: ref,
		Resources: []graph.LensResource{
			lensResource("evse", "resource.evse", "asset-evse"),
			lensResource("connector", "resource.connector", "asset-evse"),
			lensResource(vehicle, "resource.vehicle", "asset-vehicle"),
		},
		Relations: []graph.LensRelation{
			qualifiedRelation(relationConnector, "evse", "connector", "asset-evse", graph.CoreContains),
			qualifiedRelation(relationVehicle, "connector", vehicle, "asset-vehicle", graph.CoreContains),
		},
		Facts: []graph.LensFact{invalidPack, invalidVersion, invalidID, invalidVehicle,
			otherDefinitionID, otherDefinitionVersion, otherDefinitionPack, otherDefinitionPackVersion, otherSubject, fact},
	}
	script := newFeedScript(ref)
	script.setLens(ref, lensHierarchy, page)
	script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	script.setLens(ref, lensEnergy, graph.LensResult{Cut: ref})
	prepared, err := prepareCut(context.Background(), script, ref, true)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(prepared.results, func(result eebusruntime.LensResult) bool {
		return result.ResourceID == vehicle
	})
	if index < 0 {
		t.Fatal("vehicle was lost from the prepared cut")
	}
	result := &prepared.results[index]
	if len(result.Facts) != 0 {
		t.Fatalf("coordination payload escaped into public facts: %+v", result.Facts)
	}

	session := newOutputSession(nil)
	session.retain(semdriver.SemanticCut{Ref: ref}, prepared)
	facts, _, connector, partial, writer := session.vehicleFor(result)
	if len(facts) != 1 || connector != "connector" || !partial || writer == nil {
		t.Fatalf("read-only handoff: facts=%+v connector=%s partial=%t", facts, connector, partial)
	}
	if port, _, write := writer(vehicle); port != nil || write != nil {
		t.Fatal("read-only session acquired an owner writer")
	}
	if got := facts[0]; got.Key == nil || got.Key.FactID != element || len(got.Key.Dimensions) != 2 ||
		got.Key.Dimensions[0].Value.Symbol == nil || got.Key.Dimensions[0].Value.Symbol.Token != role ||
		got.Value.Time == nil || *got.Value.Time != time {
		t.Fatalf("role-scoped timestamp was flattened: %+v", got)
	}
	copied := *result
	if facts, _, _, _, _ := session.vehicleFor(&copied); len(facts) != 0 {
		t.Fatal("copied lens result accessed the retained cut")
	}
	next := prepared
	next.results = slices.Clone(prepared.results)
	nextRef := cutRef("vehicle-coordination-next", graph.CutPartial)
	session.retain(semdriver.SemanticCut{Ref: nextRef}, next)
	if facts, _, _, _, _ := session.vehicleFor(result); len(facts) != 0 {
		t.Fatal("earlier lens result accessed the replacement cut")
	}
}

func TestOutputCutBatterySOCRequiresUnambiguousPack(t *testing.T) {
	const battery, otherBattery, pack, otherPack = "battery", "other-battery", "pack", "other-pack"
	ref := cutRef("battery-pack-soc", graph.CutComplete)
	resources := []graph.LensResource{
		lensResource(battery, "resource.battery", "asset-battery"),
		lensResource(otherBattery, "resource.battery", "asset-other-battery"),
		lensResource(pack, "resource.battery_pack", "asset-pack"),
		lensResource(otherPack, "resource.battery_pack", "asset-other-pack"),
	}
	storage := semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}
	link := func(from, to string) graph.LensRelation {
		relation := qualifiedRelation("storage.relation.battery_pack", from, to, "asset-battery", graph.CoreContains)
		relation.Definition = semreg.PackElement(semreg.DefinitionRef{Pack: storage, ID: "storage.relation.battery_pack", Version: "1.1.0"})
		relation.Orientation = graph.OrientationAsCore
		return relation
	}
	soc := func(subject, value string) graph.LensFact {
		fact := powerFact(subject, "", value, "1.1.0")
		fact.Definition = semreg.DefinitionRef{Pack: storage, ID: "storage.state.soc", Version: "1.1.0"}
		fact.Key = semreg.FactKey{PackID: storage.ID, PackVersion: storage.Version, FactID: "storage.state.soc",
			Dimensions: []semreg.Dimension{{ID: "storage.dimension.pack", Value: textValue(subject)}}}
		fact.Candidates[0].Value = quantityPointer(value, -1, "unit.ratio")
		return fact
	}
	for _, tc := range []struct {
		name        string
		links       []graph.LensRelation
		coefficient string
	}{
		{"separate packs", []graph.LensRelation{link(battery, pack), link(otherBattery, otherPack)}, "5"},
		{"two packs for battery", []graph.LensRelation{link(battery, pack), link(battery, otherPack)}, ""},
		{"pack shared by two batteries", []graph.LensRelation{link(battery, pack), link(otherBattery, pack)}, ""},
		{"sibling only", []graph.LensRelation{link(otherBattery, pack)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topology := graph.LensResult{Cut: ref, Resources: resources, Relations: tc.links}
			energy := graph.LensResult{Cut: ref, Resources: resources, Facts: []graph.LensFact{soc(pack, "5"), soc(otherPack, "7")}}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, topology)
			script.setLens(ref, lensComposition, topology)
			script.setLens(ref, lensEnergy, energy)
			prepared := mustPrepare(t, script, ref, true)
			result, ok := resultByID(prepared.results, battery)
			if !ok {
				t.Fatal("battery disappeared")
			}
			if tc.coefficient == "" {
				if len(result.Facts) != 0 {
					t.Fatalf("ambiguous or unrelated pack supplied %+v", result.Facts)
				}
			} else if len(result.Facts) != 1 || result.Facts[0].Element != "storage.state.soc" ||
				result.Facts[0].Value.Coefficient != tc.coefficient || result.Facts[0].Value.Exponent != -1 || result.Facts[0].Unit != "unit.ratio" {
				t.Fatalf("battery SOC = %+v", result.Facts)
			}
		})
	}
}

func TestOutputEnergyFactUsesExactPackScope(t *testing.T) {
	const subject = "inverter"
	resource := lensResource(subject, "resource.inverter", "asset-inverter")
	row := outputEnergyFacts["resource.inverter"]
	for _, tc := range []struct {
		name      string
		mutate    func(*graph.LensFact)
		qualifies bool
		unknown   bool
	}{
		{name: "exact", qualifies: true},
		{name: "different subject", mutate: func(f *graph.LensFact) { f.Subject = "other-inverter" }},
		{name: "different definition pack", mutate: func(f *graph.LensFact) { f.Definition.Pack.ID = "helianthus.pack.storage" }},
		{name: "different definition pack version", mutate: func(f *graph.LensFact) { f.Definition.Pack.Version = "2.0.0" }},
		{name: "different definition ID", mutate: func(f *graph.LensFact) { f.Definition.ID = "pv.ac.power_factor" }},
		{name: "different definition version", mutate: func(f *graph.LensFact) { f.Definition.Version = "2.0.0" }},
		{name: "different key pack", mutate: func(f *graph.LensFact) { f.Key.PackID = "helianthus.pack.storage" }},
		{name: "different key pack version", mutate: func(f *graph.LensFact) { f.Key.PackVersion = "2.0.0" }},
		{name: "different key ID", mutate: func(f *graph.LensFact) { f.Key.FactID = "pv.ac.power_factor" }},
		{name: "different dimension ID", mutate: func(f *graph.LensFact) { f.Key.Dimensions[0].ID = "pv.dimension.array" }},
		{name: "different dimension value", mutate: func(f *graph.LensFact) { f.Key.Dimensions[0].Value = textValue("other-inverter") }},
		{name: "wrong dimension value type", mutate: func(f *graph.LensFact) { f.Key.Dimensions[0].Value.Kind = semreg.ValueSymbol }},
		{name: "absent dimension", mutate: func(f *graph.LensFact) { f.Key.Dimensions = nil }},
		{name: "omitted fact asset", mutate: func(f *graph.LensFact) { f.AssetID = "asset-omitted" }},
		{name: "explicit invalidation", qualifies: true, unknown: true, mutate: func(f *graph.LensFact) { f.Candidates = nil }},
		{name: "expired", qualifies: true, unknown: true, mutate: func(f *graph.LensFact) { f.Candidates[0].Quality.Freshness = semreg.FreshnessExpired }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fact := powerFact(subject, "", "50", "1.0.0")
			fact.Definition = semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.pv", Version: "1.0.0"}, ID: "pv.ac.frequency", Version: "1.0.0"}
			fact.Key = semreg.FactKey{PackID: "helianthus.pack.pv", PackVersion: "1.0.0", FactID: "pv.ac.frequency",
				Dimensions: []semreg.Dimension{{ID: "pv.dimension.inverter", Value: textValue(subject)}}}
			fact.Candidates[0].Value = quantityPointer("50", 0, "unit.hertz")
			if tc.mutate != nil {
				tc.mutate(&fact)
			}
			page := graph.LensResult{Resources: []graph.LensResource{resource}, Facts: []graph.LensFact{fact}}
			selected := row.selectFacts(page, subject, "resource.inverter", map[string]struct{}{"asset-omitted": {}})
			if (len(selected) == 1) != tc.qualifies {
				t.Fatalf("qualified = %+v, want %t", selected, tc.qualifies)
			}
			if !tc.qualifies {
				return
			}
			result, _, _ := convertDraft(draft{id: subject, kind: "resource.inverter", family: "inverter", facts: selected},
				"", false, true, nil)
			if len(result.Facts) != 1 || result.Facts[0].Element != "pv.ac.frequency" {
				t.Fatalf("frequency facts = %+v", result.Facts)
			}
			if tc.unknown {
				if result.Facts[0].Value.Kind != "" || !slices.Contains(result.MissingElements, "pv.ac.frequency") {
					t.Fatalf("invalidated frequency = %+v", result)
				}
			} else if result.Facts[0].Unit != "unit.hertz" || result.Facts[0].Value.Coefficient != "50" {
				t.Fatalf("frequency = %+v", result.Facts[0])
			}
		})
	}
}

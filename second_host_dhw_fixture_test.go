package eebusruntime

import (
	"cmp"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func NewSecondHostDHWOwnerFactory(t *testing.T, mode bool) *SecondHostPowerOwnerFactory {
	t.Helper()
	owners := make(map[semdriver.InstanceKey]*secondHostPowerOwner)
	for _, name := range []string{"circuit-a", "circuit-b"} {
		plant := routerPlant{
			asset: "asset:" + name, binding: "binding:" + name, source: "source:" + name,
			epoch: "source-epoch:" + name, generation: "1", service: "service:" + name, capability: "cap:" + name,
			resource: "resource:" + name, pack: "helianthus.pack.thermal",
			operation: "thermal.dhw.operation_set_temperature_setpoint",
			argument:  "thermal.dhw.setpoint_temperature_value", dimension: "thermal.dimension.dhw",
		}
		capability := "thermal.dhw.capability_set_temperature_setpoint"
		if mode {
			plant.operation, plant.argument = "thermal.operation.set_dhw_mode", "thermal.mode.dhw"
			capability = "thermal.capability.set_dhw_mode"
		}
		route := routerRoute(plant)
		if !mode {
			configureSecondHostDHWSetpoint(&route)
		}
		kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(plant.asset), routerCatalog(t), thermal.New())
		if err != nil {
			t.Fatal(err)
		}
		plant.snapshot = routerApply(t, kernel, secondHostDHWBatch(plant, route, capability))
		owners[semdriver.InstanceKey(name)] = &secondHostPowerOwner{t: t, plant: plant, setting: &route}
	}
	return &SecondHostPowerOwnerFactory{owners: owners}
}

func configureSecondHostDHWSetpoint(route *semdriver.SettingRoute) {
	route.For.Key.Dimensions = append(route.For.Key.Dimensions, semreg.Dimension{
		ID: "thermal.dimension.dhw_setpoint", Value: *routerSettingQuantity("2", 0, "unit.one"),
	})
	route.Owner.For = route.For
	route.Limits = &semdriver.ValueLimits{
		Min:    routerSettingQuantity("31315", -2, "unit.kelvin").Quantity,
		Max:    routerSettingQuantity("34315", -2, "unit.kelvin").Quantity,
		Origin: semdriver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{routerEvidence("DHW observed bounds")},
	}
}

func routerSettingQuantity(coefficient string, exponent int32, unit semreg.DefinitionID) *semreg.Value {
	return &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit,
	}}
}

func secondHostDHWBatch(plant routerPlant, route semdriver.SettingRoute, capability string) semreg.PublicationBatch {
	batch := routerBatch(plant.asset, plant.source, plant.epoch, plant.generation, "1", "0")
	resource := semreg.ResourceID(plant.resource)
	circuit := routerResource(plant.resource, "resource.domestic_hot_water", plant.resource, "", true)
	circuit.Anchor.Class = semreg.AnchorFunction
	system := routerResource(plant.resource+":system", "resource.thermal_system", plant.resource+":system", "", true)
	system.Anchor.Class = semreg.AnchorFunction
	batch.ResourceUpserts = []semreg.Resource{circuit, system}
	batch.RelationUpserts = []semreg.RelationInstance{{
		Definition: semreg.PackElement(routerRef(plant.pack, "thermal.relation.system_member")), From: system.ResourceID, To: resource,
		State: semreg.LinkQualified, Revision: "1", BasisClass: semreg.RelationConfiguration,
		Basis: []semreg.EvidenceRef{routerEvidence("DHW system membership")}, Origin: system.Origin,
	}}
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(plant.source, plant.epoch)}
	batch.BindingUpserts = []semreg.NativeBinding{routerBinding(plant.asset, plant.binding, plant.source, plant.epoch, plant.generation)}
	batch.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: semreg.AssetID(plant.asset), BindingID: route.Route.BindingID, State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{routerEvidence("DHW circuit binding")}, Revision: "1", Resource: &resource,
	}}
	batch.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: route.Route.ServiceInstance, AssetID: semreg.AssetID(plant.asset),
		Definition: routerRef(plant.pack, "thermal.service.dhw"), BindingID: route.Route.BindingID,
		SourceEpochID: route.Route.SourceEpochID, DriverGeneration: route.Route.DriverGeneration,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &resource,
	}}
	batch.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: route.Route.CapabilityInstance, AssetID: semreg.AssetID(plant.asset), ServiceInstance: route.Route.ServiceInstance,
		Definition: routerRef(plant.pack, capability), BindingID: route.Route.BindingID,
		SourceEpochID: route.Route.SourceEpochID, DriverGeneration: route.Route.DriverGeneration,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1",
		Constraints:        []semreg.TypedField{},
		ActivationEvidence: []semreg.EvidenceRef{routerEvidence("DHW temperature setting")},
	}}
	batch.FactUpserts = []semreg.FactCandidate{
		secondHostDHWFact(plant, route, "thermal.mode.dhw", &semreg.Value{Kind: semreg.ValueSymbol,
			Symbol: &semreg.Symbol{Namespace: "thermal.mode.dhw", Token: "on", Known: true}}, false),
		secondHostDHWFact(plant, route, "thermal.mode.dhw_supported", nativeDHWModeSet("thermal.mode.dhw_supported"), false),
	}
	if route.Limits != nil {
		batch.CapabilityUpserts[0].Constraints = []semreg.TypedField{{ID: route.For.Key.FactID, Value: *routerSettingQuantity("32315", -2, "unit.kelvin")}}
		addSecondHostDHWSetpointFacts(plant, route, &batch)
	} else {
		batch.CapabilityUpserts[0].Constraints = []semreg.TypedField{{ID: batch.FactUpserts[1].Key.FactID, Value: *batch.FactUpserts[1].Value}}
	}
	slices.SortFunc(batch.FactUpserts, func(a, b semreg.FactCandidate) int { return cmp.Compare(a.CandidateID, b.CandidateID) })
	return batch
}

func addSecondHostDHWSetpointFacts(plant routerPlant, route semdriver.SettingRoute, batch *semreg.PublicationBatch) {
	const prefix = "thermal.dhw.setpoint_temperature_"
	complete := true
	batch.FactUpserts = append(batch.FactUpserts,
		secondHostDHWFact(plant, route, prefix+"value", routerSettingQuantity("32315", -2, "unit.kelvin"), true),
		secondHostDHWFact(plant, route, prefix+"minimum", routerSettingQuantity("31315", -2, "unit.kelvin"), true),
		secondHostDHWFact(plant, route, prefix+"maximum", routerSettingQuantity("34315", -2, "unit.kelvin"), true),
		secondHostDHWFact(plant, route, prefix+"modes", nativeDHWModeSet(prefix+"modes"), true),
		secondHostDHWFact(plant, route, prefix+"relation_complete", &semreg.Value{Kind: semreg.ValueBoolean, Boolean: &complete}, false),
	)
}

func secondHostDHWFact(plant routerPlant, route semdriver.SettingRoute, id string, value *semreg.Value, exact bool) semreg.FactCandidate {
	fact := routerMeasuredFact("candidate:"+id, id, plant.dimension, plant.resource,
		"1", "unit.watt", plant.binding, plant.source, plant.epoch, plant.generation)
	fact.Key.PackID = semreg.DefinitionID(plant.pack)
	if exact {
		fact.Key.Dimensions = route.For.Key.Dimensions
	}
	fact.Value = value
	return fact
}

func nativeDHWModeSet(id semreg.DefinitionID) *semreg.Value {
	return &semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
		{Namespace: id, Token: "auto", Known: true},
		{Namespace: id, Token: "on", Known: true},
	}}
}

func NewSecondHostDHWLoadingOwners(t *testing.T) *SecondHostPowerOwnerFactory {
	t.Helper()
	owners := make(map[semdriver.InstanceKey]*secondHostPowerOwner)
	const fact = "thermal.dhw.one_time_overrun"
	for _, name := range []string{"circuit-a", "circuit-b"} {
		plant := routerPlant{
			asset: "asset:" + name, binding: "binding:" + name, source: "source:" + name,
			epoch: "source-epoch:" + name, generation: "1", service: "service:" + name, capability: "cap:" + name,
			resource: "resource:" + name, pack: "helianthus.pack.thermal",
			operation: "thermal.dhw.operation_start_one_time_overrun", argument: fact, dimension: "thermal.dimension.dhw",
		}
		start := routerRoute(plant)
		batch := secondHostDHWBatch(plant, start, "thermal.dhw.capability_start_one_time_overrun")
		value := func(token string) *semreg.Value {
			return &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: fact, Token: token, Known: true}}
		}
		batch.FactUpserts = []semreg.FactCandidate{secondHostDHWFact(plant, start, fact, value("inactive"), false)}
		batch.CapabilityUpserts[0].Constraints = []semreg.TypedField{{ID: fact, Value: *value("active")}}
		owner := &secondHostPowerOwner{t: t, setting: &start}
		if name == "circuit-b" {
			stop := start
			stop.Operation.ID = "thermal.dhw.operation_stop_one_time_overrun"
			stop.Route.CapabilityInstance += ":stop"
			capability := batch.CapabilityUpserts[0]
			capability.InstanceID = stop.Route.CapabilityInstance
			capability.Definition.ID = "thermal.dhw.capability_stop_one_time_overrun"
			capability.Constraints = []semreg.TypedField{{ID: fact, Value: *value("inactive")}}
			batch.CapabilityUpserts = append(batch.CapabilityUpserts, capability)
			owner.additionalSettings = []semdriver.SettingRoute{stop}
		}
		kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(plant.asset), routerCatalog(t), thermal.New())
		if err != nil {
			t.Fatal(err)
		}
		plant.snapshot = routerApply(t, kernel, batch)
		owner.plant = plant
		owners[semdriver.InstanceKey(name)] = owner
	}
	return &SecondHostPowerOwnerFactory{owners: owners}
}

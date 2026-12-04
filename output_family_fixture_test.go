package eebusruntime

import (
	"cmp"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/infrastructure"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func NewSecondHostFamilyOwners(t *testing.T, withScalar bool) *SecondHostPowerOwnerFactory {
	t.Helper()
	factory := NewSecondHostBatteryOwnerFactory(t, true)
	storageOwner := factory.owners["storage-interface"]
	plant := storageOwner.plant
	batch := secondHostBatteryBatch(plant, *storageOwner.setting, true)
	batch.ResourceUpserts = append(batch.ResourceUpserts,
		familyResource(t, "resource:family-site", "resource.site", ""),
		familyResource(t, "resource:family-grid", "resource.grid_connection", ""),
		familyResource(t, "resource:family-meter", "resource.meter", ""),
		familyResource(t, "resource:family-string", "resource.pv_string", "resource:hybrid-array"),
		familyResource(t, "resource:family-pack", "resource.battery_pack", ""),
		familyResource(t, "resource:family-pv-inverter", "resource.inverter", ""),
	)
	batteryPack := familyRelation("helianthus.pack.storage", "storage.relation.battery_pack", "resource:hybrid-battery", "resource:family-pack")
	batteryPack.Definition.Owner.Pack.Version = "1.1.0"
	batteryPack.Definition.Version = "1.1.0"
	batteryPack.BasisClass = semreg.RelationGateRule
	batch.RelationUpserts = append(batch.RelationUpserts,
		familyRelation("helianthus.pack.pv", "pv.relation.system_inverter", "resource:hybrid-pv", "resource:family-pv-inverter"),
		familyRelation("helianthus.pack.pv", "pv.relation.array_string", "resource:hybrid-array", "resource:family-string"),
		familyRelation("helianthus.pack.infrastructure", "infrastructure.relation.site_grid_connection", "resource:family-site", "resource:family-grid"),
	)
	inverter := familyBind(&batch, plant, "resource:hybrid-inverter")
	pvInverter := familyBind(&batch, plant, "resource:family-pv-inverter")
	pvString := familyBind(&batch, plant, "resource:family-string")
	grid := familyBind(&batch, plant, "resource:family-grid")
	meter := familyBind(&batch, plant, "resource:family-meter")
	pack := familyBind(&batch, plant, "resource:family-pack")
	batterySOC := familyQuantity(pack, "helianthus.pack.storage", "storage.state.soc", "storage.dimension.pack", pack.resource, "5", "unit.ratio")
	batterySOC.Key.PackVersion = "1.1.0"
	batterySOC.Value.Quantity.Number.Exponent10 = -1
	batteryPack.Origin = batterySOC.Origin
	batch.RelationUpserts = append(batch.RelationUpserts, batteryPack)
	batch.FactUpserts = append(batch.FactUpserts,
		batterySOC,
		familyQuantity(pvInverter, "helianthus.pack.pv", "pv.ac.frequency", "pv.dimension.inverter", pvInverter.resource, "49", "unit.hertz"),
		familyQuantity(inverter, "helianthus.pack.pv", "pv.ac.frequency", "pv.dimension.inverter", inverter.resource, "50", "unit.hertz"),
		familyQuantity(inverter, "helianthus.pack.pv", "pv.temperature.inverter", "pv.dimension.inverter", inverter.resource, "298", "unit.kelvin"),
		familyQuantity(pvString, "helianthus.pack.pv", "pv.string.power", "pv.dimension.string", pvString.resource, "600", "unit.watt"),
		familyQuantity(pvString, "helianthus.pack.pv", "pv.string.current", "pv.dimension.string", pvString.resource, "5", "unit.ampere"),
		familyQuantity(pvString, "helianthus.pack.pv", "pv.string.voltage", "pv.dimension.string", pvString.resource, "120", "unit.volt"),
		familyQuantity(grid, "helianthus.pack.infrastructure", "infrastructure.ac.frequency", "infrastructure.dimension.grid_connection", grid.resource, "51", "unit.hertz"),
		familyQuantity(meter, "helianthus.pack.infrastructure", "infrastructure.energy.import", "infrastructure.dimension.meter", meter.resource, "3600000", "unit.joule"),
	)
	addFamilyBatteryOwnerRows(&batch, storageOwner)
	storageOwner.plant.snapshot = familySnapshot(t, batch, pv.New(), storage.New(), infrastructure.New())

	power := NewSecondHostPowerOwnerFactory(t)
	factory.owners["heat-pump"] = power.owners["heat-pump"]
	vehicleOwner := power.owners["evse"]
	plant = vehicleOwner.plant
	batch = familyBatch(plant)
	batch.ResourceUpserts = append(batch.ResourceUpserts, familyResource(t, "resource:family-vehicle", "resource.vehicle", ""))
	batch.RelationUpserts = append(batch.RelationUpserts,
		familyRelation("helianthus.pack.evse", "evse.relation.connector_vehicle", plant.resource, "resource:family-vehicle"))
	vehicle := familyBind(&batch, plant, "resource:family-vehicle")
	soc := familyQuantity(vehicle, "helianthus.pack.evse", "evse.vehicle.state_of_charge", "evse.dimension.vehicle", vehicle.resource, "5", "unit.ratio")
	soc.Value.Quantity.Number.Exponent10 = -1
	batch.FactUpserts = append(batch.FactUpserts, soc)
	vehicleOwner.plant.snapshot = familySnapshot(t, batch, evse.New())
	factory.owners["evse"] = vehicleOwner
	factory.owners["rooms"] = newSecondHostRoomOwner(t, withScalar)
	return factory
}

func addFamilyBatteryOwnerRows(batch *semreg.PublicationBatch, owner *secondHostPowerOwner) {
	const pack = "helianthus.pack.storage"
	plant := owner.plant
	for _, row := range []struct {
		operation, field, number, unit string
	}{
		{"set_pcc_power", "storage.setpoint.pcc_power", "237", "unit.watt"},
		{"set_dc_charge_power_limit", "storage.limit.dc_charge_power", "621", "unit.watt"},
		{"set_dc_discharge_power_limit", "storage.limit.dc_discharge_power", "743", "unit.watt"},
		{"set_control_mode", "storage.configuration.control_mode", "pcc", ""},
		{"set_default_dc_power", "storage.configuration.default_dc_power", "-189", "unit.watt"},
		{"set_default_pcc_power", "storage.configuration.default_pcc_power", "216", "unit.watt"},
		{"set_failsafe_dc_power", "storage.configuration.failsafe_dc_power", "-246", "unit.watt"},
		{"set_failsafe_pcc_power", "storage.configuration.failsafe_pcc_power", "365", "unit.watt"},
		{"set_failsafe_duration_minimum", "storage.configuration.failsafe_duration_minimum", "10800", "unit.second"},
	} {
		target := plant
		target.operation = "storage.operation." + row.operation
		target.argument = row.field
		target.capability = "capability:" + row.operation
		value := routerQuantity(row.field, row.number, row.unit)
		if row.unit == "" {
			value.Value = semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
				Namespace: value.ID, Token: row.number, Known: true,
			}}
		}
		route := routerRoute(target)
		route.For.Key.PackVersion = "1.1.0"
		route.Owner.For, route.Owner.PathKey = route.For, row.operation
		route.Operation.Pack.Version, route.Operation.Version = "1.1.0", "1.1.0"
		capability := batch.CapabilityUpserts[0]
		capability.InstanceID = route.Route.CapabilityInstance
		capability.Definition.ID = semreg.DefinitionID("storage.capability." + row.operation)
		capability.Constraints = []semreg.TypedField{value}
		capability.ActivationEvidence = []semreg.EvidenceRef{routerEvidence(row.operation)}
		batch.CapabilityUpserts = append(batch.CapabilityUpserts, capability)
		owner.additionalSettings = append(owner.additionalSettings, route)
		fact := familyQuantity(plant, pack, row.field, plant.dimension, plant.resource, row.number, row.unit)
		fact.Key.PackVersion = "1.1.0"
		fact.Value = &value.Value
		batch.FactUpserts = append(batch.FactUpserts, fact)
	}
}

func (f *SecondHostPowerOwnerFactory) RemoveFamilyBatteryExecutors() {
	owner := f.owners["storage-interface"]
	unregister := owner.unregister
	owner.unregister = nil
	unregister()
}

func (f *SecondHostPowerOwnerFactory) WithholdFamilyBatteryAdmission() {
	owner := f.owners["storage-interface"]
	owner.additionalSettings = slices.DeleteFunc(owner.additionalSettings, func(route semdriver.SettingRoute) bool {
		return route.Operation.ID == "storage.operation.set_pcc_power" ||
			route.Operation.ID == "storage.operation.set_failsafe_pcc_power"
	})
	owner.plant.snapshot.Capabilities = slices.DeleteFunc(owner.plant.snapshot.Capabilities, func(capability semreg.CapabilityInstance) bool {
		return capability.Definition.ID == "storage.capability.set_failsafe_pcc_power"
	})
}

func familyResource(t *testing.T, id, kind, parent string) semreg.Resource {
	t.Helper()
	class, ok := routerCatalog(t).ResourceKindClass(semreg.DefinitionID(kind))
	if !ok {
		t.Fatalf("no class for %s", kind)
	}
	resource := routerResource(id, kind, id, parent, parent == "")
	resource.Anchor.Class = class
	return resource
}

func familyQuantity(plant routerPlant, pack, field, dimension, subject, number, unit string) semreg.FactCandidate {
	fact := routerMeasuredFact("candidate:"+subject+":"+field, field, dimension, subject, number, unit, plant.binding, plant.source, plant.epoch, plant.generation)
	fact.Key.PackID = semreg.DefinitionID(pack)
	return fact
}

func familyBind(batch *semreg.PublicationBatch, plant routerPlant, id string) routerPlant {
	plant.resource = id
	plant.binding = "binding:" + id
	batch.BindingUpserts = append(batch.BindingUpserts, routerBinding(plant.asset, plant.binding, plant.source, plant.epoch, plant.generation))
	resource := semreg.ResourceID(id)
	batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, semreg.IdentityLink{
		AssetID: batch.AssetID, BindingID: semreg.NativeBindingID(plant.binding), State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{routerEvidence(id)}, Revision: "1", Resource: &resource,
	})
	return plant
}

func familyRelation(pack, id, from, to string) semreg.RelationInstance {
	return semreg.RelationInstance{
		Definition: semreg.PackElement(routerRef(pack, id)), From: semreg.ResourceID(from), To: semreg.ResourceID(to),
		State: semreg.LinkQualified, Revision: "1", BasisClass: semreg.RelationConfiguration,
		Basis: []semreg.EvidenceRef{routerEvidence(id)}, Origin: routerResource(from, "", id, "", true).Origin,
	}
}

func familyBatch(plant routerPlant) semreg.PublicationBatch {
	batch := routerBatch(plant.asset, plant.source, plant.epoch, plant.generation, "1", "0")
	batch.BindingUpserts = plant.snapshot.Bindings
	batch.IdentityLinkUpserts = plant.snapshot.IdentityLinks
	batch.ResourceUpserts = plant.snapshot.Resources
	batch.RelationUpserts = plant.snapshot.Relations
	batch.ServiceUpserts = plant.snapshot.Services
	batch.CapabilityUpserts = plant.snapshot.Capabilities
	for _, source := range plant.snapshot.Sources {
		if source.SourceID == batch.SourceID {
			batch.SourceUpserts = append(batch.SourceUpserts, source)
		}
	}
	for _, envelope := range plant.snapshot.Facts {
		batch.FactUpserts = append(batch.FactUpserts, envelope.Candidates...)
	}
	return batch
}

func familySnapshot(t *testing.T, batch semreg.PublicationBatch, validators ...semreg.PackValidator) semreg.Snapshot {
	t.Helper()
	slices.SortFunc(batch.ResourceUpserts, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	slices.SortFunc(batch.FactUpserts, func(a, b semreg.FactCandidate) int { return cmp.Compare(a.CandidateID, b.CandidateID) })
	slices.SortFunc(batch.RelationUpserts, func(a, b semreg.RelationInstance) int {
		if c := cmp.Compare(a.Definition.ID, b.Definition.ID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.From, b.From); c != 0 {
			return c
		}
		return cmp.Compare(a.To, b.To)
	})
	slices.SortFunc(batch.ServiceUpserts, func(a, b semreg.ServiceInstance) int { return cmp.Compare(a.InstanceID, b.InstanceID) })
	slices.SortFunc(batch.CapabilityUpserts, func(a, b semreg.CapabilityInstance) int { return cmp.Compare(a.InstanceID, b.InstanceID) })
	slices.SortFunc(batch.BindingUpserts, func(a, b semreg.NativeBinding) int { return cmp.Compare(a.BindingID, b.BindingID) })
	slices.SortFunc(batch.IdentityLinkUpserts, func(a, b semreg.IdentityLink) int { return cmp.Compare(a.BindingID, b.BindingID) })
	kernel, err := semreg.NewGraphPublicationKernel(batch.AssetID, routerCatalog(t), validators...)
	if err != nil {
		t.Fatal(err)
	}
	return routerApply(t, kernel, batch)
}

func newSecondHostRoomOwner(t *testing.T, withScalar bool) *secondHostPowerOwner {
	t.Helper()
	const (
		pack    = "helianthus.pack.thermal"
		circuit = "resource:family-circuit"
		zone    = "resource:family-zone"
		dhw     = "resource:family-dhw"
		system  = "resource:family-thermal"
	)
	plant := routerPlant{asset: "asset:family-rooms", source: "source:family-rooms", epoch: "epoch:family-rooms",
		generation: "1", pack: pack, dimension: "thermal.dimension.room"}
	batch := routerBatch(plant.asset, plant.source, plant.epoch, plant.generation, "1", "0")
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(plant.source, plant.epoch)}
	batch.ResourceUpserts = []semreg.Resource{
		familyResource(t, circuit, "resource.thermal_circuit", ""),
		familyResource(t, zone, "resource.zone", ""),
		familyResource(t, dhw, "resource.domestic_hot_water", ""),
		familyResource(t, system, "resource.thermal_system", ""),
	}
	batch.RelationUpserts = []semreg.RelationInstance{
		familyRelation(pack, "thermal.relation.circuit_zone", circuit, zone),
		familyRelation(pack, "thermal.relation.system_member", system, circuit),
		familyRelation(pack, "thermal.relation.system_member", system, dhw),
	}
	var routes []semdriver.SettingRoute
	for _, room := range []struct {
		id, relation, parent, mode, scalar, command, key string
	}{
		{"resource:family-room-a", "thermal.relation.circuit_room", circuit, "on", "293", "29515", "2"},
		{"resource:family-room-b", "thermal.relation.zone_room", zone, "off", "296", "29615", "1"},
	} {
		batch.ResourceUpserts = append(batch.ResourceUpserts, familyResource(t, room.id, "resource.room", ""))
		batch.RelationUpserts = append(batch.RelationUpserts, familyRelation(pack, room.relation, room.parent, room.id))
		target := familyBind(&batch, plant, room.id)
		observation := func(field string, value *semreg.Value, key []semreg.Dimension) {
			fact := familyQuantity(target, pack, field, target.dimension, room.id, "1", "unit.kelvin")
			if key != nil {
				fact.Key.Dimensions = key
			}
			fact.Value = value
			batch.FactUpserts = append(batch.FactUpserts, fact)
		}
		const mode = "thermal.room.mode_zone"
		const scalar = "thermal.room.setpoint_temperature_setpoint"
		const prefix = "thermal.room.setpoint_heating_"
		choices := nativeDHWModeSet(mode + "_supported")
		choices.Symbols = append(choices.Symbols, semreg.Symbol{Namespace: mode + "_supported", Token: "off", Known: true})
		slices.SortFunc(choices.Symbols, func(a, b semreg.Symbol) int { return cmp.Compare(a.Token, b.Token) })
		observation(mode, &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: mode, Token: "thermal.room.mode_zone." + room.mode, Known: true}}, nil)
		observation(mode+"_supported", choices, nil)
		observation("thermal.room.measurement_air_temperature", routerSettingQuantity(room.scalar, 0, "unit.kelvin"), nil)
		scalarValue := routerSettingQuantity(room.scalar, 0, "unit.kelvin")
		observation(scalar, scalarValue, nil)
		if withScalar || room.id == "resource:family-room-a" {
			allowed := routerSettingQuantity(room.command, -2, "unit.kelvin")
			route := familyRoomRoute(&batch, target, "set_temperature", scalar, *allowed)
			route.Limits = &semdriver.ValueLimits{
				Min: routerSettingQuantity("28315", -2, "unit.kelvin").Quantity, Max: routerSettingQuantity("30315", -2, "unit.kelvin").Quantity,
				Origin: semdriver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{routerEvidence("scalar room range:" + room.id)},
			}
			routes = append(routes, route)
		}

		keyedValue := routerSettingQuantity("29415", -2, "unit.kelvin")
		keyed := familyRoomRoute(&batch, target, "set_heating_setpoint", prefix+"value", *keyedValue)
		keyed.For.Key.Dimensions = append([]semreg.Dimension{{
			ID: "thermal.dimension.heating_setpoint", Value: routerQuantity("", room.key, "unit.one").Value,
		}}, keyed.For.Key.Dimensions...)
		keyed.Owner.For = keyed.For
		keyed.Limits = &semdriver.ValueLimits{
			Min: routerSettingQuantity("28315", -2, "unit.kelvin").Quantity, Max: routerSettingQuantity("30315", -2, "unit.kelvin").Quantity,
			Origin: semdriver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{routerEvidence("room range:" + room.id)},
		}
		observation(prefix+"value", keyedValue, keyed.For.Key.Dimensions)
		observation(prefix+"minimum", &semreg.Value{Kind: semreg.ValueQuantity, Quantity: keyed.Limits.Min}, keyed.For.Key.Dimensions)
		observation(prefix+"maximum", &semreg.Value{Kind: semreg.ValueQuantity, Quantity: keyed.Limits.Max}, keyed.For.Key.Dimensions)
		observation(prefix+"modes", nativeDHWModeSet(prefix+"modes"), keyed.For.Key.Dimensions)
		complete := true
		observation(prefix+"relation_complete", &semreg.Value{Kind: semreg.ValueBoolean, Boolean: &complete}, nil)
		routes = append(routes, keyed)
	}
	dhwOwner := familyBind(&batch, plant, dhw)
	systemOwner := familyBind(&batch, plant, system)
	batch.FactUpserts = append(batch.FactUpserts,
		familyQuantity(dhwOwner, pack, "thermal.measurement.dhw_temperature", "thermal.dimension.dhw", dhw, "322", "unit.kelvin"),
		familyQuantity(systemOwner, pack, "thermal.measurement.outdoor_air_temperature", "thermal.dimension.system", system, "278", "unit.kelvin"),
	)
	plant.snapshot = familySnapshot(t, batch, thermal.New())
	return &secondHostPowerOwner{plant: plant, setting: &routes[0], additionalSettings: routes[1:], t: t}
}

func familyRoomRoute(batch *semreg.PublicationBatch, plant routerPlant, operation, field string, value semreg.Value) semdriver.SettingRoute {
	plant.operation = "thermal.room.operation_" + operation
	plant.argument = field
	plant.service = "service:" + plant.resource + ":" + operation
	plant.capability = "cap:" + plant.resource + ":" + operation
	route := routerRoute(plant)
	route.Owner.PathKey = operation
	id := semreg.ResourceID(plant.resource)
	batch.ServiceUpserts = append(batch.ServiceUpserts, semreg.ServiceInstance{
		InstanceID: route.Route.ServiceInstance, AssetID: batch.AssetID, Definition: routerRef(plant.pack, "thermal.service.room"),
		BindingID: route.Route.BindingID, SourceEpochID: route.Route.SourceEpochID, DriverGeneration: route.Route.DriverGeneration,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &id,
	})
	batch.CapabilityUpserts = append(batch.CapabilityUpserts, semreg.CapabilityInstance{
		InstanceID: route.Route.CapabilityInstance, AssetID: batch.AssetID, ServiceInstance: route.Route.ServiceInstance,
		Definition: routerRef(plant.pack, "thermal.room.capability_"+operation), BindingID: route.Route.BindingID,
		SourceEpochID: route.Route.SourceEpochID, DriverGeneration: route.Route.DriverGeneration,
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1",
		Constraints:        []semreg.TypedField{{ID: route.For.Key.FactID, Value: value}},
		ActivationEvidence: []semreg.EvidenceRef{routerEvidence(plant.operation)},
	})
	return route
}

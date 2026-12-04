package eebusruntime

import (
	"cmp"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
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
	)
	batteryPack := familyRelation("helianthus.pack.storage", "storage.relation.battery_pack", "resource:hybrid-battery", "resource:family-pack")
	batteryPack.Definition.Owner.Pack.Version = "1.1.0"
	batteryPack.Definition.Version = "1.1.0"
	batteryPack.BasisClass = semreg.RelationGateRule
	batch.RelationUpserts = append(batch.RelationUpserts,
		familyRelation("helianthus.pack.pv", "pv.relation.array_string", "resource:hybrid-array", "resource:family-string"),
		familyRelation("helianthus.pack.infrastructure", "infrastructure.relation.site_grid_connection", "resource:family-site", "resource:family-grid"),
	)
	inverter := familyBind(&batch, plant, "resource:hybrid-inverter")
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

func TestOutputBinding(t *testing.T) {
	binding := newOutputBinding(t)
	node := outputBindingNode(t, binding)
	if binding.AdvertisementCount() != node.AdvertisementCount() || binding.ServiceCount() != node.ServiceCount() {
		t.Fatalf("advertisements=%d services=%d", binding.AdvertisementCount(), binding.ServiceCount())
	}
	if binding.AdvertisementCount() != 1 || binding.ServiceCount() != 1 {
		t.Fatalf("node advertisements=%d services=%d", node.AdvertisementCount(), node.ServiceCount())
	}
	if binding.DeviceType() != node.DeviceType() || binding.DeviceType() != "EnergyManagementSystem" {
		t.Fatalf("device type %q", binding.DeviceType())
	}
	if len(node.added) != 0 {
		t.Fatalf("node entity before a lens result %v", node.added)
	}
	types := binding.EntityTypes()
	if len(types) != 1 || types[0] != "CEM" {
		t.Fatalf("entities %v", types)
	}
	if outputBindingHasType(types, "Inverter") || outputBindingHasType(types, "EVSE") || outputBindingHasType(types, "PV String") {
		t.Fatalf("entity before a lens result %v", types)
	}
	for _, address := range binding.EntityAddresses() {
		if outputBindingHasDigit(address) {
			t.Fatalf("identifier %q contains a digit", address)
		}
	}

	loss := binding.Apply(outputBindingInverter("north"))
	if len(loss) != 0 {
		t.Fatalf("loss %v", loss)
	}
	types = binding.EntityTypes()
	if len(node.added) != 1 || node.added[0].kind != "Inverter" || node.added[0].address != binding.EntityAddress("north") {
		t.Fatalf("node entities after inverter lens %v", node.added)
	}
	if !outputBindingHasType(types, "CEM") || !outputBindingHasType(types, "Inverter") {
		t.Fatalf("entities after inverter lens %v", types)
	}
	if outputBindingHasType(types, "EVSE") {
		t.Fatalf("evse appeared before a charger lens %v", types)
	}
	if binding.AdvertisementCount() != 1 || binding.ServiceCount() != 1 || binding.DeviceType() != "EnergyManagementSystem" {
		t.Fatal("existing node changed")
	}
}

func TestOutputBindingResourceFields(t *testing.T) {
	// Resource fields are family, lens admitted, runtime enabled, input dimension,
	// parent and contains cited.
	// family: a heating lens adds no entity. The production gate admits inverter,
	// pv string, charger, ev, meter, battery, heating circuit, heating zone,
	// room and grid. The family heating is not one of them.
	// lens admitted: false adds no entity. The production gate returns before allocation.
	// runtime enabled: false adds no entity. The production gate returns before allocation.
	// input dimension: true adds no pv string. The production gate treats that fact as not a string.
	// parent: an empty parent adds no pv string. The production gate requires the inverter resource.
	// contains cited: false adds no pv string. The production gate requires the cited contains instance.
	binding := newOutputBinding(t)
	if len(binding.Apply(outputBindingInverter("north"))) != 0 {
		t.Fatal("inverter lens")
	}
	base := LensResult{
		Family: "pv string", ResourceID: "east", ParentResourceID: "north",
		LensAdmitted: true, RuntimeEnabled: true, ContainsCited: true,
	}
	if loss := binding.Apply(base); len(loss) != 0 || !outputBindingHasType(binding.EntityTypes(), "PV String") {
		t.Fatalf("baseline string loss=%v types=%v", loss, binding.EntityTypes())
	}
	if binding.ParentAddress("east") == "" || binding.ParentAddress("east") != binding.EntityAddress("north") {
		t.Fatal("string parent is not the inverter")
	}
	node := outputBindingNode(t, binding)
	if node.parentOf(binding.EntityAddress("east")) != binding.EntityAddress("north") {
		t.Fatalf("string is not nested under the inverter on the node %v", node.added)
	}

	cases := []struct {
		name   string
		mutate func(*LensResult)
	}{
		{"family", func(result *LensResult) { result.Family = "heating"; result.ResourceID = "heat" }},
		{"lens admitted", func(result *LensResult) { result.LensAdmitted = false; result.ResourceID = "west" }},
		{"runtime enabled", func(result *LensResult) { result.RuntimeEnabled = false; result.ResourceID = "south" }},
		{"input dimension", func(result *LensResult) { result.InputDimension = true; result.ResourceID = "flat" }},
		{"parent", func(result *LensResult) { result.ParentResourceID = ""; result.ResourceID = "orphan" }},
		{"contains cited", func(result *LensResult) { result.ContainsCited = false; result.ResourceID = "loose" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutated := base
			tc.mutate(&mutated)
			if loss := binding.Apply(mutated); len(loss) != 0 {
				t.Fatalf("loss %v", loss)
			}
			if binding.EntityAddress(mutated.ResourceID) != "" {
				t.Fatalf("field %s still published %q", tc.name, mutated.ResourceID)
			}
		})
	}
	if loss := binding.Apply(LensResult{
		Family: "battery", ResourceID: "pack", LensAdmitted: true, RuntimeEnabled: true,
	}); len(loss) != 0 || binding.EntityAddress("pack") == "" || !outputBindingHasType(binding.EntityTypes(), "Battery") {
		t.Fatal("battery not published")
	}
	if loss := binding.Apply(LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
	}); len(loss) != 0 || !outputBindingHasType(binding.EntityTypes(), "EVSE") {
		t.Fatal("charger not published")
	}
}

func TestOutputBindingBasisAndMerge(t *testing.T) {
	// Basis is empty, index, name or address.
	// empty basis keeps the entity. A non-empty basis returns before allocation.
	// index, name and address are the same rejection.
	// A second family for one resource identifier keeps the first entity and reports merged resources.
	binding := newOutputBinding(t)
	for _, basis := range []string{"index", "name", "address"} {
		result := outputBindingInverter("north")
		result.Basis = basis
		result.ResourceID = basis
		if len(binding.Apply(result)) != 0 || binding.EntityAddress(basis) != "" {
			t.Fatalf("basis %s published", basis)
		}
	}
	if len(binding.Apply(outputBindingInverter("north"))) != 0 {
		t.Fatal("empty basis")
	}
	charger := LensResult{Family: "charger", ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true}
	loss := binding.Apply(charger)
	if len(loss) != 1 || loss[0] != "merged_resources" {
		t.Fatalf("loss %v", loss)
	}
	if !outputBindingHasType(binding.EntityTypes(), "Inverter") || outputBindingHasType(binding.EntityTypes(), "EVSE") {
		t.Fatalf("merge changed entities %v", binding.EntityTypes())
	}
}

func TestOutputBindingDeviceTypeProhibition(t *testing.T) {
	// Prohibition fields are the use-case text, the actor and the device type named in that text.
	// use-case text: without the prohibition word the entity is added. The production gate
	// requires that word before it refuses.
	// actor: text that names a different actor still adds this entity. The production gate
	// requires the actor under test to be the one named.
	// device type: text that forbids another type still adds the entity. The production gate
	// requires the node device type to be the one named.
	// exception: text that excepts this device type still adds the entity. The production gate
	// refuses only the type named as forbidden.
	// admission: a result the publication contract does not admit does not report the prohibition.
	// A matching prohibition adds nothing and the loss names the prohibition.
	binding := newOutputBinding(t)
	refused := outputBindingInverter("north")
	refused.Actor = "Inverter"
	refused.UseCaseText = "The actor Inverter forbids device type EnergyManagementSystem"
	loss := binding.Apply(refused)
	if len(loss) != 2 || loss[0] != "device_type_prohibition" || loss[1] != "EnergyManagementSystem" {
		t.Fatalf("loss %v", loss)
	}
	if binding.EntityAddress("north") != "" || len(binding.EntityTypes()) != 1 {
		t.Fatalf("prohibition added an entity %v", binding.EntityTypes())
	}

	permitted := refused
	permitted.ResourceID = "south"
	permitted.UseCaseText = "The actor Inverter describes device type EnergyManagementSystem"
	if len(binding.Apply(permitted)) != 0 || binding.EntityAddress("south") == "" {
		t.Fatal("text without the prohibition was refused")
	}
	otherActor := refused
	otherActor.ResourceID = "bay"
	otherActor.Family = "charger"
	otherActor.Actor = "EVSE"
	if len(binding.Apply(otherActor)) != 0 || binding.EntityAddress("bay") == "" {
		t.Fatal("text naming another actor was refused")
	}
	otherType := refused
	otherType.ResourceID = "roof"
	otherType.UseCaseText = "The actor Inverter forbids device type GridGuard"
	if len(binding.Apply(otherType)) != 0 || binding.EntityAddress("roof") == "" {
		t.Fatal("text forbidding another type was refused")
	}

	exempt := outputBindingInverter("exempt")
	exempt.Actor = "Inverter"
	exempt.UseCaseText = "The actor Inverter forbids every device type except EnergyManagementSystem"
	if len(binding.Apply(exempt)) != 0 || binding.EntityAddress("exempt") == "" {
		t.Fatal("exception was refused")
	}
	kept := outputBindingInverter("kept")
	kept.Actor = "Inverter"
	kept.UseCaseText = "The actor Inverter forbids device type EnergyManagementSystem except GridGuard"
	loss = binding.Apply(kept)
	if len(loss) != 2 || loss[0] != "device_type_prohibition" || loss[1] != "EnergyManagementSystem" {
		t.Fatalf("loss %v", loss)
	}
	if binding.EntityAddress("kept") != "" {
		t.Fatal("prohibition with an unrelated exception added an entity")
	}
	silent := outputBindingInverter("silent")
	silent.LensAdmitted = false
	silent.Actor = "Inverter"
	silent.UseCaseText = "The actor Inverter forbids device type EnergyManagementSystem"
	loss = binding.Apply(silent)
	if len(loss) != 0 || binding.EntityAddress("silent") != "" {
		t.Fatalf("non-admitted prohibition loss %v", loss)
	}
}

func TestOutputBindingAddressIdentity(t *testing.T) {
	// Address fields are the resource identifier and the stored address.
	// resource identifier: a different identifier receives a different address.
	// The production map is keyed by that identifier alone.
	// stored address: a later note of another address is rejected and the first address remains.
	// The production note refuses a different stored address.
	// A new binding on the same directory keeps the address. The production load reads the stored token.
	// Every address is letters only.
	directory := t.TempDir()
	first := newOutputBindingAt(t, directory)
	if len(first.Apply(outputBindingInverter("north"))) != 0 {
		t.Fatal("north")
	}
	if len(first.Apply(outputBindingInverter("south"))) != 0 {
		t.Fatal("south")
	}
	north := first.EntityAddress("north")
	south := first.EntityAddress("south")
	if north == "" || south == "" || north == south {
		t.Fatalf("addresses north=%q south=%q", north, south)
	}
	for _, address := range first.EntityAddresses() {
		if outputBindingHasDigit(address) || address == "" {
			t.Fatalf("identifier %q", address)
		}
	}
	if err := first.noteAddress("north", "other"); err == nil {
		t.Fatal("replacement admitted")
	}
	if first.addresses["north"] != north || first.EntityAddress("north") != north {
		t.Fatal("stored address changed")
	}
	second := newOutputBindingAt(t, directory)
	if len(second.Apply(outputBindingInverter("north"))) != 0 {
		t.Fatal("restart apply")
	}
	if second.EntityAddress("north") != north {
		t.Fatalf("address after restart %q", second.EntityAddress("north"))
	}
	conflict := filepath.Join(directory, "entity-addresses")
	if err := os.WriteFile(conflict, []byte("east a\neast b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openOutputBindingOnFakeNode(t, directory, newOutputBindingFakeNode()); err == nil {
		t.Fatal("conflicting stored address admitted")
	}
}

func TestOutputBindingAddressSync(t *testing.T) {
	// The stored address is synced before its name is published.
	// A failed sync removes the temporary file and does not rename it.
	directory := t.TempDir()
	binding := newOutputBindingAt(t, directory)
	original := syncBindingFile
	syncBindingFile = func(file *os.File) error {
		if err := file.Sync(); err != nil {
			return err
		}
		return errors.New("sync failed")
	}
	t.Cleanup(func() { syncBindingFile = original })
	if err := binding.noteAddress("north", "aa"); err == nil {
		t.Fatal("unsynced address was published")
	}
	if _, err := os.Stat(filepath.Join(directory, addressFileName)); !os.IsNotExist(err) {
		t.Fatal("address file renamed before sync")
	}
	if _, err := os.Stat(filepath.Join(directory, addressFileName+".new")); !os.IsNotExist(err) {
		t.Fatal("temporary address file left behind")
	}
}

func TestOutputBindingServerFeatures(t *testing.T) {
	// Feature fields are the cited element, the operation, its unit, own capability and converted.
	// cited element: an admitted inverter element becomes the matching server feature.
	// apparent power, reactive power, line-to-line voltage and string dc add no feature.
	// operation: the production limit maps to load control. The system export operation does not.
	// unit: amperes do not map a watt limit. The production gate requires watts for that limit.
	// own capability: visibility without it adds no load control. The production gate ignores visibility.
	// converted: true adds no load control. The production gate rejects a converted value.
	// allocated current on a charger maps to load control. An active-power name stays in amperes, so dropping the name comparison attaches load control.
	binding := newOutputBinding(t)
	inverter := outputBindingInverter("north")
	inverter.Elements = []string{"inverter ac measurement", "energy", "temperature", "operating state", "apparent power", "reactive power", "line-to-line voltage", "string dc"}
	inverter.Operations = []LensOperation{{
		Name: "pv.operation.set_active_power_limit", Unit: "W", OwnCapability: true,
	}}
	if len(binding.Apply(inverter)) != 0 {
		t.Fatal("inverter")
	}
	features := binding.ServerFeatures("north")
	for _, want := range []string{"measurement", "device diagnosis", "electrical connection", "load control"} {
		if !outputBindingHasType(features, want) {
			t.Fatalf("missing %s in %v", want, features)
		}
	}
	if outputBindingHasType(features, "apparent power") || outputBindingHasType(features, "string dc") {
		t.Fatalf("rejected element became a feature %v", features)
	}
	added := outputBindingNode(t, binding).features[binding.EntityAddress("north")]
	for _, want := range []string{"measurement", "device diagnosis", "electrical connection", "load control"} {
		if !outputBindingHasType(added, want) {
			t.Fatalf("node missing %s in %v", want, added)
		}
	}

	cases := []struct {
		name       string
		resourceID string
		operation  LensOperation
		want       bool
	}{
		{"system export", "exportop", LensOperation{Name: "system export", Unit: "W", OwnCapability: true}, false},
		{"amperes", "ampereunit", LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "A", OwnCapability: true}, false},
		{"visibility", "visibleonly", LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "W"}, false},
		{"converted", "convertedop", LensOperation{Name: "pv.operation.set_active_power_limit", Unit: "W", OwnCapability: true, Converted: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			one := newOutputBinding(t)
			result := outputBindingInverter("roof")
			result.ResourceID = tc.resourceID
			result.Operations = []LensOperation{tc.operation}
			if len(one.Apply(result)) != 0 {
				t.Fatal("apply")
			}
			if outputBindingHasType(one.ServerFeatures(result.ResourceID), "load control") != tc.want {
				t.Fatalf("load control=%v features %v", tc.want, one.ServerFeatures(result.ResourceID))
			}
		})
	}
	charger := newOutputBinding(t)
	admitted := LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		Operations: []LensOperation{{Name: "evse.operation.set_allocated_current", Unit: "A", OwnCapability: true}},
	}
	if len(charger.Apply(admitted)) != 0 || !outputBindingHasType(charger.ServerFeatures("bay"), "load control") {
		t.Fatalf("allocated current %v", charger.ServerFeatures("bay"))
	}
	named := admitted
	named.ResourceID = "otherbay"
	named.Operations = []LensOperation{{Name: "active power", Unit: "A", OwnCapability: true}}
	if len(charger.Apply(named)) != 0 || outputBindingHasType(charger.ServerFeatures("otherbay"), "load control") {
		t.Fatal("charger active power became load control")
	}
}

func TestOutputBindingAnnouncement(t *testing.T) {
	// Announcement fields are overlapping, device actor, missing elements and use case.
	// overlapping: true is the conflict loss and does not map the write.
	// The production gate returns that loss before feature mapping.
	// missing elements: the loss names each cited element and does not invent a feature for it.
	// use case: Limitation of Power Consumption on a charger is not refused.
	// The production gate recognizes the admitted allocated-current operation.
	binding := newOutputBinding(t)
	overlap := outputBindingInverter("north")
	overlap.Overlapping = true
	overlap.UseCase = "Limitation of Power Production"
	overlap.Operations = []LensOperation{{Name: "pv.operation.set_active_power_limit", Unit: "W", OwnCapability: true}}
	loss := binding.Apply(overlap)
	if len(loss) != 1 || loss[0] != "conflict" {
		t.Fatalf("loss %v", loss)
	}
	if outputBindingHasType(binding.ServerFeatures("north"), "load control") {
		t.Fatal("overlapping write mapped")
	}
	if !outputBindingHasType(binding.EntityTypes(), "Inverter") {
		t.Fatal("conflict removed the entity")
	}

	partial := outputBindingInverter("south")
	partial.UseCase = "Monitoring of Inverter"
	partial.MissingElements = []string{"energy", "temperature"}
	partial.Elements = []string{"energy", "temperature", "operating state"}
	loss = binding.Apply(partial)
	if len(loss) != 2 || loss[0] != "energy" || loss[1] != "temperature" {
		t.Fatalf("loss %v", loss)
	}
	if outputBindingHasType(binding.ServerFeatures("south"), "measurement") {
		t.Fatal("missing element became a feature")
	}
	if !outputBindingHasType(binding.ServerFeatures("south"), "device diagnosis") {
		t.Fatalf("present element dropped %v", binding.ServerFeatures("south"))
	}

	charger := LensResult{
		Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true,
		UseCase:    "Limitation of Power Consumption",
		Operations: []LensOperation{{Name: "evse.operation.set_allocated_current", Unit: "A", OwnCapability: true}},
	}
	loss = binding.Apply(charger)
	if len(loss) != 0 {
		t.Fatalf("loss %v", loss)
	}
	if !outputBindingHasType(binding.EntityTypes(), "EVSE") {
		t.Fatal("charger entity missing")
	}
	if !outputBindingHasType(binding.ServerFeatures("bay"), "load control") {
		t.Fatal("allocated current was dropped")
	}

	for _, tc := range []struct {
		name   string
		parent string
		cited  bool
	}{
		{name: "missing parent", cited: true},
		{name: "unbound parent", parent: "unbound", cited: true},
		{name: "non EVSE parent", parent: "north", cited: true},
		{name: "uncited parent", parent: "bay"},
	} {
		loss := binding.Apply(LensResult{
			Family: "ev", ResourceID: "car", LensAdmitted: true, RuntimeEnabled: true,
			DeviceActor: "EV", ParentResourceID: tc.parent, ContainsCited: tc.cited,
		})
		if len(loss) != 1 || loss[0] != "EV" || binding.EntityPresent("car") {
			t.Errorf("%s: EV loss %v, entity present %v", tc.name, loss, binding.EntityPresent("car"))
		}
	}
}

func TestOutputBindingRetainsSession(t *testing.T) {
	// Retained fields are the operation port, resource, direction, coefficient,
	// exponent and unit. Mutating the caller's slice or the returned slice
	// leaves the stored copy unchanged.
	binding := newOutputBinding(t)
	first := OutputPowerLimitFallback{
		Resource: "resource.east.heater", Direction: PowerLimitDirectionConsumption,
		Power: semreg.Quantity{Number: semreg.Decimal{Coefficient: "15", Exponent10: 2}, Unit: "unit.watt"},
	}
	second := OutputPowerLimitFallback{
		Resource: "resource.west.meter", Direction: PowerLimitDirectionProduction,
		Power: semreg.Quantity{Number: semreg.Decimal{Coefficient: "5", Exponent10: -1}, Unit: "unit.watt"},
	}
	fallbacks := []OutputPowerLimitFallback{first, second}
	marker := &struct{}{}
	binding.RetainSession(marker, fallbacks)
	fallbacks[0].Resource = "resource.replaced"
	fallbacks[0].Direction = PowerLimitDirectionProduction
	fallbacks[0].Power.Number.Coefficient = "9"
	fallbacks[0].Power.Number.Exponent10 = 4
	fallbacks[0].Power.Unit = "unit.volt"
	if binding.RetainedOperations() != marker {
		t.Fatal("retained port")
	}
	got := binding.PowerLimitFallbacks()
	if len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("stored %+v", got)
	}
	got[0].Power.Number.Coefficient = "1"
	got[0].Resource = "resource.alias"
	again := binding.PowerLimitFallbacks()
	if again[0] != first || again[1] != second {
		t.Fatalf("returned slice aliases the store %+v", again)
	}
	if (*OutputBinding)(nil).RetainedOperations() != nil || (*OutputBinding)(nil).PowerLimitFallbacks() != nil {
		t.Fatal("nil binding returned a port")
	}
}

func (b *OutputBinding) noteAddress(resourceID, address string) error {
	outputBindingGate.Lock()
	defer outputBindingGate.Unlock()
	return b.noteAddressLocked(resourceID, address)
}

func newOutputBinding(t *testing.T) *OutputBinding {
	t.Helper()
	return newOutputBindingAt(t, t.TempDir())
}

func newOutputBindingAt(t *testing.T, directory string) *OutputBinding {
	t.Helper()
	binding, err := openOutputBindingOnFakeNode(t, directory, newOutputBindingFakeNode())
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

// openOutputBindingOnFakeNode builds a binding on an injected node. The binding
// resolves that node on every call until the test ends.
func openOutputBindingOnFakeNode(t *testing.T, directory string, node *outputBindingFakeNode) (*OutputBinding, error) {
	t.Helper()
	useOutputBindingNode(t, func() (shipNode, error) { return node, nil })
	return NewOutputBinding(nil, directory)
}

// useOutputBindingNode makes open the running node until the test ends.
func useOutputBindingNode(t *testing.T, open func() (shipNode, error)) {
	t.Helper()
	original := openShipNode
	openShipNode = func(Runtime) (shipNode, error) { return open() }
	t.Cleanup(func() { openShipNode = original })
}

func outputBindingNode(t *testing.T, binding *OutputBinding) *outputBindingFakeNode {
	t.Helper()
	node, ok := binding.node.(*outputBindingFakeNode)
	if !ok || node == nil {
		t.Fatal("binding is not attached to the node")
	}
	return node
}

func outputBindingInverter(resourceID string) LensResult {
	return LensResult{Family: "inverter", ResourceID: resourceID, LensAdmitted: true, RuntimeEnabled: true}
}

func outputBindingHasType(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func outputBindingHasDigit(value string) bool {
	for _, r := range value {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}

func TestOutputBindingObservesNodeCounts(t *testing.T) {
	// The counts and the device type come from the node, not from the binding.
	node := newOutputBindingFakeNode()
	node.advertisements = 4
	node.services = 2
	node.deviceType = "ProbeNode"
	binding, err := openOutputBindingOnFakeNode(t, t.TempDir(), node)
	if err != nil {
		t.Fatal(err)
	}
	if binding.AdvertisementCount() != 4 || binding.ServiceCount() != 2 || binding.DeviceType() != "ProbeNode" {
		t.Fatalf("ads=%d services=%d type=%q", binding.AdvertisementCount(), binding.ServiceCount(), binding.DeviceType())
	}
	inverter := outputBindingInverter("north")
	inverter.Elements = []string{"temperature"}
	if len(binding.Apply(inverter)) != 0 {
		t.Fatal("apply")
	}
	if len(node.added) != 1 || node.added[0].kind != "Inverter" {
		t.Fatalf("node additions %v", node.added)
	}
	if !outputBindingHasType(binding.EntityTypes(), "Inverter") {
		t.Fatalf("types %v", binding.EntityTypes())
	}
	if !outputBindingHasType(node.features[binding.EntityAddress("north")], "measurement") {
		t.Fatalf("features were not added on the node %v", node.features)
	}
}

func TestOutputBindingRequiresExistingNode(t *testing.T) {
	// Without a running runtime service the binding is refused and nothing is composed.
	if _, err := NewOutputBinding(nil, t.TempDir()); !errors.Is(err, errExistingNode) {
		t.Fatalf("binding without a runtime node err=%v", err)
	}
	if _, err := NewOutputBinding(&runtimeImplementation{}, t.TempDir()); !errors.Is(err, errExistingNode) {
		t.Fatalf("binding on a runtime without a backend err=%v", err)
	}
	useOutputBindingNode(t, func() (shipNode, error) { return nil, errors.New("absent") })
	if _, err := NewOutputBinding(nil, t.TempDir()); !errors.Is(err, errExistingNode) {
		t.Fatalf("binding on an absent node err=%v", err)
	}
}

func TestOutputBindingFollowsReplacedNode(t *testing.T) {
	// A runtime restart replaces the node. A binding kept across it adds nothing
	// while no node runs, and then adds the entity on the new node at its stored address.
	first := newOutputBindingFakeNode()
	var current shipNode = first
	useOutputBindingNode(t, func() (shipNode, error) {
		if current == nil {
			return nil, errors.New("released")
		}
		return current, nil
	})
	binding, err := NewOutputBinding(nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if loss := binding.Apply(outputBindingInverter("north")); len(loss) != 0 {
		t.Fatalf("loss %v", loss)
	}
	address := binding.EntityAddress("north")
	lifetime, cancelOwner := context.WithCancel(context.Background())
	t.Cleanup(cancelOwner)
	entity := binding.byResource["north"]
	entity.powerLimit = &boundPowerLimit{ctx: lifetime, cancel: cancelOwner}
	binding.byResource["north"] = entity
	if address == "" || len(first.added) != 1 {
		t.Fatalf("first node additions %v", first.added)
	}
	current = nil
	if loss := binding.Apply(outputBindingInverter("north")); len(loss) != 1 || loss[0] != "existing_node" {
		t.Fatalf("loss without a node %v", loss)
	}
	if binding.AdvertisementCount() != 0 || binding.EntityAddress("north") != "" {
		t.Fatal("binding reports the released node")
	}
	if addresses := binding.EntityAddresses(); !reflect.DeepEqual(addresses, []string{cemAddress}) {
		t.Fatalf("released node addresses %v", addresses)
	}
	second := newOutputBindingFakeNode()
	current = second
	if types := binding.EntityTypes(); len(types) != 1 || types[0] != "CEM" {
		t.Fatalf("new node types before a lens result %v", types)
	}
	if lifetime.Err() != context.Canceled {
		t.Fatal("the replaced node still owns its power-limit lifetime")
	}
	if loss := binding.Apply(outputBindingInverter("north")); len(loss) != 0 {
		t.Fatalf("loss on the new node %v", loss)
	}
	if len(second.added) != 1 || second.added[0].address != address || binding.EntityAddress("north") != address {
		t.Fatalf("new node additions %v, want address %q", second.added, address)
	}
	if addresses := binding.EntityAddresses(); !reflect.DeepEqual(addresses, []string{cemAddress, address}) {
		t.Fatalf("replacement node addresses %v, want CEM and %q once", addresses, address)
	}
	if len(first.added) != 1 {
		t.Fatalf("released node gained entities %v", first.added)
	}
}

func TestOutputBindingNilReceiver(t *testing.T) {
	var binding *OutputBinding
	if loss := binding.Apply(outputBindingInverter("north")); len(loss) != 1 || loss[0] != "existing_node" {
		t.Fatalf("loss %v", loss)
	}
	if binding.EntityAddress("north") != "" || binding.ParentAddress("north") != "" {
		t.Fatal("nil binding reported an address")
	}
	if addresses := binding.EntityAddresses(); len(addresses) != 1 || addresses[0] != cemAddress {
		t.Fatalf("addresses %v", addresses)
	}
}

func TestOutputBindingConcurrentReaders(t *testing.T) {
	binding := newOutputBinding(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = binding.EntityTypes()
			_ = binding.EntityAddress("na")
			_ = binding.ServerFeatures("na")
			_ = binding.AdvertisementCount()
			_ = binding.ServiceCount()
			_ = binding.DeviceType()
			_ = binding.EntityAddresses()
			_ = binding.ParentAddress("na")
			_ = binding.MonitoringLoss("na")
		}
	}()
	for ordinal := 0; ordinal < 8; ordinal++ {
		result := outputBindingInverter("n" + letterToken(ordinal))
		if loss := binding.Apply(result); len(loss) != 0 {
			close(stop)
			wg.Wait()
			t.Fatalf("loss %v", loss)
		}
	}
	close(stop)
	wg.Wait()
}

func TestOutputBindingTwoRuntimes(t *testing.T) {
	// Two runtime instances each own a node. Replacing or stopping one leaves
	// the other serving, and a binding follows only the runtime it was given.
	firstRuntime, firstBackend := newOwnedOutputRuntime(t, 4711, "0123456789abcdef0123456789abcdef")
	secondRuntime, secondBackend := newOwnedOutputRuntime(t, 4712, "fedcba9876543210fedcba9876543210")
	if _, err := NewOutputBinding(nil, t.TempDir()); !errors.Is(err, errExistingNode) {
		t.Fatalf("binding without a runtime used another instance err=%v", err)
	}
	if _, err := NewOutputBinding(&runtimeImplementation{backend: &facadeRuntimeBackend{}}, t.TempDir()); !errors.Is(err, errExistingNode) {
		t.Fatalf("binding without a service backend err=%v", err)
	}
	bindingA, err := NewOutputBinding(firstRuntime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bindingB, err := NewOutputBinding(secondRuntime, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if bindingA.AdvertisementCount() != 1 || bindingB.AdvertisementCount() != 1 {
		t.Fatalf("ads A=%d B=%d", bindingA.AdvertisementCount(), bindingB.AdvertisementCount())
	}
	if loss := bindingA.Apply(outputBindingInverter("north")); len(loss) != 0 {
		t.Fatalf("inverter loss %v", loss)
	}
	charger := LensResult{Family: "charger", ResourceID: "south", LensAdmitted: true, RuntimeEnabled: true}
	if loss := bindingB.Apply(charger); len(loss) != 0 {
		t.Fatalf("charger loss %v", loss)
	}
	addressA := bindingA.EntityAddress("north")
	addressB := bindingB.EntityAddress("south")
	if addressA == "" || addressB == "" {
		t.Fatalf("addresses A=%q B=%q", addressA, addressB)
	}
	if outputBindingHasType(bindingA.EntityTypes(), "EVSE") || !outputBindingHasType(bindingA.EntityTypes(), "Inverter") {
		t.Fatalf("runtime A types %v", bindingA.EntityTypes())
	}
	if outputBindingHasType(bindingB.EntityTypes(), "Inverter") || !outputBindingHasType(bindingB.EntityTypes(), "EVSE") {
		t.Fatalf("runtime B types %v", bindingB.EntityTypes())
	}
	if bindingA.EntityAddress("south") != "" || bindingB.EntityAddress("north") != "" {
		t.Fatal("a binding read the other runtime's resource")
	}
	replacement := newConfiguredOutputService(t, 4713, "00112233445566778899aabbccddeeff")
	eebusfacade.ReplaceOutputService(firstBackend, replacement)
	if types := bindingA.EntityTypes(); len(types) != 1 || types[0] != "CEM" {
		t.Fatalf("replaced runtime A types %v", types)
	}
	if bindingB.EntityAddress("south") != addressB || !outputBindingHasType(bindingB.EntityTypes(), "EVSE") {
		t.Fatal("replacing runtime A changed runtime B")
	}
	if loss := bindingA.Apply(outputBindingInverter("north")); len(loss) != 0 {
		t.Fatalf("loss on the replaced node %v", loss)
	}
	if bindingA.EntityAddress("north") != addressA {
		t.Fatalf("stored address %q became %q", addressA, bindingA.EntityAddress("north"))
	}
	if outputBindingHasType(bindingA.EntityTypes(), "EVSE") {
		t.Fatal("replaced runtime A received runtime B's entity")
	}
	if err := firstBackend.Close(); err != nil {
		t.Fatal(err)
	}
	if loss := bindingA.Apply(outputBindingInverter("north")); len(loss) != 1 || loss[0] != "existing_node" {
		t.Fatalf("loss after runtime A stopped %v", loss)
	}
	if bindingA.AdvertisementCount() != 0 || bindingA.ServiceCount() != 0 {
		t.Fatal("stopped runtime A still reports a service")
	}
	if bindingB.AdvertisementCount() != 1 || bindingB.ServiceCount() != 1 || bindingB.EntityAddress("south") != addressB {
		t.Fatal("stopping runtime A stopped runtime B")
	}
	if loss := bindingB.Apply(charger); len(loss) != 0 {
		t.Fatalf("runtime B loss after runtime A stopped %v", loss)
	}
	if _, err := eebusfacade.OpenOutputNode(firstBackend); err == nil {
		t.Fatal("stopped runtime A still opened a node")
	}
	if _, err := eebusfacade.OpenOutputNode(secondBackend); err != nil {
		t.Fatal(err)
	}
}

func TestRootOutputAPIDoesNotExposeTheInternalNode(t *testing.T) {
	// Exported signatures in this package must not name the internal node, and
	// this test must not import a protocol implementation package.
	fset := token.NewFileSet()
	for _, name := range []string{"runtime.go", "output_binding.go"} {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Name == nil || !function.Name.IsExported() || function.Type == nil {
				continue
			}
			ast.Inspect(function.Type, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				ident, ok := selector.X.(*ast.Ident)
				if ok && ident.Name == "eebusfacade" {
					t.Errorf("%s exports %s with an internal node type", name, function.Name.Name)
				}
				return true
			})
		}
	}
	file, err := parser.ParseFile(fset, "output_binding_test.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range file.Imports {
		path := strings.Trim(spec.Path.Value, `"`)
		switch {
		case strings.HasPrefix(path, "github.com/Project-Helianthus/helianthus-ship-go"),
			strings.HasPrefix(path, "github.com/Project-Helianthus/helianthus-eebus-go"),
			strings.HasPrefix(path, "github.com/Project-Helianthus/helianthus-spine-go"),
			strings.HasPrefix(path, "github.com/"+"enbility/"):
			t.Errorf("protocol import %s", path)
		}
	}
	// The public import boundary greps this contiguous module path outside internal/.
	source, err := os.ReadFile("output_binding_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "github.com/"+"enbility") {
		t.Fatal("root output test names a direct protocol module")
	}
}

func newOwnedOutputRuntime(t *testing.T, port int, token string) (*runtimeImplementation, eebusfacade.Backend) {
	t.Helper()
	service := newConfiguredOutputService(t, port, token)
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	return &runtimeImplementation{
		enabled: true,
		started: true,
		backend: &facadeRuntimeBackend{backend: backend},
	}, backend
}

func newConfiguredOutputService(t *testing.T, port int, token string) *eebusservicebridge.Service {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface:     "fixture-interface",
		ListenPort:    port,
		ListenAddress: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)),
	}, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Shutdown() })
	return service
}

type outputBindingFakeEntity struct {
	kind    string
	address string
	parent  string
}

// outputBindingFakeNode records what the binding adds on the node. It is not
// synchronised, so the race detector reports any call outside the binding gate.
type outputBindingFakeNode struct {
	advertisements int
	services       int
	deviceType     string
	added          []outputBindingFakeEntity
	features       map[string][]string
}

func newOutputBindingFakeNode() *outputBindingFakeNode {
	return &outputBindingFakeNode{
		advertisements: 1,
		services:       1,
		deviceType:     "EnergyManagementSystem",
		features:       map[string][]string{},
	}
}

func (n *outputBindingFakeNode) AdvertisementCount() int { return n.advertisements }

func (n *outputBindingFakeNode) ServiceCount() int { return n.services }

func (n *outputBindingFakeNode) DeviceType() string { return n.deviceType }

func (n *outputBindingFakeNode) EntityTypes() []string {
	types := []string{"CEM"}
	for _, entity := range n.added {
		types = append(types, entity.kind)
	}
	return types
}

func (n *outputBindingFakeNode) AddEntity(kind, address, parent string) error {
	for _, entity := range n.added {
		if entity.address == address {
			return errors.New("duplicate address")
		}
	}
	if parent != "" && n.find(parent) == nil {
		return errors.New("missing parent")
	}
	n.added = append(n.added, outputBindingFakeEntity{kind: kind, address: address, parent: parent})
	return nil
}

func (n *outputBindingFakeNode) ServerFeatures(address string) []string {
	return append([]string(nil), n.features[address]...)
}

func (n *outputBindingFakeNode) AddServerFeature(address, name string) error {
	if n.find(address) == nil {
		return errors.New("missing entity")
	}
	if !outputBindingHasType(n.features[address], name) {
		n.features[address] = append(n.features[address], name)
		sort.Strings(n.features[address])
	}
	return nil
}

// AddServerFeatures adds every named feature or, when the entity is missing, none.
func (n *outputBindingFakeNode) AddServerFeatures(address string, names []string) (string, error) {
	if n.find(address) == nil {
		return "", errors.New("missing entity")
	}
	for _, name := range names {
		if err := n.AddServerFeature(address, name); err != nil {
			return name, err
		}
	}
	return "", nil
}

func (n *outputBindingFakeNode) find(address string) *outputBindingFakeEntity {
	for index := range n.added {
		if n.added[index].address == address {
			return &n.added[index]
		}
	}
	return nil
}

func (n *outputBindingFakeNode) parentOf(address string) string {
	if entity := n.find(address); entity != nil {
		return entity.parent
	}
	return ""
}

func TestOutputBindingAttachesSettingToAdmittedResource(t *testing.T) {
	binding := newOutputBinding(t)
	ref := routerRef("helianthus.pack.thermal", "thermal.room.operation_set_temperature")
	argument := routerQuantity("thermal.room.setpoint_temperature_setpoint", "294", "unit.kelvin")
	fixture := newPeerRouter(t, ref, argument, true)
	room := LensResult{Family: "room", ResourceID: string(fixture.resource), LensAdmitted: true, RuntimeEnabled: true}
	writes := 0
	write := func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error) {
		writes++
		return operations.Outcome{}, nil
	}
	var resourceCalls []string
	feed := func(resource string) (semdriver.ScopedOperations, operations.Capture, settingWrite) {
		if resource == "" {
			return fixture.ops, operations.Capture{}, nil
		}
		resourceCalls = append(resourceCalls, resource)
		if resource == room.ResourceID {
			return fixture.ops, fixture.capture, write
		}
		return fixture.ops, operations.Capture{}, nil
	}
	binding.RetainSession(feed, nil)
	other := room
	other.ResourceID = "resource:other-room"
	binding.ApplyCut([]LensResult{room, other})
	setting, _ := binding.byResource[room.ResourceID].setting.(*outputSetting)
	if binding.RetainedOperations() != fixture.ops || len(resourceCalls) != 2 ||
		setting == nil || !reflect.DeepEqual(setting.Capture, fixture.capture) ||
		setting.Write == nil || binding.byResource[other.ResourceID].setting != nil {
		t.Fatal("setting did not follow the exact room and scoped port")
	}
	if _, err := setting.Write(context.Background(), ref, []semreg.TypedField{argument}, operations.Budget{}, "", ""); err != nil || writes != 1 {
		t.Fatalf("setting writer called %d times with error %v", writes, err)
	}
	room.LensAdmitted = false
	binding.ApplyCut([]LensResult{room})
	if binding.byResource[room.ResourceID].setting != nil || len(resourceCalls) != 2 {
		t.Fatal("unadmitted room retained the setting")
	}
}

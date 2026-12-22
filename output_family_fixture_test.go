package eebusruntime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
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
	addFamilyBatteryOwnerRows(&batch, storageOwner, hybridBatteryRows)
	storageOwner.plant.snapshot = familySnapshot(t, batch, pv.New(), storage.New(), infrastructure.New())
	factory.owners["ac-storage-interface"] = newSecondHostACStorageOwner(t)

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

type familyBatteryRow struct {
	operation, field, number, unit string
}

var hybridBatteryRows = []familyBatteryRow{
	{"set_pcc_power", "storage.setpoint.pcc_power", "237", "unit.watt"},
	{"set_dc_charge_power_limit", "storage.limit.dc_charge_power", "621", "unit.watt"},
	{"set_dc_discharge_power_limit", "storage.limit.dc_discharge_power", "743", "unit.watt"},
	{"set_control_mode", "storage.configuration.control_mode", "pcc", ""},
	{"set_default_dc_power", "storage.configuration.default_dc_power", "-189", "unit.watt"},
	{"set_default_pcc_power", "storage.configuration.default_pcc_power", "216", "unit.watt"},
	{"set_failsafe_dc_power", "storage.configuration.failsafe_dc_power", "-246", "unit.watt"},
	{"set_failsafe_pcc_power", "storage.configuration.failsafe_pcc_power", "365", "unit.watt"},
	{"set_failsafe_duration_minimum", "storage.configuration.failsafe_duration_minimum", "10800", "unit.second"},
	{"set_charge_limit", "storage.limit.charge_power", "831", "unit.watt"},
	{"set_discharge_limit", "storage.limit.discharge_power", "947", "unit.watt"},
}

func addFamilyBatteryOwnerRows(batch *semreg.PublicationBatch, owner *secondHostPowerOwner, rows []familyBatteryRow) {
	const pack = "helianthus.pack.storage"
	plant := owner.plant
	for _, row := range rows {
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
		constraints := []semreg.TypedField{value}
		if row.operation == "set_charge_limit" || row.operation == "set_discharge_limit" {
			// The managed native owner declares a lower bound and keeps the observation out of admission.
			constraints = []semreg.TypedField{}
			route.Limits = &semdriver.ValueLimits{
				Min:    routerSettingQuantity("0", 0, "unit.watt").Quantity,
				Origin: semdriver.LimitSpecification, Evidence: []semreg.EvidenceRef{routerEvidence(row.operation + " lower bound")},
			}
		}
		capability := route.Operation
		capability.ID = semreg.DefinitionID("storage.capability." + row.operation)
		batch.CapabilityUpserts = append(batch.CapabilityUpserts, semreg.CapabilityInstance{
			InstanceID: route.Route.CapabilityInstance, AssetID: batch.AssetID, ServiceInstance: route.Route.ServiceInstance,
			Definition: capability, BindingID: route.Route.BindingID, SourceEpochID: route.Route.SourceEpochID,
			DriverGeneration: route.Route.DriverGeneration, Revision: "1",
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			Constraints: constraints, ActivationEvidence: []semreg.EvidenceRef{routerEvidence(row.operation)},
		})
		if owner.setting == nil {
			owner.setting = &route
		} else {
			owner.additionalSettings = append(owner.additionalSettings, route)
		}
		fact := familyQuantity(plant, pack, row.field, plant.dimension, plant.resource, row.number, row.unit)
		fact.Key.PackVersion = "1.1.0"
		fact.Value = &value.Value
		batch.FactUpserts = append(batch.FactUpserts, fact)
	}
}

func newSecondHostACStorageOwner(t *testing.T) *secondHostPowerOwner {
	t.Helper()
	const system, inverter, resource = "resource:family-ac-storage", "resource:family-ac-inverter", "resource:family-ac-interface"
	plant := routerPlant{
		asset: "asset:family-ac-storage", source: "source:family-ac-storage", epoch: "epoch:family-ac-storage", generation: "1",
		pack: "helianthus.pack.storage", service: "service:family-ac-interface", dimension: "storage.dimension.interface",
	}
	batch := routerBatch(plant.asset, plant.source, plant.epoch, plant.generation, "1", "0")
	batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(plant.source, plant.epoch)}
	batch.ResourceUpserts = []semreg.Resource{
		familyResource(t, system, "resource.storage_system", ""),
		familyResource(t, inverter, "resource.inverter", ""),
		familyResource(t, resource, "resource.storage_interface", inverter),
	}
	for _, edge := range []struct{ id, from, to string }{
		{"relation.storage_system_inverter", system, inverter},
		{"relation.storage_coupling", inverter, resource},
	} {
		relation := familyRelation("", edge.id, edge.from, edge.to)
		relation.Definition = semreg.CoreElement(semreg.DefinitionID(edge.id), "1.0.0")
		batch.RelationUpserts = append(batch.RelationUpserts, relation)
	}
	plant = familyBind(&batch, plant, resource)
	inverterBinding := familyBind(&batch, plant, inverter)
	batch.FactUpserts = append(batch.FactUpserts,
		familyQuantity(inverterBinding, "helianthus.pack.pv", "pv.ac.frequency", "pv.dimension.inverter", inverter, "52", "unit.hertz"))
	id := semreg.ResourceID(resource)
	pack := semreg.PackRef{ID: semreg.DefinitionID(plant.pack), Version: "1.1.0"}
	batch.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: semreg.ServiceInstanceID(plant.service), AssetID: batch.AssetID,
		Definition: semreg.DefinitionRef{Pack: pack, ID: "storage.service.interface", Version: pack.Version},
		BindingID:  semreg.NativeBindingID(plant.binding), SourceEpochID: batch.SourceEpochID, DriverGeneration: batch.DriverGeneration,
		Resource: &id, Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1",
	}}
	owner := &secondHostPowerOwner{plant: plant, t: t}
	addFamilyBatteryOwnerRows(&batch, owner, []familyBatteryRow{
		{"set_ac_power", "storage.setpoint.ac_power", "-148", "unit.watt"},
		{"set_ac_charge_power_limit", "storage.limit.ac_charge_power", "511", "unit.watt"},
		{"set_ac_discharge_power_limit", "storage.limit.ac_discharge_power", "637", "unit.watt"},
		{"set_default_ac_power", "storage.configuration.default_ac_power", "-183", "unit.watt"},
		{"set_failsafe_ac_power", "storage.configuration.failsafe_ac_power", "-257", "unit.watt"},
		{"set_charge_limit", "storage.limit.charge_power", "151", "unit.watt"},
		{"set_discharge_limit", "storage.limit.discharge_power", "152", "unit.watt"},
	})
	owner.plant.snapshot = familySnapshot(t, batch, pv.New(), storage.New())
	return owner
}

func (f *SecondHostPowerOwnerFactory) StaleFamilyScalarObservation() {
	owner := f.owners["rooms"]
	for index := range owner.plant.snapshot.Facts {
		fact := &owner.plant.snapshot.Facts[index]
		if fact.Key.FactID == "thermal.room.setpoint_temperature_setpoint" &&
			fact.Key.Dimensions[0].Value.Text != nil && *fact.Key.Dimensions[0].Value.Text == "resource:family-room-b" {
			for index := range fact.Candidates {
				candidate := &fact.Candidates[index]
				candidate.Quality.Freshness = semreg.FreshnessStale
				candidate.FreshnessPolicy.FreshForNS = "1"
				candidate.Times.ReceiptMonotonic.Nanoseconds = "1"
			}
		}
	}
}

func (f *SecondHostPowerOwnerFactory) RemoveFamilyBatteryExecutors() {
	owner := f.owners["storage-interface"]
	unregister := owner.unregister
	owner.unregister = nil
	unregister()
}

// OfferOnlyGeneralFamilyBatteryLimits leaves each storage interface with its
// general charge and discharge limits, which its owner refuses above 5000 W.
func (f *SecondHostPowerOwnerFactory) OfferOnlyGeneralFamilyBatteryLimits() {
	specific := []string{"ac_charge_power", "ac_discharge_power", "dc_charge_power", "dc_discharge_power"}
	for _, instance := range []semdriver.InstanceKey{"storage-interface", "ac-storage-interface"} {
		owner := f.owners[instance]
		for _, limit := range specific {
			owner.additionalSettings = slices.DeleteFunc(owner.additionalSettings, func(route semdriver.SettingRoute) bool {
				return route.Operation.ID == semreg.DefinitionID("storage.operation.set_"+limit+"_limit")
			})
			owner.plant.snapshot.Capabilities = slices.DeleteFunc(owner.plant.snapshot.Capabilities, func(capability semreg.CapabilityInstance) bool {
				return capability.Definition.ID == semreg.DefinitionID("storage.capability.set_"+limit+"_limit")
			})
			owner.plant.snapshot.Facts = slices.DeleteFunc(owner.plant.snapshot.Facts, func(fact semreg.FactEnvelope) bool {
				return fact.Key.FactID == semreg.DefinitionID("storage.limit."+limit)
			})
		}
		for index := range owner.additionalSettings {
			route := &owner.additionalSettings[index]
			if route.Operation.ID == "storage.operation.set_charge_limit" || route.Operation.ID == "storage.operation.set_discharge_limit" {
				route.Limits.Max = routerSettingQuantity("5", 3, "unit.watt").Quantity
			}
		}
	}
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
		id, relation, parent, mode, scalar, minimum, key string
	}{
		{"resource:family-room-a", "thermal.relation.circuit_room", circuit, "on", "293", "28315", "2"},
		{"resource:family-room-b", "thermal.relation.zone_room", zone, "off", "296", "28415", "1"},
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
			route := familyRoomRoute(&batch, target, "set_temperature", scalar, *scalarValue)
			route.Limits = &semdriver.ValueLimits{
				Min: routerSettingQuantity(room.minimum, -2, "unit.kelvin").Quantity, Max: routerSettingQuantity("30315", -2, "unit.kelvin").Quantity,
				Step:   routerSettingQuantity("2", 0, "unit.kelvin").Quantity,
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

// FamilyRoomClock holds the mixed-family proof at one observation instant
// after owner publication. Context deadlines still run on real time.
type FamilyRoomClock struct {
	start time.Time
	wall  func() time.Time
	held  atomic.Pointer[time.Time]
}

func NewFamilyRoomClock() *FamilyRoomClock {
	return &FamilyRoomClock{start: time.Now(), wall: time.Now}
}

// Hold preserves the owner-ready observation instant for the rest of the proof.
func (c *FamilyRoomClock) Hold() {
	at := c.wall()
	c.held.CompareAndSwap(nil, &at)
}

func (c *FamilyRoomClock) Now() time.Time {
	if at := c.held.Load(); at != nil {
		return *at
	}
	return c.wall()
}

func (c *FamilyRoomClock) Sample() (uint64, error) {
	return uint64(time.Since(c.start)), nil
}

type familyRoomAnchor struct {
	Start  time.Time
	Sample uint64
}

func (c *FamilyRoomClock) Anchor(sample uint64) ([]byte, error) {
	return json.Marshal(familyRoomAnchor{Start: c.start, Sample: sample})
}

func (c *FamilyRoomClock) Elapsed(raw []byte, sample uint64) (uint64, error) {
	var anchor familyRoomAnchor
	if err := json.Unmarshal(raw, &anchor); err != nil {
		return 0, err
	}
	if !anchor.Start.Equal(c.start) || sample < anchor.Sample {
		return 0, errors.New("room fixture clock continuity unavailable")
	}
	return sample - anchor.Sample, nil
}

func TestSecondHostRoomObservationFreshness(t *testing.T) {
	owner := newSecondHostRoomOwner(t, true)
	// Keep the fixture's policy and evaluate relative to its original receipt.
	snap := owner.plant.snapshot
	rooms := 0
	for _, setting := range owner.additionalSettings {
		if setting.Operation.ID != "thermal.room.operation_set_heating_setpoint" {
			continue
		}
		rooms++
		route := setting.Route
		key := setting.For.Key
		capabilityIndex := slices.IndexFunc(snap.Capabilities, func(c semreg.CapabilityInstance) bool {
			return c.InstanceID == route.CapabilityInstance
		})
		factIndex := slices.IndexFunc(snap.Facts, func(f semreg.FactEnvelope) bool {
			return reflect.DeepEqual(f.Key, key)
		})
		if capabilityIndex < 0 || factIndex < 0 || len(snap.Facts[factIndex].Candidates) != 1 {
			t.Fatalf("missing exact room capability or observation for %s", setting.For.Subject.ID)
		}
		capability := snap.Capabilities[capabilityIndex]
		candidate := snap.Facts[factIndex].Candidates[0]
		if *candidate.BindingID != route.BindingID || *candidate.Origin.SourceID != route.SourceID ||
			*candidate.SourceEpochID != route.SourceEpochID || *candidate.DriverGeneration != route.DriverGeneration {
			t.Fatal("candidate and route owner differ")
		}
		selector := key.Dimensions[0].Value
		req := semdriver.OperationRequest{
			AssetID: snap.AssetID, BindingID: route.BindingID, CapabilityInstanceID: route.CapabilityInstance, Operation: setting.Operation,
			Arguments:                []semreg.TypedField{{ID: "thermal.room.key_heating_setpoint", Value: selector}, {ID: key.FactID, Value: *routerSettingQuantity("29515", -2, "unit.kelvin")}},
			ExpectedSemanticRevision: snap.Revisions.Semantic, ExpectedCapabilityRevision: snap.Revisions.Capabilities,
			ExpectedCapabilityInstanceRevision: capability.Revision, ExpectedDriverGeneration: route.DriverGeneration, ExpectedSourceEpochID: route.SourceEpochID,
			Timeout: 10 * time.Second, Preconditions: []operation.Precondition{},
		}
		t.Logf("room %s selector %s binding %s capability %s source %s epoch %s generation %s freshness %s",
			setting.For.Subject.ID, selector.Quantity.Number.Coefficient, req.BindingID, req.CapabilityInstanceID, route.SourceID,
			route.SourceEpochID, route.DriverGeneration, candidate.FreshnessPolicy.FreshForNS)
		receipt, err := strconv.ParseInt(string(candidate.Times.ReceivedAt.UnixNanoseconds), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		received := time.Unix(0, receipt)
		for _, check := range []struct {
			hold, wrongKey bool
			reason         string
		}{
			{true, false, ""},
			{false, false, call.ReasonRouteMismatch},
			{true, true, call.ReasonNoRoute},
		} {
			wall := received.Add(time.Second)
			clock := &FamilyRoomClock{wall: func() time.Time { return wall }}
			if check.hold {
				clock.Hold()
			}
			wall = received.Add(30 * time.Second)
			router, err := call.NewRouter(call.Config{
				Capture: &routerCapture{cuts: map[string]semdriver.SemanticCut{
					string(snap.AssetID): {Snapshots: []semreg.Snapshot{snap}, SettingRoutes: []semdriver.SettingRoute{setting}},
				}},
				Owner: call.NewIntentOwner("runtime:host"), Now: clock.Now,
			})
			if err != nil {
				t.Fatal(err)
			}
			executor := &routerExec{}
			cleanup, err := router.ScopeOf(call.Scope{Instance: "rooms", Generation: 1, Producer: setting.Owner.Producer}).RegisterExecutor(setting, executor)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			request := req
			if check.wrongKey {
				request.Arguments = slices.Clone(req.Arguments)
				request.Arguments[0].Value = routerQuantity("", "3", "unit.one").Value
			}
			got, err := router.Invoke(context.Background(), request)
			t.Logf("age %s wrong selector %t result=%s/%s/%s reason=%q calls=%d err=%v",
				clock.Now().Sub(received), check.wrongKey, got.Status, got.KernelOutcome, got.Delivery, got.Reason, executor.count(), err)
			if err != nil {
				t.Fatal(err)
			}
			if check.reason == "" {
				if executor.count() != 1 || got.KernelOutcome != operation.OutcomeAcknowledgedUnverified {
					t.Fatalf("want one acknowledged dispatch")
				}
				dispatch := executor.last()
				if dispatch.Route != route || !reflect.DeepEqual(dispatch.ExpectedEffect.Fact, setting.For.Key) {
					t.Fatalf("admission changed exact route or key")
				}
			} else if got.Reason != check.reason || got.KernelOutcome != operation.OutcomeRejected || got.Delivery != operation.DeliveryNotSent || executor.count() != 0 {
				t.Fatalf("want %s with zero sends", check.reason)
			}
		}
	}
	if rooms != 2 {
		t.Fatalf("replayed %d keyed room owners, want 2", rooms)
	}
}

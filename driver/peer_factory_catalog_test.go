package driver

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
)

type inboundMappingRow struct {
	Entity       string
	Field        string
	Fact         string
	NativeMember string
}

type canonicalElement struct {
	ID          string
	OwnerKind   string
	PackID      string
	PackVersion string
	Version     string
}

type thermalMappingRow struct {
	ID            string
	NativeOwner   string
	State         string
	Qualification string
}

type packRef struct {
	ID      string
	Version string
}

func (p packRef) String() string { return p.ID + "@" + p.Version }

var acceptedInboundPacks = []string{
	"helianthus.pack.evse@1.0.0",
	"helianthus.pack.infrastructure@1.0.0",
	"helianthus.pack.pv@1.0.0",
	"helianthus.pack.storage@1.1.0",
	"helianthus.pack.thermal@1.0.0",
}

var thermalPackContract = packRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}

var thermalMappingEvidence = []thermalMappingRow{
	{"thermal.mapping.ebus.companion", "helianthus-docs-ebus", "candidate", "no_exact_profile_subject_binding"},
	{"thermal.mapping.gree.vrf", "helianthus-docs-canbus", "candidate", "indoor_and_outdoor_subject_mapping_pending"},
	{"thermal.mapping.eebus", "helianthus-docs-eebus", "qualified", "declared_by_specification"},
}

var inboundMappingRows = []inboundMappingRow{
	{"PVSystem", "yieldTotal", "pv.energy.generated", ""},
	{"BatterySystem", "energyCharged", "storage.system.energy_charged", ""},
	{"BatterySystem", "energyDischarged", "storage.system.energy_discharged", ""},
	{"GridConnectionPointOfPremises", "powerLimitationFactor", "infrastructure.limit.pv_curtailment_factor", ""},
	{"GridConnectionPointOfPremises", "power", "infrastructure.power.pcc", ""},
	{"GridConnectionPointOfPremises", "energyFeedIn", "infrastructure.energy.export", ""},
	{"GridConnectionPointOfPremises", "energyConsumed", "infrastructure.energy.import", ""},
	{"GridConnectionPointOfPremises", "currentPerPhase", "infrastructure.ac.current", ""},
	{"GridConnectionPointOfPremises", "voltagePerPhase", "infrastructure.ac.voltage", ""},
	{"GridConnectionPointOfPremises", "frequency", "infrastructure.ac.frequency", ""},
	{"GridConnectionPointOfPremises", "powerPerPhase", "infrastructure.ac.active_power", ""},
	{"HeatPumpAppliance", "power", "", "power_total"},
	{"HeatPumpAppliance", "frequency", "", "frequency"},
	{"HeatPumpAppliance", "powerPerPhase", "infrastructure.ac.active_power", ""},
	{"HeatPumpAppliance", "currentPerPhase", "infrastructure.ac.current", ""},
	{"HeatPumpAppliance", "voltagePerPhase", "infrastructure.ac.voltage", ""},
	{"HeatPumpAppliance", "energyConsumed", "infrastructure.energy.import", ""},
	{"HeatPumpAppliance", "energyProduced", "infrastructure.energy.export", ""},
	{"Inverter", "power", "", "power_total"},
	{"Inverter", "energyProduced", "", "energy_produced"},
	{"Inverter", "energyConsumed", "", "energy_consumed"},
	{"Inverter", "frequency", "pv.ac.frequency", ""},
	{"Inverter", "powerPerPhase", "pv.ac.active_power", ""},
	{"Inverter", "currentPerPhase", "pv.ac.current", ""},
	{"Inverter", "voltagePerPhase", "pv.ac.voltage", ""},
	{"EVSE", "power", "evse.ac.total_active_power", ""},
	{"EVSE", "frequency", "evse.ac.frequency", ""},
	{"EVSE", "powerPerPhase", "evse.ac.active_power", ""},
	{"EVSE", "currentPerPhase", "evse.ac.current", ""},
	{"EVSE", "voltagePerPhase", "evse.ac.voltage", ""},
	{"EVSE", "energyCharged", "evse.energy.session", ""},
	{"EV", "powerPerPhase", "evse.ac.active_power", ""},
	{"EV", "currentPerPhase", "evse.ac.current", ""},
	{"EV", "voltagePerPhase", "evse.ac.voltage", ""},
	{"EV", "energyCharged", "evse.energy.session", ""},
	{"EV", "phasesConnected", "evse.ac.connected_phases", ""},
	{"EV", "stateOfCharge", "evse.vehicle.state_of_charge", ""},
	{"EV", "nominalCapacity", "evse.vehicle.battery_capacity", ""},
	{"EV", "stateOfHealth", "evse.vehicle.state_of_health", ""},
	{"EV", "travelRange", "evse.vehicle.travel_range", ""},
	{"EV", "minimumChargingPower", "evse.vehicle.minimum_power", ""},
	{"EV", "maximumChargingPower", "evse.vehicle.maximum_power", ""},
	{"EV", "standbyChargingPower", "evse.vehicle.standby_power", ""},
	{"EV", "identification", "evse.vehicle.identifier", ""},
	{"EV", "communicationStandard", "evse.session.communication_standard", ""},
	{"EV", "asymmetricChargingSupported", "evse.session.asymmetric_charging", ""},
	{"PVSystem", "nominalPeakPower", "pv.nameplate.peak_power", ""},
	{"PVSystem", "power", "pv.vapd.ac_power_total", ""},
	{"PVSystem", "yieldTotal", "pv.vapd.ac_yield_total", ""},
	{"BatterySystem", "power", "storage.system.ac_power", ""},
	{"BatterySystem", "energyCharged", "storage.system.energy_charged", ""},
	{"BatterySystem", "energyDischarged", "storage.system.energy_discharged", ""},
	{"BatterySystem", "stateOfCharge", "storage.system.state_of_charge", ""},
	{"EVSE", "operatingState", "evse.status.fault", ""},
	{"EVSE", "operatingState", "evse.status.readiness", ""},
	{"EV", "sleepMode", "evse.vehicle.sleep", ""},
	{"any", "chargeState", "evse.status.charging", ""},
	{"any", "connected", "evse.status.connection", ""},
	{"any", "connected", "evse.status.charging", ""},
	{"any", "connected", "evse.status.state", ""},
	{"any", "chargeState", "evse.status.state", ""},
	{"EVSE", "device_name", "evse.evsecc.device_name", ""},
	{"EVSE", "device_code", "evse.evsecc.device_code", ""},
	{"EVSE", "serial_number", "evse.evsecc.serial_number", ""},
	{"EVSE", "software_revision", "evse.evsecc.software_revision", ""},
	{"EVSE", "hardware_revision", "evse.evsecc.hardware_revision", ""},
	{"EVSE", "vendor_name", "evse.evsecc.vendor_name", ""},
	{"EVSE", "vendor_code", "evse.evsecc.vendor_code", ""},
	{"EVSE", "brand_name", "evse.evsecc.brand_name", ""},
	{"EVSE", "manufacturer_label", "evse.evsecc.manufacturer_label", ""},
	{"EV", "device_name", "evse.evcc.device_name", ""},
	{"EV", "device_code", "evse.evcc.device_code", ""},
	{"EV", "serial_number", "evse.evcc.serial_number", ""},
	{"EV", "software_revision", "evse.evcc.software_revision", ""},
	{"EV", "hardware_revision", "evse.evcc.hardware_revision", ""},
	{"EV", "vendor_name", "evse.evcc.vendor_name", ""},
	{"EV", "vendor_code", "evse.evcc.vendor_code", ""},
	{"EV", "brand_name", "evse.evcc.brand_name", ""},
	{"EV", "manufacturer_label", "evse.evcc.manufacturer_label", ""},
	{"EV", "manufacturer_description", "evse.evcc.manufacturer_description", ""},
}

var canonicalCatalogElements = []canonicalElement{
	{"evse.ac.active_power", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.ac.connected_phases", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.ac.current", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.ac.frequency", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.ac.total_active_power", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.ac.voltage", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.energy.session", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.brand_name", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.device_code", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.device_name", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.hardware_revision", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.manufacturer_description", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.manufacturer_label", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.serial_number", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.software_revision", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.vendor_code", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evcc.vendor_name", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.brand_name", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.device_code", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.device_name", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.hardware_revision", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.manufacturer_label", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.serial_number", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.software_revision", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.vendor_code", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.evsecc.vendor_name", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.session.asymmetric_charging", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.session.communication_standard", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.status.charging", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.status.connection", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.status.fault", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.status.readiness", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.status.state", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.battery_capacity", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.identifier", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.maximum_power", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.minimum_power", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.sleep", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.standby_power", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.state_of_charge", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.state_of_health", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"evse.vehicle.travel_range", "pack", "helianthus.pack.evse", "1.0.0", "1.0.0"},
	{"infrastructure.ac.active_power", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.ac.current", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.ac.frequency", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.ac.voltage", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.energy.export", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.energy.import", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.limit.pv_curtailment_factor", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"infrastructure.power.pcc", "pack", "helianthus.pack.infrastructure", "1.0.0", "1.0.0"},
	{"pv.ac.active_power", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.ac.current", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.ac.frequency", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.ac.voltage", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.energy.generated", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.nameplate.peak_power", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.vapd.ac_power_total", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"pv.vapd.ac_yield_total", "pack", "helianthus.pack.pv", "1.0.0", "1.0.0"},
	{"storage.system.ac_power", "pack", "helianthus.pack.storage", "1.1.0", "1.1.0"},
	{"storage.system.energy_charged", "pack", "helianthus.pack.storage", "1.1.0", "1.1.0"},
	{"storage.system.energy_discharged", "pack", "helianthus.pack.storage", "1.1.0", "1.1.0"},
	{"storage.system.state_of_charge", "pack", "helianthus.pack.storage", "1.1.0", "1.1.0"},
}

func sortedUnique(refs []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func resolveMappedPacks(rows []inboundMappingRow, elements []canonicalElement) ([]string, error) {
	var refs []string
	for _, row := range rows {
		if row.Fact == "" {
			continue
		}
		var matches []canonicalElement
		for _, element := range elements {
			if element.ID == row.Fact {
				matches = append(matches, element)
			}
		}
		if len(matches) != 1 {
			return nil, fmt.Errorf("fact %q resolves to %d catalog elements", row.Fact, len(matches))
		}
		element := matches[0]
		if element.OwnerKind != "pack" || element.PackID == "" || element.PackVersion == "" {
			return nil, fmt.Errorf("fact %q has no pack owner", row.Fact)
		}
		refs = append(refs, packRef{ID: element.PackID, Version: element.PackVersion}.String())
	}
	return sortedUnique(refs), nil
}

func resolveThermalPack(rows []thermalMappingRow, pack packRef) []string {
	for _, row := range rows {
		if row.ID == "thermal.mapping.eebus" && row.NativeOwner == "helianthus-docs-eebus" && row.State == "qualified" && row.Qualification == "declared_by_specification" {
			return []string{pack.String()}
		}
	}
	return nil
}

func requiredInboundPacks(rows []inboundMappingRow, elements []canonicalElement, thermal []thermalMappingRow) ([]string, error) {
	electrical, err := resolveMappedPacks(rows, elements)
	if err != nil {
		return nil, err
	}
	return sortedUnique(append(electrical, resolveThermalPack(thermal, thermalPackContract)...)), nil
}

func checkFamilyPacks(family catalog.Family, required []string) error {
	if err := family.Validate(); err != nil {
		return err
	}
	declared := map[string]string{}
	for _, ref := range family.Packs() {
		id, version, _ := strings.Cut(ref, "@")
		declared[id] = version
	}
	var problems []string
	for _, ref := range required {
		id, version, _ := strings.Cut(ref, "@")
		got, ok := declared[id]
		switch {
		case !ok:
			problems = append(problems, "missing "+ref)
		case got != version:
			problems = append(problems, "wrong version "+id+"@"+got+" want "+version)
		}
		delete(declared, id)
	}
	for id, version := range declared {
		problems = append(problems, "unmapped "+id+"@"+version)
	}
	if len(problems) != 0 {
		sort.Strings(problems)
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func familyWithPacks(base catalog.Family, packs []string) catalog.Family {
	family := base
	family.SemanticPack = ""
	family.FurtherSemanticPacks = nil
	if len(packs) > 0 {
		family.SemanticPack = packs[0]
	}
	if len(packs) > 1 {
		family.FurtherSemanticPacks = append([]string(nil), packs[1:]...)
	}
	return family
}

func inboundFamilyFromDescriptor(t *testing.T) catalog.Family {
	t.Helper()
	descriptor := NewFactory().Descriptor()
	if err := descriptor.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(descriptor.Families) != 1 || descriptor.Families[0].FamilyID != "eebus-inbound" {
		t.Fatalf("families = %+v", descriptor.Families)
	}
	return descriptor.Families[0]
}

func TestInboundFamilyPacksMatchAcceptedMappingAndThermalEvidence(t *testing.T) {
	required, err := requiredInboundPacks(inboundMappingRows, canonicalCatalogElements, thermalMappingEvidence)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(required, ",") != strings.Join(acceptedInboundPacks, ",") {
		t.Fatalf("resolved packs = %v, accepted = %v", required, acceptedInboundPacks)
	}
	family := inboundFamilyFromDescriptor(t)
	if err := checkFamilyPacks(family, required); err != nil {
		t.Fatal(err)
	}
	if got := family.Packs(); strings.Join(got, ",") != strings.Join(acceptedInboundPacks, ",") {
		t.Fatalf("Packs() = %v", got)
	}
	if !sort.StringsAreSorted(family.Packs()) || family.SemanticPack != family.Packs()[0] {
		t.Fatalf("packs are not canonical: %+v", family)
	}
	reversed := make([]inboundMappingRow, len(inboundMappingRows))
	for i, row := range inboundMappingRows {
		reversed[len(reversed)-1-i] = row
	}
	again, err := requiredInboundPacks(reversed, canonicalCatalogElements, thermalMappingEvidence)
	if err != nil || strings.Join(again, ",") != strings.Join(required, ",") {
		t.Fatalf("row order changed the packs: %v, %v", again, err)
	}
}

func TestInboundFamilyKeepsQualificationAndEvidenceBesidePacks(t *testing.T) {
	family := inboundFamilyFromDescriptor(t)
	if family.State != "qualified" || family.Reason != catalog.ReasonDeclaredBySpecification ||
		family.Verification != catalog.VerificationNotTestedOnHardware ||
		family.Composition != catalog.CompositionNotComposed || family.CompositionVerified ||
		family.Module != "" || family.Version != "" || len(family.Evidence) != 1 ||
		family.Evidence[0].Kind != catalog.EvidenceKindSpecification {
		t.Fatalf("family changed beside its packs: %+v", family)
	}
}

func TestInboundMappingFixtureExcludesNativeOnlyMembers(t *testing.T) {
	nativeOnly := 0
	for _, row := range inboundMappingRows {
		if row.Fact == "" && row.NativeMember != "" {
			nativeOnly++
		}
	}
	if nativeOnly == 0 {
		t.Fatal("fixture has no native-only members")
	}
	withNative := append([]inboundMappingRow{}, inboundMappingRows...)
	withNative = append(withNative, inboundMappingRow{Entity: "Inverter", Field: "power", NativeMember: "power_total"})
	got, err := resolveMappedPacks(withNative, canonicalCatalogElements)
	if err != nil {
		t.Fatalf("a native-only member needed a catalog element: %v", err)
	}
	want, _ := resolveMappedPacks(inboundMappingRows, canonicalCatalogElements)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("native-only member changed the packs: %v want %v", got, want)
	}
}

func TestInboundThermalPackComesOnlyFromItsQualifiedEvidence(t *testing.T) {
	electrical, err := resolveMappedPacks(inboundMappingRows, canonicalCatalogElements)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range electrical {
		if strings.HasPrefix(ref, thermalPackContract.ID+"@") {
			t.Fatalf("the electrical mapping resolved %s", ref)
		}
	}
	if len(electrical) != 4 {
		t.Fatalf("electrical packs = %v", electrical)
	}
	candidatesOnly := []thermalMappingRow{thermalMappingEvidence[0], thermalMappingEvidence[1]}
	if got := resolveThermalPack(candidatesOnly, thermalPackContract); got != nil {
		t.Fatalf("candidate mappings assigned %v", got)
	}
	for _, mutate := range []func(*thermalMappingRow){
		func(r *thermalMappingRow) { r.ID = "thermal.mapping.eebus.proposed" },
		func(r *thermalMappingRow) { r.NativeOwner = "helianthus-docs-ebus" },
		func(r *thermalMappingRow) { r.State = "candidate" },
		func(r *thermalMappingRow) { r.Qualification = "no_exact_profile_subject_binding" },
	} {
		rows := append([]thermalMappingRow{}, thermalMappingEvidence...)
		mutate(&rows[2])
		if got := resolveThermalPack(rows, thermalPackContract); got != nil {
			t.Fatalf("a changed eeBUS thermal row still assigned %v: %+v", got, rows[2])
		}
	}
	withoutThermal, err := requiredInboundPacks(inboundMappingRows, canonicalCatalogElements, candidatesOnly)
	if err != nil || len(withoutThermal) != 4 {
		t.Fatalf("without qualified thermal evidence: %v, %v", withoutThermal, err)
	}
}

func TestInboundFactResolutionNeedsExactElementAndPackOwner(t *testing.T) {
	row := []inboundMappingRow{{Entity: "PVSystem", Field: "yieldTotal", Fact: "pv.energy.generated"}}
	element := canonicalElement{ID: "pv.energy.generated", OwnerKind: "pack", PackID: "helianthus.pack.pv", PackVersion: "1.0.0", Version: "1.0.0"}
	if got, err := resolveMappedPacks(row, []canonicalElement{element}); err != nil || len(got) != 1 || got[0] != "helianthus.pack.pv@1.0.0" {
		t.Fatalf("exact element = %v, %v", got, err)
	}
	prefixOnly := canonicalElement{ID: "pv.energy.generated.total", OwnerKind: "pack", PackID: "helianthus.pack.pv", PackVersion: "1.0.0"}
	if _, err := resolveMappedPacks(row, []canonicalElement{prefixOnly}); err == nil {
		t.Fatal("a longer element id resolved the fact")
	}
	if _, err := resolveMappedPacks(row, nil); err == nil {
		t.Fatal("a fact without a catalog element resolved")
	}
	other := element
	other.PackID = "helianthus.pack.infrastructure"
	if _, err := resolveMappedPacks(row, []canonicalElement{element, other}); err == nil {
		t.Fatal("a fact with two owners resolved")
	}
	core := element
	core.OwnerKind = "core"
	if _, err := resolveMappedPacks(row, []canonicalElement{core}); err == nil {
		t.Fatal("a non-pack owner resolved")
	}
	renamed := element
	renamed.ID = "evse.energy.generated"
	got, err := resolveMappedPacks([]inboundMappingRow{{Fact: "evse.energy.generated"}}, []canonicalElement{renamed})
	if err != nil || got[0] != "helianthus.pack.pv@1.0.0" {
		t.Fatalf("the owner followed the fact name: %v, %v", got, err)
	}
}

func TestInboundFamilyPackCheckDetectsMissingAndWrongRequirements(t *testing.T) {
	base := inboundFamilyFromDescriptor(t)
	required := acceptedInboundPacks
	if err := checkFamilyPacks(base, required); err != nil {
		t.Fatal(err)
	}
	for index, ref := range required {
		id, version, _ := strings.Cut(ref, "@")
		without := append(append([]string{}, required[:index]...), required[index+1:]...)
		if err := checkFamilyPacks(familyWithPacks(base, without), required); err == nil || !strings.Contains(err.Error(), "missing "+ref) {
			t.Fatalf("missing %s: %v", ref, err)
		}
		for _, wrong := range []string{id + "@9.9.9", id + "@0.0.1"} {
			changed := append([]string{}, required...)
			changed[index] = wrong
			if err := checkFamilyPacks(familyWithPacks(base, changed), required); err == nil || !strings.Contains(err.Error(), "wrong version "+wrong) {
				t.Fatalf("wrong version %s: %v", wrong, err)
			}
		}
		renamed := append([]string{}, required...)
		renamed[index] = "helianthus.pack.zz" + id[len("helianthus.pack."):] + "@" + version
		sort.Strings(renamed)
		if err := checkFamilyPacks(familyWithPacks(base, renamed), required); err == nil || !strings.Contains(err.Error(), "missing "+ref) {
			t.Fatalf("renamed %s: %v", ref, err)
		}
	}
	extra := append(append([]string{}, required...), "helianthus.pack.zzextra@1.0.0")
	if err := checkFamilyPacks(familyWithPacks(base, extra), required); err == nil || !strings.Contains(err.Error(), "unmapped helianthus.pack.zzextra@1.0.0") {
		t.Fatalf("extra pack: %v", err)
	}
	if err := checkFamilyPacks(familyWithPacks(base, nil), required); err == nil {
		t.Fatal("a family without packs passed")
	}
	disordered := familyWithPacks(base, required)
	disordered.FurtherSemanticPacks = []string{required[2], required[1], required[3], required[4]}
	if err := checkFamilyPacks(disordered, required); err == nil {
		t.Fatal("a non-canonical order passed validation")
	}
	repeated := familyWithPacks(base, required)
	repeated.FurtherSemanticPacks[0] = required[0]
	if err := checkFamilyPacks(repeated, required); err == nil {
		t.Fatal("a repeated first pack passed validation")
	}
}

func TestInboundFamilyPacksAreIsolatedAcrossDescriptorCalls(t *testing.T) {
	factory := NewFactory()
	first := factory.Descriptor()
	first.Families[0].FurtherSemanticPacks[0] = "helianthus.pack.mutated@1.0.0"
	first.Families[0].SemanticPack = "helianthus.pack.mutated@1.0.0"
	packs := first.Families[0].Packs()
	packs[0] = "helianthus.pack.alias@1.0.0"
	first.Families[0].Evidence[0].Locator = "changed"
	second := factory.Descriptor()
	if err := second.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := second.Families[0].Packs(); strings.Join(got, ",") != strings.Join(acceptedInboundPacks, ",") {
		t.Fatalf("a second descriptor saw %v", got)
	}
	if second.Families[0].Evidence[0].Locator == "changed" {
		t.Fatal("a second descriptor shares evidence")
	}
	third := NewFactory().Descriptor()
	if got := third.Families[0].Packs(); strings.Join(got, ",") != strings.Join(acceptedInboundPacks, ",") {
		t.Fatalf("another factory saw %v", got)
	}
}

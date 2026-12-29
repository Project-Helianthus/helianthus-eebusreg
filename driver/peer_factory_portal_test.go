package driver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

var _ interface {
	PortalContribution(semdriver.InstanceKey) ([]byte, error)
} = (*Factory)(nil)

const (
	portalEast semdriver.InstanceKey = "eebus.east"
	portalWest semdriver.InstanceKey = "eebus.west"
)

// portalExpected is written independently of the production table:
// group, resource kind, group label, then field, unit and label triples.
var portalExpected = []struct {
	group, kind, label string
	fields             [][3]string
}{
	{"evse", "resource.evse", "Charging point", [][3]string{
		{"evse.ac.total_active_power", "unit.watt", "Total active power"},
		{"evse.ac.frequency", "unit.hertz", "Frequency"},
	}},
	{"connector", "resource.connector", "Connector", [][3]string{
		{"evse.ac.connected_phases", "unit.one", "Connected phases"},
	}},
	{"phase", "resource.phase", "Phase", [][3]string{
		{"evse.ac.active_power", "unit.watt", "Active power"},
		{"evse.ac.current", "unit.ampere", "Current"},
		{"evse.ac.voltage", "unit.volt", "Voltage"},
	}},
	{"session", "resource.charging_session", "Charging session", [][3]string{
		{"evse.energy.session", "unit.joule", "Session energy"},
	}},
	{"vehicle", "resource.vehicle", "Vehicle", [][3]string{
		{"evse.vehicle.state_of_charge", "unit.ratio", "State of charge"},
		{"evse.vehicle.state_of_health", "unit.ratio", "State of health"},
		{"evse.vehicle.battery_capacity", "unit.joule", "Battery capacity"},
		{"evse.vehicle.travel_range", "unit.metre", "Travel range"},
		{"evse.vehicle.minimum_power", "unit.watt", "Minimum charging power"},
		{"evse.vehicle.maximum_power", "unit.watt", "Maximum charging power"},
		{"evse.vehicle.standby_power", "unit.watt", "Standby charging power"},
	}},
}

func portalDocument(key semdriver.InstanceKey) string {
	const pack = `{"id":"helianthus.pack.evse","version":"1.0.0"}`
	ref := func(id string) string { return fmt.Sprintf(`{"pack":%s,"id":%q,"version":"1.0.0"}`, pack, id) }
	var groups, fields, views []string
	for order, group := range portalExpected {
		label := fmt.Sprintf(`{"key":"portal.eebus.evse.%s","default":%q}`, group.group, group.label)
		groups = append(groups, fmt.Sprintf(`{"id":%q,"label":%s,"resource_context":%q,"order":%d}`, group.group, label, group.kind, order))
		var ids []string
		for _, field := range group.fields {
			fields = append(fields, fmt.Sprintf(`{"id":%q,"group":%q,"label":{"key":"portal.eebus.evse.%s","default":%q},"ref":%s,"service_ref":%s,"capability_ref":%s,"unit_ref":%s,"order":%d}`,
				field[0], group.group, field[0], field[2], ref(field[0]), ref("evse.service."+group.group),
				ref("evse.capability.read."+group.group), ref(field[1]), len(fields)))
			ids = append(ids, fmt.Sprintf("%q", field[0]))
		}
		views = append(views, fmt.Sprintf(`{"id":%q,"group":%q,"label":%s,"renderer":"field_table","slot":"lens","lens":"lens.energy_flow","field_ids":[%s],"diagnostic_ids":[],"order":%d}`,
			group.group, group.group, label, strings.Join(ids, ","), order))
	}
	return fmt.Sprintf(`{"contract":"helianthus.gateway.portal-contribution/v1","manifest_id":"portal.eebus.evse","manifest_version":"1.0.0",`+
		`"contributor":{"driver_id":%q,"native_contract":{"owner":"eebusreg","contract":"eebusreg.native","version":"1.0.0"}},`+
		`"requires":{"semantic_kernel":"helianthus.semantic.kernel/v1","packs":[%s]},`+
		`"groups":[%s],"fields":[%s],"views":[%s],"actions":[],"diagnostics":[]}`,
		key, pack, strings.Join(groups, ","), strings.Join(fields, ","), strings.Join(views, ","))
}

func portalFactory(t *testing.T) *Factory {
	t.Helper()
	factory := NewFactory()
	for index, key := range []semdriver.InstanceKey{portalEast, portalWest} {
		config := runtimeConfig(filepath.Join(t.TempDir(), "private-root"), "private-interface", fmt.Sprintf("192.0.2.%d:4711", 10+index), nil)
		if plans, err := factory.Plan(driverConfig(string(key), config)); err != nil || len(plans) != 1 {
			t.Fatalf("plan %s = %v, %v", key, plans, err)
		}
	}
	return factory
}

func portalPage(t *testing.T, factory *Factory, key semdriver.InstanceKey) (string, portalManifest) {
	t.Helper()
	document, err := factory.PortalContribution(key)
	if err != nil {
		t.Fatal(err)
	}
	var page portalManifest
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&page); err != nil {
		t.Fatal(err)
	}
	return string(document), page
}

func TestPeerPageStatesOnePagePerPlannedInstance(t *testing.T) {
	factory := portalFactory(t)
	for _, key := range []semdriver.InstanceKey{portalEast, portalWest} {
		document, _ := portalPage(t, factory, key)
		if want := portalDocument(key); document != want {
			t.Errorf("%s page =\n%s\nwant\n%s", key, document, want)
		}
		for _, private := range []string{"private-root", "private-interface", "192.0.2."} {
			if strings.Contains(document, private) {
				t.Errorf("%s page holds configuration text %q", key, private)
			}
		}
	}
	if plans, err := factory.Plan(semdriver.Config{Instance: "other.kind", Enabled: true, Options: []byte(`{"profile":"foreign"}`)}); err != nil || plans != nil {
		t.Fatalf("foreign plan = %v, %v", plans, err)
	}
	for _, key := range []semdriver.InstanceKey{"", "eebus.absent", "other.kind"} {
		if document, err := factory.PortalContribution(key); err == nil || document != nil {
			t.Errorf("unplanned %q has a page: %s, %v", key, document, err)
		}
	}
	if document, err := NewFactory().PortalContribution(portalEast); err == nil || document != nil {
		t.Errorf("another factory described the instance: %s, %v", document, err)
	}
}

// Every planned instance has a page under its own contributor ID. A key the
// contribution format can hold is that ID. Any other key, and a key that looks
// like a derived ID, has a derived one; the instance itself keeps its key.
func TestPeerPageIdentityCoversEveryPlannedKey(t *testing.T) {
	long := strings.Repeat("k", 128)
	derived := func(key string) string { return fmt.Sprintf("eebusreg.sha256.%x", sha256.Sum256([]byte(key))) }
	first := derived(long + "a")
	factory, seen := NewFactory(), map[string]string{}
	for _, test := range []struct{ key, id string }{
		{long, long},
		{strings.Repeat("\u0103", 128), strings.Repeat("\u0103", 128)},
		{long + "a", first},
		{long + "b", derived(long + "b")},
		{strings.Repeat("\u0103", 129), derived(strings.Repeat("\u0103", 129))},
		{first, derived(first)},
		{derived(first), derived(derived(first))},
		{"eebusreg.sha256", "eebusreg.sha256"},
		{"eebusreg.sha256.east", "eebusreg.sha256.east"},
		{first[:len(first)-1], first[:len(first)-1]},
		{first + "0", first + "0"},
		{first[:len(first)-1] + "g", first[:len(first)-1] + "g"},
		{"eebus.\xfe", derived("eebus.\xfe")},
		{"eebus.\xff", derived("eebus.\xff")},
		{"eebus.\ufffd", "eebus.\ufffd"},
		{"eebus.<&>\u2028\x00", "eebus.<&>\u2028\x00"},
	} {
		key := semdriver.InstanceKey(test.key)
		config := runtimeConfig(filepath.Join(t.TempDir(), "state"), "lo0", "192.0.2.10:4711", nil)
		plans, err := factory.Plan(driverConfig(test.key, config))
		if err != nil || len(plans) != 1 || plans[0].Instance != key {
			t.Fatalf("plan %q = %v, %v", test.key, plans, err)
		}
		created, err := factory.Construct(context.Background(), plans[0])
		if err != nil {
			t.Fatalf("construct %q: %v", test.key, err)
		}
		if own := created.(*peerInstance).key; own != key {
			t.Errorf("instance %q has key %q", test.key, own)
		}
		document, page := portalPage(t, factory, key)
		id := page.Contributor.DriverID
		if id != test.id {
			t.Errorf("driver_id of %q = %q, want %q", test.key, id, test.id)
		}
		if count := utf8.RuneCountInString(id); count == 0 || count > 128 {
			t.Errorf("driver_id %q has %d code points", id, count)
		}
		if other, taken := seen[id]; taken {
			t.Errorf("%q and %q share driver_id %q", other, test.key, id)
		}
		seen[id] = test.key
		if again, _ := portalPage(t, factory, key); again != document {
			t.Errorf("the page of %q is not stable", test.key)
		}
		// The rest of the page does not depend on the key.
		quoted, err := json.Marshal(test.id)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Replace(portalDocument("KEY"), `"KEY"`, string(quoted), 1); document != want {
			t.Errorf("page of %q =\n%s\nwant\n%s", test.key, document, want)
		}
	}
}

func TestPeerPageBindsOwnerIssuedDefinitions(t *testing.T) {
	_, page := portalPage(t, portalFactory(t), portalEast)
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := semreg.NewPackMetadataRegistry(graph.AcceptedPackMetadata()...)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Requires.Packs) != 1 || !slices.Contains(registry.Packs(), page.Requires.Packs[0]) {
		t.Fatalf("required packs = %v", page.Requires.Packs)
	}
	contexts := map[string]string{}
	for _, group := range page.Groups {
		contexts[group.ID] = group.ResourceContext
	}
	planes := map[string][]graph.PlaneID{}
	for _, lens := range catalog.Lenses() {
		planes[string(lens.ID)] = lens.Planes
	}
	lensOf := map[string]string{}
	for _, view := range page.Views {
		for _, field := range view.FieldIDs {
			lensOf[field] = view.Lens
		}
	}
	for _, field := range page.Fields {
		if unit, ok := registry.CanonicalUnit(field.Ref); !ok || unit != field.UnitRef {
			t.Errorf("%s unit = %v, catalog %v", field.ID, field.UnitRef, unit)
		}
		if !registry.FieldMatches(field.Ref, field.ServiceRef, field.CapabilityRef) {
			t.Errorf("%s is not a field of %s and %s", field.ID, field.ServiceRef.ID, field.CapabilityRef.ID)
		}
		capability, ok := catalog.Entry(semreg.PackElement(field.CapabilityRef))
		if !ok || capability.Capability == nil || capability.Capability.Operation != nil {
			t.Errorf("%s capability %s is not a read", field.ID, field.CapabilityRef.ID)
		}
		fact, ok := catalog.Entry(semreg.PackElement(field.Ref))
		if !ok || fact.Fact == nil || string(fact.Fact.Subject.Kind) != contexts[field.Group] {
			t.Errorf("%s subject is not the %s of its group", field.ID, contexts[field.Group])
			continue
		}
		if !slices.ContainsFunc(fact.Planes, func(plane graph.PlaneID) bool {
			return slices.Contains(planes[lensOf[field.ID]], plane)
		}) {
			t.Errorf("%s is outside lens %q", field.ID, lensOf[field.ID])
		}
	}
}

// The page holds the EVSE rows of the mapping table that have a unit, because
// the contract requires a unit on each field.
func TestPeerPageHoldsEveryPublishedChargerQuantity(t *testing.T) {
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	quantities := map[string]bool{}
	for _, field := range catalog.FieldMetadata() {
		quantities[string(field.Definition.ID)] = field.Unit.Ref != nil
	}
	want := map[string]bool{}
	for _, row := range inboundMappingRows {
		if strings.HasPrefix(row.Fact, "evse.") && quantities[row.Fact] {
			want[row.Fact] = true
		}
	}
	_, page := portalPage(t, portalFactory(t), portalEast)
	got := map[string]bool{}
	for _, field := range page.Fields {
		got[string(field.Ref.ID)] = true
	}
	if !maps.Equal(got, want) {
		t.Fatalf("page fields = %v, published quantities = %v", got, want)
	}
}

// portalRows joins the page with the semantic read of a real host session: a
// field shows the facts of its exact definition on current resources of its
// group's kind. The gateway's own selection, by lens and read capability, is
// not reproduced here.
func portalRows(t *testing.T, page portalManifest, session semdriver.Session) map[string]map[semreg.ResourceID]string {
	t.Helper()
	cut, err := session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	contexts := map[string]string{}
	for _, group := range page.Groups {
		contexts[group.ID] = group.ResourceContext
	}
	rows := map[string]map[semreg.ResourceID]string{}
	for _, snapshot := range cut.Snapshots {
		kinds := map[string]string{}
		for _, resource := range snapshot.Resources {
			if resource.State == semreg.ResourceCurrent {
				kinds[string(resource.ResourceID)] = string(resource.Kind)
			}
		}
		for _, field := range page.Fields {
			for _, fact := range snapshot.Facts {
				if fact.Key.PackID != field.Ref.Pack.ID || fact.Key.PackVersion != field.Ref.Pack.Version || fact.Key.FactID != field.Ref.ID ||
					len(fact.Key.Dimensions) != 1 || fact.Key.Dimensions[0].Value.Text == nil {
					continue
				}
				subject := *fact.Key.Dimensions[0].Value.Text
				if kinds[subject] != contexts[field.Group] {
					continue
				}
				for _, candidate := range fact.Candidates {
					if candidate.Value == nil || candidate.Value.Quantity == nil || candidate.Value.Quantity.Unit != field.UnitRef.ID {
						t.Errorf("%s value does not have the unit of its field: %+v", field.ID, candidate.Value)
						continue
					}
					if rows[field.ID] == nil {
						rows[field.ID] = map[semreg.ResourceID]string{}
					}
					number := candidate.Value.Quantity.Number
					rows[field.ID][semreg.ResourceID(subject)] = fmt.Sprintf("%se%d", number.Coefficient, number.Exponent10)
				}
			}
		}
	}
	return rows
}

func portalValues(rows map[string]map[semreg.ResourceID]string) map[string][]string {
	values := map[string][]string{}
	for field, byResource := range rows {
		for _, value := range byResource {
			values[field] = append(values[field], value)
		}
		slices.Sort(values[field])
	}
	return values
}

func requirePortalValues(t *testing.T, when string, rows map[string]map[semreg.ResourceID]string, want map[string][]string) {
	t.Helper()
	if got := portalValues(rows); !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("%s: page values = %q, want %q", when, got, want)
	}
}

// requirePortalStations compares the connected phases of each connector with the
// power of the charging point the connector is a component of.
func requirePortalStations(t *testing.T, session semdriver.Session, rows map[string]map[semreg.ResourceID]string, want map[string]string) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			phases, shown := rows["evse.ac.connected_phases"][resource.ResourceID]
			if !shown {
				continue
			}
			if resource.Anchor.Parent == nil {
				t.Fatalf("connector %s states no charging point", resource.ResourceID)
			}
			got[rows["evse.ac.total_active_power"][*resource.Anchor.Parent]] = phases
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("connected phases by charging point power = %v, want %v", got, want)
	}
}

// startPortalPeer constructs the planned instance, replaces its runtime with a
// synthetic one and starts it on a real host session.
func startPortalPeer(t *testing.T, factory *Factory, key semdriver.InstanceKey) (*peerInstance, *declarationSession, *pairingRuntime) {
	t.Helper()
	ctx := context.Background()
	created, err := factory.Construct(ctx, semdriver.InstancePlan{Driver: Kind, Instance: key})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &pairingRuntime{}
	instance := created.(*peerInstance)
	instance.runtime = runtime
	session := &declarationSession{Session: hostsession.Open(t, Kind, key, factory.Descriptor())}
	if err := instance.Start(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Stop(ctx) })
	return instance, session, runtime
}

func portalChargers(ski, device string, stations ...[]composedReading) eebusfacade.RemoteSourceNotice {
	notice := eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 4}
	notice.Monitored.Device, notice.Monitored.Generation = device, 4
	for index, readings := range stations {
		station := uint64(index + 1)
		for _, own := range []struct {
			address []uint64
			kind    string
		}{{[]uint64{station}, "EVSE"}, {[]uint64{station, 1}, "EV"}} {
			at := len(notice.Monitored.Entities)
			notice.Monitored.Entities = slices.Grow(notice.Monitored.Entities, 1)[:at+1]
			entity := &notice.Monitored.Entities[at]
			entity.Entity, entity.EntityType, entity.Actor = own.address, own.kind, own.kind
			for _, value := range readings {
				if value.entityType != own.kind {
					continue
				}
				last := len(entity.Readings)
				entity.Readings = slices.Grow(entity.Readings, 1)[:last+1]
				reading := &entity.Readings[last]
				reading.Field, reading.Phase, reading.Text, reading.Unit = value.field, value.phase, value.text, value.unit
				reading.Selector, reading.Carrier, reading.ObservedAt = "value/"+value.field+"/"+value.phase, "notify", time.Unix(4, 0)
			}
		}
	}
	return notice
}

func portalCharger(power, current, energy, phases string) []composedReading {
	return []composedReading{
		{entityType: "EVSE", field: "power", text: power, unit: "W"},
		{entityType: "EV", field: "connected", text: "true"},
		{entityType: "EV", field: "chargeState", text: "normalOperation"},
		{entityType: "EV", field: "currentPerPhase", phase: "a", text: current, unit: "A"},
		{entityType: "EV", field: "energyCharged", text: energy, unit: "Wh"},
		{entityType: "EV", field: "phasesConnected", text: phases},
		{entityType: "EV", field: "identification", text: "synthetic-vehicle"},
	}
}

func TestPeerPageKeepsConnectorsAndInstancesApart(t *testing.T) {
	factory := portalFactory(t)
	eastDocument, eastPage := portalPage(t, factory, portalEast)
	westDocument, westPage := portalPage(t, factory, portalWest)
	if eastPage.Contributor.DriverID != string(portalEast) || westPage.Contributor.DriverID != string(portalWest) || eastDocument == westDocument {
		t.Fatalf("two instances share one identity: %q and %q", eastPage.Contributor.DriverID, westPage.Contributor.DriverID)
	}
	_, east, eastRuntime := startPortalPeer(t, factory, portalEast)
	_, west, westRuntime := startPortalPeer(t, factory, portalWest)
	eastSKI, westSKI := strings.Repeat("a", 40), strings.Repeat("b", 40)
	eastRuntime.sourceNotice(portalChargers(eastSKI, "synthetic-east",
		portalCharger("37e2", "16", "2e3", "3"), portalCharger("23e2", "10", "1e3", "1")))
	westRuntime.sourceNotice(portalChargers(westSKI, "synthetic-west", portalCharger("11e2", "5", "5e2", "2")))

	eastRows, westRows := portalRows(t, eastPage, east), portalRows(t, westPage, west)
	requirePortalValues(t, "two connectors", eastRows, map[string][]string{
		"evse.ac.total_active_power": {"23e2", "37e2"},
		"evse.ac.connected_phases":   {"1e0", "3e0"},
		"evse.ac.current":            {"16e0", "1e1"},
		"evse.energy.session":        {"36e5", "72e5"},
	})
	requirePortalStations(t, east, eastRows, map[string]string{"37e2": "3e0", "23e2": "1e0"})
	requirePortalValues(t, "other instance", westRows, map[string][]string{
		"evse.ac.total_active_power": {"11e2"},
		"evse.ac.connected_phases":   {"2e0"},
		"evse.ac.current":            {"5e0"},
		"evse.energy.session":        {"18e5"},
	})
	for field, rows := range eastRows {
		for resource := range westRows[field] {
			if _, shared := rows[resource]; shared {
				t.Errorf("%s of both instances is on resource %s", field, resource)
			}
		}
	}
	for _, native := range []string{eastSKI, westSKI, "synthetic-east", "synthetic-west", "synthetic-vehicle"} {
		if strings.Contains(eastDocument+westDocument, native) {
			t.Errorf("a page holds native text %q", native)
		}
	}
}

func TestPeerPageHoldsNoValueWithoutAnAdmittedCharger(t *testing.T) {
	factory := portalFactory(t)
	before, page := portalPage(t, factory, portalEast)
	instance, session, runtime := startPortalPeer(t, factory, portalEast)
	ski := strings.Repeat("a", 40)
	none := map[string][]string{}
	requirePortalValues(t, "absent peer", portalRows(t, page, session), none)

	runtime.snapshot = remoteSnapshot(ski, "connecting", "unpaired", false)
	runtime.transportNotice(eebusfacade.RemoteTransportNotice{Kind: eebusfacade.RemoteTransportRemotesChanged})
	requirePortalValues(t, "unpaired peer", portalRows(t, page, session), none)

	runtime.sourceNotice(compositionNotice(ski, true, false))
	requirePortalValues(t, "peer without a charger", portalRows(t, page, session), none)

	runtime.sourceNotice(compositionNotice(ski, true, true))
	mixed := map[string][]string{
		"evse.ac.total_active_power":   {"37e2"},
		"evse.ac.connected_phases":     {"3e0"},
		"evse.ac.current":              {"16e0"},
		"evse.energy.session":          {"72e5"},
		"evse.vehicle.state_of_charge": {"55e-2"},
	}
	requirePortalValues(t, "charger beside heating, grid, inverter and battery", portalRows(t, page, session), mixed)

	begins, declared, reads := session.begins, len(session.committed), runtime.reads
	facts := readComposed(t, session)
	for range 3 {
		if document, _ := portalPage(t, factory, portalEast); document != before {
			t.Fatalf("the page depends on the peer: %s", document)
		}
	}
	after := readComposed(t, session)
	if session.begins != begins || len(session.committed) != declared || runtime.reads != reads ||
		!maps.EqualFunc(after.facts, facts.facts, slices.Equal[[]string]) || !slices.Equal(after.resources, facts.resources) {
		t.Fatalf("describing the page changed the instance: begins %d to %d, declarations %d to %d, native reads %d to %d",
			begins, session.begins, declared, len(session.committed), reads, runtime.reads)
	}

	runtime.sourceNotice(eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 4})
	requirePortalValues(t, "withdrawn peer", portalRows(t, page, session), none)
	instance.FenceWithdrawal()
	if document, _ := portalPage(t, factory, portalEast); document != before {
		t.Fatalf("the page changed on withdrawal: %s", document)
	}
}

// portalReads returns the available read capability of each resource. Each one
// states its declared service, resource, native binding and source on one cut,
// and no other charger capability is published.
func portalReads(t *testing.T, session semdriver.Session) map[semreg.ResourceID]semreg.CapabilityInstance {
	t.Helper()
	cut, err := session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	reads := map[semreg.ResourceID]semreg.CapabilityInstance{}
	for _, snapshot := range cut.Snapshots {
		services := map[semreg.ServiceInstanceID]semreg.ServiceInstance{}
		for _, service := range snapshot.Services {
			services[service.InstanceID] = service
		}
		current := map[semreg.ResourceID]bool{}
		for _, resource := range snapshot.Resources {
			current[resource.ResourceID] = resource.State == semreg.ResourceCurrent
		}
		for _, service := range snapshot.Services {
			if service.Definition.Pack == portalEVSEPack && service.Availability != semreg.AvailabilityWithdrawn &&
				!slices.ContainsFunc(snapshot.Capabilities, func(capability semreg.CapabilityInstance) bool {
					return capability.ServiceInstance == service.InstanceID && capability.Availability == semreg.AvailabilityAvailable
				}) {
				t.Fatalf("%s is available without its read", service.Definition.ID)
			}
		}
		for _, capability := range snapshot.Capabilities {
			if capability.Definition.Pack != portalEVSEPack || capability.Availability == semreg.AvailabilityWithdrawn {
				continue
			}
			service := services[capability.ServiceInstance]
			if service.Resource == nil || !current[*service.Resource] {
				t.Fatalf("%s is not on a current resource: %+v", capability.Definition.ID, service)
			}
			name, isRead := strings.CutPrefix(string(capability.Definition.ID), "evse.capability.read.")
			if !isRead || service.Definition != portalDefinition("evse.service."+name) {
				t.Fatalf("%s belongs to %s", capability.Definition.ID, service.Definition.ID)
			}
			if capability.Qualification != semreg.QualificationQualified || service.Qualification != semreg.QualificationQualified ||
				capability.Availability != semreg.AvailabilityAvailable || service.Availability != semreg.AvailabilityAvailable ||
				capability.BindingID != service.BindingID || capability.SourceEpochID != service.SourceEpochID || len(capability.Constraints) != 0 {
				t.Fatalf("read %+v does not follow service %+v", capability, service)
			}
			if other, taken := reads[*service.Resource]; taken {
				t.Fatalf("resource %s has reads %s and %s", *service.Resource, other.InstanceID, capability.InstanceID)
			}
			reads[*service.Resource] = capability
		}
	}
	return reads
}

// portalBoundRows keeps the page values whose field, service, capability, fact
// and current source meet on the resource of the value.
func portalBoundRows(t *testing.T, page portalManifest, session semdriver.Session) map[string]map[semreg.ResourceID]string {
	t.Helper()
	cut, err := session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	reads, values := portalReads(t, session), portalRows(t, page, session)
	rows := map[string]map[semreg.ResourceID]string{}
	for _, snapshot := range cut.Snapshots {
		for _, field := range page.Fields {
			for _, fact := range snapshot.Facts {
				if fact.Key.FactID != field.Ref.ID || len(fact.Key.Dimensions) != 1 || fact.Key.Dimensions[0].Value.Text == nil {
					continue
				}
				resource := semreg.ResourceID(*fact.Key.Dimensions[0].Value.Text)
				read, readable := reads[resource]
				if !readable || read.Definition != field.CapabilityRef {
					continue
				}
				if !slices.ContainsFunc(snapshot.Services, func(service semreg.ServiceInstance) bool {
					return service.InstanceID == read.ServiceInstance && service.Definition == field.ServiceRef && *service.Resource == resource
				}) {
					continue
				}
				for _, candidate := range fact.Candidates {
					if candidate.BindingID == nil || *candidate.BindingID != read.BindingID || !portalCurrentSource(snapshot, candidate) {
						continue
					}
					if rows[field.ID] == nil {
						rows[field.ID] = map[semreg.ResourceID]string{}
					}
					rows[field.ID][resource] = values[field.ID][resource]
				}
			}
		}
	}
	return rows
}

func portalCurrentSource(snapshot semreg.Snapshot, candidate semreg.FactCandidate) bool {
	return slices.ContainsFunc(snapshot.Bindings, func(binding semreg.NativeBinding) bool {
		return binding.BindingID == *candidate.BindingID && binding.State == semreg.BindingCurrent &&
			candidate.SourceEpochID != nil && binding.SourceEpochID == *candidate.SourceEpochID &&
			slices.ContainsFunc(snapshot.Sources, func(source semreg.SourceDescriptor) bool {
				return source.SourceID == binding.SourceID && source.SourceEpochID == binding.SourceEpochID && source.State == semreg.SourceCurrent
			})
	})
}

func portalReadNames(reads map[semreg.ResourceID]semreg.CapabilityInstance) []string {
	var names []string
	for _, read := range reads {
		names = append(names, strings.TrimPrefix(string(read.Definition.ID), "evse.capability.read."))
	}
	slices.Sort(names)
	return names
}

func requirePortalReads(t *testing.T, when string, session semdriver.Session, want ...string) map[semreg.ResourceID]semreg.CapabilityInstance {
	t.Helper()
	reads := portalReads(t, session)
	if got := portalReadNames(reads); !slices.Equal(got, want) {
		t.Fatalf("%s: read capabilities = %v, want %v", when, got, want)
	}
	return reads
}

// requireKeptReads fails when a read of before is gone from after or has another instance.
func requireKeptReads(t *testing.T, when string, before, after map[semreg.ResourceID]semreg.CapabilityInstance) {
	t.Helper()
	for resource, read := range before {
		if after[resource].InstanceID != read.InstanceID || after[resource].Revision != read.Revision {
			t.Errorf("%s: %s of a sibling changed from %s to %s", when, read.Definition.ID, read.InstanceID, after[resource].InstanceID)
		}
	}
}

func portalSubjects(reads map[semreg.ResourceID]semreg.CapabilityInstance, but map[semreg.ResourceID]semreg.CapabilityInstance) map[semreg.ResourceID]semreg.CapabilityInstance {
	own := maps.Clone(reads)
	maps.DeleteFunc(own, func(resource semreg.ResourceID, _ semreg.CapabilityInstance) bool {
		_, shared := but[resource]
		return shared
	})
	return own
}

func portalStop(ski string) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 4}
}

// Two instances and two peers of one instance publish their own reads. Every
// value of the page has the read service and capability its field names.
func TestPeerPageFieldsHaveReadsOnTheirOwnResources(t *testing.T) {
	factory := portalFactory(t)
	_, page := portalPage(t, factory, portalEast)
	_, east, eastRuntime := startPortalPeer(t, factory, portalEast)
	_, west, westRuntime := startPortalPeer(t, factory, portalWest)
	first, second, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	charger := []string{"connector", "evse", "phase", "session", "vehicle"}
	twice := []string{"connector", "connector", "evse", "evse", "phase", "phase", "session", "session", "vehicle", "vehicle"}

	westRuntime.sourceNotice(portalChargers(other, "synthetic-west", portalCharger("11e2", "5", "5e2", "2")))
	westReads := requirePortalReads(t, "other instance", west, charger...)
	eastRuntime.sourceNotice(portalChargers(first, "synthetic-first", portalCharger("37e2", "16", "2e3", "3"), portalCharger("23e2", "10", "1e3", "1")))
	firstReads := requirePortalReads(t, "one peer with two charging points", east, twice...)
	eastRuntime.sourceNotice(portalChargers(second, "synthetic-second", portalCharger("7e2", "3", "2e2", "2")))
	bothReads := portalReads(t, east)
	requireKeptReads(t, "second peer", firstReads, bothReads)
	secondReads := portalSubjects(bothReads, firstReads)
	if got := portalReadNames(secondReads); !slices.Equal(got, charger) {
		t.Fatalf("reads of the second peer = %v", got)
	}

	want := map[string][]string{
		"evse.ac.total_active_power": {"23e2", "37e2", "7e2"},
		"evse.ac.connected_phases":   {"1e0", "2e0", "3e0"},
		"evse.ac.current":            {"16e0", "1e1", "3e0"},
		"evse.energy.session":        {"36e5", "72e4", "72e5"},
	}
	requirePortalValues(t, "published", portalRows(t, page, east), want)
	requirePortalValues(t, "bound", portalBoundRows(t, page, east), want)
	for resource := range bothReads {
		if _, shared := westReads[resource]; shared {
			t.Errorf("both instances read resource %s", resource)
		}
	}

	reads := eastRuntime.reads
	eastRuntime.sourceNotice(portalStop(first))
	left := requirePortalReads(t, "first peer withdrawn", east, charger...)
	requireKeptReads(t, "first peer withdrawn", secondReads, left)
	requirePortalValues(t, "first peer withdrawn", portalBoundRows(t, page, east), map[string][]string{
		"evse.ac.total_active_power": {"7e2"}, "evse.ac.connected_phases": {"2e0"},
		"evse.ac.current": {"3e0"}, "evse.energy.session": {"72e4"},
	})

	// Another peer takes the place of the withdrawn one under the same device name.
	replacement := portalChargers(strings.Repeat("d", 40), "synthetic-first", portalCharger("5e2", "4", "1e2", "2"))
	eastRuntime.sourceNotice(replacement)
	replaced := portalReads(t, east)
	requireKeptReads(t, "peer replaced", secondReads, replaced)
	added := portalSubjects(replaced, secondReads)
	if got := portalReadNames(added); !slices.Equal(got, charger) {
		t.Fatalf("reads of the replacement = %v", got)
	}
	for resource, read := range added {
		if read.InstanceID == firstReads[resource].InstanceID {
			t.Errorf("%s of the replaced peer is available again as %s", read.Definition.ID, read.InstanceID)
		}
	}
	requirePortalValues(t, "peer replaced", portalBoundRows(t, page, east), map[string][]string{
		"evse.ac.total_active_power": {"5e2", "7e2"}, "evse.ac.connected_phases": {"2e0", "2e0"},
		"evse.ac.current": {"3e0", "4e0"}, "evse.energy.session": {"36e4", "72e4"},
	})
	requireKeptReads(t, "other instance", westReads, portalReads(t, west))
	if eastRuntime.reads != reads {
		t.Errorf("publishing reads made %d native reads", eastRuntime.reads-reads)
	}
}

// A resource without an admitted charger observation has no read. The station
// has none, and no relation from a station or a charging point is published.
func TestPeerPageStatesWhatHasNoRead(t *testing.T) {
	factory := portalFactory(t)
	_, page := portalPage(t, factory, portalEast)
	_, session, runtime := startPortalPeer(t, factory, portalEast)
	ski := strings.Repeat("a", 40)
	requirePortalReads(t, "absent peer", session)

	runtime.sourceNotice(compositionNotice(ski, true, false))
	requirePortalReads(t, "peer without a charger", session)
	runtime.sourceNotice(portalStop(ski))

	power := []composedReading{{entityType: "EVSE", field: "power", text: "37e2", unit: "W"}}
	unsupported := []composedReading{{entityType: "EVSE", field: "power", text: "not a number", unit: "W"}}
	charger := strings.Repeat("b", 40)
	runtime.sourceNotice(portalChargers(charger, "synthetic-charger", power, unsupported, nil))
	reads := requirePortalReads(t, "one of three charging points reports", session, "evse")
	requirePortalValues(t, "one of three charging points reports", portalBoundRows(t, page, session),
		map[string][]string{"evse.ac.total_active_power": {"37e2"}})

	full := portalCharger("37e2", "16", "2e3", "3")
	runtime.sourceNotice(portalChargers(charger, "synthetic-charger", power, full, nil))
	requireKeptReads(t, "sibling reports", reads, requirePortalReads(t, "sibling reports", session,
		"connector", "evse", "evse", "phase", "session", "vehicle"))
	runtime.sourceNotice(portalChargers(charger, "synthetic-charger", power, nil, nil))
	requireKeptReads(t, "sibling is silent", reads, requirePortalReads(t, "sibling is silent", session, "evse"))

	cut, err := session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[semreg.ResourceID]string{}
	points := 0
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			kinds[resource.ResourceID] = string(resource.Kind)
			if resource.Kind == "resource.evse" && resource.State == semreg.ResourceCurrent {
				points++
			}
		}
	}
	if points != 3 {
		t.Fatalf("charging points = %d, want the two without a reading too", points)
	}
	for _, snapshot := range cut.Snapshots {
		for _, relation := range snapshot.Relations {
			if from := kinds[relation.From]; from == "resource.charging_station" || from == "resource.evse" {
				t.Errorf("relation %s starts at %s", relation.Definition.ID, from)
			}
		}
		for _, service := range snapshot.Services {
			if service.Resource != nil && kinds[*service.Resource] == "resource.charging_station" {
				t.Errorf("the station has service %s", service.Definition.ID)
			}
		}
	}
}

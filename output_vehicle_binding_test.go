package eebusruntime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/base"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestOutputVehicleOrdinarySession(t *testing.T) {
	input := newVehicleCutInput()
	service, output := startVehicleOutput(t, input)
	input.settled(t)

	peer := newVehicleReader(t, service)
	discover := func() map[string][][]uint {
		t.Helper()
		return peer.discover(t)
	}
	bare := discover()
	if len(bare["EV"]) != 0 || len(bare["EVSE"]) != 2 ||
		len(bare["SubMeterElectricity"]) != 1 {
		t.Fatalf("bare cut entities: %v", bare)
	}
	input.advance(t, "competing")
	if got := discover()["EV"]; len(got) != 0 {
		t.Errorf("competing connector parents produced an EV: %v", got)
	}
	if line := vehicleResourceLine(output.Reason()); line.Grouping != "ambiguous" || line.Announced {
		t.Errorf("competing parent reason: %+v", line)
	}

	input.advance(t, "admitted")
	cut := discover()
	vehicles := cut["EV"]
	if len(vehicles) != 1 || len(vehicles[0]) != 2 ||
		!slices.Equal(vehicles[0][:1], bare["EVSE"][0]) ||
		!reflect.DeepEqual(cut["EVSE"], bare["EVSE"]) ||
		!reflect.DeepEqual(cut["SubMeterElectricity"], bare["SubMeterElectricity"]) {
		t.Fatalf("admitted cut entities: %v", cut)
	}
	address := vehicles[0]
	assertVehiclePeerValues(t, peer, address, 7)
	line := vehicleResourceLine(output.Reason())
	if !line.Announced || slices.Contains(line.Losses, "EV") ||
		!slices.Contains(line.Losses, "evse.vehicle.state_of_health") ||
		!slices.ContainsFunc(line.Losses, func(loss string) bool { return strings.Contains(loss, "typed EV identification") }) {
		t.Errorf("admitted EV losses: %+v", line)
	}

	input.advance(t, "partial")
	if got := discover()["EV"]; len(got) != 1 || !slices.Equal(got[0], address) {
		t.Fatalf("partial cut lost the EV: %v", got)
	}
	assertVehiclePeerValues(t, peer, address, 7)

	input.advance(t, "withdrawn")
	if got := discover(); !reflect.DeepEqual(got, bare) {
		t.Errorf("withdrawn cut entities: %v, want %v", got, bare)
	}
	if got := peer.evUseCases(t, nil); len(got) != 0 {
		t.Errorf("withdrawn actor still advertises %v", got)
	}
	if line := vehicleResourceLine(output.Reason()); !line.Withdrawn || line.Announced || !slices.Equal(line.Losses, []string{"withdrawn"}) {
		t.Errorf("withdrawal reason: %+v", line)
	}

	input.advance(t, "admitted")
	if got := discover()["EV"]; len(got) != 1 || !slices.Equal(got[0], address) {
		t.Fatalf("readmitted EV did not reuse its address: %v", got)
	}
	assertVehiclePeerValues(t, peer, address, 7)

	for _, step := range []semreg.Digest{"unknown-standard", "wrong-standard-namespace"} {
		t.Run(string(step), func(t *testing.T) {
			input.advance(t, step)
			assertVehicleCommissioning(t, peer, address, false)
			if line := vehicleResourceLine(output.Reason()); !slices.Contains(line.Losses, vehicleStandardElement) {
				t.Errorf("missing communication standard loss: %+v", line)
			}
			input.advance(t, "admitted")
			assertVehicleCommissioning(t, peer, address, true)
		})
	}

	input.advance(t, "updated")
	assertVehiclePeerValues(t, peer, address, 9)

	input.advance(t, "reparented")
	moved := discover()
	vehicles = moved["EV"]
	if len(vehicles) != 1 || len(vehicles[0]) != 3 || !slices.Equal(vehicles[0][1:], address) ||
		!slices.ContainsFunc(moved["EVSE"], func(parent []uint) bool { return slices.Equal(parent, vehicles[0][:2]) }) {
		t.Fatalf("EVSE reparent did not move the EV branch: %v", moved)
	}
	assertVehiclePeerValues(t, peer, vehicles[0], 9)
}

func TestOutputVehicleParentAdmissionLoss(t *testing.T) {
	input := newVehicleCutInput()
	service, output := startVehicleOutput(t, input)
	input.settled(t)
	peer := newVehicleReader(t, service)
	bare := peer.discover(t)
	input.advance(t, "admitted")
	vehicles := peer.discover(t)["EV"]
	if len(vehicles) != 1 {
		t.Fatalf("admitted EV entities: %v", vehicles)
	}
	address := vehicles[0]
	input.advance(t, "partial-missing-parent")
	if got := peer.discover(t)["EV"]; !reflect.DeepEqual(got, vehicles) || len(peer.evUseCases(t, address)) == 0 {
		t.Fatalf("partial parent omission lost the EV: %v", got)
	}
	for _, step := range []semreg.Digest{"missing-parent", "competing"} {
		t.Run(string(step), func(t *testing.T) {
			if got := peer.discover(t)["EV"]; !reflect.DeepEqual(got, vehicles) {
				t.Fatalf("readmitted EV entities: %v, want %v", got, vehicles)
			}
			input.advance(t, step)
			if got := peer.discover(t); !reflect.DeepEqual(got, bare) {
				t.Errorf("entities after EV parent admission loss: %v, want %v", got, bare)
			}
			if got := peer.evUseCases(t, nil); len(got) != 0 {
				t.Errorf("withdrawn EV still advertises %v", got)
			}
			reason := output.Reason()
			var withdrawn bool
			for _, line := range reason.Resources {
				if line.ResourceID == "vehicle" {
					withdrawn = withdrawn || line.Withdrawn
					if line.Announced {
						t.Errorf("withdrawn EV marked announced: %+v", line)
					}
				}
			}
			if !withdrawn || reason.Published != 3 {
				t.Errorf("EV withdrawal reason: %+v", reason)
			}
			input.advance(t, "admitted")
		})
	}
}

func newVehicleReader(t *testing.T, service *eebusservicebridge.Service) *vehicleReader {
	t.Helper()
	device := service.LocalDevice()
	peer := &vehicleReader{}
	peer.receiver = device.SetupRemoteDevice("synthetic-peer", nil)
	remote := device.RemoteDeviceForSki("synthetic-peer")
	peer.receive = func(request []byte) error {
		_, err := remote.HandleSpineMesssage(request)
		return err
	}
	peer.results = make(chan error, 4)
	peer.remote = remote
	installVehicleSender(peer, remote, remote.Sender())
	t.Cleanup(func() { device.RemoveRemoteDeviceConnection("synthetic-peer") })
	return peer
}

func assertVehiclePeerValues(t *testing.T, peer *vehicleReader, address []uint, currentA float64) {
	t.Helper()
	want := map[string][]uint{
		"evStateOfCharge":                          {1},
		"measurementOfElectricityDuringEvCharging": {1, 2},
		"evCommissioningAndConfiguration":          {1, 2, 3, 8},
	}
	if got := peer.evUseCases(t, address); !reflect.DeepEqual(got, want) {
		t.Fatalf("EV use cases %v, want %v", got, want)
	}
	discovery := peer.discovery(t)
	measurement := discovery.server(t, address, "Measurement")
	var measurements struct {
		MeasurementData []struct {
			ID    *uint `json:"measurementId"`
			Value *struct {
				Number *float64 `json:"number"`
				Scale  int      `json:"scale"`
			} `json:"value"`
		} `json:"measurementData"`
	}
	peer.read(t, measurement, "measurementListData", &measurements)
	if len(measurements.MeasurementData) != 5 {
		t.Fatalf("EV measurements: %+v", measurements)
	}
	for i, expected := range []float64{50, currentA, 8, 1500, 2000} {
		got := measurements.MeasurementData[i].Value
		if got == nil || got.Number == nil || *got.Number*math.Pow10(got.Scale) != expected {
			t.Errorf("EV measurement %d = %+v, want %v", i, got, expected)
		}
	}

	var descriptions struct {
		MeasurementDescriptionData []struct {
			ID    *uint  `json:"measurementId"`
			Scope string `json:"scopeType"`
			Unit  string `json:"unit"`
		} `json:"measurementDescriptionData"`
	}
	peer.read(t, measurement, "measurementDescriptionListData", &descriptions)
	wantScopes := []string{"stateOfCharge", "acCurrent", "acCurrent", "acPower", "charge"}
	wantUnits := []string{"pct", "A", "A", "W", "Wh"}
	if len(descriptions.MeasurementDescriptionData) != len(wantScopes) {
		t.Fatalf("EV measurement descriptions: %+v", descriptions)
	}
	for i, row := range descriptions.MeasurementDescriptionData {
		reading := measurements.MeasurementData[i]
		if row.ID == nil || reading.ID == nil || *row.ID != *reading.ID ||
			row.Scope != wantScopes[i] || row.Unit != wantUnits[i] {
			t.Errorf("EV measurement %d description: %+v", i, row)
		}
	}

	assertVehicleCommissioning(t, peer, address, true)
}

const vehicleStandardElement = "evse.session.communication_standard"

func assertVehicleCommissioning(t *testing.T, peer *vehicleReader, address []uint, standardKnown bool) {
	t.Helper()
	config := peer.discovery(t).server(t, address, "DeviceConfiguration")
	var commissioning struct {
		DeviceConfigurationKeyValueData []struct {
			Value *struct {
				String  *string `json:"string"`
				Boolean *bool   `json:"boolean"`
			} `json:"value"`
		} `json:"deviceConfigurationKeyValueData"`
	}
	peer.read(t, config, "deviceConfigurationKeyValueListData", &commissioning)
	if len(commissioning.DeviceConfigurationKeyValueData) != 2 {
		t.Fatalf("EV commissioning: %+v", commissioning)
	}
	standard := commissioning.DeviceConfigurationKeyValueData[0].Value
	asymmetry := commissioning.DeviceConfigurationKeyValueData[1].Value
	if standardKnown {
		if standard == nil || standard.String == nil || *standard.String != "iec61851" {
			t.Errorf("EV communication standard: got %+v, want iec61851", standard)
		}
	} else if standard != nil {
		t.Errorf("EV communication standard: got %+v, want unknown", standard)
	}
	if asymmetry == nil || asymmetry.Boolean == nil || *asymmetry.Boolean {
		t.Errorf("EV commissioning values: %+v", commissioning)
	}
}

func startVehicleOutput(t *testing.T, input *vehicleCutInput) (*eebusservicebridge.Service, *base.Output) {
	t.Helper()
	address := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, 1}), 4951)
	raw, err := json.Marshal(eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "fixture-vehicle",
		ListenAddress: address, PairingPolicy: eebusruntime.PairingPolicyClosed,
	})
	if err != nil {
		t.Fatal(err)
	}
	factory := driver.NewFactory()
	plans, err := factory.Plan(semdriver.Config{Instance: "test.vehicle", Enabled: true, Options: raw})
	if err != nil || len(plans) != 1 {
		t.Fatalf("factory plan %v, %v", plans, err)
	}
	instance, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-vehicle", ListenAddress: address, ListenPort: int(address.Port()),
	}, strings.Repeat("01", 16))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	backend := eebusfacade.NewOutputServiceBackend(service)
	t.Cleanup(func() { _ = backend.Close() })
	node, err := eebusfacade.OpenOutputNode(backend)
	if err != nil {
		t.Fatal(err)
	}
	vehicleFixtureField(instance, "runtime").Set(reflect.ValueOf(&vehicleOfflineRuntime{node: node}))
	session := &vehicleSession{
		PairingSessionSurface: eebusservicebridge.NewPairingSessionSurface(vehicleNative{}).WithInput(input),
		ops:                   input.ops,
	}
	if err := instance.Start(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Stop(context.Background()) })
	output, _ := vehicleFixtureField(instance, "output").Interface().(*base.Output)
	if output == nil {
		t.Fatal("factory Start did not attach the output feed")
	}
	return service, output
}

func vehicleFixtureField(pointer any, name string) reflect.Value {
	field := reflect.ValueOf(pointer).Elem().FieldByName(name)
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

type vehicleOutputNode = eebusfacade.OutputNode

type vehicleOfflineRuntime struct {
	eebusruntime.Runtime
	node *eebusfacade.OutputNode
}

func (*vehicleOfflineRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

func (r *vehicleOfflineRuntime) OutputNode() (*vehicleOutputNode, error) { return r.node, nil }
func (*vehicleOfflineRuntime) Start(context.Context) error               { return nil }
func (*vehicleOfflineRuntime) Shutdown() error                           { return nil }

type vehicleSession struct {
	eebusservicebridge.PairingSessionSurface
	ops semdriver.ScopedOperations
}

func (s *vehicleSession) ScopedOperations() semdriver.ScopedOperations { return s.ops }
func (*vehicleSession) Publisher() semdriver.Publisher                 { return nil }
func (*vehicleSession) Calendar() semdriver.Calendar                   { return nil }
func (*vehicleSession) Prepare(func(*semreg.PublicationBatch)) (semreg.PublicationBatch, error) {
	return semreg.PublicationBatch{}, nil
}
func (*vehicleSession) RegisterExecutor(semdriver.SettingRoute, semdriver.Executor) (func(), error) {
	return nil, nil
}

type vehicleNative struct{ semdriver.NativeRegistry }

func (vehicleNative) Root() semdriver.NodeRef {
	return semdriver.NodeRef{Bridge: "bridge.eebus", ID: "installations/test/instances/eebus-inbound/test.vehicle"}
}
func (vehicleNative) Method(semdriver.NodeRef, semdriver.MethodSpec, semdriver.NativeMethod) error {
	return nil
}
func (vehicleNative) ReadMember(semdriver.NodeRef, semdriver.MemberSpec, semdriver.NativeReader) error {
	return nil
}
func (vehicleNative) View(semdriver.ViewSpec) error { return nil }

type vehicleCut = semdriver.SemanticCut

type vehicleCutInput struct {
	ops         semdriver.ScopedOperations
	snapshots   map[semreg.Digest][]semreg.Snapshot
	pages       map[semreg.Digest]graph.LensResult
	energyPages map[semreg.Digest]graph.LensResult
	next        chan semdriver.SemanticCut
	resume      chan struct{}
}

func newVehicleCutInput() *vehicleCutInput {
	resource := func(id, kind string) graph.LensResource {
		return graph.LensResource{AssetID: semreg.AssetID("asset-" + id), Resource: semreg.Resource{
			ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind), State: semreg.ResourceCurrent,
		}}
	}
	relation := func(id, from, to string) graph.LensRelation {
		return graph.LensRelation{Definition: semreg.DefinitionRef{ID: semreg.DefinitionID(id)},
			From: semreg.ResourceID(from), To: semreg.ResourceID(to), State: semreg.LinkQualified,
			Coherence: graph.CoherenceCoherent, InPlane: true}
	}
	root := []graph.LensResource{resource("bay-a", "resource.evse"), resource("bay-b", "resource.evse"), resource("meter", "resource.meter")}
	phase := func(id, connector, letter string) graph.LensResource {
		row := resource(id, "resource.phase")
		slot := connector + "/phase/" + letter
		row.Resource.Anchor.Slot = &slot
		return row
	}
	withVehicle := append(slices.Clone(root), resource("connector-a", "resource.connector"),
		resource("vehicle", "resource.vehicle"), resource("unattached", "resource.vehicle"),
		resource("session-a", "resource.charging_session"), resource("connector-idle", "resource.connector"),
		resource("session-idle", "resource.charging_session"),
		phase("phase-1", "connector-a", "a"), phase("phase-2", "connector-a", "b"),
		phase("phase-idle", "connector-idle", "a"))
	links := []graph.LensRelation{
		relation("evse.relation.evse_connector", "bay-a", "connector-a"),
		relation("evse.relation.connector_vehicle", "connector-a", "vehicle"),
		relation("contains", "bay-b", "vehicle"),
		relation("evse.relation.connector_session", "connector-a", "session-a"),
		relation("evse.relation.evse_connector", "bay-a", "connector-idle"),
		relation("evse.relation.connector_session", "connector-idle", "session-idle"),
		relation("evse.relation.connector_phase", "connector-a", "phase-1"),
		relation("evse.relation.connector_phase", "connector-a", "phase-2"),
		relation("evse.relation.connector_phase", "connector-idle", "phase-idle"),
	}
	links[2].CoreType = graph.CoreContains
	missingParent := slices.Delete(slices.Clone(links), 1, 2)
	unqualified := relation("evse.relation.connector_session", "connector-a", "session-idle")
	unqualified.InPlane = false
	links = append(links, unqualified)
	competingResources := append(slices.Clone(withVehicle), resource("connector-b", "resource.connector"))
	competing := append(slices.Clone(links),
		relation("evse.relation.evse_connector", "bay-b", "connector-b"),
		relation("evse.relation.connector_vehicle", "connector-b", "vehicle"),
	)
	facts := []graph.LensFact{
		vehicleQuantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"),
		vehicleQuantity("evse.ac.connected_phases", "", "2", 0, "unit.one"),
		subjectFact("phase-1", vehicleQuantity("evse.ac.current", "phase-1", "7", 0, "unit.ampere")),
		subjectFact("phase-2", vehicleQuantity("evse.ac.current", "phase-2", "8", 0, "unit.ampere")),
		subjectFact("phase-1", vehicleQuantity("evse.ac.active_power", "phase-1", "15", 2, "unit.watt")),
		subjectFact("phase-idle", vehicleQuantity("evse.ac.current", "phase-idle", "99", 0, "unit.ampere")),
		subjectFact("session-a", vehicleQuantity("evse.energy.session", "", "72", 5, "unit.joule")),
		vehicleStandardFact(vehicleStandardElement, true),
		subjectFact("session-a", vehicleFact("evse.session.asymmetric_charging", "",
			&semreg.Value{Kind: semreg.ValueBoolean, Boolean: new(bool)})),
		subjectFact("session-idle", vehicleStandardFact(vehicleStandardElement, false)),
	}
	unpromoted := vehicleQuantity("evse.vehicle.state_of_health", "", "9", -1, "unit.ratio")
	unpromoted.Candidates[0].Quality.Promotion = ""
	otherSOC := vehicleQuantity("evse.vehicle.state_of_charge", "", "8", -1, "unit.ratio")
	otherSOC.Subject = "unattached"
	facts = append(facts, unpromoted, otherSOC)
	movedResources := append(slices.Clone(root), resource("station", "resource.charging_station"))
	movedLink := relation("contains", "station", "bay-a")
	movedLink.CoreType = graph.CoreContains
	input := &vehicleCutInput{
		pages: map[semreg.Digest]graph.LensResult{}, energyPages: map[semreg.Digest]graph.LensResult{},
		next: make(chan semdriver.SemanticCut, 1), resume: make(chan struct{}),
	}
	for _, step := range []struct {
		id        semreg.Digest
		resources []graph.LensResource
		relations []graph.LensRelation
		facts     []graph.LensFact
	}{
		{"bare", root, nil, nil},
		{"competing", competingResources, competing, facts},
		{"admitted", withVehicle, links, facts},
		{"partial", root, nil, nil},
		{"missing-parent", withVehicle, missingParent, facts},
		{"partial-missing-parent", withVehicle, missingParent, nil},
		{"withdrawn", root, nil, nil},
		{"unknown-standard", withVehicle, links, []graph.LensFact{vehicleStandardFact(vehicleStandardElement, false)}},
		{"wrong-standard-namespace", withVehicle, links, []graph.LensFact{vehicleStandardFact("evse.vehicle.sleep", true)}},
		{"updated", withVehicle, links, []graph.LensFact{
			subjectFact("phase-1", vehicleQuantity("evse.ac.current", "phase-1", "9", 0, "unit.ampere")),
		}},
		{"reparented", movedResources, []graph.LensRelation{movedLink}, nil},
	} {
		ref := graph.CutRef{CutID: step.id, Completeness: graph.CutComplete}
		switch step.id {
		case "partial", "partial-missing-parent", "unknown-standard", "wrong-standard-namespace", "updated", "reparented":
			ref.Completeness = graph.CutPartial
		}
		if step.id == "reparented" {
			ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-vehicle"}}
		}
		page := graph.LensResult{Cut: ref}
		energy := graph.LensResult{Cut: ref, Resources: step.resources}
		for _, resource := range step.resources {
			if resource.Resource.Kind != "resource.charging_session" && resource.Resource.Kind != "resource.phase" {
				page.Resources = append(page.Resources, resource)
			}
		}
		for _, relation := range step.relations {
			if relation.Definition.ID == "evse.relation.connector_session" || relation.Definition.ID == "evse.relation.connector_phase" {
				energy.Relations = append(energy.Relations, relation)
			} else {
				page.Relations = append(page.Relations, relation)
			}
		}
		for _, fact := range step.facts {
			if strings.HasPrefix(string(fact.Subject), "session-") || strings.HasPrefix(string(fact.Subject), "phase-") {
				energy.Facts = append(energy.Facts, fact)
			} else {
				page.Facts = append(page.Facts, fact)
			}
		}
		input.pages[step.id], input.energyPages[step.id] = page, energy
	}
	return input
}

func vehicleStandardFact(namespace semreg.DefinitionID, known bool) graph.LensFact {
	return subjectFact("session-a", vehicleFact(vehicleStandardElement, "", &semreg.Value{Kind: semreg.ValueSymbol,
		Symbol: &semreg.Symbol{Namespace: namespace, Token: "iec_61851", Known: known}}))
}

func subjectFact(subject semreg.ResourceID, fact graph.LensFact) graph.LensFact {
	fact.Subject = subject
	return fact
}

func vehicleQuantity(element, phase, coefficient string, exponent int32, unit semreg.DefinitionID) graph.LensFact {
	value := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit,
	}}
	return vehicleFact(element, phase, &value)
}

func vehicleFact(element, phase string, value *semreg.Value) graph.LensFact {
	id := semreg.DefinitionID(element)
	fact := graph.LensFact{Subject: "vehicle", Definition: semreg.DefinitionRef{ID: id}, Key: semreg.FactKey{FactID: id}}
	if phase != "" {
		fact.Key.Dimensions = []semreg.Dimension{{ID: "evse.dimension.phase", Value: semreg.Value{Kind: semreg.ValueText, Text: &phase}}}
	}
	fact.Candidates = []semreg.FactCandidate{{Value: value, Quality: semreg.Quality{
		Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted,
		Availability: semreg.AvailabilityAvailable, Validity: semreg.ValidityGood, Freshness: semreg.FreshnessFresh,
	}}}
	return fact
}

func (i *vehicleCutInput) settled(t *testing.T) {
	t.Helper()
	select {
	case <-i.resume:
	case <-time.After(5 * time.Second):
		t.Fatal("output did not settle the committed cut")
	}
}
func (i *vehicleCutInput) advance(t *testing.T, name semreg.Digest) {
	t.Helper()
	i.next <- semdriver.SemanticCut{Ref: i.pages[name].Cut, Snapshots: i.snapshots[name]}
	i.settled(t)
}
func (i *vehicleCutInput) Capture(context.Context, semdriver.Filter) (vehicleCut, error) {
	return semdriver.SemanticCut{Ref: i.pages["bare"].Cut}, nil
}
func (i *vehicleCutInput) Resume(ctx context.Context, _ semdriver.Cursor, _ semdriver.Filter) (semdriver.Changes, error) {
	select {
	case i.resume <- struct{}{}:
	case <-ctx.Done():
		return semdriver.Changes{}, ctx.Err()
	}
	select {
	case cut := <-i.next:
		return semdriver.Changes{Commits: []semdriver.SemanticCut{cut}}, nil
	case <-ctx.Done():
		return semdriver.Changes{}, ctx.Err()
	}
}
func (i *vehicleCutInput) RetrieveLens(_ context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	if request.Lens == "lens.installation_hierarchy" {
		return i.pages[ref.CutID], nil
	}
	if request.Lens == "lens.energy_flow" && request.Entry.Resource == "bay-a" {
		return i.energyPages[ref.CutID], nil
	}
	return graph.LensResult{Cut: ref}, nil
}
func (*vehicleCutInput) SumMembers(context.Context, graph.CutRef, graph.LensRequest, semreg.DefinitionRef, semreg.ResourceID) (graph.MemberSum, error) {
	return graph.MemberSum{Withheld: true}, nil
}

func vehicleResourceLine(reason base.Reason) base.ResourceLine {
	for _, line := range reason.Resources {
		if line.ResourceID == "vehicle" {
			return line
		}
	}
	return base.ResourceLine{}
}

type vehicleWireAddress struct {
	Device  string `json:"device,omitempty"`
	Entity  []uint `json:"entity"`
	Feature uint   `json:"feature"`
}

func vehicleNodeManagement() vehicleWireAddress {
	return vehicleWireAddress{Entity: []uint{0}}
}

type vehicleReader struct {
	receiver   interface{ HandleShipPayloadMessage([]byte) }
	receive    func([]byte) error
	counter    uint64
	reply      []byte
	err        error
	waitResult bool
	results    chan error
	remote     any
}

// vehicleSenderPort lets the read recorder forward the rest of the remote
// sender's methods to the stack, with the wire types inferred from that sender.
type vehicleSenderPort[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram any] interface {
	Reply(*Header, *Address, Command) error
	ResultError(*Header, *Address, *Result) error
	ResultSuccess(*Header, *Address) error
	ProcessResponseForMsgCounterReference(*Counter)
	Request(Classifier, *Address, *Address, bool, []Command) (*Counter, error)
	Subscribe(*Address, *Address, Feature) (*Counter, error)
	Unsubscribe(*Address, *Address) (*Counter, error)
	Bind(*Address, *Address, Feature) (*Counter, error)
	Unbind(*Address, *Address) (*Counter, error)
	Notify(*Address, *Address, Command) (*Counter, error)
	Write(*Address, *Address, Command) (*Counter, error)
	DatagramForMsgCounter(Counter) (Datagram, error)
}

type vehicleReadSender[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram any] struct {
	vehicleSenderPort[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram]
	peer *vehicleReader
}

func (s *vehicleReadSender[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram]) Reply(_ *Header, _ *Address, command Command) error {
	s.peer.reply, s.peer.err = json.Marshal(command)
	return s.peer.err
}

func (s *vehicleReadSender[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram]) ResultError(_ *Header, _ *Address, result *Result) error {
	failure := fmt.Errorf("peer rejected: %+v", result)
	if s.peer.waitResult {
		s.peer.results <- failure
	} else {
		s.peer.err = failure
	}
	return nil
}

func (s *vehicleReadSender[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram]) ResultSuccess(_ *Header, _ *Address) error {
	if s.peer.waitResult {
		s.peer.results <- nil
	}
	return nil
}

func installVehicleSender[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram any](
	peer *vehicleReader, remote any, sender vehicleSenderPort[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram],
) {
	recorder := &vehicleReadSender[Header, Address, Command, Result, Classifier, Counter, Feature, Datagram]{
		vehicleSenderPort: sender,
		peer:              peer,
	}
	vehicleFixtureField(remote, "sender").Set(reflect.ValueOf(recorder))
}

func (p *vehicleReader) read(t *testing.T, destination vehicleWireAddress, function string, result any) {
	t.Helper()
	p.counter++
	source := vehicleNodeManagement()
	source.Device = "synthetic-peer"
	request, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": map[string]any{
			"addressSource": source, "addressDestination": destination,
			"msgCounter": p.counter, "cmdClassifier": "read",
		},
		"payload": map[string]any{"cmd": []map[string]any{{function: struct{}{}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p.reply, p.err = nil, nil
	p.receiver.HandleShipPayloadMessage(request)
	if p.err != nil {
		t.Fatalf("peer read of %s: %v", function, p.err)
	}
	if p.reply == nil {
		t.Fatalf("peer read of %s produced no reply", function)
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(p.reply, &reply); err != nil {
		t.Fatalf("decode %s command: %v", function, err)
	}
	if err := json.Unmarshal(reply[function], result); err != nil {
		t.Fatalf("decode %s reply: %v", function, err)
	}
}

type vehicleDiscovery struct {
	EntityInformation []struct {
		Description struct {
			Type    string `json:"entityType"`
			Address struct {
				Entity []uint `json:"entity"`
			} `json:"entityAddress"`
		} `json:"description"`
	} `json:"entityInformation"`
	FeatureInformation []struct {
		Description struct {
			Type    string             `json:"featureType"`
			Role    string             `json:"role"`
			Address vehicleWireAddress `json:"featureAddress"`
		} `json:"description"`
	} `json:"featureInformation"`
}

func (p *vehicleReader) discovery(t *testing.T) vehicleDiscovery {
	t.Helper()
	var discovery vehicleDiscovery
	p.read(t, vehicleNodeManagement(), "nodeManagementDetailedDiscoveryData", &discovery)
	return discovery
}

func (p *vehicleReader) discover(t *testing.T) map[string][][]uint {
	t.Helper()
	entities := map[string][][]uint{}
	for _, row := range p.discovery(t).EntityInformation {
		desc := row.Description
		entities[desc.Type] = append(entities[desc.Type], desc.Address.Entity)
	}
	return entities
}

func (p *vehicleReader) evUseCases(t *testing.T, address []uint) map[string][]uint {
	t.Helper()
	var data struct {
		UseCaseInformation []struct {
			Actor   string              `json:"actor"`
			Address *vehicleWireAddress `json:"address"`
			Support []struct {
				Name      string `json:"useCaseName"`
				Available bool   `json:"useCaseAvailable"`
				Scenarios []uint `json:"scenarioSupport"`
			} `json:"useCaseSupport"`
		} `json:"useCaseInformation"`
	}
	p.read(t, vehicleNodeManagement(), "nodeManagementUseCaseData", &data)
	cases := map[string][]uint{}
	for _, row := range data.UseCaseInformation {
		if row.Actor != "EV" {
			continue
		}
		if row.Address == nil || !slices.Equal(row.Address.Entity, address) {
			t.Fatalf("EV use case found at %v, want %v", row.Address, address)
		}
		for _, supported := range row.Support {
			if supported.Available {
				cases[supported.Name] = supported.Scenarios
			}
		}
	}
	return cases
}

func (discovery vehicleDiscovery) server(t *testing.T, address []uint, kind string) vehicleWireAddress {
	t.Helper()
	for _, row := range discovery.FeatureInformation {
		desc := row.Description
		if desc.Type == kind && desc.Role == "server" && slices.Equal(desc.Address.Entity, address) {
			return desc.Address
		}
	}
	t.Fatalf("no %s server on EV %v", kind, address)
	return vehicleWireAddress{}
}

type vehicleOwnerRecorder struct {
	semdriver.ScopedOperations
	requests chan semdriver.OperationRequest
}

func (r *vehicleOwnerRecorder) Invoke(_ context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	r.requests <- request
	return semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}, nil
}

func (p *vehicleReader) installSettingClient(t *testing.T, actor string, kinds []string) []vehicleWireAddress {
	t.Helper()
	method := reflect.ValueOf(p.remote).MethodByName("AddEntityAndFeatures")
	arg := reflect.New(method.Type().In(1).Elem())
	var addresses []vehicleWireAddress
	var features []map[string]any
	for index, kind := range kinds {
		address := vehicleWireAddress{Device: "synthetic-peer", Entity: []uint{1}, Feature: uint(index + 1)}
		addresses = append(addresses, address)
		features = append(features, map[string]any{"description": map[string]any{
			"featureAddress": address, "featureType": kind, "role": "client",
		}})
	}
	data, err := json.Marshal(map[string]any{
		"deviceInformation": map[string]any{"description": map[string]any{"deviceAddress": map[string]any{"device": "synthetic-peer"}}},
		"entityInformation": []any{map[string]any{"description": map[string]any{
			"entityAddress": map[string]any{"entity": []uint{1}}, "entityType": actor,
		}}},
		"featureInformation": features,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, arg.Interface()); err != nil {
		t.Fatal(err)
	}
	out := method.Call([]reflect.Value{reflect.ValueOf(false), arg})
	if !out[1].IsNil() {
		t.Fatalf("installing synthetic client: %v", out[1].Interface())
	}
	return addresses
}

func (p *vehicleReader) sendSetting(t *testing.T, source, dest vehicleWireAddress, classifier, function string, data any, accepted bool, filter ...json.RawMessage) {
	t.Helper()
	request := p.settingRequest(t, source, dest, classifier, function, data, filter...)
	p.waitResult = true
	defer func() { p.waitResult = false }()
	p.receiver.HandleShipPayloadMessage(request)
	p.checkSettingResult(t, classifier, function, accepted)
}

func (p *vehicleReader) settingRequest(t *testing.T, source, dest vehicleWireAddress, classifier, function string, data any, filter ...json.RawMessage) []byte {
	t.Helper()
	p.counter++
	command := map[string]any{function: data}
	if len(filter) != 0 && len(filter[0]) != 0 {
		command["filter"] = filter[0]
	}
	request, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": map[string]any{
			"addressSource": source, "addressDestination": dest,
			"msgCounter": p.counter, "cmdClassifier": classifier, "ackRequest": true,
		},
		"payload": map[string]any{"cmd": []map[string]any{command}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func (p *vehicleReader) checkSettingResult(t *testing.T, classifier, function string, accepted bool) {
	t.Helper()
	select {
	case err := <-p.results:
		if (err == nil) != accepted {
			t.Fatalf("peer %s for %s accepted=%v, got %v", classifier, function, accepted, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("peer %s for %s produced no result", classifier, function)
	}
}

type vehicleTestFact struct {
	Element, Subject string
	Value            semreg.Value
	Dimensions       map[string]semreg.Value
}

type vehicleTestRead struct {
	Function, Path string
	Value          any
}

type vehicleTestWrite struct {
	Function, Operation, Resource string
	Payload, Filter               json.RawMessage
	Arguments                     []semreg.TypedField
	Accept                        bool
}

func TestOutputVehicleOrdinarySessionOwners(t *testing.T) {
	var fixture struct {
		Facts, UpdatedFacts        []vehicleTestFact
		InitialReads, UpdatedReads []vehicleTestRead
		Writes                     []vehicleTestWrite
	}
	raw, err := os.ReadFile("driver/output/ev/testdata/ordinary_session.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}

	input := newVehicleCutInput()
	owner := &vehicleOwnerRecorder{requests: make(chan semdriver.OperationRequest, 8)}
	input.ops = owner
	var snapshots, readOnly []semreg.Snapshot
	for resource, capabilities := range map[string][]string{
		"vehicle": {"read.vehicle_power_curve", "read.vehicle_charging_demand", "read.vehicle_charging_plan",
			"read.vehicle_tariff_description", "read.vehicle_incentives",
			"change_vehicle_power_curve", "change_vehicle_incentives", "change_vehicle_tariff_description"},
		"phase-1": {"set_allocated_current_phase", "set_recommended_current_phase"},
		"phase-2": {"set_allocated_current_phase"},
	} {
		id := semreg.ResourceID(resource)
		service := semreg.ServiceInstanceID("service-" + resource)
		asset := semreg.AssetID("asset-" + resource)
		kind := semreg.DefinitionID("resource.phase")
		if resource == "vehicle" {
			kind = "resource.vehicle"
		}
		snapshot := semreg.Snapshot{AssetID: asset, Resources: []semreg.Resource{{ResourceID: id, State: semreg.ResourceCurrent, Kind: kind}},
			Services: []semreg.ServiceInstance{{InstanceID: service, Resource: &id, Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable}}}
		onlyReads := snapshot
		for _, capability := range capabilities {
			instance := semreg.CapabilityInstance{
				AssetID: asset, ServiceInstance: service, BindingID: semreg.NativeBindingID("binding-" + resource),
				InstanceID: semreg.CapabilityInstanceID(resource + "-" + capability),
				Definition: vehicleDefinition("capability." + capability), Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			}
			snapshot.Capabilities = append(snapshot.Capabilities, instance)
			if strings.HasPrefix(capability, "read.") {
				onlyReads.Capabilities = append(onlyReads.Capabilities, instance)
			}
		}
		snapshots, readOnly = append(snapshots, snapshot), append(readOnly, onlyReads)
	}
	input.snapshots = map[semreg.Digest][]semreg.Snapshot{
		"admitted": snapshots, "tariff-delete-readback": snapshots, "owner-readback": snapshots, "read-only": readOnly,
	}
	deleteFacts := slices.Clone(fixture.Facts)
	for i, fact := range deleteFacts {
		if fact.Element == "evse.coordination.tariff.values_present" &&
			fact.Dimensions["coordination_tariff"].Quantity.Number == (semreg.Decimal{Coefficient: "1"}) {
			absent := false
			deleteFacts[i].Value.Boolean = &absent
		}
	}
	for _, cut := range []struct {
		name  semreg.Digest
		facts []vehicleTestFact
	}{
		{"admitted", fixture.Facts}, {"tariff-delete-readback", deleteFacts}, {"owner-readback", fixture.UpdatedFacts},
		{"read-only", nil}, {"partial-owner-gap", nil},
	} {
		page, energy := input.pages["admitted"], input.energyPages["admitted"]
		if cut.name != "admitted" {
			page.Cut = graph.CutRef{CutID: cut.name, Completeness: graph.CutPartial}
			energy.Cut = page.Cut
			page.Facts, energy.Facts = nil, nil
		}
		if cut.name == "partial-owner-gap" {
			energy.Resources = nil
			for _, resource := range input.energyPages["admitted"].Resources {
				if resource.Resource.ResourceID != "phase-1" {
					energy.Resources = append(energy.Resources, resource)
				}
			}
		}
		for _, row := range cut.facts {
			fact := vehicleFact(row.Element, "", &row.Value)
			fact.Subject = semreg.ResourceID(row.Subject)
			fact.Definition = vehicleDefinition(strings.TrimPrefix(row.Element, "evse."))
			fact.Key.PackID, fact.Key.PackVersion = fact.Definition.Pack.ID, fact.Definition.Pack.Version
			var dimensions []string
			for dimension := range row.Dimensions {
				dimensions = append(dimensions, dimension)
			}
			slices.Sort(dimensions)
			for _, dimension := range dimensions {
				fact.Key.Dimensions = append(fact.Key.Dimensions, semreg.Dimension{
					ID: semreg.DefinitionID("evse.dimension." + dimension), Value: row.Dimensions[dimension],
				})
			}
			if row.Subject == "vehicle" {
				page.Facts = append(page.Facts, fact)
			} else {
				energy.Facts = append(energy.Facts, fact)
			}
		}
		input.pages[cut.name], input.energyPages[cut.name] = page, energy
	}
	service, _ := startVehicleOutput(t, input)
	input.settled(t)
	input.advance(t, "admitted")
	peer := newVehicleReader(t, service)
	vehicles := peer.discover(t)["EV"]
	if len(vehicles) != 1 {
		t.Fatalf("vehicle entities: %v", vehicles)
	}
	discovered := peer.evUseCases(t, vehicles[0])
	for _, name := range []string{
		"overloadProtectionByEvChargingCurrentCurtailment",
		"optimizationOfSelfConsumptionDuringEvCharging",
		"coordinatedEvCharging",
	} {
		if scenarios, announced := discovered[name]; announced {
			t.Errorf("%s advertises %v with mandatory scenarios missing", name, scenarios)
		}
	}
	discovery := peer.discovery(t)
	kinds := []string{"LoadControl", "TimeSeries", "IncentiveTable"}
	sources := peer.installSettingClient(t, "CEM", kinds)
	clients, servers := map[string]vehicleWireAddress{}, map[string]vehicleWireAddress{}
	for i, kind := range kinds {
		destination := discovery.server(t, vehicles[0], kind)
		clients[kind], servers[kind] = sources[i], destination
		management := vehicleNodeManagement()
		management.Device = sources[i].Device
		peer.sendSetting(t, management, vehicleNodeManagement(), "call", "nodeManagementBindingRequestCall", map[string]any{
			"bindingRequest": map[string]any{"clientAddress": sources[i], "serverAddress": destination, "serverFeatureType": kind},
		}, true)
	}

	checkVehicleReads(t, peer, servers, fixture.InitialReads)
	tariffServer := servers["IncentiveTable"]
	before := readVehicleTariffs(t, peer, tariffServer)
	t.Run("refuse nested tariff delete before dispatch", func(t *testing.T) {
		const function = "incentiveTableData"
		filter := json.RawMessage(`[{"cmdControl":{"delete":{}},"incentiveTableDataSelectors":{"tariff":{"tariffId":2,"tierId":3}}}]`)
		request := peer.settingRequest(t, clients["IncentiveTable"], tariffServer, "write", function,
			json.RawMessage(`{"incentiveTable":[]}`), filter)
		peer.waitResult = true
		err := peer.receive(request)
		if err == nil {
			defer func() { peer.waitResult = false }()
			peer.checkSettingResult(t, "write", function, false)
			t.Fatal("nested tariff selector reached command dispatch")
		}
		peer.waitResult = false
		if !strings.Contains(err.Error(), "incentive table delete selector") {
			t.Fatalf("nested tariff selector returned %v", err)
		}
		select {
		case call := <-owner.requests:
			t.Fatalf("refused tariff selector invoked owner: %+v", call)
		default:
		}
		if got := readVehicleTariffs(t, peer, tariffServer); !reflect.DeepEqual(got, before) {
			t.Fatalf("refused tariff selector changed readback: got %+v, want %+v", got, before)
		}
	})
	for _, write := range append(curveSiblingWrites(t, fixture.Writes), fixture.Writes...) {
		kind := vehicleFunctionFeature[write.Function]
		peer.sendSetting(t, clients[kind], servers[kind], "write", write.Function, write.Payload, write.Accept, write.Filter)
		select {
		case request := <-owner.requests:
			if !write.Accept || request.Operation != vehicleDefinition("operation."+write.Operation) ||
				request.AssetID != semreg.AssetID("asset-"+write.Resource) || request.BindingID != semreg.NativeBindingID("binding-"+write.Resource) ||
				request.CapabilityInstanceID != semreg.CapabilityInstanceID(write.Resource+"-"+write.Operation) || !reflect.DeepEqual(request.Arguments, write.Arguments) {
				t.Fatalf("request for %s: %+v, expected %+v", write.Function, request, write)
			}
		default:
			if write.Accept {
				t.Fatalf("%s accepted without an owner request", write.Function)
			}
		}
	}
	checkVehicleReads(t, peer, servers, fixture.InitialReads)
	input.advance(t, "tariff-delete-readback")
	want := before
	want.values = before.values[1:] // Tariff 1 is first in the admitted fixture.
	if got := readVehicleTariffs(t, peer, tariffServer); !reflect.DeepEqual(got, want) {
		t.Fatalf("whole-tariff delete readback: got %+v, want %+v", got, want)
	}
	input.advance(t, "owner-readback")
	checkVehicleReads(t, peer, servers, fixture.UpdatedReads)
	for _, cut := range []semreg.Digest{"partial-owner-gap", "read-only"} {
		input.advance(t, cut)
		checkVehicleReads(t, peer, servers, fixture.UpdatedReads)
		for _, write := range fixture.Writes {
			if !write.Accept {
				continue
			}
			kind := vehicleFunctionFeature[write.Function]
			peer.sendSetting(t, clients[kind], servers[kind], "write", write.Function, write.Payload, false, write.Filter)
		}
	}
	select {
	case request := <-owner.requests:
		t.Fatalf("absent capability invoked %+v", request)
	default:
	}
	{
		readOnly := newVehicleCutInput()
		readOnly.pages["admitted"] = input.pages["admitted"]
		readOnly.energyPages["admitted"] = input.energyPages["admitted"]
		readOnly.snapshots = map[semreg.Digest][]semreg.Snapshot{"admitted": snapshots}
		service, _ := startVehicleOutput(t, readOnly)
		readOnly.settled(t)
		readOnly.advance(t, "admitted")
		peer := newVehicleReader(t, service)
		vehicles := peer.discover(t)["EV"]
		if len(vehicles) != 1 {
			t.Fatalf("read-only session vehicle entities: %v", vehicles)
		}
		discovery := peer.discovery(t)
		for _, kind := range kinds {
			servers[kind] = discovery.server(t, vehicles[0], kind)
		}
		checkVehicleReads(t, peer, servers, fixture.InitialReads)
		checkVehicleReads(t, peer, servers, []vehicleTestRead{
			{Function: "loadControlLimitListData", Path: "loadControlLimitData.0.isLimitChangeable", Value: false},
			{Function: "timeSeriesDescriptionListData", Path: "timeSeriesDescriptionData.1.timeSeriesWriteable", Value: false},
			{Function: "incentiveTableDescriptionData", Path: "incentiveTableDescription.0.tariffDescription.tariffWriteable", Value: false},
		})
	}
}

func curveSiblingWrites(t *testing.T, writes []vehicleTestWrite) []vehicleTestWrite {
	t.Helper()
	index := slices.IndexFunc(writes, func(write vehicleTestWrite) bool {
		return write.Operation == "change_vehicle_power_curve" && write.Accept
	})
	if index < 0 {
		t.Fatal("fixture is missing the accepted single-slot curve write")
	}
	const (
		changed = `{"timeSeriesSlotId":1,"duration":"PT600S","maxValue":{"number":39,"scale":2}}`
		prior   = `{"timeSeriesSlotId":1,"duration":"PT600S","maxValue":{"number":31,"scale":2}}`
		sibling = `{"timeSeriesSlotId":6,"duration":"PT600S","maxValue":{"number":33,"scale":2}}`
	)
	var cases []vehicleTestWrite
	for _, test := range []struct {
		slots  string
		accept bool
	}{
		{changed + "," + sibling, true},
		{changed + `,{"timeSeriesSlotId":6,"duration":"PT600S","maxValue":{"number":34,"scale":2}}`, false},
		{changed + "," + prior, false},
		{prior + "," + sibling, false},
		{changed + `,{"timeSeriesSlotId":7,"duration":"PT600S","maxValue":{"number":33,"scale":2}}`, false},
	} {
		write := writes[index]
		write.Payload = json.RawMessage(`{"timeSeriesData":[{"timeSeriesId":2,"timePeriod":{"startTime":"PT0S","endTime":"PT600S"},"timeSeriesSlot":[` + test.slots + `]}]}`)
		write.Filter = json.RawMessage(`[{"cmdControl":{"partial":{}}}]`)
		write.Accept = test.accept
		if !test.accept {
			write.Arguments = nil
		}
		cases = append(cases, write)
	}
	return cases
}

type vehicleTariffReadback struct {
	descriptions json.RawMessage
	values       []json.RawMessage
}

func readVehicleTariffs(t *testing.T, peer *vehicleReader, server vehicleWireAddress) vehicleTariffReadback {
	t.Helper()
	var result vehicleTariffReadback
	var data struct {
		Tables []json.RawMessage `json:"incentiveTable"`
	}
	peer.read(t, server, "incentiveTableDescriptionData", &result.descriptions)
	peer.read(t, server, "incentiveTableData", &data)
	result.values = data.Tables
	return result
}

var vehicleFunctionFeature = map[string]string{
	"loadControlLimitListData":      "LoadControl",
	"timeSeriesListData":            "TimeSeries",
	"timeSeriesDescriptionListData": "TimeSeries",
	"incentiveTableDescriptionData": "IncentiveTable",
	"incentiveTableData":            "IncentiveTable",
}

func vehicleDefinition(id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"},
		ID: semreg.DefinitionID("evse." + id), Version: "1.0.0"}
}

func checkVehicleReads(t *testing.T, peer *vehicleReader, servers map[string]vehicleWireAddress, reads []vehicleTestRead) {
	t.Helper()
	replies := map[string]map[string]any{}
	for _, read := range reads {
		reply := replies[read.Function]
		if reply == nil {
			peer.read(t, servers[vehicleFunctionFeature[read.Function]], read.Function, &reply)
			replies[read.Function] = reply
		}
		var got any = reply
		for _, part := range strings.Split(read.Path, ".") {
			switch item := got.(type) {
			case map[string]any:
				got = item[part]
			case []any:
				i, err := strconv.Atoi(part)
				if err != nil || i < 0 || i >= len(item) {
					t.Fatalf("%s path %s: missing index %s", read.Function, read.Path, part)
				}
				got = item[i]
			default:
				t.Fatalf("%s path %s: missing %s", read.Function, read.Path, part)
			}
		}
		if !reflect.DeepEqual(got, read.Value) {
			t.Fatalf("%s path %s: got %+v, want %+v", read.Function, read.Path, got, read.Value)
		}
	}
}

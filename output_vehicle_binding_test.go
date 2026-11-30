package eebusruntime_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/base"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestOutputVehicleOrdinarySession(t *testing.T) {
	input := newVehicleCutInput()
	device, output := startVehicleOutput(t, input)
	input.settled(t)

	peer := &vehicleReader{}
	discover := func() map[model.EntityTypeType][][]model.AddressEntityType {
		t.Helper()
		return peer.discover(t, device)
	}
	bare := discover()
	if len(bare[model.EntityTypeTypeEV]) != 0 || len(bare[model.EntityTypeTypeEVSE]) != 2 ||
		len(bare[model.EntityTypeTypeSubMeterElectricity]) != 1 {
		t.Fatalf("bare cut entities: %v", bare)
	}
	input.advance(t, "competing")
	if got := discover()[model.EntityTypeTypeEV]; len(got) != 0 {
		t.Errorf("competing connector parents produced an EV: %v", got)
	}
	if line := vehicleResourceLine(output.Reason()); line.Grouping != "ambiguous" || line.Announced {
		t.Errorf("competing parent reason: %+v", line)
	}

	input.advance(t, "admitted")
	cut := discover()
	vehicles := cut[model.EntityTypeTypeEV]
	if len(vehicles) != 1 || len(vehicles[0]) != 2 ||
		!slices.Equal(vehicles[0][:1], bare[model.EntityTypeTypeEVSE][0]) ||
		!reflect.DeepEqual(cut[model.EntityTypeTypeEVSE], bare[model.EntityTypeTypeEVSE]) ||
		!reflect.DeepEqual(cut[model.EntityTypeTypeSubMeterElectricity], bare[model.EntityTypeTypeSubMeterElectricity]) {
		t.Fatalf("admitted cut entities: %v", cut)
	}
	address := vehicles[0]
	assertVehiclePeerValues(t, peer, device, address)
	line := vehicleResourceLine(output.Reason())
	if !line.Announced || slices.Contains(line.Losses, "EV") ||
		!slices.Contains(line.Losses, "evse.vehicle.state_of_health") ||
		!slices.ContainsFunc(line.Losses, func(loss string) bool { return strings.Contains(loss, "typed EV identification") }) {
		t.Errorf("admitted EV losses: %+v", line)
	}

	input.advance(t, "partial")
	if got := discover()[model.EntityTypeTypeEV]; len(got) != 1 || !slices.Equal(got[0], address) {
		t.Fatalf("partial cut lost the EV: %v", got)
	}
	assertVehiclePeerValues(t, peer, device, address)

	input.advance(t, "withdrawn")
	if got := discover(); !reflect.DeepEqual(got, bare) {
		t.Errorf("withdrawn cut entities: %v, want %v", got, bare)
	}
	if got := peer.evUseCases(t, device, nil); len(got) != 0 {
		t.Errorf("withdrawn actor still advertises %v", got)
	}
	if line := vehicleResourceLine(output.Reason()); !line.Withdrawn || line.Announced || !slices.Equal(line.Losses, []string{"withdrawn"}) {
		t.Errorf("withdrawal reason: %+v", line)
	}

	input.advance(t, "admitted")
	if got := discover()[model.EntityTypeTypeEV]; len(got) != 1 || !slices.Equal(got[0], address) {
		t.Fatalf("readmitted EV did not reuse its address: %v", got)
	}
	assertVehiclePeerValues(t, peer, device, address)
}

func assertVehiclePeerValues(t *testing.T, peer *vehicleReader, device spineapi.DeviceLocalInterface, address []model.AddressEntityType) {
	t.Helper()
	want := map[model.UseCaseNameType][]model.UseCaseScenarioSupportType{
		model.UseCaseNameTypeEVStateOfCharge:                          {1},
		model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging: {1, 2},
		model.UseCaseNameTypeEVCommissioningAndConfiguration:          {1, 2, 3, 8},
	}
	if got := peer.evUseCases(t, device, address); !reflect.DeepEqual(got, want) {
		t.Fatalf("EV use cases %v, want %v", got, want)
	}
	measurement := vehicleServer(t, device, address, model.FeatureTypeTypeMeasurement)
	measurements := peer.read(t, measurement, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
	if measurements == nil || len(measurements.MeasurementData) != 5 {
		t.Fatalf("EV measurements: %+v", measurements)
	}
	for i, expected := range []float64{50, 7, 8, 1500, 2000} {
		got := measurements.MeasurementData[i].Value
		if got == nil || got.GetValue() != expected {
			t.Errorf("EV measurement %d = %v, want %v", i, got, expected)
		}
	}
	descriptions := peer.read(t, measurement, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}}).
		MeasurementDescriptionListData
	wantScopes := []model.ScopeTypeType{model.ScopeTypeTypeStateOfCharge, model.ScopeTypeTypeACCurrent,
		model.ScopeTypeTypeACCurrent, model.ScopeTypeTypeACPower, model.ScopeTypeTypeCharge}
	wantUnits := []model.UnitOfMeasurementType{"pct", "A", "A", "W", "Wh"}
	if descriptions == nil || len(descriptions.MeasurementDescriptionData) != len(wantScopes) {
		t.Fatalf("EV measurement descriptions: %+v", descriptions)
	}
	for i, row := range descriptions.MeasurementDescriptionData {
		reading := measurements.MeasurementData[i]
		if row.MeasurementId == nil || reading.MeasurementId == nil || *row.MeasurementId != *reading.MeasurementId ||
			row.ScopeType == nil || *row.ScopeType != wantScopes[i] || row.Unit == nil || *row.Unit != wantUnits[i] {
			t.Errorf("EV measurement %d description: %+v", i, row)
		}
	}
	config := vehicleServer(t, device, address, model.FeatureTypeTypeDeviceConfiguration)
	commissioning := peer.read(t, config, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}}).
		DeviceConfigurationKeyValueListData
	if commissioning == nil || len(commissioning.DeviceConfigurationKeyValueData) != 2 {
		t.Fatalf("EV commissioning: %+v", commissioning)
	}
	standard, asymmetry := commissioning.DeviceConfigurationKeyValueData[0].Value, commissioning.DeviceConfigurationKeyValueData[1].Value
	if standard == nil || standard.String == nil || *standard.String != "iec61851" ||
		asymmetry == nil || asymmetry.Boolean == nil || *asymmetry.Boolean {
		t.Errorf("EV commissioning values: %+v", commissioning)
	}
}

func startVehicleOutput(t *testing.T, input *vehicleCutInput) (spineapi.DeviceLocalInterface, *base.Output) {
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
	vehicleInstanceField(instance, "runtime").Set(reflect.ValueOf(&vehicleOfflineRuntime{node: node}))
	session := &vehicleSession{input: input}
	if err := instance.Start(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Stop(context.Background()) })
	output, _ := vehicleInstanceField(instance, "output").Interface().(*base.Output)
	if output == nil {
		t.Fatal("factory Start did not attach the output feed")
	}
	return service.LocalDevice(), output
}

func vehicleInstanceField(instance semdriver.Instance, name string) reflect.Value {
	field := reflect.ValueOf(instance).Elem().FieldByName(name)
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

type vehicleOfflineRuntime struct {
	eebusruntime.Runtime
	node *eebusfacade.OutputNode
}

func (*vehicleOfflineRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

func (r *vehicleOfflineRuntime) OutputNode() (*eebusfacade.OutputNode, error) { return r.node, nil }
func (*vehicleOfflineRuntime) Start(context.Context) error                    { return nil }
func (*vehicleOfflineRuntime) Shutdown() error                                { return nil }

type vehicleSession struct {
	semdriver.Session
	input *vehicleCutInput
}

func (*vehicleSession) Native() semdriver.NativeRegistry             { return vehicleRegistry{} }
func (s *vehicleSession) SemanticInput() semdriver.SemanticInput     { return s.input }
func (*vehicleSession) ScopedOperations() semdriver.ScopedOperations { return nil }
func (*vehicleSession) Publisher() semdriver.Publisher               { return nil }

type vehicleRegistry struct{ semdriver.NativeRegistry }

func (vehicleRegistry) Root() semdriver.NodeRef {
	return semdriver.NodeRef{Bridge: "bridge.eebus", ID: "installations/test/instances/eebus-inbound/test.vehicle"}
}
func (vehicleRegistry) Method(semdriver.NodeRef, semdriver.MethodSpec, semdriver.NativeMethod) error {
	return nil
}
func (vehicleRegistry) ReadMember(semdriver.NodeRef, semdriver.MemberSpec, semdriver.NativeReader) error {
	return nil
}
func (vehicleRegistry) View(semdriver.ViewSpec) error { return nil }

type vehicleCutInput struct {
	pages  map[semreg.Digest]graph.LensResult
	next   chan semdriver.SemanticCut
	resume chan struct{}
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
	withVehicle := append(slices.Clone(root), resource("connector-a", "resource.connector"),
		resource("vehicle", "resource.vehicle"), resource("unattached", "resource.vehicle"))
	links := []graph.LensRelation{
		relation("evse.relation.evse_connector", "bay-a", "connector-a"),
		relation("evse.relation.connector_vehicle", "connector-a", "vehicle"),
		relation("contains", "bay-b", "vehicle"),
	}
	links[2].CoreType = graph.CoreContains
	competingResources := append(slices.Clone(withVehicle), resource("connector-b", "resource.connector"))
	competing := append(slices.Clone(links),
		relation("evse.relation.evse_connector", "bay-b", "connector-b"),
		relation("evse.relation.connector_vehicle", "connector-b", "vehicle"),
	)
	facts := []graph.LensFact{
		vehicleQuantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"),
		vehicleQuantity("evse.ac.connected_phases", "", "2", 0, "unit.one"),
		vehicleQuantity("evse.ac.current", "a", "7", 0, "unit.ampere"),
		vehicleQuantity("evse.ac.current", "b", "8", 0, "unit.ampere"),
		vehicleQuantity("evse.ac.active_power", "a", "15", 2, "unit.watt"),
		vehicleQuantity("evse.energy.session", "", "72", 5, "unit.joule"),
		vehicleFact("evse.session.communication_standard", "", &semreg.Value{Kind: semreg.ValueSymbol,
			Symbol: &semreg.Symbol{Namespace: "evse.session.communication_standard", Token: "iec_61851", Known: true}}),
		vehicleFact("evse.session.asymmetric_charging", "", &semreg.Value{Kind: semreg.ValueBoolean, Boolean: new(bool)}),
	}
	unpromoted := vehicleQuantity("evse.vehicle.state_of_health", "", "9", -1, "unit.ratio")
	unpromoted.Candidates[0].Quality.Promotion = ""
	otherSOC := vehicleQuantity("evse.vehicle.state_of_charge", "", "8", -1, "unit.ratio")
	otherSOC.Subject = "unattached"
	facts = append(facts, unpromoted, otherSOC)
	input := &vehicleCutInput{pages: map[semreg.Digest]graph.LensResult{}, next: make(chan semdriver.SemanticCut, 1), resume: make(chan struct{})}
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
		{"withdrawn", root, nil, nil},
	} {
		ref := graph.CutRef{CutID: step.id, Completeness: graph.CutComplete}
		if step.id == "partial" {
			ref.Completeness = graph.CutPartial
		}
		input.pages[step.id] = graph.LensResult{Cut: ref, Resources: step.resources, Relations: step.relations, Facts: step.facts}
	}
	return input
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
	i.next <- semdriver.SemanticCut{Ref: i.pages[name].Cut}
	i.settled(t)
}
func (i *vehicleCutInput) Capture(context.Context, semdriver.Filter) (semdriver.SemanticCut, error) {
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

type vehicleReader struct {
	spineapi.SenderInterface
	reply     model.CmdType
	rejection *model.ErrorType
}

func (p *vehicleReader) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, reply model.CmdType) error {
	p.reply = reply
	return nil
}
func (p *vehicleReader) ResultError(_ *model.HeaderType, _ *model.FeatureAddressType, rejection *model.ErrorType) error {
	p.rejection = rejection
	return nil
}
func (p *vehicleReader) read(t *testing.T, server spineapi.FeatureLocalInterface, command model.CmdType) model.CmdType {
	t.Helper()
	p.reply, p.rejection = model.CmdType{}, nil
	remote := spine.NewDeviceRemote(server.Device(), "synthetic-peer", p)
	actor := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, actor, server.Type(), model.RoleTypeClient)
	actor.AddFeature(client)
	remote.AddEntity(actor)
	read := model.CmdClassifierTypeRead
	err := server.Device().ProcessCmd(model.DatagramType{
		Header:  model.HeaderType{AddressSource: client.Address(), AddressDestination: server.Address(), CmdClassifier: &read},
		Payload: model.PayloadType{Cmd: []model.CmdType{command}},
	}, remote)
	if err != nil || p.rejection != nil {
		t.Fatalf("SPINE peer read failed: %v, %v", err, p.rejection)
	}
	return p.reply
}

func (p *vehicleReader) discover(t *testing.T, device spineapi.DeviceLocalInterface) map[model.EntityTypeType][][]model.AddressEntityType {
	t.Helper()
	reply := p.read(t, device.NodeManagement(), model.CmdType{NodeManagementDetailedDiscoveryData: &model.NodeManagementDetailedDiscoveryDataType{}})
	if reply.NodeManagementDetailedDiscoveryData == nil {
		t.Fatal("missing discovery reply")
	}
	entities := map[model.EntityTypeType][][]model.AddressEntityType{}
	for _, row := range reply.NodeManagementDetailedDiscoveryData.EntityInformation {
		desc := row.Description
		entities[*desc.EntityType] = append(entities[*desc.EntityType], slices.Clone(desc.EntityAddress.Entity))
	}
	return entities
}

func (p *vehicleReader) evUseCases(t *testing.T, device spineapi.DeviceLocalInterface, address []model.AddressEntityType) map[model.UseCaseNameType][]model.UseCaseScenarioSupportType {
	t.Helper()
	reply := p.read(t, device.NodeManagement(), model.CmdType{NodeManagementUseCaseData: &model.NodeManagementUseCaseDataType{}})
	cases := map[model.UseCaseNameType][]model.UseCaseScenarioSupportType{}
	if reply.NodeManagementUseCaseData == nil {
		return cases
	}
	for _, row := range reply.NodeManagementUseCaseData.UseCaseInformation {
		if row.Actor == nil || *row.Actor != model.UseCaseActorTypeEV {
			continue
		}
		if row.Address == nil || !slices.Equal(row.Address.Entity, address) {
			t.Fatalf("EV use case found at %v, want %v", row.Address, address)
		}
		for _, supported := range row.UseCaseSupport {
			if supported.UseCaseAvailable != nil && *supported.UseCaseAvailable {
				cases[*supported.UseCaseName] = supported.ScenarioSupport
			}
		}
	}
	return cases
}

func vehicleServer(t *testing.T, device spineapi.DeviceLocalInterface, address []model.AddressEntityType, kind model.FeatureTypeType) spineapi.FeatureLocalInterface {
	t.Helper()
	for _, entity := range device.Entities() {
		if slices.Equal(entity.Address().Entity, address) {
			if server := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer); server != nil {
				return server
			}
		}
	}
	t.Fatalf("no %s server on EV %v", kind, address)
	return nil
}

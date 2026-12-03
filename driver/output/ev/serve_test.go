package ev

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestVehicleCurveWriteUsesSeriesPeriod(t *testing.T) {
	_, entity := preparedVehicle(t)
	const kind = model.FeatureTypeTypeTimeSeries
	const function = model.FunctionTypeTimeSeriesListData
	const seriesID = model.TimeSeriesIdType(2)
	const slotID = model.TimeSeriesSlotIdType(1)
	const duration = 10 * time.Minute
	start := ptr(model.AbsoluteOrRelativeTimeType("PT5M"))
	committedEnd := ptr(model.AbsoluteOrRelativeTimeType("PT25M"))
	first := model.TimeSeriesSlotType{
		TimeSeriesSlotId: ptr(slotID), Duration: model.NewDurationType(duration), MaxValue: scaledNumber(31, 2),
	}
	sibling := model.TimeSeriesSlotType{
		TimeSeriesSlotId: ptr(model.TimeSeriesSlotIdType(6)), Duration: model.NewDurationType(duration), MaxValue: scaledNumber(33, 2),
	}
	committed := &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{{
		TimeSeriesId: ptr(seriesID), TimePeriod: &model.TimePeriodType{StartTime: start, EndTime: committedEnd},
		TimeSeriesSlot: []model.TimeSeriesSlotType{first, sibling},
	}}}
	feature := &seriesFeature{
		entity: entity, curves: map[model.TimeSeriesIdType]bool{seriesID: true},
		FeatureLocalInterface: spine.NewFeatureLocal(entity.NextFeatureId(), entity, kind, model.RoleTypeServer),
	}
	feature.AddFunctionType(function, true, true)
	entity.AddFeature(feature)
	if err := writeData(feature, function, committed); err != nil {
		t.Fatal(err)
	}
	remote := spine.NewDeviceRemote(entity.Device(), "synthetic-curve-peer", &readingPeer{})
	remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType("synthetic-curve-peer"))},
	})
	actor := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, actor, kind, model.RoleTypeClient)
	actor.AddFeature(client)
	remote.AddEntity(actor)
	if err := entity.Device().BindingManager().AddBinding(remote, model.BindingManagementRequestCallType{
		ClientAddress: client.Address(), ServerAddress: feature.Address(), ServerFeatureType: ptr(kind),
	}); err != nil {
		t.Fatal(err)
	}
	announceCoordinationPeer(t, remote, coordinationAnnouncement(client.Address(), model.UseCaseActorTypeCEM, 2))

	for _, test := range []struct {
		name string
		end  *model.AbsoluteOrRelativeTimeType
		want time.Duration
	}{
		{"explicit end", ptr(model.AbsoluteOrRelativeTimeType("PT30M")), 30 * time.Minute},
		{"omitted end", nil, 25 * time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := first
			changed.MaxValue = scaledNumber(39, 2)
			wantArgs := []semreg.TypedField{
				coordinationField("key.series", unsignedValue(uint(seriesID))),
				coordinationField("key.series_slot", unsignedValue(uint(slotID))),
				coordinationField("curve.start", secondsValue(5*time.Minute)),
				coordinationField("curve.end", secondsValue(test.want)),
				coordinationField("curve.duration", secondsValue(duration)),
				coordinationField("curve.maximum_power", wireQuantity(changed.MaxValue, "unit.watt")),
				coordinationField("curve.slots_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}),
			}
			calls := 0
			feature.target.Write = func(_ context.Context, operation semreg.DefinitionRef, args []semreg.TypedField, _ operations.Budget, role, scenario string) (operations.Outcome, error) {
				calls++
				if operation != evDefinition("evse.operation."+curveOperation) || role != "CEM" || scenario != "CEVC-sc2" {
					t.Fatalf("unexpected owner route %s for %s %s", operation.ID, role, scenario)
				}
				if len(args) != len(wantArgs) {
					t.Fatalf("owner received %d arguments, want %d", len(args), len(wantArgs))
				}
				for i, want := range wantArgs {
					if !reflect.DeepEqual(args[i], want) {
						t.Errorf("owner argument %d = %s %+v, want %s %+v", i, args[i].ID, args[i].Value.Quantity, want.ID, want.Value.Quantity)
					}
				}
				return operations.Outcome{Reply: operations.ReplyACK}, nil
			}
			msg := &spineapi.Message{DeviceRemote: remote, EntityRemote: actor, FeatureRemote: client, FilterPartial: model.NewFilterTypePartial(),
				Cmd: model.CmdType{TimeSeriesListData: &model.TimeSeriesListDataType{TimeSeriesData: []model.TimeSeriesDataType{{
					TimeSeriesId: ptr(seriesID), TimePeriod: &model.TimePeriodType{StartTime: start, EndTime: test.end},
					TimeSeriesSlot: []model.TimeSeriesSlotType{changed, sibling},
				}}}},
			}
			if result := feature.write(msg); result.ErrorNumber != model.ErrorNumberTypeNoError || calls != 1 {
				t.Fatalf("write returned %s and invoked owner %d times", result.String(), calls)
			}
			if !reflect.DeepEqual(msg.Cmd.TimeSeriesListData, committed) {
				t.Fatalf("write reply changed the committed series or its sibling slot: %+v", msg.Cmd.TimeSeriesListData)
			}
			if got := localData[*model.TimeSeriesListDataType](feature, function); !reflect.DeepEqual(got, committed) {
				t.Fatalf("write changed the committed series or its sibling slot: %+v", got)
			}
		})
	}
	t.Run("scoped deletion and approval deadline", func(t *testing.T) {
		deadline := time.Now().Add(time.Second)
		calls := 0
		feature.target.Write = func(_ context.Context, operation semreg.DefinitionRef, args []semreg.TypedField, budget operations.Budget, _, _ string) (operations.Outcome, error) {
			calls++
			want := []semreg.TypedField{
				coordinationField("key.series", unsignedValue(uint(seriesID))),
				coordinationField("curve.slots_present", semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}),
				coordinationField("key.series_slot", unsignedValue(uint(slotID))),
			}
			if operation.ID != "evse.operation."+curveOperation || !reflect.DeepEqual(args, want) || budget.Absolute != deadline {
				t.Fatalf("unexpected owner call: %s, %+v, %+v", operation.ID, args, budget)
			}
			return operations.Outcome{Reply: operations.ReplyACK}, nil
		}
		msg := &spineapi.Message{DeviceRemote: remote, EntityRemote: actor, FeatureRemote: client, WriteApprovalDeadline: deadline,
			FilterDelete: &model.FilterType{TimeSeriesListDataSelectors: &model.TimeSeriesListDataSelectorsType{
				TimeSeriesId: ptr(seriesID), TimeSeriesSlotId: ptr(slotID),
			}},
			Cmd: model.CmdType{TimeSeriesListData: &model.TimeSeriesListDataType{}},
		}
		compound := *msg
		compound.FilterPartial = model.NewFilterTypePartial()
		if result := feature.write(&compound); result.ErrorNumber == model.ErrorNumberTypeNoError || calls != 0 {
			t.Fatalf("compound request returned %s and invoked owner %d times", result.String(), calls)
		}
		if result := feature.write(msg); result.ErrorNumber != model.ErrorNumberTypeNoError || calls != 1 || msg.FilterDelete != nil ||
			!reflect.DeepEqual(msg.Cmd.TimeSeriesListData, committed) {
			t.Fatalf("scoped deletion returned %s and invoked owner %d times", result.String(), calls)
		}
	})

}

func TestServeHasGodoc(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "serve.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "Serve" &&
			strings.HasPrefix(fn.Doc.Text(), "Serve ") {
			return
		}
	}
	t.Fatal("Serve needs a declaration comment")
}

func TestVehicleDiagnosisHeartbeatFollowsEVCC(t *testing.T) {
	node, entity := preparedVehicle(t)
	heartbeat := entity.HeartbeatManager()
	facts := []fact{
		symbolFact(standardElement, standardElement, "iec_61851", true),
		{Element: asymmetryElement, Assertion: semreg.AssertionObserved,
			Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}},
		symbolFact(sleepElement, sleepElement, "sleeping", true),
	}
	if _, err := Serve(node, "b", "a", facts); err != nil {
		t.Fatal(err)
	}
	assertSupport(t, entity, evcc, "1.0.1", []model.UseCaseScenarioSupportType{1, 2, 3, 7, 8})
	if !heartbeat.IsHeartbeatRunning() {
		t.Fatal("EVCC scenario 7 announced without a running heartbeat")
	}
	diagnosis := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeServer)
	if diagnosis == nil || !slices.Contains(diagnosis.Functions(), model.FunctionTypeDeviceDiagnosisHeartbeatData) {
		t.Fatal("DeviceDiagnosis server has no heartbeat function")
	}

	if err := node.WithdrawUseCase("b", model.UseCaseActorTypeEV, evcc); err != nil {
		t.Fatal(err)
	}
	if heartbeat.IsHeartbeatRunning() {
		t.Fatal("heartbeat is still running after EVCC withdrawal")
	}
}

func TestWithdrawVehicleUseCasesRemovesExclusiveFeatures(t *testing.T) {
	node, entity := preparedVehicle(t)
	facts := []fact{
		symbolFact(standardElement, standardElement, "iec_61851", true),
		{Element: asymmetryElement, Assertion: semreg.AssertionObserved,
			Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}},
		symbolFact(sleepElement, sleepElement, "sleeping", true),
		{Element: "evse.evcc.device_name", Assertion: semreg.AssertionObserved,
			Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("Synthetic EV")}},
		quantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"),
		quantity(capacityElement, "", "36", 5, "unit.joule"),
		quantity("evse.ac.active_power", "a", "15", 2, "unit.watt"),
	}
	if _, err := Serve(node, "b", "a", facts); err != nil {
		t.Fatal(err)
	}
	withdraw := func(name model.UseCaseNameType, exclusive ...model.FeatureTypeType) {
		t.Helper()
		if !node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, name) {
			t.Fatalf("use case %s is missing before withdrawal", name)
		}
		for _, kind := range exclusive {
			if entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer) == nil {
				t.Fatalf("%s server is missing before withdrawal", kind)
			}
		}
		if err := node.WithdrawUseCase("b", model.UseCaseActorTypeEV, name); err != nil {
			t.Fatal(err)
		}
		if node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, name) {
			t.Errorf("withdrawn use case %s is still announced", name)
		}
		for _, kind := range exclusive {
			if entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer) != nil {
				t.Errorf("%s server remains after withdrawing %s", kind, name)
			}
		}
	}
	withdraw(evcc, model.FeatureTypeTypeDeviceConfiguration, model.FeatureTypeTypeDeviceDiagnosis, model.FeatureTypeTypeDeviceClassification)
	withdraw(evcem)
	assertSupport(t, entity, evsoc, "1.0.0", []model.UseCaseScenarioSupportType{1, 2})
	measurements := readFeature(t, entity, model.FeatureTypeTypeMeasurement,
		model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData.MeasurementData
	if len(measurements) == 0 || number(measurements[0].Value) != 50 {
		t.Fatalf("shared measurement server lost the state of charge: %+v", measurements)
	}
	capacity := readFeature(t, entity, model.FeatureTypeTypeElectricalConnection,
		model.CmdType{ElectricalConnectionCharacteristicListData: &model.ElectricalConnectionCharacteristicListDataType{}}).
		ElectricalConnectionCharacteristicListData.ElectricalConnectionCharacteristicData
	if len(capacity) != 1 || number(capacity[0].Value) != 1000 {
		t.Fatalf("shared electrical connection server lost the capacity: %+v", capacity)
	}
	withdraw(evsoc, model.FeatureTypeTypeMeasurement, model.FeatureTypeTypeElectricalConnection)
}

func TestVehicleMeasurementsAndRetainedValues(t *testing.T) {
	node, entity := preparedVehicle(t)
	facts := []fact{
		quantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"),
		quantity("evse.vehicle.state_of_health", "", "87", -2, "unit.ratio"),
		quantity("evse.vehicle.travel_range", "", "27", 4, "unit.metre"),
		quantity("evse.vehicle.battery_capacity", "", "36", 5, "unit.joule"),
		quantity("evse.ac.connected_phases", "", "3", 0, "unit.one"),
		quantity("evse.ac.current", "a", "7", 0, "unit.ampere"),
		quantity("evse.ac.current", "b", "8", 0, "unit.ampere"),
		quantity("evse.ac.current", "c", "9", 0, "unit.ampere"),
		quantity("evse.ac.active_power", "a", "15", 2, "unit.watt"),
		quantity("evse.ac.active_power", "b", "16", 2, "unit.watt"),
		quantity("evse.ac.active_power", "c", "17", 2, "unit.watt"),
		quantity("evse.energy.session", "", "72", 5, "unit.joule"),
	}
	if _, err := Serve(node, "b", "a", facts); err != nil {
		t.Fatal(err)
	}
	assertSupport(t, entity, model.UseCaseNameTypeEVStateOfCharge, "1.0.0", []model.UseCaseScenarioSupportType{1, 2, 3, 4})
	assertSupport(t, entity, model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, "1.0.1", []model.UseCaseScenarioSupportType{1, 2})

	data := readFeature(t, entity, model.FeatureTypeTypeMeasurement, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
	numbers := []float64{50, 87, 270000, 7, 8, 9, 1500, 1600, 1700, 2000}
	if len(data.MeasurementData) != len(numbers) {
		t.Fatalf("got %d measurement values, want %d", len(data.MeasurementData), len(numbers))
	}
	for index, entry := range data.MeasurementData {
		if value := number(entry.Value); value != numbers[index] {
			t.Errorf("measurement %d = %v, want %v", index, value, numbers[index])
		}
	}

	capacity := readFeature(t, entity, model.FeatureTypeTypeElectricalConnection,
		model.CmdType{ElectricalConnectionCharacteristicListData: &model.ElectricalConnectionCharacteristicListDataType{}}).
		ElectricalConnectionCharacteristicListData.ElectricalConnectionCharacteristicData
	if len(capacity) != 1 || *capacity[0].CharacteristicType != model.ElectricalConnectionCharacteristicTypeTypeEnergyCapacityNominalMax ||
		*capacity[0].Unit != "Wh" || number(capacity[0].Value) != 1000 {
		t.Fatalf("invalid capacity reply: %+v", capacity)
	}

	unknown := fact{Element: "evse.vehicle.state_of_charge", Value: semreg.Value{}}
	losses, err := Serve(node, "b", "a", []fact{unknown})
	if err != nil || !slices.Contains(losses, unknown.Element) {
		t.Fatalf("unknown update returned %v, %v", losses, err)
	}
	data = readFeature(t, entity, model.FeatureTypeTypeMeasurement, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
	if data.MeasurementData[0].Value != nil || number(data.MeasurementData[1].Value) != 87 {
		t.Fatal("explicit unknown must clear only its own value")
	}
}

func TestEVCEMScenarioOneRequiresConnectedPhases(t *testing.T) {
	node, entity := preparedVehicle(t)
	// EVSOC keeps both servers readable while EVCEM comes and goes.
	if _, err := Serve(node, "b", "a", []fact{
		quantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"),
		quantity(capacityElement, "", "36", 5, "unit.joule"),
	}); err != nil {
		t.Fatal(err)
	}
	current := quantity("evse.ac.current", "a", "7", 0, "unit.ampere")
	connected := quantity("evse.ac.connected_phases", "", "3", 0, "unit.one")
	for _, step := range []struct {
		name  string
		facts []fact
		want  *uint
	}{
		{"current alone", []fact{current}, nil},
		{"explicit count", []fact{connected}, ptr(uint(3))},
		{"omitted count with new phase reading", []fact{quantity("evse.ac.current", "b", "8", 0, "unit.ampere")}, ptr(uint(3))},
		{"fractional count", []fact{quantity("evse.ac.connected_phases", "", "15", -1, "unit.one")}, nil},
		{"restored count", []fact{connected}, ptr(uint(3))},
		{"explicitly unknown count", []fact{{Element: connected.Element}}, nil},
	} {
		t.Run(step.name, func(t *testing.T) {
			losses, err := Serve(node, "b", "a", step.facts)
			if err != nil {
				t.Fatal(err)
			}
			data := readFeature(t, entity, model.FeatureTypeTypeElectricalConnection,
				model.CmdType{ElectricalConnectionDescriptionListData: &model.ElectricalConnectionDescriptionListDataType{}}).
				ElectricalConnectionDescriptionListData.ElectricalConnectionDescriptionData
			if len(data) != 1 || data[0].ElectricalConnectionId == nil || *data[0].ElectricalConnectionId != connectionID {
				t.Fatalf("unexpected electrical connection description: %+v", data)
			}
			got := data[0].AcConnectedPhases
			if step.want != nil {
				if got == nil || *got != *step.want {
					t.Fatalf("connected phases = %v, want %d", got, *step.want)
				}
				assertSupport(t, entity, evcem, "1.0.1", []model.UseCaseScenarioSupportType{1})
				return
			}
			if got != nil || node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, evcem) {
				t.Fatal("advertised current scenario without an explicit connected-phase count")
			}
			if !slices.ContainsFunc(losses, func(loss string) bool {
				return strings.Contains(loss, "scenario 1:") && strings.Contains(loss, connected.Element)
			}) {
				t.Fatalf("missing connected-phase mapping loss: %v", losses)
			}
		})
	}
}

func TestAutomaticEVCEMWithdrawalRemovesExclusiveFeatures(t *testing.T) {
	for _, test := range []struct {
		name           string
		stateOfCharge  bool
		capacityUpdate bool
	}{
		{name: "exclusive servers"},
		{name: "shared measurement", stateOfCharge: true},
		{name: "newly shared electrical connection", stateOfCharge: true, capacityUpdate: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			node, entity := preparedVehicle(t)
			facts := []fact{
				quantity("evse.ac.current", "a", "7", 0, "unit.ampere"),
				quantity(connectedPhasesElement, "", "3", 0, "unit.one"),
			}
			if test.stateOfCharge {
				facts = append(facts, quantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"))
			}
			if _, err := Serve(node, "b", "a", facts); err != nil {
				t.Fatal(err)
			}
			assertSupport(t, entity, evcem, "1.0.1", []model.UseCaseScenarioSupportType{1})

			update := []fact{{Element: connectedPhasesElement}}
			if test.capacityUpdate {
				update = append(update, quantity(capacityElement, "", "36", 5, "unit.joule"))
			}
			if _, err := Serve(node, "b", "a", update); err != nil {
				t.Fatal(err)
			}
			if node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, evcem) {
				t.Fatal("EVCEM remains announced after its connected-phase count became unknown")
			}
			for _, feature := range []struct {
				kind model.FeatureTypeType
				keep bool
			}{
				{model.FeatureTypeTypeMeasurement, test.stateOfCharge},
				{model.FeatureTypeTypeElectricalConnection, test.capacityUpdate},
			} {
				if got := entity.FeatureOfTypeAndRole(feature.kind, model.RoleTypeServer) != nil; got != feature.keep {
					t.Errorf("%s server present after automatic EVCEM withdrawal = %t, want %t", feature.kind, got, feature.keep)
				}
			}
			if test.stateOfCharge {
				if err := node.WithdrawUseCase("b", model.UseCaseActorTypeEV, evsoc); err != nil {
					t.Fatal(err)
				}
				for _, kind := range []model.FeatureTypeType{model.FeatureTypeTypeMeasurement, model.FeatureTypeTypeElectricalConnection} {
					if entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer) != nil {
						t.Errorf("%s server remains after withdrawing EVSOC", kind)
					}
				}
			}
		})
	}
}

func TestEVCEMRestoresPhaseMappingForRetainedCurrent(t *testing.T) {
	node, entity := preparedVehicle(t)
	connected := quantity(connectedPhasesElement, "", "3", 0, "unit.one")
	if _, err := Serve(node, "b", "a", []fact{
		quantity("evse.vehicle.state_of_charge", "", "5", -1, "unit.ratio"),
		quantity("evse.ac.current", "b", "8", 0, "unit.ampere"),
		connected,
	}); err != nil {
		t.Fatal(err)
	}
	assertSupport(t, entity, evcem, "1.0.1", []model.UseCaseScenarioSupportType{1})

	if _, err := Serve(node, "b", "a", []fact{{Element: connectedPhasesElement}}); err != nil {
		t.Fatal(err)
	}
	if entity.FeatureOfTypeAndRole(model.FeatureTypeTypeElectricalConnection, model.RoleTypeServer) != nil {
		t.Fatal("electrical connection server survived EVCEM withdrawal")
	}
	assertSupport(t, entity, evsoc, "1.0.0", []model.UseCaseScenarioSupportType{1})

	// Restore only the count so the current must come from the retained Measurement server.
	if _, err := Serve(node, "b", "a", []fact{connected}); err != nil {
		t.Fatal(err)
	}
	assertSupport(t, entity, evcem, "1.0.1", []model.UseCaseScenarioSupportType{1})
	readings := readFeature(t, entity, model.FeatureTypeTypeMeasurement,
		model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData.MeasurementData
	if len(readings) != 2 || readings[1].MeasurementId == nil || number(readings[1].Value) != 8 {
		t.Fatalf("missing retained current: %+v", readings)
	}
	reply := readFeature(t, entity, model.FeatureTypeTypeElectricalConnection,
		model.CmdType{ElectricalConnectionParameterDescriptionListData: &model.ElectricalConnectionParameterDescriptionListDataType{}})
	if reply.ElectricalConnectionParameterDescriptionListData == nil {
		t.Fatal("restored electrical connection has no parameter descriptions")
	}
	parameters := reply.ElectricalConnectionParameterDescriptionListData.ElectricalConnectionParameterDescriptionData
	if len(parameters) != 1 || parameters[0].MeasurementId == nil || *parameters[0].MeasurementId != *readings[1].MeasurementId ||
		parameters[0].AcMeasuredPhases == nil || *parameters[0].AcMeasuredPhases != "b" {
		t.Fatalf("missing phase b mapping for retained current %d: %+v", *readings[1].MeasurementId, parameters)
	}
}

func TestVehicleRequiresItsEVSEParent(t *testing.T) {
	node, entity := preparedVehicle(t)
	if !node.NestedUnder("b", "a") {
		t.Fatal("fixture EV is outside its EVSE")
	}
	if err := node.AddEntity("EVSE", "c", ""); err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct{ address, parent string }{
		{"a", ""}, {"b", ""}, {"b", "c"}, {"b", "b"}, {"", "a"},
	} {
		if _, err := Serve(node, input.address, input.parent, nil); err == nil {
			t.Errorf("admitted address %q under %q", input.address, input.parent)
		}
	}
	if entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer) != nil {
		t.Fatal("rejected entity acquired a measurement feature")
	}
}

func preparedVehicle(t *testing.T) (*eebusfacade.OutputNode, spineapi.EntityLocalInterface) {
	t.Helper()
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-interface", ListenPort: 4711,
		ListenAddress: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), 4711),
	}, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.NewOutputNode(service)
	if err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("EVSE", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("EV", "b", "a"); err != nil {
		t.Fatal(err)
	}
	entity := service.LocalDevice().Entity([]model.AddressEntityType{2, 3})
	t.Cleanup(entity.HeartbeatManager().StopHeartbeat)
	return node, entity
}

func quantity(element, phase, coefficient string, exponent int32, unit semreg.DefinitionID) fact {
	return fact{Element: element, Phase: phase, Assertion: semreg.AssertionObserved, Value: semreg.Value{
		Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit},
	}}
}

func number(value *model.ScaledNumberType) float64 {
	if value == nil || value.Number == nil {
		return math.NaN()
	}
	scale := 0
	if value.Scale != nil {
		scale = int(*value.Scale)
	}
	return float64(*value.Number) * math.Pow10(scale)
}

func assertSupport(t *testing.T, entity spineapi.EntityLocalInterface, name model.UseCaseNameType, version string, scenarios []model.UseCaseScenarioSupportType) {
	t.Helper()
	data, err := spine.LocalFeatureDataCopyOfType[*model.NodeManagementUseCaseDataType](entity.Device().NodeManagement(), model.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		t.Fatalf("use case discovery: %v", err)
	}
	for _, information := range data.UseCaseInformation {
		if information.Actor == nil || *information.Actor != model.UseCaseActorTypeEV || !slices.Equal(information.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range information.UseCaseSupport {
			if *support.UseCaseName == name && string(*support.UseCaseVersion) == version &&
				support.UseCaseAvailable != nil && *support.UseCaseAvailable && slices.Equal(support.ScenarioSupport, scenarios) {
				return
			}
		}
	}
	t.Fatalf("missing supported EV use case %s %s %v", name, version, scenarios)
}

func readFeature(t *testing.T, entity spineapi.EntityLocalInterface, kind model.FeatureTypeType, command model.CmdType) model.CmdType {
	t.Helper()
	server := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
	if server == nil {
		t.Fatalf("%s has no %s server", entity.EntityType(), kind)
	}
	peer := &readingPeer{}
	remote := spine.NewDeviceRemote(server.Device(), "synthetic-peer", peer)
	actor := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, actor, kind, model.RoleTypeClient)
	actor.AddFeature(client)
	remote.AddEntity(actor)
	classifier := model.CmdClassifierTypeRead
	err := server.Device().ProcessCmd(model.DatagramType{
		Header:  model.HeaderType{AddressSource: client.Address(), AddressDestination: server.Address(), CmdClassifier: &classifier},
		Payload: model.PayloadType{Cmd: []model.CmdType{command}},
	}, remote)
	if err != nil || peer.rejection != nil {
		t.Fatalf("peer read failed: %v, %v", err, peer.rejection)
	}
	return peer.reply
}

type readingPeer struct {
	spineapi.SenderInterface
	reply     model.CmdType
	rejection *model.ErrorType
}

func (p *readingPeer) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	p.reply = data
	return nil
}

func (p *readingPeer) ResultError(_ *model.HeaderType, _ *model.FeatureAddressType, err *model.ErrorType) error {
	p.rejection = err
	return nil
}

func TestChargingUseCaseDiscoveryRequiresMandatoryScenarios(t *testing.T) {
	for _, useCase := range useCases {
		switch useCase.name {
		case opev, oscev, cevc:
		default:
			continue
		}
		t.Run(string(useCase.name), func(t *testing.T) {
			node, entity := preparedVehicle(t)
			ready := map[scenarioKey]bool{}
			var mandatoryScenarios []model.UseCaseScenarioSupportType
			for _, scenario := range useCase.scenarios {
				if scenario.obligation == mandatory {
					ready[scenarioKey{useCase.name, scenario.number}] = true
					mandatoryScenarios = append(mandatoryScenarios, scenario.number)
				}
			}
			for _, missing := range mandatoryScenarios {
				if _, err := publishUseCases(node, "b", ready); err != nil {
					t.Fatal(err)
				}
				assertSupport(t, entity, useCase.name, "1.0.1", mandatoryScenarios)

				delete(ready, scenarioKey{useCase.name, missing})
				if _, err := publishUseCases(node, "b", ready); err != nil {
					t.Fatal(err)
				}
				if node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, useCase.name) {
					t.Errorf("scenario %d missing, but %s is still announced", missing, useCase.name)
				}
				ready[scenarioKey{useCase.name, missing}] = true
			}
		})
	}
}

func TestCommissioningPublishesOnlyAdmittedScenarios(t *testing.T) {
	node, entity := preparedVehicle(t)
	standard := symbolFact(standardElement, standardElement, "iec_61851", true)
	asymmetry := fact{Element: asymmetryElement, Assertion: semreg.AssertionObserved,
		Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(false)}}
	sleep := symbolFact(sleepElement, sleepElement, "sleeping", true)
	name := fact{Element: "evse.evcc.device_name", Assertion: semreg.AssertionObserved,
		Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("Synthetic EV")}}

	input := []fact{standard, asymmetry, sleep, name}
	losses, err := Serve(node, "b", "a", input)
	if err != nil {
		t.Fatal(err)
	}
	for _, loss := range []string{
		"overloadProtectionByEvChargingCurrentCurtailment scenario 1: evse.operation.set_allocated_current_phase",
		"optimizationOfSelfConsumptionDuringEvCharging scenario 1: evse.operation.set_recommended_current_phase",
		"coordinatedEvCharging scenario 2: EV maximum-power limitation curve operation",
		"coordinatedEvCharging scenario 3: EV incentive table operation",
	} {
		if !slices.Contains(losses, loss) {
			t.Errorf("missing loss %q", loss)
		}
	}
	for _, name := range []model.UseCaseNameType{opev, oscev, cevc} {
		if node.HasUseCaseSupport("b", model.UseCaseActorTypeEV, name) {
			t.Errorf("advertised unavailable use case %s", name)
		}
	}
	for _, kind := range []model.FeatureTypeType{model.FeatureTypeTypeLoadControl, model.FeatureTypeTypeTimeSeries, model.FeatureTypeTypeIncentiveTable} {
		if entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer) != nil {
			t.Errorf("exposed an unrouteable %s server", kind)
		}
	}

	assertSupport(t, entity, evcc, "1.0.1", []model.UseCaseScenarioSupportType{1, 2, 3, 5, 7, 8})
	values := readFeature(t, entity, model.FeatureTypeTypeDeviceConfiguration,
		model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}}).
		DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData
	if len(values) != 2 || *values[0].Value.String != "iec61851" || *values[1].Value.Boolean {
		t.Fatalf("unexpected configuration: %+v", values)
	}
	state := readFeature(t, entity, model.FeatureTypeTypeDeviceDiagnosis,
		model.CmdType{DeviceDiagnosisStateData: &model.DeviceDiagnosisStateDataType{}}).DeviceDiagnosisStateData
	if state.OperatingState == nil || *state.OperatingState != model.DeviceDiagnosisOperatingStateTypeStandby {
		t.Fatalf("unexpected EV state: %+v", state)
	}
	manufacturer := readFeature(t, entity, model.FeatureTypeTypeDeviceClassification,
		model.CmdType{DeviceClassificationManufacturerData: &model.DeviceClassificationManufacturerDataType{}}).
		DeviceClassificationManufacturerData
	if manufacturer.DeviceName == nil || *manufacturer.DeviceName != "Synthetic EV" {
		t.Fatalf("unexpected manufacturer metadata: %+v", manufacturer)
	}
}

func TestMeasurementKeyKeepsElementAndPhaseDistinct(t *testing.T) {
	node, entity := preparedVehicle(t)
	first := quantity("evse.ac.current", "a", "7", 0, "unit.ampere")
	otherPhase := quantity("evse.ac.current", "b", "8", 0, "unit.ampere")
	otherElement := quantity("evse.ac.active_power", "a", "15", 2, "unit.watt")
	if _, err := Serve(node, "b", "a", []fact{first, otherPhase, otherElement}); err != nil {
		t.Fatal(err)
	}
	changed := quantity("evse.ac.current", "a", "9", 0, "unit.ampere")
	if _, err := Serve(node, "b", "a", []fact{first, changed}); err != nil {
		t.Fatal(err)
	}
	values := readFeature(t, entity, model.FeatureTypeTypeMeasurement,
		model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData.MeasurementData
	if len(values) != 3 || values[0].Value != nil || number(values[1].Value) != 8 || number(values[2].Value) != 1500 {
		t.Fatalf("conflict leaked across measurement key: %+v", values)
	}
}

func symbolFact(element, namespace, token string, known bool) fact {
	return fact{Element: element, Assertion: semreg.AssertionObserved,
		Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
			Namespace: semreg.DefinitionID(namespace), Token: token, Known: known,
		}}}
}

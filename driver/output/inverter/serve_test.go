package inverter

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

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

func TestInverterNominalsWithoutAggregateMeasurements(t *testing.T) {
	node, entity := preparedInverter(t, "PV")
	ratings := []fact{
		quantityFact("pv.nameplate.production_nominal_maximum", "", "5", 3, "unit.watt"),
		quantityFact("pv.nameplate.apparent_consumption_nominal_maximum", "", "6", 3, "unit.volt_ampere"),
	}
	serve := func(facts []fact) {
		t.Helper()
		if losses, err := Serve(node, "b", facts); err != nil || len(losses) != 0 {
			t.Fatalf("serve losses %v, error %v", losses, err)
		}
	}
	serve(append(slices.Clone(ratings), quantityFact("pv.ac.active_power", "a", "1", 3, "unit.watt")))

	electrical := serverFeature(entity, model.FeatureTypeTypeElectricalConnection)
	assertParameters := func(linked bool) {
		t.Helper()
		params := outputData[*model.ElectricalConnectionParameterDescriptionListDataType](t, electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData)
		if len(params.ElectricalConnectionParameterDescriptionData) != 3 {
			t.Fatalf("expected two aggregate parameters and one phase parameter: %+v", params)
		}
		for id, scope := range map[model.ElectricalConnectionParameterIdType]model.ScopeTypeType{1: "acPowerTotal", 8: "acPowerApparentTotal"} {
			index := slices.IndexFunc(params.ElectricalConnectionParameterDescriptionData, func(row model.ElectricalConnectionParameterDescriptionDataType) bool {
				return row.ParameterId != nil && *row.ParameterId == id
			})
			if index < 0 {
				t.Fatalf("missing nominal parameter %d", id)
			}
			row := params.ElectricalConnectionParameterDescriptionData[index]
			if row.ElectricalConnectionId == nil || *row.ElectricalConnectionId != 1 ||
				row.ScopeType == nil || *row.ScopeType != scope ||
				(row.MeasurementId != nil) != linked || (linked && *row.MeasurementId != model.MeasurementIdType(id)) {
				t.Fatalf("parameter %d has wrong scope or measurement link: %+v", id, row)
			}
		}
	}
	assertParameters(false)
	measurement := serverFeature(entity, model.FeatureTypeTypeMeasurement)
	if list := peerMeasurementRead(t, measurement); len(list.MeasurementData) != 1 {
		t.Fatalf("nameplate publication created live samples: %+v", list)
	}
	readRatings := func() *model.ElectricalConnectionCharacteristicListDataType {
		t.Helper()
		return outputData[*model.ElectricalConnectionCharacteristicListDataType](t, electrical, model.FunctionTypeElectricalConnectionCharacteristicListData)
	}
	published := readRatings()
	want := []struct {
		kind model.ElectricalConnectionCharacteristicTypeType
		id   model.ElectricalConnectionParameterIdType
		max  float64
	}{{"powerProductionNominalMax", 1, 5000}, {"apparentPowerConsumptionNominalMax", 8, 6000}}
	if len(published.ElectricalConnectionCharacteristicData) != len(want) {
		t.Fatalf("published ratings: %+v", published)
	}
	for index, rating := range want {
		row := published.ElectricalConnectionCharacteristicData[index]
		if row.CharacteristicType == nil || *row.CharacteristicType != rating.kind ||
			row.ParameterId == nil || *row.ParameterId != rating.id || row.Value == nil || row.Value.GetValue() != rating.max {
			t.Fatalf("rating %d: %+v", index, row)
		}
	}

	serve([]fact{
		quantityFact("pv.ac.aggregate_active_power", "", "1", 3, "unit.watt"),
		quantityFact("pv.ac.aggregate_apparent_power", "", "12", 2, "unit.volt_ampere"),
	})
	assertParameters(true)
	serve(ratings)
	assertParameters(true)
	if got := readRatings(); !reflect.DeepEqual(got, published) {
		t.Fatalf("rating replay changed the characteristics: %+v", got)
	}
}

func TestInverterServesMonitoringScenariosAndMeasurements(t *testing.T) {
	node, entity := preparedInverter(t, "PVESHybrid")
	facts := []fact{
		quantityFact("pv.ac.aggregate_active_power", "", "1", 3, "unit.watt"),
		quantityFact("pv.ac.aggregate_apparent_power", "", "12", 2, "unit.volt_ampere"),
		quantityFact("pv.ac.apparent_power", "a", "4", 2, "unit.volt_ampere"),
		quantityFact("pv.ac.apparent_power", "b", "5", 2, "unit.volt_ampere"),
		quantityFact("pv.ac.voltage", "ab", "4", 2, "unit.volt"),
		quantityFact("pv.moi.ac_yield_day", "", "-36", 5, "unit.joule"),
		quantityFact("pv.temperature.inverter", "", "29315", -2, "unit.kelvin"),
		quantityFact("pv.nameplate.production_nominal_maximum", "", "5", 3, "unit.watt"),
		{Element: "pv.status.operating", Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "pv.status.operating", Token: "generating", Known: true}}},
		{Element: "pv.status.functional_states", Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{{Namespace: "pv.status.functional_states", Token: "functional_10", Known: true}}}},
		{Element: "equipment.identification.product_name", Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("synthetic inverter")}},
		{Element: "pv.configuration.grid_code", Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("synthetic rule")}},
	}
	if losses, err := Serve(node, "b", facts); err != nil || len(losses) != 0 {
		t.Fatalf("serve losses %v, error %v", losses, err)
	}
	feature := serverFeature(entity, model.FeatureTypeTypeMeasurement)
	list := peerMeasurementRead(t, feature)
	if got := len(list.MeasurementData); got != 7 {
		t.Fatalf("peer read %d rows, want 7", got)
	}
	if got := measurementAt(t, list, 1).Value.GetValue(); got != -1000 {
		t.Fatalf("active power %v", got)
	}
	for id, want := range map[model.MeasurementIdType]float64{8: 1200, 37: 400, 38: 500, 61: 400, 106: -1000, 127: 20} {
		if got := measurementAt(t, list, id).Value.GetValue(); got != want {
			t.Errorf("measurement %d = %v, want %v", id, got, want)
		}
	}
	electrical := serverFeature(entity, model.FeatureTypeTypeElectricalConnection)
	params := outputData[*model.ElectricalConnectionParameterDescriptionListDataType](t, electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData)
	pair := slices.IndexFunc(params.ElectricalConnectionParameterDescriptionData, func(parameter model.ElectricalConnectionParameterDescriptionDataType) bool {
		return parameter.MeasurementId != nil && *parameter.MeasurementId == 61
	})
	if pair < 0 {
		t.Fatal("line voltage parameter absent")
	}
	got := params.ElectricalConnectionParameterDescriptionData[pair]
	if *got.AcMeasuredPhases != "a" || *got.AcMeasuredInReferenceTo != "b" {
		t.Fatalf("line voltage phase/reference %s/%s", *got.AcMeasuredPhases, *got.AcMeasuredInReferenceTo)
	}
	nominal := outputData[*model.ElectricalConnectionCharacteristicListDataType](t, electrical, model.FunctionTypeElectricalConnectionCharacteristicListData)
	if got := nominal.ElectricalConnectionCharacteristicData; len(got) != 1 ||
		*got[0].CharacteristicType != "powerProductionNominalMax" || *got[0].ParameterId != 1 || got[0].Value.GetValue() != 5000 {
		t.Fatalf("nominal maximum %+v", got)
	}
	diagnosis := serverFeature(entity, model.FeatureTypeTypeDeviceDiagnosis)
	state := outputData[*model.DeviceDiagnosisStateDataType](t, diagnosis, model.FunctionTypeDeviceDiagnosisStateData)
	if state.OperatingState == nil || *state.OperatingState != "normalOperation" || !entity.HeartbeatManager().IsHeartbeatRunning() {
		t.Fatalf("diagnosis state %+v, heartbeat %t", state, entity.HeartbeatManager().IsHeartbeatRunning())
	}
	states := outputData[*model.StateInformationListDataType](t, serverFeature(entity, model.FeatureTypeTypeStateInformation), model.FunctionTypeStateInformationListData)
	if len(states.StateInformationData) != 13 || *states.StateInformationData[9].StateInformation != "mppt" || !*states.StateInformationData[9].IsActive {
		t.Fatalf("functional states %+v", states)
	}
	manufacturer := outputData[*model.DeviceClassificationManufacturerDataType](t, serverFeature(entity, model.FeatureTypeTypeDeviceClassification), model.FunctionTypeDeviceClassificationManufacturerData)
	if manufacturer.DeviceName == nil || *manufacturer.DeviceName != "synthetic inverter" {
		t.Fatalf("classification %+v", manufacturer)
	}
	useCases := outputData[*model.NodeManagementUseCaseDataType](t, entity.Device().NodeManagement(), model.FunctionTypeNodeManagementUseCaseData)
	assertUseCase(t, useCases, entity, "Inverter", "monitoringOfInverter", []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5, 6, 7})
	assertUseCase(t, useCases, entity, "MonitoredUnit", "monitoringOfPowerConsumption", []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5})

	if losses, err := Serve(node, "b", []fact{{Element: "pv.ac.apparent_power", Phase: "b"}}); err != nil || !slices.Equal(losses, []string{"pv.ac.apparent_power"}) {
		t.Fatalf("serve partial losses %v, error %v", losses, err)
	}
	list = peerMeasurementRead(t, feature)
	unknown := measurementAt(t, list, 38)
	if unknown.Value != nil || unknown.ValueState == nil || *unknown.ValueState != "error" {
		t.Fatalf("withdrawn sample %+v", unknown)
	}
	if got := measurementAt(t, list, 37).Value.GetValue(); got != 400 || len(list.MeasurementData) != 7 {
		t.Fatalf("partial replay changed phase A or duplicated a value: %v, %+v", got, list)
	}
}

func TestInverterMeasurementNeedsElementPhaseAndPassiveConvention(t *testing.T) {
	cases := []struct {
		name       string
		change     func(*fact)
		wantRow    bool
		wantNumber bool
	}{
		{"admitted", func(*fact) {}, true, true},
		{"element", func(f *fact) { f.Element = "pv.ac.apparent_power" }, false, false},
		{"phase", func(f *fact) { f.Phase = "b" }, false, false},
		{"passive sign unread", func(f *fact) { f.PassiveSign = false }, true, true},
		{"no quantity", func(f *fact) { f.Value.Quantity = nil }, true, false},
		{"unit", func(f *fact) { f.Value.Quantity.Unit = "unit.volt" }, true, false},
		{"kind", func(f *fact) { f.Value.Kind = semreg.ValueText }, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node, entity := preparedInverter(t, "PV")
			candidate := quantityFact("pv.ac.active_power", "a", "3", 2, "unit.watt")
			tc.change(&candidate)
			frequency := quantityFact("pv.ac.frequency", "", "5", 1, "unit.hertz")
			if _, err := Serve(node, "b", []fact{candidate, frequency}); err != nil {
				t.Fatal(err)
			}
			list := peerMeasurementRead(t, serverFeature(entity, model.FeatureTypeTypeMeasurement))
			index := slices.IndexFunc(list.MeasurementData, func(entry model.MeasurementDataType) bool {
				return entry.MeasurementId != nil && *entry.MeasurementId == 30
			})
			if got := index >= 0; got != tc.wantRow {
				t.Fatalf("matched phase-a active-power row %t, want %t", got, tc.wantRow)
			}
			if index >= 0 {
				value := list.MeasurementData[index].Value
				if (value != nil) != tc.wantNumber || (value != nil && value.GetValue() != -300) {
					t.Fatalf("phase-a active power %+v, want numeric %t", value, tc.wantNumber)
				}
			}
		})
	}
}

func TestInverterHierarchyKeepsNamedParent(t *testing.T) {
	for _, parent := range []string{"PV", "PVESHybrid", "ElectricalStorage", ""} {
		t.Run(parent, func(t *testing.T) {
			node, _ := preparedInverter(t, parent)
			losses, err := Serve(node, "b", nil)
			if err != nil {
				t.Fatal(err)
			}
			if parent == "" {
				if !slices.Contains(losses, "inverter hierarchy parent") || node.NestedUnder("b", "a") {
					t.Fatalf("unnamed hierarchy %v", losses)
				}
			} else if !node.NestedUnder("b", "a") || slices.Contains(losses, "inverter hierarchy parent") {
				t.Fatalf("lost known hierarchy %v", losses)
			}
		})
	}
}

func TestInverterEmptyStateSetsAreKnownAndInactive(t *testing.T) {
	for _, tc := range []struct {
		element  string
		category model.StateInformationCategoryType
		token    string
		entries  int
	}{
		{"pv.status.failure_states", "failure", "failure_4", 18},
		{"pv.status.functional_states", "functionality", "functional_10", 13},
	} {
		t.Run(tc.element, func(t *testing.T) {
			node, entity := preparedInverter(t, "PV")
			serve := func(symbols []semreg.Symbol, active int) {
				t.Helper()
				losses, err := Serve(node, "b", []fact{symbolSetFact(tc.element, symbols)})
				if err != nil || len(losses) != 0 {
					t.Fatalf("serve losses %v, error %v", losses, err)
				}
				rows := stateRows(t, entity, tc.category, tc.entries)
				got := 0
				for _, row := range rows {
					if row.IsActive == nil {
						t.Fatalf("state is unknown: %+v", row)
					}
					if *row.IsActive {
						got++
					}
				}
				if got != active {
					t.Fatalf("%d active states, want %d", got, active)
				}
			}
			one := []semreg.Symbol{{Namespace: semreg.DefinitionID(tc.element), Token: tc.token, Known: true}}
			serve(one, 1)
			serve([]semreg.Symbol{}, 0)
			serve(one, 1)
			serve([]semreg.Symbol{}, 0)
		})
	}
}

func TestInverterStatesWithoutAUsableSetStayUnknown(t *testing.T) {
	const element = "pv.status.failure_states"
	valid := semreg.Symbol{Namespace: element, Token: "failure_4", Known: true}
	foreign := semreg.Symbol{Namespace: "pv.status.functional_states", Token: "failure_4", Known: true}
	unrecognized := semreg.Symbol{Namespace: element, Token: "failure_4"}
	for _, tc := range []struct {
		name  string
		facts []fact
	}{
		{"no set", []fact{symbolSetFact(element, nil)}},
		{"no value", []fact{{Element: element}}},
		{"another kind with an empty set", []fact{{Element: element, Value: semreg.Value{Kind: semreg.ValueText, Text: ptr(""), Symbols: []semreg.Symbol{}}}}},
		{"another namespace", []fact{symbolSetFact(element, []semreg.Symbol{foreign})}},
		{"another namespace beside a valid symbol", []fact{symbolSetFact(element, []semreg.Symbol{valid, foreign})}},
		{"unknown symbol", []fact{symbolSetFact(element, []semreg.Symbol{unrecognized})}},
		{"two empty sets for one scope", []fact{symbolSetFact(element, []semreg.Symbol{}), symbolSetFact(element, []semreg.Symbol{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, entity := preparedInverter(t, "PV")
			if _, err := Serve(node, "b", []fact{symbolSetFact(element, []semreg.Symbol{})}); err != nil {
				t.Fatal(err)
			}
			losses, err := Serve(node, "b", tc.facts)
			if err != nil || !slices.Equal(losses, []string{element}) {
				t.Fatalf("serve losses %v, error %v", losses, err)
			}
			for _, row := range stateRows(t, entity, "failure", 18) {
				if row.IsActive != nil {
					t.Fatalf("unusable set states activity: %+v", row)
				}
			}
		})
	}
}

func symbolSetFact(element string, symbols []semreg.Symbol) fact {
	return fact{Element: element, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: symbols}}
}

// stateRows reads the state list as a peer does and returns one category.
func stateRows(t *testing.T, entity spineapi.EntityLocalInterface, category model.StateInformationCategoryType, want int) []model.StateInformationDataType {
	t.Helper()
	server := serverFeature(entity, model.FeatureTypeTypeStateInformation)
	peer := &readingPeer{}
	remote := spine.NewDeviceRemote(server.Device(), "synthetic-peer", peer)
	remoteEntity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, remoteEntity, model.FeatureTypeTypeStateInformation, model.RoleTypeClient)
	if err := server.HandleMessage(&spineapi.Message{
		CmdClassifier: model.CmdClassifierTypeRead, FeatureRemote: client, RequestHeader: &model.HeaderType{},
		Cmd: model.CmdType{StateInformationListData: &model.StateInformationListDataType{}},
	}); err != nil {
		t.Fatal(err.String())
	}
	if peer.reply.StateInformationListData == nil {
		t.Fatal("peer received no state information list")
	}
	var rows []model.StateInformationDataType
	for _, row := range peer.reply.StateInformationListData.StateInformationData {
		if row.Category != nil && *row.Category == category {
			rows = append(rows, row)
		}
	}
	if len(rows) != want {
		t.Fatalf("%d %s states, want %d", len(rows), category, want)
	}
	return rows
}

func preparedInverter(t *testing.T, parent string) (*eebusfacade.OutputNode, spineapi.EntityLocalInterface) {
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
	parentAddress := ""
	path := []model.AddressEntityType{3}
	if parent != "" {
		parentAddress = "a"
		path = []model.AddressEntityType{2, 3}
		if err := node.AddEntity(parent, parentAddress, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := node.AddEntity("Inverter", "b", parentAddress); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.RemoveEntity("b") })
	return node, service.LocalDevice().Entity(path)
}

func quantityFact(element, phase, coefficient string, exponent int32, unit semreg.DefinitionID) fact {
	return fact{
		Element: element, Phase: phase, Assertion: semreg.AssertionObserved, PassiveSign: true,
		Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit,
		}},
	}
}

type readingPeer struct {
	spineapi.SenderInterface
	reply model.CmdType
}

func (p *readingPeer) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	p.reply = data
	return nil
}

func peerMeasurementRead(t *testing.T, server spineapi.FeatureLocalInterface) *model.MeasurementListDataType {
	t.Helper()
	peer := &readingPeer{}
	remote := spine.NewDeviceRemote(server.Device(), "synthetic-peer", peer)
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, entity, model.FeatureTypeTypeMeasurement, model.RoleTypeClient)
	if err := server.HandleMessage(&spineapi.Message{
		CmdClassifier: model.CmdClassifierTypeRead, FeatureRemote: client, RequestHeader: &model.HeaderType{},
		Cmd: model.CmdType{MeasurementListData: &model.MeasurementListDataType{}},
	}); err != nil {
		t.Fatal(err.String())
	}
	if peer.reply.MeasurementListData == nil {
		t.Fatal("peer received no measurement list")
	}
	return peer.reply.MeasurementListData
}

func outputData[T any](t *testing.T, feature spineapi.FeatureLocalInterface, function model.FunctionType) T {
	t.Helper()
	value, err := spine.LocalFeatureDataCopyOfType[T](feature, function)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func measurementAt(t *testing.T, list *model.MeasurementListDataType, id model.MeasurementIdType) model.MeasurementDataType {
	t.Helper()
	for _, value := range list.MeasurementData {
		if value.MeasurementId != nil && *value.MeasurementId == id {
			return value
		}
	}
	t.Fatalf("no measurement %d in %+v", id, list)
	return model.MeasurementDataType{}
}

func assertUseCase(t *testing.T, data *model.NodeManagementUseCaseDataType, entity spineapi.EntityLocalInterface, actor model.UseCaseActorType, name model.UseCaseNameType, want []model.UseCaseScenarioSupportType) {
	t.Helper()
	for _, info := range data.UseCaseInformation {
		if info.Actor != nil && *info.Actor == actor && info.Address != nil && reflect.DeepEqual(info.Address.Entity, entity.Address().Entity) {
			for _, useCase := range info.UseCaseSupport {
				if useCase.UseCaseName != nil && *useCase.UseCaseName == name && useCase.UseCaseAvailable != nil && *useCase.UseCaseAvailable &&
					useCase.UseCaseVersion != nil && *useCase.UseCaseVersion == "1.0.0" && slices.Equal(useCase.ScenarioSupport, want) {
					return
				}
			}
		}
	}
	t.Fatalf("missing support %s on %v in %+v", name, entity.Address().Entity, data)
}

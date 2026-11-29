package string

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/netip"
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

func TestStringServesOnlyStringMeasurements(t *testing.T) {
	node, entity := preparedString(t, "PV", "Inverter")
	facts := []fact{
		stringQuantity("pv.string.voltage", "45", "unit.volt"),
		stringQuantity("pv.string.power", "23", "unit.watt"),
		stringQuantity("pv.dc.current", "11", "unit.ampere"),
	}
	losses, err := Serve(node, "c", "resource.pv_string", facts)
	if err != nil || !slices.Equal(losses, []string{"pv.string.power"}) {
		t.Fatalf("serve losses %v, error %v", losses, err)
	}
	server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	peer := &readingPeer{}
	remote := spine.NewDeviceRemote(server.Device(), "synthetic-peer", peer)
	client := spine.NewFeatureRemote(1, spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1}),
		model.FeatureTypeTypeMeasurement, model.RoleTypeClient)
	read := func() []model.MeasurementDataType {
		t.Helper()
		if err := server.HandleMessage(&spineapi.Message{
			CmdClassifier: model.CmdClassifierTypeRead, FeatureRemote: client, RequestHeader: &model.HeaderType{},
			Cmd: model.CmdType{MeasurementListData: &model.MeasurementListDataType{}},
		}); err != nil {
			t.Fatal(err.String())
		}
		if peer.reply.MeasurementListData == nil {
			t.Fatal("peer received no measurement list")
		}
		return peer.reply.MeasurementListData.MeasurementData
	}
	got := read()
	if len(got) != 2 || *got[0].MeasurementId != 1 || got[0].Value != nil || *got[0].ValueState != "error" ||
		*got[1].MeasurementId != 3 || got[1].Value.GetValue() != 45 {
		t.Fatalf("expected only the string power (unknown) and voltage: %+v", got)
	}
	if losses, err := Serve(node, "c", "resource.pv_string", []fact{{Element: "pv.string.voltage"}}); err != nil || !slices.Equal(losses, []string{"pv.string.voltage"}) {
		t.Fatalf("replay losses %v, error %v", losses, err)
	}
	got = read()
	if len(got) != 2 || got[1].Value != nil || got[1].ValueSource != nil || *got[1].ValueState != "error" {
		t.Fatalf("expected prior voltage to become unknown without inserting a new row: %+v", got)
	}
	if !node.NestedUnder("c", "b") {
		t.Fatal("PV string lost its inverter parent")
	}
	useCases, readErr := spine.LocalFeatureDataCopyOfType[*model.NodeManagementUseCaseDataType](entity.Device().NodeManagement(), model.FunctionTypeNodeManagementUseCaseData)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, info := range useCases.UseCaseInformation {
		if info.Actor == nil || *info.Actor != "PVString" || info.Address == nil || !slices.Equal(info.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range info.UseCaseSupport {
			if support.UseCaseName != nil && *support.UseCaseName == "monitoringOfPvString" &&
				support.UseCaseVersion != nil && *support.UseCaseVersion == "1.0.0" &&
				slices.Equal(support.ScenarioSupport, []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5, 6}) &&
				support.UseCaseAvailable != nil && *support.UseCaseAvailable {
				return
			}
		}
	}
	t.Fatal("PV String actor did not serve scenarios 1–6")
}

func TestStringRejectsDCInputEvenAtPVStringAddress(t *testing.T) {
	node, entity := preparedString(t, "PV", "Inverter")
	facts := []fact{stringQuantity("pv.string.voltage", "45", "unit.volt")}
	if _, err := Serve(node, "c", "resource.dc_input", facts); err == nil {
		t.Fatal("DC input was admitted")
	}
	if entity.HasUseCaseSupport("PVString", "monitoringOfPvString") || len(node.ServerFeatures("c")) != 0 {
		t.Fatal("rejected DC input published monitoring")
	}
}

func TestStringRequiresPermittedHierarchy(t *testing.T) {
	for _, tc := range []struct {
		parent, inverter string
		admitted         bool
	}{
		{"PV", "Inverter", true},
		{"PVESHybrid", "Inverter", true},
		{"ElectricalStorage", "Inverter", false},
		{"PV", "Battery", false},
		{"", "Inverter", false},
	} {
		t.Run(tc.parent+"/"+tc.inverter, func(t *testing.T) {
			node, entity := preparedString(t, tc.parent, tc.inverter)
			_, err := Serve(node, "c", "resource.pv_string", nil)
			has := entity.HasUseCaseSupport("PVString", "monitoringOfPvString")
			if (err == nil) != tc.admitted || has != tc.admitted {
				t.Fatalf("use case present %t, error %v, want admission %t", has, err, tc.admitted)
			}
		})
	}
}

func preparedString(t *testing.T, parent, inverter string) (*eebusfacade.OutputNode, spineapi.EntityLocalInterface) {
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
	path := []model.AddressEntityType{3, 4}
	if parent != "" {
		parentAddress = "a"
		path = []model.AddressEntityType{2, 3, 4}
		if err := node.AddEntity(parent, parentAddress, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := node.AddEntity(inverter, "b", parentAddress); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("PV String", "c", "b"); err != nil {
		t.Fatal(err)
	}
	return node, service.LocalDevice().Entity(path)
}

func stringQuantity(element, coefficient string, unit semreg.DefinitionID) fact {
	return fact{Element: element, Assertion: semreg.AssertionObserved, Value: semreg.Value{
		Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient}, Unit: unit},
	}}
}

type readingPeer struct {
	spineapi.SenderInterface
	reply model.CmdType
}

func (p *readingPeer) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	p.reply = data
	return nil
}

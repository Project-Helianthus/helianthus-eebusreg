package battery

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestServeProjectsBatteryMeasurementsAndUnknown(t *testing.T) {
	node := preparedBattery(t, "PVESHybrid")
	facts := []fact{
		{Element: "storage.state.soc", Value: quantity("5", -1, ratio)},
		{Element: "storage.state.soh", Value: quantity("83", -2, ratio)},
		{Element: "storage.energy.remaining", Value: quantity("18", 5, joule)},
		{Element: "storage.energy.usable_capacity", Value: quantity("72", 5, joule)},
		{Element: "storage.pack.power", Value: quantity("-49", 0, watt)},
		{Element: "storage.pack.current", Value: quantity("-7", 0, "unit.ampere"), Assertion: semreg.AssertionObserved},
		{Element: "storage.pack.voltage", Phase: "phase", Value: quantity("12", 0, "unit.volt")},
		{Element: "storage.pack.voltage", Value: quantity("54", 0, "unit.volt")},
		{Element: "storage.energy.charged", Value: quantity("36", 5, joule)},
		{Element: "storage.energy.discharged", Value: quantity("54", 5, joule)},
		{Element: "storage.state.cycle_count", Value: quantity("5", 0, "unit.one")},
		{Element: "storage.temperature.pack", Value: quantity("29315", -2, kelvin)},
		{Element: "storage.energy.nominal_capacity", Value: quantity("9", 6, joule)},
		{Element: "storage.nameplate.dc_charge_power_maximum", Value: quantity("19", 2, watt)},
		{Element: "storage.nameplate.dc_discharge_power_maximum", Value: quantity("23", 2, watt)},
		{Element: "storage.configuration.battery_type", Value: semanticSymbol("storage.configuration.battery_type", "lithium_iron_phosphate")},
		{Element: "storage.configuration.maximum_cycles_per_day", Value: quantity("4", 0, "unit.one")},
		{Element: "equipment.identification.vendor_name", Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("Fixture vendor")}},
		{Element: "equipment.diagnosis.operating_state", Value: semanticSymbol("equipment.diagnosis.operating_state", "standby")},
	}
	if losses, err := Serve(node, "c", "resource.battery", facts); err != nil || len(losses) != 0 {
		t.Fatalf("serve losses %v, error %v", losses, err)
	}
	_, entity := resolveEntity(node, "c")
	measurement := serverFeature(entity, "Measurement")
	peer := remotePeer(measurement, model.EntityTypeTypeCEM)
	peer.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
	got := peer.reply.MeasurementListData.MeasurementData
	want := []float64{50, 83, 500, 2000, -49, -7, 54, 1000, 1500, 5, 20}
	if len(got) != len(want) {
		t.Fatalf("point count %d, want %d Battery-scoped points", len(got), len(want))
	}
	for i, item := range got {
		if item.Value == nil || item.Value.GetValue() != want[i] {
			t.Fatalf("measurement %d got %v want %v", i, item.Value, want[i])
		}
	}
	if got[0].ValueSource == nil || *got[0].ValueSource != "calculatedValue" {
		t.Fatal("state of charge must be calculatedValue")
	}
	if losses, err := Serve(node, "c", "resource.battery", []fact{{Element: "storage.pack.current"}}); err != nil || !slices.Equal(losses, []string{"storage.pack.current"}) {
		t.Fatalf("unknown measurement losses %v, error %v", losses, err)
	}
	peer.read(t, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}})
	got = peer.reply.MeasurementListData.MeasurementData
	if len(got) != len(want) || got[5].Value != nil || got[5].ValueSource != nil ||
		got[5].ValueState == nil || *got[5].ValueState != "error" || got[7].Value.GetValue() != 1000 {
		t.Fatalf("unknown current or retained energy mismatch: %+v", got)
	}
	if !entity.HeartbeatManager().IsHeartbeatRunning() || !node.NestedUnder("c", "b") {
		t.Fatal("expected Battery heartbeat and inverter parent")
	}
	requireScenarios(t, entity, "Battery", "monitoringOfBattery", []model.UseCaseScenarioSupportType{1, 2, 3, 4, 5, 6, 7, 8, 9})
	electrical := remotePeer(serverFeature(entity, "ElectricalConnection"), "CEM")
	electrical.read(t, model.CmdType{ElectricalConnectionCharacteristicListData: &model.ElectricalConnectionCharacteristicListDataType{}})
	characteristics := electrical.reply.ElectricalConnectionCharacteristicListData.ElectricalConnectionCharacteristicData
	expected := []float64{2500, 1900, 2300}
	if len(characteristics) != len(expected) {
		t.Fatalf("nominal characteristics %+v", characteristics)
	}
	for i, item := range characteristics {
		if item.Value == nil || item.Value.GetValue() != expected[i] || item.ParameterId == nil {
			t.Fatalf("nominal characteristic %d %+v", i, item)
		}
	}
	config := remotePeer(serverFeature(entity, "DeviceConfiguration"), "CEM")
	config.read(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}})
	values := config.reply.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData
	if len(values) != 2 || values[0].Value == nil || values[0].Value.String == nil || *values[0].Value.String != "liIon" ||
		values[1].Value == nil || values[1].Value.ScaledNumber == nil || values[1].Value.ScaledNumber.GetValue() != 4 {
		t.Fatalf("battery configuration values %+v", values)
	}
	diagnosis := remotePeer(serverFeature(entity, "DeviceDiagnosis"), "CEM")
	diagnosis.read(t, model.CmdType{DeviceDiagnosisStateData: &model.DeviceDiagnosisStateDataType{}})
	if state := diagnosis.reply.DeviceDiagnosisStateData.OperatingState; state == nil || *state != "standby" {
		t.Fatalf("diagnosis operating state %v", state)
	}
	classification := remotePeer(serverFeature(entity, "DeviceClassification"), "CEM")
	classification.read(t, model.CmdType{DeviceClassificationManufacturerData: &model.DeviceClassificationManufacturerDataType{}})
	if vendor := classification.reply.DeviceClassificationManufacturerData.VendorName; vendor == nil || *vendor != "Fixture vendor" {
		t.Fatalf("manufacturer %v", vendor)
	}
}

func TestServeRequiresBatteryResourceAndHierarchy(t *testing.T) {
	for _, tc := range []struct {
		parent, address, resource string
		want                      bool
	}{
		{"ElectricalStorage", "c", "resource.battery", true},
		{"PVESHybrid", "c", "resource.battery", true},
		{"PV", "c", "resource.battery", false},
		{"", "c", "resource.battery", false},
		{"PVESHybrid", "b", "resource.battery", false},
		{"PVESHybrid", "c", "resource.storage_system", false},
	} {
		t.Run(tc.parent+tc.address+tc.resource, func(t *testing.T) {
			node := preparedBattery(t, tc.parent)
			_, err := Serve(node, tc.address, tc.resource, nil)
			if (err == nil) != tc.want || node.HasUseCaseSupport(tc.address, "Battery", "monitoringOfBattery") != tc.want {
				t.Fatalf("monitoring admission error %v, want success %t", err, tc.want)
			}
		})
	}
}

func preparedBattery(t *testing.T, parent string) *eebusfacade.OutputNode {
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
	if parent != "" {
		parentAddress = "a"
		if err := node.AddEntity(parent, parentAddress, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := node.AddEntity("Inverter", "b", parentAddress); err != nil {
		t.Fatal(err)
	}
	if err := node.AddEntity("Battery", "c", "b"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, address := range []string{"c", "b", parentAddress} {
			if address != "" {
				if err := node.RemoveEntity(address); err != nil {
					t.Error(err)
				}
			}
		}
	})
	return node
}

func requireScenarios(t *testing.T, entity spineapi.EntityLocalInterface, actor model.UseCaseActorType, name model.UseCaseNameType, want []model.UseCaseScenarioSupportType) {
	t.Helper()
	data := localData[model.NodeManagementUseCaseDataType](entity.Device().NodeManagement(), model.FunctionTypeNodeManagementUseCaseData)
	for _, entry := range data.UseCaseInformation {
		if entry.Actor == nil || *entry.Actor != actor || entry.Address == nil || !slices.Equal(entry.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range entry.UseCaseSupport {
			if support.UseCaseName != nil && *support.UseCaseName == name && support.UseCaseVersion != nil &&
				*support.UseCaseVersion == "1.0.0" && support.UseCaseAvailable != nil && *support.UseCaseAvailable &&
				slices.Equal(support.ScenarioSupport, want) {
				return
			}
		}
	}
	t.Fatalf("address %v missing %s/%s with scenarios %v", entity.Address().Entity, actor, name, want)
}

type peerSender struct {
	spineapi.SenderInterface
	reply  model.CmdType
	result chan model.ErrorType
}

func (p *peerSender) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	p.reply = data
	return nil
}

func (p *peerSender) ResultSuccess(_ *model.HeaderType, _ *model.FeatureAddressType) error {
	p.result <- model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
	return nil
}

func (p *peerSender) ResultError(_ *model.HeaderType, _ *model.FeatureAddressType, err *model.ErrorType) error {
	p.result <- *err
	return nil
}

type offlinePeer struct {
	*peerSender
	device  spineapi.DeviceRemoteInterface
	client  spineapi.FeatureRemoteInterface
	server  spineapi.FeatureLocalInterface
	counter model.MsgCounterType
}

func remotePeer(server spineapi.FeatureLocalInterface, kind model.EntityTypeType) *offlinePeer {
	sender := &peerSender{result: make(chan model.ErrorType, 1)}
	device := spine.NewDeviceRemote(server.Device(), "synthetic-peer", sender)
	device.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{
		DeviceAddress: &model.DeviceAddressType{Device: ptr(model.AddressDeviceType("synthetic-peer"))},
	})
	entity := spine.NewEntityRemote(device, kind, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(1, entity, server.Type(), model.RoleTypeClient)
	entity.AddFeature(client)
	device.AddEntity(entity)
	return &offlinePeer{peerSender: sender, device: device, client: client, server: server}
}

func (p *offlinePeer) command(classifier model.CmdClassifierType, cmd model.CmdType) error {
	p.counter++
	counter := p.counter
	return p.server.Device().ProcessCmd(model.DatagramType{
		Header: model.HeaderType{
			AddressDestination: p.server.Address(), AddressSource: p.client.Address(), CmdClassifier: &classifier,
			MsgCounter: &counter, AckRequest: ptr(classifier == model.CmdClassifierTypeWrite),
		},
		Payload: model.PayloadType{Cmd: []model.CmdType{cmd}},
	}, p.device)
}

func (p *offlinePeer) read(t *testing.T, cmd model.CmdType) {
	t.Helper()
	if err := p.command(model.CmdClassifierTypeRead, cmd); err != nil {
		t.Fatal(err)
	}
}

func (p *offlinePeer) bind(t *testing.T) {
	t.Helper()
	err := p.server.Device().BindingManager().AddBinding(p.device, model.BindingManagementRequestCallType{
		ClientAddress: p.client.Address(), ServerAddress: p.server.Address(), ServerFeatureType: ptr(p.server.Type()),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (p *offlinePeer) write(t *testing.T, cmd model.CmdType) model.ErrorType {
	t.Helper()
	if err := p.command(model.CmdClassifierTypeWrite, cmd); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-p.result:
		return result
	case <-time.After(time.Second):
		t.Fatal("peer received no write result")
		return model.ErrorType{}
	}
}

func semanticSymbol(element, token string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(element), Token: token, Known: true}}
}

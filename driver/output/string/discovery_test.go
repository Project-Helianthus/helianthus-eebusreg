package string

import (
	"bytes"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/outputpeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipmocks "github.com/Project-Helianthus/helianthus-ship-go/mocks"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestStringDeclaresExactlyTheFunctionsHoldingData(t *testing.T) {
	node, entity := preparedString(t, "PV", "Inverter")
	facts := []fact{
		stringQuantity("pv.string.power", "-23", "unit.watt"),
		stringQuantity("pv.string.current", "-11", "unit.ampere"),
		stringQuantity("pv.string.voltage", "45", "unit.volt"),
		stringQuantity("pv.dc.energy", "-7200", "unit.joule"),
		stringQuantity("pv.string.insulation_resistance", "31", "unit.ohm"),
		stringQuantity("pv.string.temperature", "300", "unit.kelvin"),
	}
	for range 2 {
		if _, err := Serve(node, "c", "resource.pv_string", facts); err != nil {
			t.Fatal(err)
		}
		held, declared := map[model.FunctionType]bool{}, map[model.FunctionType]bool{}
		for _, feature := range entity.Features() {
			for _, candidate := range spine.CreateFunctionData[spineapi.FunctionDataCmdInterface](feature.Type()) {
				if data := reflect.ValueOf(feature.DataCopy(candidate.FunctionType())); data.IsValid() && !data.IsNil() {
					held[candidate.FunctionType()] = true
				}
			}
			for _, entry := range feature.Information().Description.SupportedFunction {
				declared[*entry.Function] = true
				if entry.PossibleOperations.Read == nil || entry.PossibleOperations.Write != nil {
					t.Errorf("%s access %+v, want read only", *entry.Function, entry.PossibleOperations)
				}
			}
		}
		if len(held) != 4 || !maps.Equal(held, declared) {
			t.Fatalf("functions with data %v, declared %v", held, declared)
		}
	}
}

func TestStringAdvertisesFunctionsAsTheyAreFilled(t *testing.T) {
	node, entity := preparedString(t, "PV", "Inverter")
	for _, step := range []struct {
		name  string
		facts []fact
		want  []model.FunctionType
	}{
		{"no facts", nil, []model.FunctionType{model.FunctionTypeElectricalConnectionDescriptionListData}},
		{"temperature", []fact{stringQuantity("pv.string.temperature", "300", "unit.kelvin")}, []model.FunctionType{
			model.FunctionTypeElectricalConnectionDescriptionListData,
			model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData,
		}},
		{"voltage", []fact{stringQuantity("pv.string.voltage", "45", "unit.volt")}, []model.FunctionType{
			model.FunctionTypeElectricalConnectionDescriptionListData, model.FunctionTypeElectricalConnectionParameterDescriptionListData,
			model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData,
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			if _, err := Serve(node, "c", "resource.pv_string", step.facts); err != nil {
				t.Fatal(err)
			}
			pair := pairStringClient(t, entity.Device())
			var advertised []model.FunctionType
			for _, server := range pair.device.Entity(entity.Address().Entity).Features() {
				for function, operations := range server.Operations() {
					advertised = append(advertised, function)
					if !operations.Read() || operations.Write() {
						t.Errorf("%s is not advertised as read only", function)
					}
					if _, err := pair.client(server).RequestRemoteData(function, nil, nil, server); err != nil {
						t.Fatal(err)
					}
					pair.pump()
					data := reflect.ValueOf(server.DataCopy(function))
					if !data.IsValid() || data.IsNil() || data.Elem().IsZero() {
						t.Errorf("advertised %s returned no data", function)
					}
				}
			}
			slices.Sort(advertised)
			if !slices.Equal(advertised, step.want) {
				t.Errorf("advertised %v, want %v", advertised, step.want)
			}
		})
	}
}

// A connected client that reads discovery again on the availability
// notification must find every function filled.
func TestStringAnnouncesAfterItsFunctionsAreFilled(t *testing.T) {
	node, entity := preparedString(t, "PV", "Inverter")
	path := entity.Address().Entity
	pair := pairStringClient(t, entity.Device())
	management := pair.device.FeatureByEntityTypeAndRole(pair.device.Entity([]model.AddressEntityType{0}), model.FeatureTypeTypeNodeManagement, model.RoleTypeSpecial)
	client := pair.entity.Device().NodeManagement()
	if _, err := client.SubscribeToRemote(management.Address()); err != nil {
		t.Fatal(err)
	}
	pair.pump()

	announcements := 0
	pair.frames.observe = func(payload []byte) {
		if !bytes.Contains(payload, []byte(model.UseCaseNameTypeMonitoringOfPvString)) {
			return
		}
		pair.frames.observe = nil
		announcements++
		if _, err := client.RequestRemoteData(model.FunctionTypeNodeManagementDetailedDiscoveryData, nil, nil, management); err != nil {
			t.Error(err)
			return
		}
		pair.pump()
		if got, want := pair.values(t, path), (map[stringScope]float64{{"dcPower", "W"}: -613, {"dcCurrent", "A"}: -13, {"dcVoltage", "V"}: 47}); !maps.Equal(got, want) {
			t.Errorf("string reads %v when announced, want %v", got, want)
		}
	}
	serve := func() {
		t.Helper()
		if _, err := Serve(node, "c", "resource.pv_string", []fact{
			stringQuantity("pv.string.power", "-613", "unit.watt"),
			stringQuantity("pv.string.current", "-13", "unit.ampere"),
			stringQuantity("pv.string.voltage", "47", "unit.volt"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	observe := pair.frames.observe
	serve()
	if announcements != 1 {
		t.Fatalf("client saw %d announcements, want 1", announcements)
	}
	if err := node.WithdrawUseCase("c", model.UseCaseActorTypePVString, model.UseCaseNameTypeMonitoringOfPvString); err != nil {
		t.Fatal(err)
	}
	pair.pump()
	pair.frames.observe = observe
	serve()
	if announcements != 2 {
		t.Fatalf("client saw %d announcements after a withdrawal, want 2", announcements)
	}
}

func TestStringPairedClientReadsAdvertisedFunctions(t *testing.T) {
	node, entity := preparedString(t, "PVESHybrid", "Inverter")
	for address, facts := range map[string][]fact{
		"c": {
			stringQuantity("pv.string.power", "-613", "unit.watt"),
			stringQuantity("pv.string.current", "-13", "unit.ampere"),
			stringQuantity("pv.string.voltage", "47", "unit.volt"),
		},
		"d": {
			stringQuantity("pv.string.power", "-927", "unit.watt"),
			stringQuantity("pv.string.current", "-8", "unit.ampere"),
			stringQuantity("pv.string.voltage", "115", "unit.volt"),
		},
	} {
		if err := node.AddEntity("PV String", address, "b"); err != nil {
			t.Fatal(err)
		}
		if _, err := Serve(node, address, "resource.pv_string", facts); err != nil {
			t.Fatal(err)
		}
	}
	pair := pairStringClient(t, entity.Device())
	for _, tc := range []struct {
		entity []model.AddressEntityType
		want   map[stringScope]float64
	}{
		{[]model.AddressEntityType{2, 3, 4}, map[stringScope]float64{{"dcPower", "W"}: -613, {"dcCurrent", "A"}: -13, {"dcVoltage", "V"}: 47}},
		{[]model.AddressEntityType{2, 3, 5}, map[stringScope]float64{{"dcPower", "W"}: -927, {"dcCurrent", "A"}: -8, {"dcVoltage", "V"}: 115}},
	} {
		if got := pair.values(t, tc.entity); !maps.Equal(got, tc.want) {
			t.Errorf("string at %v reads %v, want %v", tc.entity, got, tc.want)
		}
	}

	// A client that holds the earlier values must lose what is withdrawn.
	path := []model.AddressEntityType{2, 3, 4}
	measurement, function := pair.advertised(t, path, model.FunctionTypeMeasurementListData)
	if _, err := pair.client(measurement).SubscribeToRemote(measurement.Address()); err != nil {
		t.Fatal(err)
	}
	pair.pump()
	notified := func(facts ...fact) map[model.MeasurementIdType]model.MeasurementDataType {
		t.Helper()
		if _, err := Serve(node, "c", "resource.pv_string", facts); err != nil {
			t.Fatal(err)
		}
		pair.pump()
		rows := map[model.MeasurementIdType]model.MeasurementDataType{}
		for _, row := range measurement.DataCopy(function).(*model.MeasurementListDataType).MeasurementData {
			rows[*row.MeasurementId] = row
		}
		return rows
	}
	rows := notified(stringQuantity("pv.string.voltage", "48", "unit.volt"))
	if rows[3].Value.GetValue() != 48 || rows[1].Value.GetValue() != -613 || rows[2].Value.GetValue() != -13 {
		t.Fatalf("values after a voltage change: %+v", rows)
	}
	rows = notified(fact{Element: "pv.string.voltage"})
	if rows[3].Value != nil || rows[3].ValueSource != nil || *rows[3].ValueState != model.MeasurementValueStateTypeError {
		t.Fatalf("client keeps the withdrawn voltage: %+v", rows[3])
	}
	if rows[1].Value.GetValue() != -613 || rows[2].Value.GetValue() != -13 {
		t.Fatalf("other values changed with the withdrawn voltage: %+v", rows)
	}
	inferred := stringQuantity("pv.string.current", "-14", "unit.ampere")
	inferred.Assertion = semreg.AssertionInferred
	rows = notified(inferred)
	if rows[2].Value.GetValue() != -14 || rows[2].ValueSource != nil {
		t.Fatalf("client keeps the source of the earlier current: %+v", rows[2])
	}
	if rows = notified(fact{Element: "pv.string.current"}); rows[2].Value != nil {
		t.Fatalf("client keeps the withdrawn current: %+v", rows[2])
	}
}

type stringScope struct {
	scope model.ScopeTypeType
	unit  model.UnitOfMeasurementType
}

// observedFrames shows each frame to observe while its sender still waits.
type observedFrames struct {
	outputpeer.FrameCapture
	observe func(payload []byte)
}

func (f *observedFrames) writer(t *testing.T) shipapi.ShipConnectionDataWriterInterface {
	t.Helper()
	writer := shipmocks.NewShipConnectionDataWriterInterface(t)
	writer.EXPECT().WriteShipMessageWithPayload("mock.Anything").Run(func(payload []byte) {
		f.WriteShipMessageWithPayload(payload)
		if f.observe != nil {
			f.observe(payload)
		}
	}).Return().Maybe()
	return writer
}

type stringClient struct {
	frames *observedFrames
	device spineapi.DeviceRemoteInterface
	entity *spine.EntityLocal
	pump   func()
}

func pairStringClient(t *testing.T, server spineapi.DeviceLocalInterface) *stringClient {
	t.Helper()
	const serverKey, clientKey = "synthetic-string", "synthetic-cem"
	client := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", model.DeviceTypeTypeEnergyManagementSystem, "")
	entity := spine.NewEntityLocal(client, model.EntityTypeTypeCEM, []model.AddressEntityType{1}, 0)
	for index, feature := range []model.FeatureTypeType{model.FeatureTypeTypeMeasurement, model.FeatureTypeTypeElectricalConnection} {
		entity.AddFeature(spine.NewFeatureLocal(uint(index+1), entity, feature, model.RoleTypeClient))
	}
	client.AddEntity(entity)
	toServer, toClient := &outputpeer.FrameCapture{}, &observedFrames{}
	clientReader := client.SetupRemoteDevice(serverKey, toServer)
	serverReader := server.SetupRemoteDevice(clientKey, toClient.writer(t))
	t.Cleanup(func() {
		client.RemoveRemoteDevice(serverKey)
		server.RemoveRemoteDevice(clientKey)
	})
	pump := func() {
		for {
			requests, replies := toServer.Drain(), toClient.Drain()
			if len(requests)+len(replies) == 0 {
				return
			}
			for _, message := range requests {
				serverReader.HandleShipPayloadMessage(message)
			}
			for _, message := range replies {
				clientReader.HandleShipPayloadMessage(message)
			}
		}
	}
	pump()
	device := client.RemoteDeviceForSki(serverKey)
	if device == nil {
		t.Fatal("string device missing from discovery")
	}
	return &stringClient{frames: toClient, device: device, entity: entity, pump: pump}
}

func (pair *stringClient) client(server spineapi.FeatureRemoteInterface) spineapi.FeatureLocalInterface {
	return pair.entity.FeatureOfTypeAndRole(server.Type(), model.RoleTypeClient)
}

func (pair *stringClient) advertised(t *testing.T, path []model.AddressEntityType, function model.FunctionType) (spineapi.FeatureRemoteInterface, model.FunctionType) {
	t.Helper()
	entity := pair.device.Entity(path)
	if entity == nil || entity.EntityType() != model.EntityTypeTypePVString {
		t.Fatalf("no PV string discovered at %v", path)
	}
	for _, feature := range entity.Features() {
		if operations := feature.Operations()[function]; operations != nil && operations.Read() && !operations.Write() {
			return feature, function
		}
	}
	t.Fatalf("string at %v does not advertise a read of %s", path, function)
	return nil, ""
}

func readAdvertised[T any](t *testing.T, pair *stringClient, path []model.AddressEntityType, function model.FunctionType) *T {
	t.Helper()
	server, function := pair.advertised(t, path, function)
	if _, err := pair.client(server).RequestRemoteData(function, nil, nil, server); err != nil {
		t.Fatal(err)
	}
	pair.pump()
	data, _ := server.DataCopy(function).(*T)
	if data == nil {
		t.Fatalf("read of %s at %v returned no data", function, path)
	}
	return data
}

func (pair *stringClient) values(t *testing.T, path []model.AddressEntityType) map[stringScope]float64 {
	t.Helper()
	descriptions := readAdvertised[model.MeasurementDescriptionListDataType](t, pair, path, model.FunctionTypeMeasurementDescriptionListData)
	measurements := readAdvertised[model.MeasurementListDataType](t, pair, path, model.FunctionTypeMeasurementListData)
	connections := readAdvertised[model.ElectricalConnectionDescriptionListDataType](t, pair, path, model.FunctionTypeElectricalConnectionDescriptionListData)
	parameters := readAdvertised[model.ElectricalConnectionParameterDescriptionListDataType](t, pair, path, model.FunctionTypeElectricalConnectionParameterDescriptionListData)
	if rows := connections.ElectricalConnectionDescriptionData; len(rows) != 1 || *rows[0].PowerSupplyType != model.ElectricalConnectionVoltageTypeTypeDc {
		t.Fatalf("string connections at %v: %+v", path, rows)
	}
	scopes := map[model.MeasurementIdType]stringScope{}
	for _, row := range descriptions.MeasurementDescriptionData {
		scopes[*row.MeasurementId] = stringScope{*row.ScopeType, *row.Unit}
	}
	for id, scope := range scopes {
		if !slices.ContainsFunc(parameters.ElectricalConnectionParameterDescriptionData, func(row model.ElectricalConnectionParameterDescriptionDataType) bool {
			return *row.MeasurementId == id && *row.ScopeType == scope.scope &&
				*row.ElectricalConnectionId == *connections.ElectricalConnectionDescriptionData[0].ElectricalConnectionId
		}) {
			t.Errorf("measurement %d at %v has no electrical parameter", id, path)
		}
	}
	values := map[stringScope]float64{}
	for _, row := range measurements.MeasurementData {
		if row.Value != nil {
			values[scopes[*row.MeasurementId]] = row.Value.GetValue()
		}
	}
	return values
}

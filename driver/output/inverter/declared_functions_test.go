package inverter

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/battery"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	shipapi "github.com/Project-Helianthus/helianthus-ship-go/api"
	shipmocks "github.com/Project-Helianthus/helianthus-ship-go/mocks"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const configurationValues = model.FunctionTypeDeviceConfigurationKeyValueListData

func TestInverterDeclaresEveryFunctionHoldingData(t *testing.T) {
	for _, limited := range []bool{false, true} {
		t.Run("power limit "+strconv.FormatBool(limited), func(t *testing.T) {
			node, entity := preparedInverter(t, "PV")
			serveEveryFact(t, node)
			if limited {
				serveProductionLimit(t, node)
			}
			held := map[model.FunctionType]bool{}
			for _, feature := range entity.Features() {
				if feature.Role() != model.RoleTypeServer {
					continue
				}
				declared := feature.Information().Description.SupportedFunction
				for _, candidate := range spine.CreateFunctionData[spineapi.FunctionDataCmdInterface](feature.Type()) {
					function := candidate.FunctionType()
					data := reflect.ValueOf(feature.DataCopy(function))
					if !data.IsValid() || data.IsNil() {
						continue
					}
					held[function] = true
					if !slices.ContainsFunc(declared, func(entry model.FunctionPropertyType) bool {
						return *entry.Function == function && entry.PossibleOperations.Read != nil
					}) {
						t.Errorf("%s holds %s without declaring it readable", feature.Type(), function)
					}
				}
			}
			for _, function := range []model.FunctionType{
				model.FunctionTypeMeasurementDescriptionListData,
				model.FunctionTypeMeasurementListData,
				model.FunctionTypeElectricalConnectionDescriptionListData,
				model.FunctionTypeElectricalConnectionParameterDescriptionListData,
				model.FunctionTypeElectricalConnectionCharacteristicListData,
				model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
				configurationValues,
				model.FunctionTypeDeviceDiagnosisStateData,
				model.FunctionTypeDeviceClassificationManufacturerData,
				model.FunctionTypeStateInformationListData,
			} {
				if !held[function] {
					t.Errorf("fixture left %s without data", function)
				}
			}
		})
	}
}

func TestInverterConfigurationValuesKeepWriterPermission(t *testing.T) {
	assert := func(t *testing.T, entity spineapi.EntityLocalInterface, write bool) {
		t.Helper()
		feature := serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration)
		operations := feature.Operations()[configurationValues]
		if operations == nil || !operations.Read() || operations.Write() != write || operations.WritePartial() != write {
			t.Fatalf("configuration value access %v, want write %t", operations, write)
		}
		if description := feature.Operations()[model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData]; description == nil || !description.Read() || description.Write() {
			t.Fatalf("configuration description access %v", description)
		}
	}
	t.Run("monitoring alone", func(t *testing.T) {
		node, entity := preparedInverter(t, "PV")
		serveEveryFact(t, node)
		assert(t, entity, false)
	})
	t.Run("power limit after monitoring", func(t *testing.T) {
		node, entity := preparedInverter(t, "PV")
		serveEveryFact(t, node)
		serveProductionLimit(t, node)
		assert(t, entity, true)
		serveEveryFact(t, node)
		assert(t, entity, true)
		if err := node.WithdrawPowerLimit("b", eebusfacade.PowerLimitKindProduction); err != nil {
			t.Fatal(err)
		}
		assert(t, entity, false)
	})
	t.Run("power limit before monitoring", func(t *testing.T) {
		node, entity := preparedInverter(t, "PV")
		serveProductionLimit(t, node)
		serveEveryFact(t, node)
		assert(t, entity, true)
	})
	for _, controlFirst := range []bool{false, true} {
		t.Run("battery control first "+strconv.FormatBool(controlFirst), func(t *testing.T) {
			node, entity := preparedInverter(t, "ElectricalStorage")
			control := func() {
				t.Helper()
				if _, err := battery.ServeControl(node, "b", nil, true, struct {
					Snapshot  semreg.Snapshot
					Resource  string
					PeerWrite func(semreg.Snapshot, string, semreg.DefinitionRef, []semreg.TypedField, string, string, time.Time) (bool, string)
				}{}); err != nil {
					t.Fatal(err)
				}
			}
			if controlFirst {
				control()
			}
			serveEveryFact(t, node)
			if !controlFirst {
				control()
			}
			assert(t, entity, true)
		})
	}
}

func TestInverterRepeatedServeKeepsOneConfigurationAccess(t *testing.T) {
	node, entity := preparedInverter(t, "PV")
	serveEveryFact(t, node)
	feature := serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration)
	installed := feature.Operations()[configurationValues]
	for range 3 {
		serveEveryFact(t, node)
	}
	if got := feature.Operations()[configurationValues]; got != installed {
		t.Fatalf("repeated serve replaced the configuration value access: %#v", got)
	}
}

func TestInverterPairedClientReadsActivePowerAndIsNotified(t *testing.T) {
	node, entity := preparedInverter(t, "PV")
	serve := func(watts string) {
		t.Helper()
		if _, err := Serve(node, "b", []fact{
			quantityFact("pv.ac.aggregate_active_power", "", watts, 2, "unit.watt"),
			{Element: "pv.configuration.grid_code", Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("synthetic rule")}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	serve("-12")
	pair := pairClient(t, entity)

	measurement := pair.server(t, model.FeatureTypeTypeMeasurement)
	electrical := pair.server(t, model.FeatureTypeTypeElectricalConnection)
	configurationServer := pair.server(t, model.FeatureTypeTypeDeviceConfiguration)
	for _, read := range []struct {
		server   spineapi.FeatureRemoteInterface
		function model.FunctionType
	}{
		{measurement, model.FunctionTypeMeasurementDescriptionListData},
		{measurement, model.FunctionTypeMeasurementListData},
		{electrical, model.FunctionTypeElectricalConnectionDescriptionListData},
		{electrical, model.FunctionTypeElectricalConnectionParameterDescriptionListData},
		{electrical, model.FunctionTypeElectricalConnectionCharacteristicListData},
		{configurationServer, model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData},
		{configurationServer, configurationValues},
	} {
		operations := read.server.Operations()[read.function]
		if operations == nil || !operations.Read() || operations.Write() {
			t.Fatalf("discovered access of %s: %v", read.function, operations)
		}
	}

	client := pair.client(model.FeatureTypeTypeMeasurement)
	read := func(function model.FunctionType) any {
		t.Helper()
		if _, err := client.RequestRemoteData(function, nil, nil, measurement); err != nil {
			t.Fatal(err)
		}
		pair.pump()
		return measurement.DataCopy(function)
	}
	descriptions := read(model.FunctionTypeMeasurementDescriptionListData).(*model.MeasurementDescriptionListDataType)
	index := slices.IndexFunc(descriptions.MeasurementDescriptionData, func(row model.MeasurementDescriptionDataType) bool {
		return row.ScopeType != nil && *row.ScopeType == model.ScopeTypeTypeACPowerTotal
	})
	if index < 0 {
		t.Fatalf("no active power description: %+v", descriptions)
	}
	id := *descriptions.MeasurementDescriptionData[index].MeasurementId
	activePower := func(data any) float64 {
		t.Helper()
		return measurementAt(t, data.(*model.MeasurementListDataType), id).Value.GetValue()
	}
	if got := activePower(read(model.FunctionTypeMeasurementListData)); got != -1200 {
		t.Fatalf("read active power %v", got)
	}

	if _, err := client.SubscribeToRemote(measurement.Address()); err != nil {
		t.Fatal(err)
	}
	pair.pump()
	serve("-15")
	notified := pair.pump()
	if !slices.ContainsFunc(notified, func(command model.CmdType) bool {
		return command.MeasurementListData != nil && activePower(command.MeasurementListData) == -1500
	}) {
		t.Fatalf("no active power notification in %+v", notified)
	}
	if got := activePower(measurement.DataCopy(model.FunctionTypeMeasurementListData)); got != -1500 {
		t.Fatalf("active power after notification %v", got)
	}
}

func TestInverterPairedClientWritesFailsafeLimit(t *testing.T) {
	node, entity := preparedInverter(t, "PV")
	serveEveryFact(t, node)
	serveProductionLimit(t, node)
	pair := pairClient(t, entity)
	server := pair.server(t, model.FeatureTypeTypeDeviceConfiguration)
	if operations := server.Operations()[configurationValues]; operations == nil || !operations.Read() || !operations.Write() {
		t.Fatalf("discovered configuration value access %v", operations)
	}
	client := pair.client(model.FeatureTypeTypeDeviceConfiguration)
	if _, err := client.BindToRemote(server.Address()); err != nil {
		t.Fatal(err)
	}
	pair.pump()

	local := serverFeature(entity, model.FeatureTypeTypeDeviceConfiguration)
	descriptions := outputData[*model.DeviceConfigurationKeyValueDescriptionListDataType](t, local, model.FunctionTypeDeviceConfigurationKeyValueDescriptionListData)
	id, found := configurationID(descriptions, model.DeviceConfigurationKeyNameTypeFailsafeProductionActivePowerLimit)
	if !found {
		t.Fatalf("no failsafe key in %+v", descriptions)
	}
	filter := model.NewFilterTypePartial()
	filter.DeviceConfigurationKeyValueListDataSelectors = &model.DeviceConfigurationKeyValueListDataSelectorsType{KeyId: &id}
	if _, err := server.Device().Sender().Write(client.Address(), server.Address(), model.CmdType{
		Function: ptr(configurationValues),
		Filter:   []model.FilterType{*filter},
		DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{
				KeyId: &id, Value: &model.DeviceConfigurationKeyValueValueType{ScaledNumber: model.NewScaledNumberType(700)},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	stored := func() float64 {
		values := outputData[*model.DeviceConfigurationKeyValueListDataType](t, local, configurationValues)
		for _, entry := range values.DeviceConfigurationKeyValueData {
			if *entry.KeyId == id {
				return entry.Value.ScaledNumber.GetValue()
			}
		}
		return 0
	}
	deadline := time.Now().Add(10 * time.Second)
	for stored() != 700 && time.Now().Before(deadline) {
		pair.pump()
		time.Sleep(time.Millisecond)
	}
	if got := stored(); got != 700 {
		t.Fatalf("failsafe limit %v after peer write", got)
	}
}

func serveEveryFact(t *testing.T, node *eebusfacade.OutputNode) {
	t.Helper()
	var facts []fact
	for _, row := range measurements {
		for index, phase := range phases {
			if applicablePhase(row, index) {
				facts = append(facts, quantityFact(row.element, phase.key, "-1", 0, semreg.DefinitionID(row.unit)))
			}
		}
	}
	for _, row := range nominals {
		facts = append(facts, quantityFact(row.element, "", "1", 3, semreg.DefinitionID(row.unit)))
	}
	text := func(element string) fact {
		return fact{Element: element, Value: semreg.Value{Kind: semreg.ValueText, Text: ptr("synthetic")}}
	}
	symbol := func(element, token string) semreg.Symbol {
		return semreg.Symbol{Namespace: semreg.DefinitionID(element), Token: token, Known: true}
	}
	for _, row := range configuration {
		if row.symbols == nil {
			facts = append(facts, text(row.element))
			continue
		}
		for token := range row.symbols {
			value := symbol(row.element, token)
			facts = append(facts, fact{Element: row.element, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &value}})
			break
		}
	}
	for _, group := range inverterStates {
		facts = append(facts, fact{Element: group.element, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{symbol(group.element, group.tokenPrefix+"1")}}})
	}
	operating := symbol("pv.status.operating", "generating")
	facts = append(facts, text("equipment.identification.product_name"),
		fact{Element: "pv.status.operating", Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &operating}})
	if _, err := Serve(node, "b", facts); err != nil {
		t.Fatal(err)
	}
}

func serveProductionLimit(t *testing.T, node *eebusfacade.OutputNode) {
	t.Helper()
	if err := node.ServePowerLimit("b", eebusfacade.PowerLimitKindProduction, func(eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
		return eebusfacade.PowerLimitAnswer{Answered: true, Approve: true}
	}); err != nil {
		t.Fatal(err)
	}
}

type pairedWire struct {
	mu     sync.Mutex
	frames [][]byte
}

func (wire *pairedWire) writer(t *testing.T) shipapi.ShipConnectionDataWriterInterface {
	t.Helper()
	writer := shipmocks.NewShipConnectionDataWriterInterface(t)
	writer.EXPECT().WriteShipMessageWithPayload("mock.Anything").Run(func(message []byte) {
		wire.mu.Lock()
		defer wire.mu.Unlock()
		wire.frames = append(wire.frames, slices.Clone(message))
	}).Return().Maybe()
	return writer
}

func (wire *pairedWire) take() [][]byte {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	frames := wire.frames
	wire.frames = nil
	return frames
}

type pairedClient struct {
	remote spineapi.EntityRemoteInterface
	entity *spine.EntityLocal
	pump   func() []model.CmdType
}

func pairClient(t *testing.T, served spineapi.EntityLocalInterface) *pairedClient {
	t.Helper()
	const serverKey, clientKey = "synthetic-inverter", "synthetic-cem"
	server := served.Device()
	client := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", model.DeviceTypeTypeEnergyManagementSystem, "")
	entity := spine.NewEntityLocal(client, model.EntityTypeTypeCEM, []model.AddressEntityType{1}, 0)
	for index, featureType := range []model.FeatureTypeType{model.FeatureTypeTypeMeasurement, model.FeatureTypeTypeDeviceConfiguration} {
		entity.AddFeature(spine.NewFeatureLocal(uint(index+1), entity, featureType, model.RoleTypeClient))
	}
	client.AddEntity(entity)

	toServer, toClient := &pairedWire{}, &pairedWire{}
	clientReader := client.SetupRemoteDevice(serverKey, toServer.writer(t))
	serverReader := server.SetupRemoteDevice(clientKey, toClient.writer(t))
	t.Cleanup(func() {
		client.RemoveRemoteDevice(serverKey)
		server.RemoveRemoteDevice(clientKey)
	})
	pair := &pairedClient{entity: entity}
	pair.pump = func() []model.CmdType {
		t.Helper()
		var notified []model.CmdType
		for {
			requests, replies := toServer.take(), toClient.take()
			if len(requests)+len(replies) == 0 {
				return notified
			}
			for _, message := range requests {
				serverReader.HandleShipPayloadMessage(message)
			}
			for _, message := range replies {
				var frame model.Datagram
				if err := json.Unmarshal(message, &frame); err != nil {
					t.Fatal(err)
				}
				if classifier := frame.Datagram.Header.CmdClassifier; classifier != nil && *classifier == model.CmdClassifierTypeNotify {
					notified = append(notified, frame.Datagram.Payload.Cmd...)
				}
				clientReader.HandleShipPayloadMessage(message)
			}
		}
	}
	pair.pump()
	device := client.RemoteDeviceForSki(serverKey)
	if device == nil {
		t.Fatal("inverter device missing from discovery")
	}
	pair.remote = device.Entity(served.Address().Entity)
	if pair.remote == nil {
		t.Fatal("inverter entity missing from discovery")
	}
	return pair
}

func (pair *pairedClient) server(t *testing.T, featureType model.FeatureTypeType) spineapi.FeatureRemoteInterface {
	t.Helper()
	feature := pair.remote.FeatureOfTypeAndRole(featureType, model.RoleTypeServer)
	if feature == nil {
		t.Fatalf("%s server missing from discovery", featureType)
	}
	return feature
}

func (pair *pairedClient) client(featureType model.FeatureTypeType) spineapi.FeatureLocalInterface {
	return pair.entity.FeatureOfTypeAndRole(featureType, model.RoleTypeClient)
}

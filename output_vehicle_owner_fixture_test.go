package eebusruntime_test

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const vehicleSeriesDescription = "timeSeriesDescriptionListData"
const vehicleSeriesData = "timeSeriesListData"

func TestOutputVehicleCoordinatedChargingSeriesReachBothRoles(t *testing.T) {
	input := coordinatedSeriesInput()
	service, _ := startVehicleOutput(t, input)
	input.settled(t)
	input.advance(t, "admitted")
	discoveryPeer := newVehicleReader(t, service)
	vehicles := discoveryPeer.discover(t)["EV"]
	if len(vehicles) != 1 {
		t.Fatalf("vehicle entities: %v", vehicles)
	}
	server := discoveryPeer.discovery(t).server(t, vehicles[0], "TimeSeries")

	const descriptions = `{"timeSeriesDescriptionData":[
		{"timeSeriesId":3,"timeSeriesType":"singleDemand","unit":"Wh","timeSeriesWriteable":false},
		{"timeSeriesId":4,"timeSeriesType":"plan","unit":"W","timeSeriesWriteable":false}
	]}`
	const initial = `{"timeSeriesData":[
		{"timeSeriesId":3,"timePeriod":{"startTime":"PT2M","endTime":"PT30M"},
		 "timeSeriesSlot":[{"minValue":{"number":5,"scale":2},"value":{"number":1,"scale":3},"maxValue":{"number":2,"scale":3}}]},
		{"timeSeriesId":4,"timePeriod":{"startTime":"PT4M","endTime":"PT30M"},
		 "timeSeriesSlot":[
			{"timeSeriesSlotId":9,"duration":"PT10M","minValue":{"number":7,"scale":2},"value":{"number":19,"scale":2},"maxValue":{"number":23,"scale":2}},
			{"timeSeriesSlotId":8,"duration":"PT15M","minValue":{"number":6,"scale":2},"value":{"number":17,"scale":2},"maxValue":{"number":21,"scale":2}}
		 ]}
	]}`
	const updated = `{"timeSeriesData":[
		{"timeSeriesId":3,"timePeriod":{"startTime":"PT3M","endTime":"PT40M"},
		 "timeSeriesSlot":[{"minValue":{"number":5,"scale":2},"value":{"number":15,"scale":2},"maxValue":{"number":2,"scale":3}}]},
		{"timeSeriesId":4,"timePeriod":{"startTime":"PT5M","endTime":"PT40M"},
		 "timeSeriesSlot":[
			{"timeSeriesSlotId":8,"duration":"PT15M","minValue":{"number":6,"scale":2},"value":{"number":17,"scale":2},"maxValue":{"number":21,"scale":2}},
			{"timeSeriesSlotId":9,"duration":"PT20M","minValue":{"number":8,"scale":2},"value":{"number":21,"scale":2},"maxValue":{"number":25,"scale":2}}
		 ]}
	]}`
	guard := newCoordinatedSeriesPeer(t, service, "EnergyGuard", 1, 2)
	broker := newCoordinatedSeriesPeer(t, service, "EnergyBroker", 3, 4)
	cem := newCoordinatedSeriesPeer(t, service, "CEM", 5, 6)
	for _, peer := range []*coordinatedSeriesPeer{guard, broker, cem} {
		peer.readSeries(t, server, vehicleSeriesDescription, descriptions)
		peer.readSeries(t, server, vehicleSeriesData, initial)
		peer.subscribeSeries(t, server)
	}

	input.advance(t, "series-update")
	for _, peer := range []*coordinatedSeriesPeer{guard, broker, cem} {
		notice := peer.wire.take(t, "notify", vehicleSeriesData)
		notice.assertHeader(t, server, peer.client, 0)
		assertSeriesJSON(t, "committed notification to "+peer.name, notice.data, updated)
		peer.readSeries(t, server, vehicleSeriesData, updated)
	}
}

func coordinatedSeriesInput() *vehicleCutInput {
	input := newVehicleCutInput()
	_, readOnly := vehicleOwnerSnapshots()
	input.snapshots = map[semreg.Digest][]semreg.Snapshot{"admitted": readOnly, "series-update": readOnly}

	admitted := input.pages["admitted"]
	admitted.Facts = append(admitted.Facts, []graph.LensFact{
		coordinatedSeriesFact("demand.start", "3", "", "12", 1, "unit.second"),
		coordinatedSeriesFact("demand.end", "3", "", "18", 2, "unit.second"),
		coordinatedSeriesFact("demand.minimum_energy", "3", "", "18", 5, "unit.joule"),
		coordinatedSeriesFact("demand.optimum_energy", "3", "", "36", 5, "unit.joule"),
		coordinatedSeriesFact("demand.maximum_energy", "3", "", "72", 5, "unit.joule"),
		coordinatedSeriesFact("plan.start", "4", "", "24", 1, "unit.second"),
		coordinatedSeriesFact("plan.end", "4", "", "18", 2, "unit.second"),
		coordinatedSeriesFact("plan.slot_order", "4", "8", "1", 0, "unit.one"),
		coordinatedSeriesFact("plan.duration", "4", "8", "9", 2, "unit.second"),
		coordinatedSeriesFact("plan.minimum_power", "4", "8", "6", 2, "unit.watt"),
		coordinatedSeriesFact("plan.nominal_power", "4", "8", "17", 2, "unit.watt"),
		coordinatedSeriesFact("plan.maximum_power", "4", "8", "21", 2, "unit.watt"),
		coordinatedSeriesFact("plan.slot_order", "4", "9", "0", 0, "unit.one"),
		coordinatedSeriesFact("plan.duration", "4", "9", "6", 2, "unit.second"),
		coordinatedSeriesFact("plan.minimum_power", "4", "9", "7", 2, "unit.watt"),
		coordinatedSeriesFact("plan.nominal_power", "4", "9", "19", 2, "unit.watt"),
		coordinatedSeriesFact("plan.maximum_power", "4", "9", "23", 2, "unit.watt"),
	}...)
	input.pages["admitted"] = admitted

	update := admitted
	update.Cut = graph.CutRef{CutID: "series-update", Completeness: graph.CutPartial}
	update.Facts = []graph.LensFact{
		coordinatedSeriesFact("demand.start", "3", "", "18", 1, "unit.second"),
		coordinatedSeriesFact("demand.end", "3", "", "24", 2, "unit.second"),
		coordinatedSeriesFact("demand.optimum_energy", "3", "", "54", 5, "unit.joule"),
		coordinatedSeriesFact("plan.start", "4", "", "3", 2, "unit.second"),
		coordinatedSeriesFact("plan.end", "4", "", "24", 2, "unit.second"),
		coordinatedSeriesFact("plan.slot_order", "4", "8", "0", 0, "unit.one"),
		coordinatedSeriesFact("plan.slot_order", "4", "9", "1", 0, "unit.one"),
		coordinatedSeriesFact("plan.duration", "4", "9", "12", 2, "unit.second"),
		coordinatedSeriesFact("plan.minimum_power", "4", "9", "8", 2, "unit.watt"),
		coordinatedSeriesFact("plan.nominal_power", "4", "9", "21", 2, "unit.watt"),
		coordinatedSeriesFact("plan.maximum_power", "4", "9", "25", 2, "unit.watt"),
	}
	energy := input.energyPages["admitted"]
	energy.Cut = update.Cut
	energy.Facts = nil
	input.pages["series-update"], input.energyPages["series-update"] = update, energy
	return input
}

func coordinatedSeriesFact(field, series, slot, coefficient string, exponent int32, unit semreg.DefinitionID) graph.LensFact {
	quantity := func(number string, power int32, unit semreg.DefinitionID) semreg.Value {
		return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: number, Exponent10: power}, Unit: unit,
		}}
	}
	vehicle := "vehicle"
	dimensions := map[string]semreg.Value{
		"vehicle":             {Kind: semreg.ValueText, Text: &vehicle},
		"coordination_series": quantity(series, 0, "unit.one"),
	}
	if slot != "" {
		dimensions["coordination_series_slot"] = quantity(slot, 0, "unit.one")
	}
	return (vehicleTestFact{
		Element: "evse.coordination." + field, Subject: vehicle, Dimensions: dimensions, Value: quantity(coefficient, exponent, unit),
	}).lensFact()
}

type coordinatedSeriesPeer struct {
	*vehicleReader
	client vehicleWireAddress
	wire   *vehicleSeriesWire
}

func newCoordinatedSeriesPeer(t *testing.T, service *eebusservicebridge.Service, actor string, entity, feature uint) *coordinatedSeriesPeer {
	t.Helper()
	name := "synthetic-" + actor
	device := service.LocalDevice()
	wire := &vehicleSeriesWire{}
	reader := &vehicleReader{name: name, receiver: device.SetupRemoteDevice(name, wire), remote: device.RemoteDeviceForSki(name)}
	t.Cleanup(func() { device.RemoveRemoteDeviceConnection(name) })
	source := reader.installVehicleClients(t, "CEM", entity, feature, []string{"TimeSeries"})[0]
	management := vehicleNodeManagement()
	management.Device = source.Device
	announcement := []any{map[string]any{
		"actor":   actor,
		"address": vehicleWireAddress{Entity: source.Entity, Feature: source.Feature},
		"useCaseSupport": []any{map[string]any{
			"useCaseName": "coordinatedEvCharging", "useCaseVersion": "1.0.1",
			"useCaseAvailable": true, "scenarioSupport": []uint{1, 4},
		}},
	}}
	data, err := json.Marshal(announcement)
	if err != nil {
		t.Fatal(err)
	}
	request := reader.settingRequest(t, management, vehicleNodeManagement(), "notify", "nodeManagementUseCaseData",
		map[string]any{"useCaseInformation": announcement})
	reader.receiver.HandleShipPayloadMessage(request)
	stored, err := json.Marshal(reflect.ValueOf(reader.remote).MethodByName("UseCases").Call(nil)[0].Interface())
	if err != nil {
		t.Fatal(err)
	}
	assertSeriesJSON(t, "announced actor for "+name, stored, string(data))
	return &coordinatedSeriesPeer{vehicleReader: reader, client: source, wire: wire}
}

func (p *coordinatedSeriesPeer) readSeries(t *testing.T, server vehicleWireAddress, function, want string) {
	t.Helper()
	request := p.settingRequest(t, p.client, server, "read", function, struct{}{})
	p.receiver.HandleShipPayloadMessage(request)
	reply := p.wire.take(t, "reply", function)
	reply.assertHeader(t, server, p.client, p.counter)
	assertSeriesJSON(t, p.name+" "+function, reply.data, want)
}

func (p *coordinatedSeriesPeer) subscribeSeries(t *testing.T, server vehicleWireAddress) {
	t.Helper()
	management := vehicleNodeManagement()
	management.Device = p.client.Device
	localManagement := vehicleNodeManagement()
	localManagement.Device = server.Device
	request := p.settingRequest(t, management, localManagement, "call", "nodeManagementSubscriptionRequestCall", map[string]any{
		"subscriptionRequest": map[string]any{"clientAddress": p.client, "serverAddress": server, "serverFeatureType": "TimeSeries"},
	})
	p.receiver.HandleShipPayloadMessage(request)
	result := p.wire.take(t, "result", "resultData")
	result.assertHeader(t, localManagement, management, p.counter)
	assertSeriesJSON(t, p.name+" subscription result", result.data, `{"errorNumber":0}`)
}

type vehicleSeriesHeader struct {
	Source      vehicleWireAddress `json:"addressSource"`
	Destination vehicleWireAddress `json:"addressDestination"`
	Classifier  string             `json:"cmdClassifier"`
	Reference   uint64             `json:"msgCounterReference"`
}

type vehicleSeriesMessage struct {
	header vehicleSeriesHeader
	data   json.RawMessage
}

func (m vehicleSeriesMessage) assertHeader(t *testing.T, source, destination vehicleWireAddress, reference uint64) {
	t.Helper()
	if !reflect.DeepEqual(m.header.Source, source) || !reflect.DeepEqual(m.header.Destination, destination) || m.header.Reference != reference {
		t.Fatalf("%s header %+v, want source %+v, destination %+v, reference %d", m.header.Classifier, m.header, source, destination, reference)
	}
}

type vehicleSeriesWire struct {
	mu     sync.Mutex
	frames [][]byte
}

func (w *vehicleSeriesWire) WriteShipMessageWithPayload(payload []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.frames = append(w.frames, append([]byte(nil), payload...))
}

func (w *vehicleSeriesWire) take(t *testing.T, classifier, function string) vehicleSeriesMessage {
	t.Helper()
	w.mu.Lock()
	frames := w.frames
	w.frames = nil
	w.mu.Unlock()

	var matches []vehicleSeriesMessage
	for _, frame := range frames {
		var message struct {
			Datagram struct {
				Header  vehicleSeriesHeader
				Payload struct {
					Cmd []map[string]json.RawMessage
				}
			}
		}
		if err := json.Unmarshal(frame, &message); err != nil {
			t.Fatal(err)
		}
		if message.Datagram.Header.Classifier != classifier {
			continue
		}
		for _, command := range message.Datagram.Payload.Cmd {
			if data, ok := command[function]; ok {
				matches = append(matches, vehicleSeriesMessage{message.Datagram.Header, data})
			}
		}
	}
	if len(matches) != 1 {
		t.Fatalf("got %d %s frames for %s, want one (captured %q)", len(matches), classifier, function, frames)
	}
	return matches[0]
}

func assertSeriesJSON(t *testing.T, label string, got []byte, want string) {
	t.Helper()
	var actual, expected any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatalf("%s: decode actual: %v", label, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("%s: decode expected: %v", label, err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("%s: got %s, want %s", label, got, want)
	}
}

package eebusruntime_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/outputpeer"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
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
	Counter     uint64             `json:"msgCounter"`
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
	outputpeer.FrameCapture
}

func (w *vehicleSeriesWire) take(t *testing.T, classifier, function string) vehicleSeriesMessage {
	t.Helper()
	frames := w.Drain()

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

type vehicleObservingSession struct {
	*vehicleSession
	observer semdriver.ObservationSession
}

// vehicleObservedNative reports the root of the observing session, which the
// observation grant is checked against.
type vehicleObservedNative struct {
	vehicleNative
	root semdriver.NodeRef
}

func (n vehicleObservedNative) Root() semdriver.NodeRef { return n.root }

func (s *vehicleObservingSession) OpenObservation(resource semreg.ResourceID) (semdriver.ObservationPublication, error) {
	return s.observer.OpenObservation(resource)
}

// vehiclePartner is a remote energy device on the wire. It serves its diagnosis
// and reads and writes the vehicle through its own client features.
type vehiclePartner struct {
	*vehicleReader
	wire    *vehicleSeriesWire
	role    string
	support map[string][]uint
	writes  []string
	clients map[string]vehicleWireAddress
	serving vehicleWireAddress
	asked   map[string]vehicleSeriesHeader
	answers []vehicleSeriesMessage
	beats   uint64
	sent    map[string]string
}

func (p *vehiclePartner) install(t *testing.T) {
	t.Helper()
	p.clients = map[string]vehicleWireAddress{}
	var features []map[string]any
	for index, kind := range []string{"LoadControl", "TimeSeries", "IncentiveTable"} {
		address := vehicleWireAddress{Device: p.name, Entity: []uint{1}, Feature: uint(index + 1)}
		p.clients[kind] = address
		features = append(features, map[string]any{"description": map[string]any{
			"featureAddress": address, "featureType": kind, "role": "client",
		}})
	}
	p.serving = vehicleWireAddress{Device: p.name, Entity: []uint{1}, Feature: 4}
	var functions []map[string]any
	for _, function := range []string{togetherHeartbeat, togetherState} {
		functions = append(functions, map[string]any{"function": function, "possibleOperations": map[string]any{"read": map[string]any{}}})
	}
	features = append(features, map[string]any{"description": map[string]any{
		"featureAddress": p.serving, "featureType": "DeviceDiagnosis", "role": "server", "supportedFunction": functions,
	}})
	method := reflect.ValueOf(p.remote).MethodByName("AddEntityAndFeatures")
	arg := reflect.New(method.Type().In(1).Elem())
	data, err := json.Marshal(map[string]any{
		"deviceInformation": map[string]any{"description": map[string]any{"deviceAddress": map[string]any{"device": p.name}}},
		"entityInformation": []any{map[string]any{"description": map[string]any{
			"entityAddress": map[string]any{"entity": []uint{1}}, "entityType": "CEM",
		}}},
		"featureInformation": features,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, arg.Interface()); err != nil {
		t.Fatal(err)
	}
	if out := method.Call([]reflect.Value{reflect.ValueOf(false), arg}); !out[1].IsNil() {
		t.Fatalf("installing the %s partner: %v", p.role, out[1].Interface())
	}
}

func (p *vehiclePartner) management() vehicleWireAddress {
	management := vehicleNodeManagement()
	management.Device = p.name
	return management
}

func (p *vehiclePartner) announce(t *testing.T, support map[string][]uint) {
	t.Helper()
	var names []string
	for name := range support {
		names = append(names, name)
	}
	slices.Sort(names)
	var rows []any
	for _, name := range names {
		rows = append(rows, map[string]any{"useCaseName": name, "useCaseVersion": "1.0.1",
			"useCaseAvailable": true, "scenarioSupport": support[name]})
	}
	p.receiver.HandleShipPayloadMessage(p.settingRequest(t, p.management(), vehicleNodeManagement(), "notify", "nodeManagementUseCaseData",
		map[string]any{"useCaseInformation": []any{map[string]any{
			"actor": p.actor(), "address": map[string]any{"entity": []uint{1}}, "useCaseSupport": rows,
		}}}))
}

func (p *vehiclePartner) actor() string {
	return map[string]string{togetherGuard: "EnergyGuard", togetherBroker: "EnergyBroker", togetherCEM: "CEM"}[p.role]
}

// pump sorts the captured frames into diagnosis requests and answers.
func (p *vehiclePartner) pump(t *testing.T) {
	t.Helper()
	for _, frame := range p.wire.Drain() {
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
		header := message.Datagram.Header
		for _, command := range message.Datagram.Payload.Cmd {
			for function, data := range command {
				switch {
				case header.Classifier == "read" && (function == togetherHeartbeat || function == togetherState):
					p.asked[function] = header
				case header.Classifier == "reply" || header.Classifier == "result":
					p.answers = append(p.answers, vehicleSeriesMessage{header, data})
				}
			}
		}
	}
}

// answer waits for the reply or the result of the latest request.
func (p *vehiclePartner) answer(t *testing.T, classifier string) json.RawMessage {
	t.Helper()
	deadline := time.Now().Add(familyPhaseTimeout)
	for {
		p.pump(t)
		for _, message := range p.answers {
			if message.header.Classifier == classifier && message.header.Reference == p.counter {
				p.answers = nil
				return message.data
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s got no %s for request %d", p.role, classifier, p.counter)
		}
		time.Sleep(time.Millisecond)
	}
}

func (p *vehiclePartner) read(t *testing.T, destination vehicleWireAddress, function string, result any) {
	t.Helper()
	p.receiver.HandleShipPayloadMessage(p.settingRequest(t, p.management(), destination, "read", function, struct{}{}))
	if err := json.Unmarshal(p.answer(t, "reply"), result); err != nil {
		t.Fatalf("decode %s reply: %v", function, err)
	}
}

func (p *vehiclePartner) useCases(t *testing.T, address []uint) map[string][]uint {
	t.Helper()
	var data vehicleUseCaseList
	p.read(t, vehicleNodeManagement(), "nodeManagementUseCaseData", &data)
	return data.vehicle(t, address)
}

func (p *vehiclePartner) requireResult(t *testing.T, accept bool, what string) {
	t.Helper()
	var result struct {
		Number int    `json:"errorNumber"`
		Reason string `json:"description"`
	}
	if err := json.Unmarshal(p.answer(t, "result"), &result); err != nil {
		t.Fatal(err)
	}
	if (result.Number == 0) != accept {
		t.Fatalf("%s %s accepted=%t, got %+v", p.role, what, accept, result)
	}
}

func (p *vehiclePartner) bind(t *testing.T, server vehicleWireAddress, kind string) {
	t.Helper()
	p.receiver.HandleShipPayloadMessage(p.settingRequest(t, p.management(), vehicleNodeManagement(), "call", "nodeManagementBindingRequestCall",
		map[string]any{"bindingRequest": map[string]any{"clientAddress": p.clients[kind], "serverAddress": server, "serverFeatureType": kind}}))
	p.requireResult(t, true, kind+" binding")
}

func (p *vehiclePartner) write(t *testing.T, server vehicleWireAddress, kind string, write vehicleTestWrite, accept bool) {
	t.Helper()
	p.receiver.HandleShipPayloadMessage(p.settingRequest(t, p.clients[kind], server, "write", write.Function, write.Payload, write.Filter))
	p.requireResult(t, accept, write.Operation)
}

func (p *vehiclePartner) nextHeartbeat(timeout int) json.RawMessage {
	p.beats++
	p.sent["timestamp"], p.sent["counter"] = "stated", strconv.FormatUint(p.beats, 10)
	// A timeout beyond every limit of the partner's use cases is not published.
	limit := map[string]int{togetherGuard: 60, togetherBroker: 60, togetherCEM: 4}[p.role]
	delete(p.sent, "timeout")
	if timeout <= limit {
		p.sent["timeout"] = strconv.Itoa(timeout)
	}
	return json.RawMessage(fmt.Sprintf(`{"timestamp":"2000-01-01T00:00:21Z","heartbeatCounter":%d,"heartbeatTimeout":"PT%dS"}`, p.beats, timeout))
}

func (p *vehiclePartner) nextState(state, code string) json.RawMessage {
	data := map[string]string{}
	delete(p.sent, "operating_state")
	delete(p.sent, "last_error_code")
	if state != "" {
		data["operatingState"], p.sent["operating_state"] = state, "normal_operation"
	}
	if code != "" {
		data["lastErrorCode"], p.sent["last_error_code"] = code, code
	}
	raw, _ := json.Marshal(data)
	return raw
}

func (p *vehiclePartner) heartbeat(t *testing.T, timeout int) {
	t.Helper()
	p.send(t, "notify", togetherHeartbeat, p.nextHeartbeat(timeout))
}

func (p *vehiclePartner) state(t *testing.T, state, code string) {
	t.Helper()
	p.send(t, "notify", togetherState, p.nextState(state, code))
}

// send answers or notifies the diagnosis client that read function.
func (p *vehiclePartner) send(t *testing.T, classifier, function string, data json.RawMessage) {
	t.Helper()
	asked := p.asked[function]
	p.counter++
	header := map[string]any{"addressSource": p.serving, "addressDestination": asked.Source,
		"msgCounter": p.counter, "cmdClassifier": classifier}
	if classifier == "reply" {
		header["msgCounterReference"] = asked.Counter
	}
	request, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": header, "payload": map[string]any{"cmd": []map[string]any{{function: data}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p.receiver.HandleShipPayloadMessage(request)
}

// togetherPeerFacts returns the partner diagnosis the SemReg lenses hold for
// the vehicle, as lens facts and as the value of each role and field.
func togetherPeerFacts(t *testing.T, session semdriver.Session) ([]graph.LensFact, map[string]map[string]string) {
	t.Helper()
	input := session.SemanticInput()
	cut, err := input.Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	// The car is linked to its connector in the plane that the composition lens
	// walks.
	const lens = "lens.equipment_composition"
	page, err := input.RetrieveLens(context.Background(), cut.Ref, graph.LensRequest{
		Lens: lens, Entry: graph.EntryPoint{Kind: graph.EntryLensRoots, Lens: lens},
		Direction: graph.DirectionOutgoing, Depth: 8, PageSize: graph.MaxPageSize,
	})
	if err != nil {
		t.Fatal(err)
	}
	var facts []graph.LensFact
	stated := map[string]map[string]string{}
	for _, fact := range page.Facts {
		field, ok := strings.CutPrefix(string(fact.Key.FactID), "evse.coordination.peer.")
		if !ok || fact.Subject != "vehicle" || len(fact.Candidates) != 1 || fact.Candidates[0].Value == nil {
			continue
		}
		role := fact.Key.Dimensions[0].Value.Symbol.Token
		if stated[role] == nil {
			stated[role] = map[string]string{}
		}
		switch value := *fact.Candidates[0].Value; value.Kind {
		case semreg.ValueQuantity:
			stated[role][field] = value.Quantity.Number.Coefficient + strings.Repeat("0", int(value.Quantity.Number.Exponent10))
		case semreg.ValueSymbol:
			stated[role][field] = value.Symbol.Token
		case semreg.ValueText:
			stated[role][field] = *value.Text
		default:
			stated[role][field] = "stated"
		}
		facts = append(facts, fact)
	}
	return facts, stated
}

// openTogetherObserver opens a real SemReg observation session for the output
// instance, with a grant for each partner role of the vehicle.
func openTogetherObserver(t *testing.T) semdriver.ObservationSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), familyPhaseTimeout)
	t.Cleanup(cancel)
	proof := semreg.EvidenceRef{
		Owner: "owner.test", Kind: "evidence.test", Contract: "test.evidence/v1",
		Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("synthetic vehicle")))),
		Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
	sessions := make(chan semdriver.Session, 1)
	owner := togetherFactory{kind: "fixture.together", start: func(ctx context.Context, session semdriver.Session) error {
		tx, err := session.Publisher().Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Abort(ctx) }()
		if err := tx.Stage(togetherOwnerBatch(t, proof)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}}
	observer := togetherFactory{kind: driver.Kind, start: func(_ context.Context, session semdriver.Session) error {
		sessions <- session
		return nil
	}}
	ownerRef := life.Ref{Driver: owner.kind, Instance: "vehicles"}
	observerRef := life.Ref{Driver: observer.kind, Instance: "test.vehicle"}
	const dimension = "evse.dimension.coordination_peer_role"
	subject := "vehicle"
	var keys []semreg.FactKey
	for _, role := range []string{togetherGuard, togetherBroker, togetherCEM} {
		for _, field := range []string{"counter", "timeout", "timestamp", "operating_state", "last_error_code"} {
			keys = append(keys, semreg.FactKey{
				PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: semreg.DefinitionID("evse.coordination.peer." + field),
				Dimensions: []semreg.Dimension{
					{ID: dimension, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: dimension, Token: role, Known: true}}},
					{ID: "evse.dimension.vehicle", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}},
				},
			})
		}
	}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "test", BridgeID: "bridge.eebus", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{
			{Kind: ownerRef.Driver, Instance: ownerRef.Instance, Enabled: true},
			{Kind: observerRef.Driver, Instance: observerRef.Instance, Enabled: true},
		},
		ObservationGrants: []runtime.ObservationGrant{{
			Owner: ownerRef, Observer: observerRef, Resource: "vehicle", Keys: keys, Priority: 10,
			Freshness: semreg.FreshnessPolicy{PolicyID: "fresh.fixture", Version: "1.0.0", FreshForNS: "600000000000",
				RetainForNS: "1200000000000", MaxWallUncertaintyNS: "1000000000"},
		}},
	}, owner, observer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case session := <-sessions:
		observing, ok := session.(semdriver.ObservationSession)
		if !ok {
			t.Fatal("the host gave no observation session")
		}
		return observing
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil
	}
}

// togetherOwnerBatch is the vehicle on a connector of one charger, so the
// composition lens reaches it.
func togetherOwnerBatch(t *testing.T, proof semreg.EvidenceRef) semreg.PublicationBatch {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	origin := func(id string) semreg.OriginRef {
		return semreg.OriginRef{OriginID: semreg.OriginID("origin:" + id), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{proof}}
	}
	batch := semreg.PublicationBatch{SourceUpserts: []semreg.SourceDescriptor{{
		ProtocolID: "protocol.fixture", ProfileID: "profile.fixture", ProfileVersion: "1.0.0", State: semreg.SourceCurrent,
		RegistryEvidence: proof, StartedAt: semreg.TimePoint{ClockID: "clock.utc", UnixNanoseconds: "946684800000000000", UncertaintyNS: "0"}, Revision: "1",
	}}}
	for _, row := range []struct{ id, kind, parent string }{
		{"bay-a", "resource.evse", "station"}, {"connector-a", "resource.connector", "bay-a"},
		{"station", "resource.charging_station", ""}, {"vehicle", "resource.vehicle", ""},
	} {
		class, ok := catalog.ResourceKindClass(semreg.DefinitionID(row.kind))
		if !ok {
			t.Fatalf("no class for %s", row.kind)
		}
		slot := row.id
		anchor := semreg.ResourceAnchor{Class: class, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{proof}}
		if parent := semreg.ResourceID(row.parent); class != semreg.AnchorEquipment {
			anchor.Parent = &parent
		}
		batch.ResourceUpserts = append(batch.ResourceUpserts, semreg.Resource{
			ResourceID: semreg.ResourceID(row.id), Kind: semreg.DefinitionID(row.kind), State: semreg.ResourceCurrent, Revision: "1",
			Anchor: anchor, Origin: origin(row.id),
		})
	}
	for _, row := range []struct{ id, from, to string }{
		{"evse.relation.asset_evse", "station", "bay-a"},
		{"evse.relation.connector_vehicle", "connector-a", "vehicle"},
		{"evse.relation.evse_connector", "bay-a", "connector-a"},
	} {
		batch.RelationUpserts = append(batch.RelationUpserts, semreg.RelationInstance{
			Definition: semreg.PackElement(vehicleDefinition(strings.TrimPrefix(row.id, "evse."))),
			From:       semreg.ResourceID(row.from), To: semreg.ResourceID(row.to), State: semreg.LinkQualified, Revision: "1",
			BasisClass: semreg.RelationConfiguration, Basis: []semreg.EvidenceRef{proof}, Origin: origin(row.from),
		})
	}
	return batch
}

type togetherFactory struct {
	kind  semdriver.DriverKind
	start func(context.Context, semdriver.Session) error
}

func (f togetherFactory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{f.kind}}
}
func (f togetherFactory) Plan(config semdriver.Config) ([]semdriver.InstancePlan, error) {
	return []semdriver.InstancePlan{{Driver: f.kind, Instance: semdriver.InstanceKey(config.Instance)}}, nil
}
func (f togetherFactory) Construct(context.Context, semdriver.InstancePlan) (semdriver.Instance, error) {
	return f, nil
}
func (f togetherFactory) Start(ctx context.Context, session semdriver.Session) error {
	return f.start(ctx, session)
}
func (togetherFactory) FenceWithdrawal() {}
func (togetherFactory) Stop(context.Context) semdriver.CloseReport {
	return semdriver.CloseReport{Confirmed: true}
}

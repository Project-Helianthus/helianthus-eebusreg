package outputpeer

import (
	"context"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/ev"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	managedVehicleA        semreg.ResourceID = "resource:vehicle:first"
	managedVehicleB        semreg.ResourceID = "resource:vehicle:second"
	guardRole                                = "energy_guard"
	brokerRole                               = "energy_broker"
	cemRole                                  = "cem"
	overloadUseCase                          = model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment
	selfConsumptionUseCase                   = model.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging
	coordinationUseCase                      = model.UseCaseNameTypeCoordinatedEVCharging
	heartbeatFunction                        = model.FunctionTypeDeviceDiagnosisHeartbeatData
	stateFunction                            = model.FunctionTypeDeviceDiagnosisStateData
)

func TestManagedVehicleDiagnosisPublishesDedicatedRoles(t *testing.T) {
	f := newManagedDiagnosisFixture(t)
	guard := f.peer(t, "guard", 7, 2, f.first)
	broker := f.peer(t, "broker", 8, 3, f.first)
	announceWireDiagnosis(t, guard.server, model.UseCaseActorTypeEnergyGuard, wireDiagnosisSupport(overloadUseCase, 2, 3))
	announceWireDiagnosis(t, broker.server, model.UseCaseActorTypeEnergyBroker, wireDiagnosisSupport(coordinationUseCase, 6, 8))
	guard.subscription(t)
	broker.subscription(t)

	guard.reply(t, heartbeatFunction, diagnosisHeartbeat(1, 21, "PT4S"))
	guard.reply(t, stateFunction, diagnosisState(model.DeviceDiagnosisOperatingStateTypeFailure, ""))
	broker.reply(t, heartbeatFunction, diagnosisHeartbeat(2, 31, "PT60S"))
	broker.reply(t, stateFunction, diagnosisState(model.DeviceDiagnosisOperatingStateTypeFailure, "broker-initial"))
	f.expect(t, managedVehicleA, guardRole)
	f.expect(t, managedVehicleA, guardRole)
	f.expect(t, managedVehicleA, brokerRole)
	f.expect(t, managedVehicleA, brokerRole)
	f.assertCut(t, diagnosisWant{managedVehicleA, guardRole, 1, 21, 4, "failure", ""},
		diagnosisWant{managedVehicleA, brokerRole, 2, 31, 60, "failure", "broker-initial"})
	f.assertReadiness(t, f.first, "overloadProtectionByEvChargingCurrentCurtailment scenario 1",
		"coordinatedEvCharging scenario 5", "coordinatedEvCharging scenario 7")

	guard.notify(t, diagnosisHeartbeat(3, 22, "PT3S"))
	guard.notify(t, diagnosisState(model.DeviceDiagnosisOperatingStateTypeNormalOperation, "guard-update"))
	broker.notify(t, diagnosisHeartbeat(4, 32, "PT59S"))
	broker.notify(t, diagnosisState(model.DeviceDiagnosisOperatingStateTypeNormalOperation, "broker-initial"))
	f.expect(t, managedVehicleA, guardRole)
	f.expect(t, managedVehicleA, guardRole)
	f.expect(t, managedVehicleA, brokerRole)
	f.expect(t, managedVehicleA, brokerRole)
	f.assertCut(t, diagnosisWant{managedVehicleA, guardRole, 3, 22, 3, "normal_operation", "guard-update"},
		diagnosisWant{managedVehicleA, brokerRole, 4, 32, 59, "normal_operation", "broker-initial"})
}

func TestManagedVehicleDiagnosisPublishesCoordinatedGuard(t *testing.T) {
	f := newManagedDiagnosisFixture(t)
	guard := f.peer(t, "guard", 7, 2, f.first)
	announceWireDiagnosis(t, guard.server, model.UseCaseActorTypeEnergyGuard, wireDiagnosisSupport(coordinationUseCase, 5, 7))
	guard.subscription(t)
	guard.reply(t, heartbeatFunction, diagnosisHeartbeat(5, 41, "PT60S"))
	guard.reply(t, stateFunction, diagnosisState(model.DeviceDiagnosisOperatingStateTypeFailure, "guard-initial"))
	f.expect(t, managedVehicleA, guardRole)
	f.expect(t, managedVehicleA, guardRole)
	f.assertCut(t, diagnosisWant{managedVehicleA, guardRole, 5, 41, 60, "failure", "guard-initial"})

	guard.notify(t, diagnosisHeartbeat(6, 42, "PT59S"))
	guard.notify(t, diagnosisState(model.DeviceDiagnosisOperatingStateTypeNormalOperation, "guard-initial"))
	f.expect(t, managedVehicleA, guardRole)
	f.expect(t, managedVehicleA, guardRole)
	f.assertCut(t, diagnosisWant{managedVehicleA, guardRole, 6, 42, 59, "normal_operation", "guard-initial"})
}

func TestManagedVehicleDiagnosisPublishesCombinedRolesAndFencesSuccessor(t *testing.T) {
	f := newManagedDiagnosisFixture(t)
	guard := f.peer(t, "guard", 7, 2, f.first)
	cem := f.peer(t, "cem", 9, 4, f.second)
	announceWireDiagnosis(t, guard.server, model.UseCaseActorTypeEnergyGuard, wireDiagnosisSupport(overloadUseCase, 2))
	guard.subscription(t)
	guard.reply(t, heartbeatFunction, diagnosisHeartbeat(7, 51, "PT4S"))
	f.expect(t, managedVehicleA, guardRole)
	otherVehicle := diagnosisWant{managedVehicleA, guardRole, 7, 51, 4, "", ""}

	announceWireDiagnosis(t, cem.server, model.UseCaseActorTypeCEM, wireDiagnosisSupport(selfConsumptionUseCase, 2),
		wireDiagnosisSupport(coordinationUseCase, 5, 6))
	cem.subscription(t)
	cem.reply(t, heartbeatFunction, diagnosisHeartbeat(8, 61, "PT4S"))
	f.expectCombined(t)
	f.assertCombinedCut(t, otherVehicle, diagnosisWant{second: 8, counter: 61, timeout: 4})
	cem.noRequests(t)

	announceCombinedDiagnosis(t, cem)
	cem.reply(t, stateFunction, diagnosisState(model.DeviceDiagnosisOperatingStateTypeFailure, "cem-initial"))
	f.expectCombined(t)
	f.assertCombinedCut(t, otherVehicle, diagnosisWant{second: 8, counter: 61, timeout: 4, state: "failure", code: "cem-initial"})
	cem.noRequests(t)
	f.assertReadiness(t, f.second, "optimizationOfSelfConsumptionDuringEvCharging scenario 1")

	cem.notify(t, diagnosisHeartbeat(9, 62, "PT5S"))
	f.expectCombined(t)
	f.assertCut(t, otherVehicle,
		diagnosisWant{managedVehicleB, cemRole, 9, 62, 0, "failure", "cem-initial"},
		diagnosisWant{managedVehicleB, guardRole, 9, 62, 5, "failure", "cem-initial"},
		diagnosisWant{managedVehicleB, brokerRole, 9, 62, 5, "failure", "cem-initial"})
	cem.notify(t, diagnosisState(model.DeviceDiagnosisOperatingStateTypeNormalOperation, ""))
	f.expectCombined(t)
	f.assertReadiness(t, f.second, "optimizationOfSelfConsumptionDuringEvCharging scenario 1",
		"optimizationOfSelfConsumptionDuringEvCharging scenario 2", "coordinatedEvCharging scenario 7",
		"coordinatedEvCharging scenario 8")

	f.device.RemoveRemoteDevice("cem")
	successor := f.peer(t, "cem", 9, 4, f.second)
	announceCombinedDiagnosis(t, successor)
	successor.subscription(t)
	successor.reply(t, heartbeatFunction, diagnosisHeartbeat(10, 71, "PT4S"))
	f.expectCombined(t)
	f.assertCombinedCut(t, otherVehicle, diagnosisWant{second: 10, counter: 71, timeout: 4})
	successor.reply(t, stateFunction, diagnosisState(model.DeviceDiagnosisOperatingStateTypeFailure, "successor-initial"))
	f.expectCombined(t)

	cem.notify(t, diagnosisState(model.DeviceDiagnosisOperatingStateTypeNormalOperation, "predecessor"))
	spine.Events.Publish(spineapi.EventPayload{
		Ski: "cem", Device: cem.server.Device(), EventType: spineapi.EventTypeDeviceChange, ChangeType: spineapi.ElementChangeRemove,
	})
	successor.notify(t, diagnosisHeartbeat(11, 72, "PT3S"))
	f.expectDisconnect(t, cem.server.Device())
	f.expectCombined(t)
	f.assertCombinedCut(t, otherVehicle, diagnosisWant{second: 11, counter: 72, timeout: 3, state: "failure", code: "successor-initial"})
	successor.notify(t, diagnosisState(model.DeviceDiagnosisOperatingStateTypeNormalOperation, "successor-initial"))
	f.expectCombined(t)
	f.assertCombinedCut(t, otherVehicle, diagnosisWant{second: 11, counter: 72, timeout: 3, state: "normal_operation", code: "successor-initial"})
	successor.noRequests(t)
}

type managedDiagnosisVehicle struct {
	resource semreg.ResourceID
	letter   string
	path     []model.AddressEntityType
	options  wirePeerOptions
}

type managedDiagnosisEvent struct {
	resource semreg.ResourceID
	event    Observation
	err      error
}

type managedDiagnosisFixture struct {
	ctx           context.Context
	session       semdriver.Session
	device        spineapi.DeviceLocalInterface
	node          *eebusfacade.OutputNode
	events        chan managedDiagnosisEvent
	first, second managedDiagnosisVehicle
}

// Bound each handshake, publication, and cut capture independently. This
// fixture runs many separate SemReg commits in one connection lifecycle.
const managedDiagnosisOperationTimeout = 45 * time.Second

func newManagedDiagnosisFixture(t *testing.T) *managedDiagnosisFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	keys := make(map[semreg.ResourceID][]semreg.FactKey)
	for vehicle, roles := range map[semreg.ResourceID][]string{
		managedVehicleA: {guardRole, brokerRole},
		managedVehicleB: {cemRole, guardRole, brokerRole},
	} {
		for _, role := range roles {
			keys[vehicle] = append(keys[vehicle], fixtureDiagnosisKeys(vehicle, role, "timestamp", "counter", "timeout", "operating_state", "last_error_code")...)
		}
	}
	session := openGrantedFixtureObserver(t, ctx, keys)
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "offline-vehicle-diagnosis", ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"), ListenPort: 4711,
	}, strings.Repeat("01", 16))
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
	f := &managedDiagnosisFixture{ctx: ctx, session: session, device: service.LocalDevice(), node: node, events: make(chan managedDiagnosisEvent, 64)}
	publisher := NewPublisher(session.(semdriver.ObservationSession))
	f.first = f.serve(t, publisher, managedVehicleA, "b", 3, []wirePeerSelector{
		{Role: guardRole, RemoteSKI: "guard", RemoteEntity: []uint{7}},
		{Role: brokerRole, RemoteSKI: "broker", RemoteEntity: []uint{8}},
	})
	f.second = f.serve(t, publisher, managedVehicleB, "c", 4, []wirePeerSelector{
		{Role: cemRole, RemoteSKI: "cem", RemoteEntity: []uint{9}},
		{Role: guardRole, RemoteSKI: "cem", RemoteEntity: []uint{9}},
		{Role: brokerRole, RemoteSKI: "cem", RemoteEntity: []uint{9}},
	})
	return f
}

func (f *managedDiagnosisFixture) serve(t *testing.T, publisher *Publisher, resource semreg.ResourceID, letter string, id model.AddressEntityType, peers []wirePeerSelector) managedDiagnosisVehicle {
	t.Helper()
	if err := f.node.AddEntity("EV", letter, "a"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.node.RemoveEntity(letter) })
	options := wirePeerOptions{
		Owner: string(resource), Peers: peers,
		Observe: func(event Observation) {
			ctx, cancel := context.WithTimeout(f.ctx, managedDiagnosisOperationTimeout)
			defer cancel()
			publisher.mu.Lock()
			err := publisher.publish(ctx, resource, event)
			publisher.mu.Unlock()
			f.events <- managedDiagnosisEvent{resource, event, err}
		},
		PeerCurrent: func(role string, connection any, route string, fields ...string) bool {
			return publisher.Current(resource, role, connection, route, fields...)
		},
	}
	if _, err := ev.Serve(f.node, letter, "a", nil, options); err != nil {
		t.Fatal(err)
	}
	return managedDiagnosisVehicle{resource, letter, []model.AddressEntityType{2, id}, options}
}

func (f *managedDiagnosisFixture) expect(t *testing.T, vehicle semreg.ResourceID, roles ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, managedDiagnosisOperationTimeout)
	defer cancel()
	for range roles {
		select {
		case received := <-f.events:
			if received.err != nil {
				t.Fatalf("publish %s/%s diagnosis: %v", received.resource, received.event.Role, received.err)
			}
			index := slices.Index(roles, received.event.Role)
			if received.resource != vehicle || index < 0 || received.event.Ended {
				t.Fatalf("unexpected diagnosis of %s/%s (ended %t), want %s and remaining roles %v", received.resource, received.event.Role, received.event.Ended, vehicle, roles)
			}
			roles = slices.Delete(roles, index, index+1)
		case <-ctx.Done():
			t.Fatalf("no diagnosis of %s roles %v: %v", vehicle, roles, ctx.Err())
		}
	}
}

func (f *managedDiagnosisFixture) expectCombined(t *testing.T) {
	t.Helper()
	f.expect(t, managedVehicleB, cemRole, guardRole, brokerRole)
}

func (f *managedDiagnosisFixture) expectDisconnect(t *testing.T, old spineapi.DeviceRemoteInterface) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, managedDiagnosisOperationTimeout)
	defer cancel()
	for _, role := range []string{cemRole, guardRole, brokerRole} {
		select {
		case received := <-f.events:
			if received.err != nil {
				t.Fatalf("publish %s/%s diagnosis: %v", received.resource, received.event.Role, received.err)
			}
			if received.resource != managedVehicleB || received.event.Role != role || received.event.Connection != old || !received.event.Ended {
				t.Fatalf("expected predecessor disconnect for %s, got %+v", role, received)
			}
		case <-ctx.Done():
			t.Fatal("no predecessor disconnect:", ctx.Err())
		}
	}
}

type managedWireDiagnosisPeer struct {
	ctx    context.Context
	device spineapi.DeviceLocalInterface
	server spineapi.FeatureRemoteInterface
	sender *wireDiagnosisSender
	client *model.FeatureAddressType
}

func (f *managedDiagnosisFixture) peer(t *testing.T, ski string, entity model.AddressEntityType, feature uint, vehicle managedDiagnosisVehicle) *managedWireDiagnosisPeer {
	t.Helper()
	server, sender := newWireDiagnosisPeer(t, f.device, ski, entity, feature, heartbeatFunction, stateFunction)
	client := f.device.Entity(vehicle.path).FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	return &managedWireDiagnosisPeer{f.ctx, f.device, server, sender, client.Address()}
}

func announceCombinedDiagnosis(t *testing.T, p *managedWireDiagnosisPeer) {
	t.Helper()
	announceWireDiagnosis(t, p.server, model.UseCaseActorTypeCEM, wireDiagnosisSupport(selfConsumptionUseCase, 2, 3),
		wireDiagnosisSupport(coordinationUseCase, 5, 6, 7, 8))
}

func (p *managedWireDiagnosisPeer) subscription(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, managedDiagnosisOperationTimeout)
	defer cancel()
	select {
	case address := <-p.sender.subscriptions:
		if !reflect.DeepEqual(&address, p.server.Address()) {
			t.Fatalf("subscribed to %v, want %v", address, p.server.Address())
		}
		if p.device.BindingManager().HasLocalFeatureRemoteBinding(p.client, p.server.Address()) {
			t.Fatal("diagnosis acquired a write binding")
		}
	case <-ctx.Done():
		t.Fatal("no diagnosis subscription:", ctx.Err())
	}
}

func (p *managedWireDiagnosisPeer) reply(t *testing.T, function model.FunctionType, cmd model.CmdType) {
	t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, managedDiagnosisOperationTimeout)
	defer cancel()
	select {
	case read := <-p.sender.reads:
		if read.function != function || !reflect.DeepEqual(&read.source, p.client) || !reflect.DeepEqual(&read.destination, p.server.Address()) {
			t.Fatalf("read for %s from %v to %v, want %s from %v to %v", read.function, read.source, read.destination, function, p.client, p.server.Address())
		}
		p.send(t, model.CmdClassifierTypeReply, &read.counter, cmd)
	case <-ctx.Done():
		t.Fatal("no diagnosis read for", function, ctx.Err())
	}
}

func (p *managedWireDiagnosisPeer) notify(t *testing.T, cmd model.CmdType) {
	t.Helper()
	p.send(t, model.CmdClassifierTypeNotify, nil, cmd)
}

func (p *managedWireDiagnosisPeer) send(t *testing.T, classifier model.CmdClassifierType, reference *model.MsgCounterType, cmd model.CmdType) {
	t.Helper()
	err := p.device.ProcessCmd(model.DatagramType{
		Header: model.HeaderType{
			AddressSource: p.server.Address(), AddressDestination: p.client, CmdClassifier: &classifier, MsgCounterReference: reference,
		},
		Payload: model.PayloadType{Cmd: []model.CmdType{cmd}},
	}, p.server.Device())
	if err != nil {
		t.Fatal(err)
	}
}

func (p *managedWireDiagnosisPeer) noRequests(t *testing.T) {
	t.Helper()
	if len(p.sender.subscriptions) != 0 || len(p.sender.reads) != 0 {
		t.Fatalf("extra discovery traffic: %d subscriptions, %d reads", len(p.sender.subscriptions), len(p.sender.reads))
	}
}

func diagnosisHeartbeat(second, counter uint64, timeout model.DurationType) model.CmdType {
	return model.CmdType{DeviceDiagnosisHeartbeatData: &model.DeviceDiagnosisHeartbeatDataType{
		Timestamp:        wirePeerPtr(model.AbsoluteOrRelativeTimeType(fmt.Sprintf("2000-01-01T00:00:%02dZ", second))),
		HeartbeatCounter: &counter, HeartbeatTimeout: &timeout,
	}}
}

func diagnosisState(state model.DeviceDiagnosisOperatingStateType, code string) model.CmdType {
	data := &model.DeviceDiagnosisStateDataType{OperatingState: &state}
	if code != "" {
		data.LastErrorCode = wirePeerPtr(model.LastErrorCodeType(code))
	}
	return model.CmdType{DeviceDiagnosisStateData: data}
}

type diagnosisWant struct {
	vehicle                  semreg.ResourceID
	role                     string
	second, counter, timeout uint64
	state, code              string
}

func (f *managedDiagnosisFixture) assertCombinedCut(t *testing.T, other diagnosisWant, shared diagnosisWant) {
	t.Helper()
	want := []diagnosisWant{other}
	shared.vehicle = managedVehicleB
	for _, role := range []string{cemRole, guardRole, brokerRole} {
		shared.role = role
		want = append(want, shared)
	}
	f.assertCut(t, want...)
}

func (f *managedDiagnosisFixture) assertCut(t *testing.T, want ...diagnosisWant) {
	t.Helper()
	type expectedFact struct {
		key   semreg.FactKey
		value semreg.Value
	}
	id := func(key semreg.FactKey) string {
		return fmt.Sprintf("%s/%s/%s", *key.Dimensions[1].Value.Text, key.Dimensions[0].Value.Symbol.Token, key.FactID)
	}
	expected := make(map[string]expectedFact)
	for _, peer := range want {
		for field, value := range peer.values() {
			key := fixtureDiagnosisKeys(peer.vehicle, peer.role, field)[0]
			expected[id(key)] = expectedFact{key, value}
		}
	}
	bindings := make(map[semreg.NativeBindingID]string)
	for _, fact := range f.facts(t) {
		name := id(fact.Key)
		value, ok := expected[name]
		if !ok || !reflect.DeepEqual(fact.Key, value.key) || fact.Value == nil || !reflect.DeepEqual(*fact.Value, value.value) {
			t.Fatalf("unexpected fact %s: got %+v, want %+v", name, fact.Value, value.value)
		}
		if fact.Quality.Assertion != semreg.AssertionObserved || fact.Quality.Qualification != semreg.QualificationQualified ||
			fact.Quality.Promotion != semreg.PromotionPromoted || fact.BindingID == nil || len(fact.Evidence) != 1 {
			t.Fatalf("diagnosis lost qualification or native evidence: %+v", fact)
		}
		route, _, _ := strings.Cut(name, "/evse.coordination.peer.")
		if prior, ok := bindings[*fact.BindingID]; ok && prior != route {
			t.Fatalf("native binding shared between %s and %s", prior, route)
		}
		bindings[*fact.BindingID] = route
		delete(expected, name)
	}
	if len(expected) != 0 {
		missing := make([]string, 0, len(expected))
		for name := range expected {
			missing = append(missing, name)
		}
		slices.Sort(missing)
		t.Fatalf("missing diagnosis facts: %v", missing)
	}
}

func (f *managedDiagnosisFixture) facts(t *testing.T) []semreg.FactCandidate {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, managedDiagnosisOperationTimeout)
	defer cancel()
	cut, err := f.session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var facts []semreg.FactCandidate
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			if len(envelope.Candidates) != 1 {
				t.Fatalf("expected one candidate per granted fact: %+v", envelope)
			}
			facts = append(facts, envelope.Candidates[0])
		}
	}
	return facts
}

func (p diagnosisWant) values() map[string]semreg.Value {
	values := map[string]semreg.Value{
		"timestamp": {Kind: semreg.ValueTime, Time: &semreg.TimePoint{ClockID: "clock.utc", UnixNanoseconds: semreg.Int64(strconv.FormatUint(946684800000000000+p.second*1000000000, 10)), UncertaintyNS: "0"}},
		"counter":   diagnosisQuantity(p.counter, "unit.one"),
	}
	if p.timeout != 0 {
		values["timeout"] = diagnosisQuantity(p.timeout, "unit.second")
	}
	if p.state != "" {
		values["operating_state"] = semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
			Namespace: "evse.coordination.peer.operating_state", Token: p.state, Known: true,
		}}
	}
	if p.code != "" {
		values["last_error_code"] = semreg.Value{Kind: semreg.ValueText, Text: &p.code}
	}
	return values
}

func diagnosisQuantity(n uint64, unit semreg.DefinitionID) semreg.Value {
	var exponent int32
	for n != 0 && n%10 == 0 {
		n /= 10
		exponent++
	}
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: strconv.FormatUint(n, 10), Exponent10: exponent}, Unit: unit,
	}}
}

type managedDiagnosisFact = struct {
	Element       string
	Phase         string
	Value         semreg.Value
	Assertion     semreg.AssertionKind
	Key           *semreg.FactKey
	PhaseResource string
}

func (f *managedDiagnosisFixture) assertReadiness(t *testing.T, vehicle managedDiagnosisVehicle, wantLosses ...string) {
	t.Helper()
	var facts []managedDiagnosisFact
	for _, fact := range f.facts(t) {
		if *fact.Key.Dimensions[1].Value.Text == string(vehicle.resource) {
			facts = append(facts, managedDiagnosisFact{Element: string(fact.Key.FactID), Value: *fact.Value, Assertion: fact.Quality.Assertion, Key: &fact.Key})
		}
	}
	losses, err := ev.Serve(f.node, vehicle.letter, "a", facts, vehicle.options)
	if err != nil {
		t.Fatal(err)
	}
	var diagnosisLosses []string
	for _, loss := range losses {
		name, _, _ := strings.Cut(loss, ":")
		switch name {
		case "coordinatedEvCharging scenario 5", "coordinatedEvCharging scenario 6",
			"coordinatedEvCharging scenario 7", "coordinatedEvCharging scenario 8":
			diagnosisLosses = append(diagnosisLosses, name)
		default:
			useCase := overloadUseCase
			if vehicle.resource == managedVehicleB {
				useCase = selfConsumptionUseCase
			}
			if strings.HasPrefix(name, string(useCase)+" scenario ") {
				diagnosisLosses = append(diagnosisLosses, name)
			}
		}
	}
	slices.Sort(wantLosses)
	if !slices.Equal(diagnosisLosses, wantLosses) {
		t.Fatalf("vehicle %s missing scenarios %v, want %v", vehicle.resource, diagnosisLosses, wantLosses)
	}
}

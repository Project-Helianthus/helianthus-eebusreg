package outputpeer

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/ev"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestAddressedGuardAndBrokerDiagnosisPublishDistinctFacts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const vehicle = semreg.ResourceID("resource:vehicle:first")
	fields := []string{"counter", "operating_state", "last_error_code", "timestamp", "timeout"}
	const other = semreg.ResourceID("resource:vehicle:second")
	session := openGrantedFixtureObserver(t, ctx, map[semreg.ResourceID][]semreg.FactKey{
		vehicle: append(fixtureDiagnosisKeys(vehicle, "energy_guard", fields...), fixtureDiagnosisKeys(vehicle, "energy_broker", fields...)...),
		other:   fixtureDiagnosisKeys(other, "cem", "counter"),
	})
	publisher := NewPublisher(session.(semdriver.ObservationSession))
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "offline-vehicle-peer", ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"), ListenPort: 4711,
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
	t.Cleanup(func() { _ = node.RemoveEntity("b") })

	local := service.LocalDevice()
	cevc := model.UseCaseNameTypeCoordinatedEVCharging
	opev := model.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment
	functions := []model.FunctionType{model.FunctionTypeDeviceDiagnosisHeartbeatData, model.FunctionTypeDeviceDiagnosisStateData}
	guard, guardSender := newWireDiagnosisPeer(t, local, "fixture-guard", 1, 1, functions...)
	announceWireDiagnosis(t, guard, model.UseCaseActorTypeEnergyGuard, wireDiagnosisSupport(opev, 2, 3), wireDiagnosisSupport(cevc, 5, 7))
	broker, brokerSender := newWireDiagnosisPeer(t, local, "fixture-broker", 1, 1, functions...)
	announceWireDiagnosis(t, broker, model.UseCaseActorTypeEnergyBroker, wireDiagnosisSupport(cevc, 6, 8))
	observed := make(chan Observation, 8)
	_, err = ev.Serve(node, "b", "a", nil, wirePeerOptions{
		Owner: string(vehicle),
		Peers: []wirePeerSelector{
			{Role: "energy_guard", RemoteSKI: "fixture-guard", RemoteEntity: []uint{1}},
			{Role: "energy_broker", RemoteSKI: "fixture-broker", RemoteEntity: []uint{1}},
		},
		Observe: func(event Observation) { observed <- event },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct {
		role    string
		server  spineapi.FeatureRemoteInterface
		sender  *wireDiagnosisSender
		counter uint64
		timeout time.Duration
	}{
		{"energy_guard", guard, guardSender, 31, 4 * time.Second},
		{"energy_broker", broker, brokerSender, 47, 60 * time.Second},
	} {
		client, replies := awaitVehicleDiagnosisReads(t, ctx, local, source.sender)
		heartbeat := model.CmdType{DeviceDiagnosisHeartbeatData: &model.DeviceDiagnosisHeartbeatDataType{
			Timestamp:        wirePeerPtr(model.AbsoluteOrRelativeTimeType("2026-01-02T03:04:05Z")),
			HeartbeatCounter: &source.counter, HeartbeatTimeout: model.NewDurationType(source.timeout),
		}}
		state := model.CmdType{DeviceDiagnosisStateData: &model.DeviceDiagnosisStateDataType{
			OperatingState: wirePeerPtr(model.DeviceDiagnosisOperatingStateTypeFailure),
			LastErrorCode:  wirePeerPtr(model.LastErrorCodeType(source.role + "-initial")),
		}}
		for _, message := range []struct {
			class   model.CmdClassifierType
			command model.CmdType
			fields  int
		}{
			{model.CmdClassifierTypeReply, heartbeat, 3},
			{model.CmdClassifierTypeReply, state, 2},
			{model.CmdClassifierTypeNotify, model.CmdType{DeviceDiagnosisStateData: &model.DeviceDiagnosisStateDataType{
				OperatingState: state.DeviceDiagnosisStateData.OperatingState,
				LastErrorCode:  wirePeerPtr(model.LastErrorCodeType(source.role + "-updated")),
			}}, 2},
		} {
			command, err := message.command.Data()
			if err != nil {
				t.Fatal(err)
			}
			var reference *model.MsgCounterType
			if message.class == model.CmdClassifierTypeReply {
				counter, found := replies[*command.Function]
				if !found {
					t.Fatalf("no matching read for %s", *command.Function)
				}
				reference = &counter
			}
			event := deliverVehicleDiagnosis(t, ctx, client, source.server, message.class, message.command, reference, observed, source.role, message.fields)
			if err := publisher.publish(ctx, vehicle, event); err != nil {
				t.Fatalf("publish addressed %s diagnosis: %v", source.role, err)
			}
		}
	}
	assertFixturePeerFacts(t, ctx, session, map[semreg.ResourceID]int{vehicle: 10})
	assertVehicleDiagnosisRoleFacts(t, ctx, session)
}

func awaitVehicleDiagnosisReads(t *testing.T, ctx context.Context, local spineapi.DeviceLocalInterface, sender *wireDiagnosisSender) (spineapi.FeatureLocalInterface, map[model.FunctionType]model.MsgCounterType) {
	t.Helper()
	select {
	case address := <-sender.subscriptions:
		if len(address.Entity) != 1 || address.Entity[0] != 1 {
			t.Fatalf("diagnosis subscribed to %v, want peer entity 1", address)
		}
	case <-ctx.Done():
		t.Fatal("no scoped subscription:", ctx.Err())
	}
	var address model.FeatureAddressType
	replies := make(map[model.FunctionType]model.MsgCounterType, 2)
	for index := 0; index < 2; index++ {
		select {
		case read := <-sender.reads:
			address = read.source
			replies[read.function] = read.counter
			if len(address.Entity) != 2 || address.Entity[1] != 3 || len(read.destination.Entity) != 1 || read.destination.Entity[0] != 1 {
				t.Fatalf("diagnosis read addressed the wrong endpoint: %+v", read)
			}
		case <-ctx.Done():
			t.Fatal("no initial diagnosis read:", ctx.Err())
		}
	}
	return local.Entity(address.Entity).FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient), replies
}

func deliverVehicleDiagnosis(t *testing.T, ctx context.Context, client spineapi.FeatureLocalInterface, server spineapi.FeatureRemoteInterface,
	class model.CmdClassifierType, command model.CmdType, reference *model.MsgCounterType, observations <-chan Observation, role string, fields int,
) Observation {
	t.Helper()
	if err := client.HandleMessage(&spineapi.Message{
		CmdClassifier: class, Cmd: command, RequestHeader: &model.HeaderType{MsgCounterReference: reference},
		FeatureRemote: server, EntityRemote: server.Entity(), DeviceRemote: server.Device(),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case observed := <-observations:
		if observed.Role != role || len(observed.Values) != fields {
			t.Fatalf("diagnosis reached role %s with %d fields, want %s and %d", observed.Role, len(observed.Values), role, fields)
		}
		return observed
	case <-ctx.Done():
		t.Fatalf("addressed %s diagnosis %s with %d fields wasn't observed: %v", role, class, fields, ctx.Err())
		return Observation{}
	}
}

func assertVehicleDiagnosisRoleFacts(t *testing.T, ctx context.Context, session semdriver.Session) {
	t.Helper()
	cut, err := session.SemanticInput().Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]map[semreg.DefinitionID]*semreg.Value{}
	for _, snapshot := range cut.Snapshots {
		for _, fact := range snapshot.Facts {
			role := fact.Key.Dimensions[0].Value.Symbol.Token
			if values[role] == nil {
				values[role] = map[semreg.DefinitionID]*semreg.Value{}
			}
			values[role][fact.Key.FactID] = fact.Candidates[0].Value
		}
	}
	for role, expected := range map[string]struct {
		counter string
		timeout semreg.Decimal
	}{
		"energy_guard":  {"31", semreg.Decimal{Coefficient: "4"}},
		"energy_broker": {"47", semreg.Decimal{Coefficient: "6", Exponent10: 1}},
	} {
		row := values[role]
		counter := row[vehiclePeerElement+"counter"]
		timeout := row[vehiclePeerElement+"timeout"]
		timestamp := row[vehiclePeerElement+"timestamp"]
		state := row[vehiclePeerElement+"operating_state"]
		code := row[vehiclePeerElement+"last_error_code"]
		if len(row) != 5 || counter == nil || counter.Quantity == nil || counter.Quantity.Number.Coefficient != expected.counter {
			t.Fatalf("wrong retained %s counter or field count: %+v", role, row)
		}
		if timeout == nil || timeout.Quantity == nil || timeout.Quantity.Unit != "unit.second" ||
			timeout.Quantity.Number != expected.timeout {
			t.Fatalf("wrong retained %s heartbeat timeout: %+v", role, timeout)
		}
		if timestamp == nil || timestamp.Time == nil || timestamp.Time.ClockID != "clock.utc" ||
			timestamp.Time.UnixNanoseconds != "1767323045000000000" {
			t.Fatalf("wrong retained %s heartbeat timestamp: %+v", role, timestamp)
		}
		if state == nil || state.Symbol == nil || !state.Symbol.Known || state.Symbol.Token != "failure" ||
			code == nil || code.Text == nil || *code.Text != role+"-updated" {
			t.Fatalf("wrong retained %s diagnosis state or last error: %+v, %+v", role, state, code)
		}
	}
}

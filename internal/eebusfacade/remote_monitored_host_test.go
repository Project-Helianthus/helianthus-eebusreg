package eebusfacade_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	eebusdriver "github.com/Project-Helianthus/helianthus-eebusreg/driver"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type monitoredRuntime struct {
	eebusruntime.Runtime
	notice eebusfacade.RemoteSourceFunc
}

func (runtime *monitoredRuntime) Start(ctx context.Context) error {
	runtime.notice = eebusfacade.RemoteSourceFrom(ctx)
	return nil
}

func (*monitoredRuntime) Shutdown() error { return nil }

func (*monitoredRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	return eebusruntime.SnapshotV1{}, nil
}

func (*monitoredRuntime) OutputNode() (*eebusfacade.OutputNode, error) { return nil, nil }

type monitoredFactory struct {
	*eebusdriver.Factory
	runtime *monitoredRuntime
	session semdriver.Session
}

func (factory *monitoredFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	instance, err := factory.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	field := reflect.ValueOf(instance).Elem().FieldByName("runtime")
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(factory.runtime))
	return monitoredInstance{Instance: instance, factory: factory}, nil
}

type monitoredInstance struct {
	semdriver.Instance
	factory *monitoredFactory
}

func (instance monitoredInstance) Start(ctx context.Context, session semdriver.Session) error {
	instance.factory.session = session
	return instance.Instance.Start(ctx, session)
}

type monitoredSite struct {
	t       *testing.T
	ski     string
	site    *host.Site
	runtime *monitoredRuntime
	peer    *eebusfacade.MonitoredPeerForTest
	session semdriver.Session
}

func openMonitoredSite(t *testing.T) *monitoredSite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	config := eebusruntime.Config{
		Enabled: true, StateRoot: t.TempDir(), Interface: "offline-peer",
		ListenAddress: netip.MustParseAddrPort("192.0.2.10:4814"), PairingPolicy: eebusruntime.PairingPolicyClosed,
	}
	options, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &monitoredRuntime{}
	factory := &monitoredFactory{Factory: eebusdriver.NewFactory(), runtime: runtime}
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.monitor", BridgeID: "bridge.monitor", StateDir: t.TempDir(),
		Instances: []host.InstanceConfig{{Kind: eebusdriver.Kind, Instance: "registered-peer", Enabled: true, Options: options}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancelClose()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	if runtime.notice == nil {
		t.Fatal("native source callback is not installed")
	}
	got := &monitoredSite{t: t, ski: strings.Repeat("a", 40), site: site, runtime: runtime, session: factory.session}
	got.peer = eebusfacade.NewMonitoredPeerForTest(t, got.ski, func(notice eebusfacade.RemoteSourceNotice) {
		runtime.notice(notice)
	})
	return got
}

func (got *monitoredSite) read() map[string][]string {
	got.t.Helper()
	cut, err := got.site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		got.t.Fatal(err)
	}
	out := make(map[string][]string)
	for _, snapshot := range cut.Snapshots {
		kinds := make(map[string]string)
		for _, resource := range snapshot.Resources {
			kinds[string(resource.ResourceID)] = strings.TrimPrefix(string(resource.Kind), "resource.")
		}
		for _, fact := range snapshot.Facts {
			subject := ""
			for _, dimension := range fact.Key.Dimensions {
				if dimension.Value.Text != nil && kinds[*dimension.Value.Text] != "" {
					subject = kinds[*dimension.Value.Text]
				}
			}
			key := subject + " " + string(fact.Key.FactID)
			for _, candidate := range fact.Candidates {
				out[key] = append(out[key], renderCandidate(candidate))
			}
		}
	}
	for key := range out {
		slices.Sort(out[key])
	}
	return out
}

func (got *monitoredSite) nativeMembers() []string {
	got.t.Helper()
	cut, err := got.site.Tree().Capture(context.Background(), tree.CutOptions{})
	if err != nil {
		got.t.Fatal(err)
	}
	defer func() { _ = cut.Close() }()
	root := cut.InstallationRoot()
	var out []string
	pending := []tree.NodeRef{root}
	for len(pending) != 0 {
		node := pending[0]
		pending = pending[1:]
		entries, err := cut.List(context.Background(), node, tree.Page{Size: 1000})
		if err != nil {
			got.t.Fatal(err)
		}
		for _, entry := range entries.Entries {
			switch {
			case entry.Kind == tree.EntryNode:
				child := root
				child.ID = semreg.ResourceID(strings.TrimPrefix(string(entry.Ref), "/"))
				pending = append(pending, child)
			case entry.Kind == tree.EntryAttribute && entry.Domain == tree.KeywordNative:
				value, err := cut.Read(context.Background(), tree.AttrRef(entry.Ref), tree.ReadOptions{})
				if err != nil {
					got.t.Fatal(err)
				}
				out = append(out, entry.Local+"="+string(value.Encoded))
			}
		}
	}
	slices.Sort(out)
	return out
}

func (got *monitoredSite) requireMembers(want ...string) {
	got.t.Helper()
	members := got.nativeMembers()
	for _, member := range want {
		if !slices.Contains(members, member) {
			got.t.Fatalf("native members = %q, want %q", members, member)
		}
	}
}

func renderCandidate(candidate semreg.FactCandidate) string {
	text := "no-value"
	if value := candidate.Value; value != nil {
		switch {
		case value.Quantity != nil:
			number := value.Quantity.Number.Coefficient
			if value.Quantity.Number.Exponent10 != 0 {
				exponent, _ := json.Marshal(value.Quantity.Number.Exponent10)
				number += "e" + strings.Trim(string(exponent), `"`)
			}
			text = number + " " + strings.TrimPrefix(string(value.Quantity.Unit), "unit.")
		case value.Symbol != nil:
			text = string(value.Symbol.Token)
		case value.Boolean != nil:
			text = "false"
			if *value.Boolean {
				text = "true"
			}
		case value.Text != nil:
			text = *value.Text
		}
	}
	if slices.Contains(candidate.Quality.Reasons, semreg.ReasonDirectionUnstated) {
		text += " direction_unstated"
	}
	if candidate.Quality.Availability != semreg.AvailabilityAvailable {
		text += " " + string(candidate.Quality.Availability)
	}
	return text
}

func (got *monitoredSite) require(want map[string][]string) {
	got.t.Helper()
	facts := got.read()
	for key, values := range want {
		if !slices.Equal(facts[key], values) {
			got.t.Errorf("%s = %q, want %q", key, facts[key], values)
		}
	}
	if got.t.Failed() {
		got.t.Fatalf("semantic read = %q", facts)
	}
}

func (got *monitoredSite) disconnect() {
	got.runtime.notice(eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: got.ski, Generation: 1,
	})
}

func measured(id uint, kind model.MeasurementTypeType, scope model.ScopeTypeType, unit model.UnitOfMeasurementType) model.MeasurementDescriptionDataType {
	identifier, commodity := model.MeasurementIdType(id), model.CommodityTypeTypeElectricity
	return model.MeasurementDescriptionDataType{
		MeasurementId: &identifier, MeasurementType: &kind, CommodityType: &commodity, ScopeType: &scope, Unit: &unit,
	}
}

func power(id uint, scope model.ScopeTypeType) model.MeasurementDescriptionDataType {
	return measured(id, model.MeasurementTypeTypePower, scope, model.UnitOfMeasurementTypeW)
}

func energy(id uint, scope model.ScopeTypeType) model.MeasurementDescriptionDataType {
	return measured(id, model.MeasurementTypeTypeEnergy, scope, model.UnitOfMeasurementTypeWh)
}

func current(id uint) model.MeasurementDescriptionDataType {
	return measured(id, model.MeasurementTypeTypeCurrent, model.ScopeTypeTypeACCurrent, model.UnitOfMeasurementTypeA)
}

func voltage(id uint) model.MeasurementDescriptionDataType {
	return measured(id, model.MeasurementTypeTypeVoltage, model.ScopeTypeTypeACVoltage, model.UnitOfMeasurementTypeV)
}

func frequency(id uint) model.MeasurementDescriptionDataType {
	return measured(id, model.MeasurementTypeTypeFrequency, model.ScopeTypeTypeACFrequency, model.UnitOfMeasurementTypeHz)
}

func descriptions(rows ...model.MeasurementDescriptionDataType) *model.MeasurementDescriptionListDataType {
	return &model.MeasurementDescriptionListDataType{MeasurementDescriptionData: rows}
}

func values(pairs ...int64) *model.MeasurementListDataType {
	out := &model.MeasurementListDataType{}
	for index := 0; index < len(pairs); index += 2 {
		id, number := model.MeasurementIdType(pairs[index]), model.NumberType(pairs[index+1])
		kind := model.MeasurementValueTypeTypeValue
		out.MeasurementData = append(out.MeasurementData, model.MeasurementDataType{
			MeasurementId: &id, ValueType: &kind, Value: &model.ScaledNumberType{Number: &number},
		})
	}
	return out
}

func wired(phase model.ElectricalConnectionPhaseNameType, ids ...uint) *model.ElectricalConnectionParameterDescriptionListDataType {
	out := &model.ElectricalConnectionParameterDescriptionListDataType{}
	for _, id := range ids {
		measurement, parameter := model.MeasurementIdType(id), model.ElectricalConnectionParameterIdType(id)
		connection, measured := model.ElectricalConnectionIdType(1), phase
		out.ElectricalConnectionParameterDescriptionData = append(out.ElectricalConnectionParameterDescriptionData,
			model.ElectricalConnectionParameterDescriptionDataType{
				ElectricalConnectionId: &connection, ParameterId: &parameter, MeasurementId: &measurement, AcMeasuredPhases: &measured,
			})
	}
	return out
}

func connected(direction model.EnergyDirectionType) *model.ElectricalConnectionDescriptionListDataType {
	id, supply := model.ElectricalConnectionIdType(1), model.ElectricalConnectionVoltageTypeTypeAc
	row := model.ElectricalConnectionDescriptionDataType{ElectricalConnectionId: &id, PowerSupplyType: &supply}
	if direction != "" {
		row.PositiveEnergyDirection = &direction
	}
	return &model.ElectricalConnectionDescriptionListDataType{
		ElectricalConnectionDescriptionData: []model.ElectricalConnectionDescriptionDataType{row},
	}
}

const (
	reply  = model.CmdClassifierTypeReply
	notify = model.CmdClassifierTypeNotify
)

func TestPairedGridConnectionValuesReachTheSemanticRead(t *testing.T) {
	got := openMonitoredSite(t)
	entity := []uint{1}
	got.peer.Add(model.EntityTypeTypeGridConnectionPointOfPremises, entity...)
	got.peer.Announce(eebusfacade.MonitoredSupportForTest{
		Entity: entity, Actor: model.UseCaseActorTypeGridConnectionPoint,
		UseCase: model.UseCaseNameTypeMonitoringOfGridConnectionPoint, Scenarios: 7,
	})
	got.peer.Send(entity, reply, descriptions(
		power(1, model.ScopeTypeTypeACPowerTotal), energy(2, model.ScopeTypeTypeGridFeedIn),
		energy(3, model.ScopeTypeTypeGridConsumption), current(4), voltage(5), frequency(6),
	))
	got.peer.Send(entity, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 1, 2, 4, 5))
	got.peer.Send(entity, reply, connected(""))
	got.peer.Send(entity, reply, values(1, 1500, 2, -70, 3, 90, 4, 6, 5, 230, 6, 50))
	got.require(map[string][]string{
		"grid_connection infrastructure.power.pcc":    {"15e2 watt"},
		"grid_connection infrastructure.ac.frequency": {"5e1 hertz"},
		"meter infrastructure.energy.export":          {"252e3 joule"},
		"meter infrastructure.energy.import":          {"324e3 joule"},
		"phase infrastructure.ac.current":             {"6 ampere"},
		"phase infrastructure.ac.voltage":             {"23e1 volt"},
	})

	got.peer.Send(entity, notify, values(1, -200))
	got.require(map[string][]string{"grid_connection infrastructure.power.pcc": {"-2e2 watt"}})

	got.peer.Send(entity, notify, connected(model.EnergyDirectionTypeProduce))
	got.require(map[string][]string{"grid_connection infrastructure.power.pcc": {"2e2 watt"}})

	got.disconnect()
	facts := got.read()
	for _, key := range []string{
		"grid_connection infrastructure.power.pcc", "grid_connection infrastructure.ac.frequency",
		"meter infrastructure.energy.import", "phase infrastructure.ac.current", "phase infrastructure.ac.voltage",
	} {
		if len(facts[key]) != 0 {
			t.Errorf("%s survived the disconnect: %q", key, facts[key])
		}
	}
}

func TestPairedMonitoredUnitValuesReachTheSemanticRead(t *testing.T) {
	for _, kind := range []model.EntityTypeType{model.EntityTypeTypeHeatPumpAppliance, model.EntityTypeTypeCompressor} {
		t.Run(string(kind), func(t *testing.T) {
			got := openMonitoredSite(t)
			entity := []uint{1}
			got.peer.Add(kind, entity...)
			got.peer.Announce(eebusfacade.MonitoredSupportForTest{
				Entity: entity, Actor: model.UseCaseActorTypeMonitoredUnit,
				UseCase: model.UseCaseNameTypeMonitoringOfPowerConsumption, Scenarios: 5,
			})
			got.peer.Send(entity, reply, descriptions(
				power(1, model.ScopeTypeTypeACPower), energy(2, model.ScopeTypeTypeACEnergyConsumed),
				energy(3, model.ScopeTypeTypeACEnergyProduced), current(4), voltage(5),
				power(6, model.ScopeTypeTypeACPowerTotal), frequency(7),
			))
			got.peer.Send(entity, reply, wired(model.ElectricalConnectionPhaseNameTypeB, 1, 4, 5))
			got.peer.Send(entity, reply, values(1, 800, 2, 11, 3, 12, 4, 4, 5, 231, 6, 2400, 7, 50))
			got.require(map[string][]string{
				"phase infrastructure.ac.active_power": {"8e2 watt"},
				"meter infrastructure.energy.import":   {"396e2 joule"},
				"meter infrastructure.energy.export":   {"432e2 joule"},
				"phase infrastructure.ac.current":      {"4 ampere"},
				"phase infrastructure.ac.voltage":      {"231 volt"},
			})
			got.peer.Send(entity, notify, values(4, 5))
			got.require(map[string][]string{"phase infrastructure.ac.current": {"5 ampere"}})
			got.requireMembers("frequency=50e0", "power_total=2400e0")
			got.peer.Send(entity, notify, values(6, 2500))
			got.requireMembers("frequency=50e0", "power_total=2500e0")

			got.peer.Remove(entity...)
			if facts := got.read(); len(facts) != 0 {
				t.Fatalf("values of a removed unit survived: %q", facts)
			}
			for _, member := range got.nativeMembers() {
				if strings.HasPrefix(member, "power_total=2") || strings.HasPrefix(member, "frequency=5") {
					t.Fatalf("native value of a removed unit survived: %q of %q", member, got.nativeMembers())
				}
			}
		})
	}
}

func TestPairedInverterValuesReachTheSemanticRead(t *testing.T) {
	got := openMonitoredSite(t)
	entity := []uint{1}
	got.peer.Add(model.EntityTypeTypeInverter, entity...)
	got.peer.Announce(eebusfacade.MonitoredSupportForTest{
		Entity: entity, Actor: model.UseCaseActorTypeMonitoredUnit,
		UseCase: model.UseCaseNameTypeMonitoringOfPowerConsumption, Scenarios: 5,
	})
	got.peer.Send(entity, reply, descriptions(
		power(1, model.ScopeTypeTypeACPower), current(2), voltage(3), frequency(4),
		power(5, model.ScopeTypeTypeACPowerTotal), energy(6, model.ScopeTypeTypeACEnergyProduced),
		energy(7, model.ScopeTypeTypeACEnergyConsumed),
	))
	got.peer.Send(entity, reply, wired(model.ElectricalConnectionPhaseNameTypeC, 1, 2, 3))
	got.peer.Send(entity, reply, connected(model.EnergyDirectionType("sideways")))
	got.peer.Send(entity, reply, values(1, 800, 2, 4, 3, 231, 4, 50, 5, 2400, 6, 70, 7, 3))
	got.require(map[string][]string{
		"phase pv.ac.active_power": {"8e2 watt direction_unstated"},
		"phase pv.ac.current":      {"4 ampere"},
		"phase pv.ac.voltage":      {"231 volt"},
		"inverter pv.ac.frequency": {"5e1 hertz"},
	})
	got.peer.Send(entity, notify, connected(""))
	got.require(map[string][]string{"phase pv.ac.active_power": {"-8e2 watt"}})
	got.requireMembers("power_total=2400e0", "energy_produced=70e0", "energy_consumed=3e0")
	got.disconnect()
	got.requireMembers("power_total=", "energy_produced=", "energy_consumed=")
}

func TestPairedChargerVehicleAndSessionValuesReachTheSemanticRead(t *testing.T) {
	got := openMonitoredSite(t)
	station, vehicle := []uint{1}, []uint{1, 1}
	got.peer.Add(model.EntityTypeTypeEVSE, station...)
	got.peer.Add(model.EntityTypeTypeEV, vehicle...)
	got.peer.Announce(
		eebusfacade.MonitoredSupportForTest{Entity: station, Actor: model.UseCaseActorTypeEVSE,
			UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 2},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVStateOfCharge, Scenarios: 4},
		eebusfacade.MonitoredSupportForTest{Entity: station, Actor: model.UseCaseActorTypeMonitoredUnit,
			UseCase: model.UseCaseNameTypeMonitoringOfPowerConsumption, Scenarios: 5},
	)
	got.peer.Send(vehicle, reply, descriptions(
		current(1), power(2, model.ScopeTypeTypeACPower), energy(3, model.ScopeTypeTypeCharge),
		measured(4, model.MeasurementTypeTypePercentage, model.ScopeTypeTypeStateOfCharge, model.UnitOfMeasurementTypepct),
	))
	got.peer.Send(vehicle, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 1, 2))
	got.peer.Send(vehicle, reply, values(1, 16, 2, 3600, 3, 2000, 4, 55))
	state := model.DeviceDiagnosisOperatingStateTypeNormalOperation
	fault := model.LastErrorCodeType("synthetic-code")
	got.peer.Send(vehicle, reply, &model.DeviceDiagnosisStateDataType{OperatingState: &state, LastErrorCode: &fault})
	serial := model.DeviceClassificationStringType("synthetic-serial")
	for _, entity := range [][]uint{station, vehicle} {
		got.peer.Send(entity, reply, &model.DeviceClassificationManufacturerDataType{SerialNumber: &serial})
	}
	got.peer.Send(station, reply, descriptions(power(1, model.ScopeTypeTypeACPowerTotal), current(2), frequency(3)))
	got.peer.Send(station, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 1, 2))
	got.peer.Send(station, reply, values(1, 3700, 2, 17, 3, 50))
	got.peer.Send(station, reply, &model.DeviceDiagnosisStateDataType{OperatingState: &state})
	kind, name := model.IdentificationTypeTypeEui48, model.IdentificationValueType("synthetic-vehicle")
	id := model.IdentificationIdType(1)
	got.peer.Send(vehicle, reply, &model.IdentificationListDataType{IdentificationData: []model.IdentificationDataType{
		{IdentificationId: &id, IdentificationType: &kind, IdentificationValue: &name},
	}})
	parameter, scope := model.ElectricalConnectionParameterIdType(7), model.ScopeTypeTypeACPowerTotal
	connection := model.ElectricalConnectionIdType(1)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []model.ElectricalConnectionParameterDescriptionDataType{
			{ElectricalConnectionId: &connection, ParameterId: &parameter, ScopeType: &scope},
		},
	})
	lowest, highest, standby := model.NumberType(1400), model.NumberType(11000), model.NumberType(100)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionPermittedValueSetListDataType{
		ElectricalConnectionPermittedValueSetData: []model.ElectricalConnectionPermittedValueSetDataType{{
			ElectricalConnectionId: &connection, ParameterId: &parameter,
			PermittedValueSet: []model.ScaledNumberSetType{{
				Range: []model.ScaledNumberRangeType{{
					Min: &model.ScaledNumberType{Number: &lowest}, Max: &model.ScaledNumberType{Number: &highest},
				}},
				Value: []model.ScaledNumberType{{Number: &standby}},
			}},
		}},
	})
	context, capacityKind, capacity := model.ElectricalConnectionCharacteristicContextTypeEntity,
		model.ElectricalConnectionCharacteristicTypeTypeEnergyCapacityNominalMax, model.NumberType(60000)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionCharacteristicListDataType{
		ElectricalConnectionCharacteristicData: []model.ElectricalConnectionCharacteristicDataType{{
			CharacteristicContext: &context, CharacteristicType: &capacityKind, Value: &model.ScaledNumberType{Number: &capacity},
		}},
	})
	got.require(map[string][]string{
		"phase evse.ac.current":                 {"16 ampere", "17 ampere"},
		"evse evse.ac.total_active_power":       {"37e2 watt"},
		"evse evse.ac.frequency":                {"5e1 hertz"},
		"evse evse.status.readiness":            {"ready"},
		"connector evse.evsecc.serial_number":   {"synthetic-serial"},
		"connector evse.evcc.serial_number":     {"synthetic-serial"},
		"vehicle evse.vehicle.identifier":       {"synthetic-vehicle"},
		"vehicle evse.vehicle.minimum_power":    {"14e2 watt"},
		"vehicle evse.vehicle.maximum_power":    {"11e3 watt"},
		"vehicle evse.vehicle.standby_power":    {"1e2 watt"},
		"vehicle evse.vehicle.battery_capacity": {"216e6 joule"},
		"connector evse.status.connection":      {"connected"},
		"connector evse.status.charging":        {"charging"},
		"phase evse.ac.active_power":            {"36e2 watt"},
		"charging_session evse.energy.session":  {"72e5 joule"},
		"vehicle evse.vehicle.state_of_charge":  {"55e-2 ratio"},
	})

	got.peer.Send(vehicle, notify, values(1, 10, 3, 2500))
	got.require(map[string][]string{
		"phase evse.ac.current":                {"17 ampere", "1e1 ampere"},
		"charging_session evse.energy.session": {"9e6 joule"},
	})

	for key := range got.read() {
		if strings.Contains(key, "last_error") || strings.Contains(key, "phases_connected") {
			t.Fatalf("unmapped reading was published as %s", key)
		}
	}

	got.peer.Remove(vehicle...)
	got.require(map[string][]string{
		"connector evse.status.connection": {"disconnected"},
		"connector evse.status.charging":   {"idle"},
	})
	got.require(map[string][]string{
		"phase evse.ac.current":                {"17 ampere"},
		"evse evse.ac.total_active_power":      {"37e2 watt"},
		"phase evse.ac.active_power":           nil,
		"charging_session evse.energy.session": nil,
		"vehicle evse.vehicle.state_of_charge": nil,
		"vehicle evse.vehicle.maximum_power":   nil,
	})
	got.disconnect()
	for key, values := range got.read() {
		t.Errorf("%s survived the disconnect: %q", key, values)
	}

	got.peer.Reconnect(2)
	got.peer.Add(model.EntityTypeTypeEV, vehicle...)
	got.peer.Announce(
		eebusfacade.MonitoredSupportForTest{Entity: station, Actor: model.UseCaseActorTypeEVSE,
			UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 2},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
	)
	got.peer.Send(vehicle, reply, descriptions(energy(3, model.ScopeTypeTypeCharge)))
	got.peer.Send(vehicle, reply, values(3, 100))
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected"},
		"charging_session evse.energy.session": {"36e4 joule"},
	})
}

func TestPairedSystemValuesReachTheSemanticReadOnce(t *testing.T) {
	for _, test := range []struct {
		kind          model.EntityTypeType
		actor         model.UseCaseActorType
		useCase       model.UseCaseNameType
		scenarios     int
		key           string
		total         model.ScopeTypeType
		totalKey      string
		peakKey       string
		chargeKey     string
		first, second []string
	}{
		{
			kind: model.EntityTypeTypePVSystem, actor: model.UseCaseActorTypePVSystem,
			useCase: model.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData, scenarios: 3,
			key: "pv_system pv.vapd.ac_power_total", total: model.ScopeTypeTypeACYieldTotal,
			totalKey: "pv_system pv.energy.generated", peakKey: "pv_system pv.nameplate.peak_power",
			first: []string{"-15e2 watt"}, second: []string{"-9e2 watt"},
		},
		{
			kind: model.EntityTypeTypeBatterySystem, actor: model.UseCaseActorTypeBatterySystem,
			useCase: model.UseCaseNameTypeVisualizationOfAggregatedBatteryData, scenarios: 4,
			key: "storage_system storage.system.ac_power", total: model.ScopeTypeTypeDischarge,
			totalKey:  "storage_system storage.system.energy_discharged",
			chargeKey: "storage_system storage.system.state_of_charge",
			first:     []string{"15e2 watt"}, second: []string{"9e2 watt"},
		},
	} {
		t.Run(string(test.kind), func(t *testing.T) {
			got := openMonitoredSite(t)
			entity := []uint{1}
			got.peer.Add(test.kind, entity...)
			got.peer.Announce(
				eebusfacade.MonitoredSupportForTest{Entity: entity, Actor: test.actor, UseCase: test.useCase, Scenarios: test.scenarios},
				eebusfacade.MonitoredSupportForTest{Entity: entity, Actor: model.UseCaseActorTypeMonitoredUnit,
					UseCase: model.UseCaseNameTypeMonitoringOfPowerConsumption, Scenarios: 5},
			)
			got.peer.Send(entity, reply, descriptions(power(1, model.ScopeTypeTypeACPowerTotal), energy(2, test.total)))
			got.peer.Send(entity, reply, wired(model.ElectricalConnectionPhaseNameTypeAbc, 1, 2))
			got.peer.Send(entity, reply, connected(""))
			got.peer.Send(entity, reply, values(1, 1500, 2, -2))
			want := map[string][]string{test.key: test.first}
			if test.peakKey != "" {
				key := model.DeviceConfigurationKeyIdType(1)
				name := model.DeviceConfigurationKeyNameTypePeakPowerOfPVSystem
				number := model.NumberType(8000)
				got.peer.Send(entity, reply, &model.DeviceConfigurationKeyValueDescriptionListDataType{
					DeviceConfigurationKeyValueDescriptionData: []model.DeviceConfigurationKeyValueDescriptionDataType{{KeyId: &key, KeyName: &name}},
				})
				got.peer.Send(entity, reply, &model.DeviceConfigurationKeyValueListDataType{
					DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{KeyId: &key,
						Value: &model.DeviceConfigurationKeyValueValueType{ScaledNumber: &model.ScaledNumberType{Number: &number}}}},
				})
				want[test.peakKey] = []string{"8e3 watt"}
			}
			if test.chargeKey != "" {
				got.peer.Send(entity, reply, descriptions(
					power(1, model.ScopeTypeTypeACPowerTotal), energy(2, test.total),
					measured(3, model.MeasurementTypeTypePercentage, model.ScopeTypeTypeStateOfCharge, model.UnitOfMeasurementTypepct),
				))
				got.peer.Send(entity, reply, values(1, 1500, 2, -2, 3, 55))
				want[test.chargeKey] = []string{"55e-2 ratio"}
			}
			got.require(want)
			if total := got.read()[test.totalKey]; len(total) != 1 {
				t.Fatalf("energy total = %q, want one candidate: %q", total, got.read())
			}
			got.peer.Send(entity, notify, values(1, 900))
			got.require(map[string][]string{test.key: test.second})

			got.disconnect()
			if power := got.read()[test.key]; len(power) != 0 {
				t.Fatalf("power survived the disconnect: %q", power)
			}
		})
	}
}

func TestPairedReadingsThatAreNotUsableStayOut(t *testing.T) {
	got := openMonitoredSite(t)
	entity := []uint{1}
	got.peer.Add(model.EntityTypeTypeGridConnectionPointOfPremises, entity...)
	got.peer.Announce(eebusfacade.MonitoredSupportForTest{
		Entity: entity, Actor: model.UseCaseActorTypeGridConnectionPoint,
		UseCase: model.UseCaseNameTypeMonitoringOfGridConnectionPoint, Scenarios: 7,
	})
	got.peer.Send(entity, reply, descriptions(power(1, model.ScopeTypeTypeACPowerTotal), frequency(2)))
	got.peer.Send(entity, reply, values(1, 1500, 2, 50))
	got.require(map[string][]string{
		"grid_connection infrastructure.power.pcc":    {"15e2 watt"},
		"grid_connection infrastructure.ac.frequency": {"5e1 hertz"},
	})

	failed := values(1, 1600, 2, 49)
	state := model.MeasurementValueStateTypeError
	failed.MeasurementData[0].ValueState = &state
	got.peer.Send(entity, notify, failed)
	got.require(map[string][]string{
		"grid_connection infrastructure.power.pcc":    nil,
		"grid_connection infrastructure.ac.frequency": {"49 hertz"},
	})

	got.peer.Reconnect(2)
	got.peer.Send(entity, notify, values(1, 1700))
	if facts := got.read(); len(facts["grid_connection infrastructure.power.pcc"]) != 0 {
		t.Fatalf("a value without the use case of this session was published: %q", facts)
	}
}

func TestPairedReadingsThatThePeerFailsOrRemovesAreWithdrawn(t *testing.T) {
	const (
		powerKey     = "grid_connection infrastructure.power.pcc"
		frequencyKey = "grid_connection infrastructure.ac.frequency"
		currentKey   = "phase infrastructure.ac.current"
	)
	entity := []uint{1}
	rows := descriptions(power(1, model.ScopeTypeTypeACPowerTotal), frequency(2), current(3))
	failed := func(state model.MeasurementValueStateType) *model.MeasurementListDataType {
		out := values(1, 0, 3, 0)
		for index := range out.MeasurementData {
			out.MeasurementData[index].Value, out.MeasurementData[index].ValueState = nil, &state
		}
		return out
	}
	withdrawn := map[string][]string{powerKey: nil, currentKey: {"6 ampere"}, frequencyKey: {"49 hertz"}}
	for name, test := range map[string]struct {
		withdraw func(*monitoredSite)
		want     map[string][]string
	}{
		"error without a value": {
			withdraw: func(got *monitoredSite) {
				got.peer.Send(entity, notify, failed(model.MeasurementValueStateTypeError))
			},
			want: map[string][]string{powerKey: nil, currentKey: nil, frequencyKey: {"5e1 hertz"}},
		},
		"out of range without a value": {
			withdraw: func(got *monitoredSite) {
				got.peer.Send(entity, notify, failed(model.MeasurementValueStateTypeOutofrange))
			},
			want: map[string][]string{powerKey: nil, currentKey: nil, frequencyKey: {"5e1 hertz"}},
		},
		"full value list without the row": {
			withdraw: func(got *monitoredSite) { got.peer.Send(entity, reply, values(2, 49, 3, 6)) },
			want:     withdrawn,
		},
		"full description list without the row": {
			withdraw: func(got *monitoredSite) {
				got.peer.Send(entity, reply, descriptions(frequency(2), current(3)))
				got.peer.Send(entity, notify, values(2, 49))
			},
			want: withdrawn,
		},
		"deleted value": {
			withdraw: func(got *monitoredSite) {
				got.peer.Delete(entity, 1, values())
				got.peer.Send(entity, notify, values(2, 49))
			},
			want: withdrawn,
		},
		"deleted description": {
			withdraw: func(got *monitoredSite) {
				got.peer.Delete(entity, 1, descriptions())
				got.peer.Send(entity, notify, values(2, 49))
			},
			want: withdrawn,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := openMonitoredSite(t)
			got.peer.Add(model.EntityTypeTypeGridConnectionPointOfPremises, entity...)
			got.peer.Announce(eebusfacade.MonitoredSupportForTest{
				Entity: entity, Actor: model.UseCaseActorTypeGridConnectionPoint,
				UseCase: model.UseCaseNameTypeMonitoringOfGridConnectionPoint, Scenarios: 7,
			})
			got.peer.Send(entity, reply, rows)
			got.peer.Send(entity, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 3))
			got.peer.Send(entity, reply, values(1, 1500, 2, 50, 3, 6))
			got.require(map[string][]string{powerKey: {"15e2 watt"}, currentKey: {"6 ampere"}, frequencyKey: {"5e1 hertz"}})
			test.withdraw(got)
			got.require(test.want)
		})
	}
}

func TestPairedReadingsRenumberedAfterAReconnectArePublished(t *testing.T) {
	var last eebusfacade.RemoteSourceNotice
	peer := eebusfacade.NewMonitoredPeerForTest(t, strings.Repeat("a", 40), func(notice eebusfacade.RemoteSourceNotice) {
		last = notice
	})
	entity, vehicle := []uint{1}, []uint{2}
	peer.Add(model.EntityTypeTypeGridConnectionPointOfPremises, entity...)
	peer.Add(model.EntityTypeTypeEV, vehicle...)
	session := func(id uint, identifierType model.IdentificationTypeType, watt int64) {
		peer.Announce(eebusfacade.MonitoredSupportForTest{
			Entity: entity, Actor: model.UseCaseActorTypeGridConnectionPoint,
			UseCase: model.UseCaseNameTypeMonitoringOfGridConnectionPoint, Scenarios: 7,
		}, eebusfacade.MonitoredSupportForTest{
			Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8,
		})
		row, name := model.IdentificationIdType(1), model.IdentificationValueType("synthetic-"+string(identifierType))
		peer.Send(vehicle, reply, &model.IdentificationListDataType{IdentificationData: []model.IdentificationDataType{
			{IdentificationId: &row, IdentificationType: &identifierType, IdentificationValue: &name},
		}})
		peer.Send(entity, reply, descriptions(power(id, model.ScopeTypeTypeACPowerTotal)))
		peer.Send(entity, reply, values(int64(id), watt))
	}
	session(1, model.IdentificationTypeTypeEui48, 1500)
	peer.Reconnect(2)
	session(5, model.IdentificationTypeTypeEui64, 1700)
	if got := fmt.Sprintf("%v", last.Monitored); !strings.Contains(got, "power") || !strings.Contains(got, "1700e0") ||
		!strings.Contains(got, "measurement/5") || !strings.Contains(got, "synthetic-"+string(model.IdentificationTypeTypeEui64)) {
		t.Fatalf("monitored values = %s", got)
	}
}

func TestPairedBatteryKeepsOnePackWithItsStateOfCharge(t *testing.T) {
	got := openMonitoredSite(t)
	entity := []uint{1}
	got.peer.Add(model.EntityTypeTypeBattery, entity...)
	got.peer.Announce(
		eebusfacade.MonitoredSupportForTest{Entity: entity, Actor: model.UseCaseActorTypeBattery,
			UseCase: model.UseCaseNameTypeMonitoringOfBattery, Scenarios: 2},
		eebusfacade.MonitoredSupportForTest{Entity: entity, Actor: model.UseCaseActorTypeMonitoredUnit,
			UseCase: model.UseCaseNameTypeMonitoringOfPowerConsumption, Scenarios: 5},
	)
	got.peer.Send(entity, reply, descriptions(measured(
		1, model.MeasurementTypeTypePercentage, model.ScopeTypeTypeStateOfCharge, model.UnitOfMeasurementTypepct,
	), current(2)))
	got.peer.Send(entity, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 2))
	got.peer.Send(entity, reply, values(1, 55, 2, 4))
	got.require(map[string][]string{
		"battery_pack storage.state.soc":  {"55e-2 ratio"},
		"phase infrastructure.ac.current": {"4 ampere"},
	})
	if facts := got.read(); len(facts) != 2 {
		t.Fatalf("semantic read = %q, want one pack and the current of its unit", facts)
	}
}

func pairedCharger(got *monitoredSite, station, vehicle []uint, amps, watts, connectedPhases int64) {
	stated := uint(connectedPhases)
	connection := connected("")
	connection.ElectricalConnectionDescriptionData[0].AcConnectedPhases = &stated
	got.peer.Send(vehicle, reply, descriptions(current(1), power(2, model.ScopeTypeTypeACPower), energy(3, model.ScopeTypeTypeCharge)))
	got.peer.Send(vehicle, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 1, 2))
	got.peer.Send(vehicle, reply, connection)
	got.peer.Send(vehicle, reply, values(1, amps, 2, watts, 3, watts/2))
	operating := model.DeviceDiagnosisOperatingStateTypeNormalOperation
	got.peer.Send(vehicle, reply, &model.DeviceDiagnosisStateDataType{OperatingState: &operating})
	identifier, kind := model.IdentificationIdType(1), model.IdentificationTypeTypeEui48
	name := model.IdentificationValueType(fmt.Sprintf("synthetic-vehicle-%d", amps))
	got.peer.Send(vehicle, reply, &model.IdentificationListDataType{IdentificationData: []model.IdentificationDataType{
		{IdentificationId: &identifier, IdentificationType: &kind, IdentificationValue: &name},
	}})
	parameter, scope := model.ElectricalConnectionParameterIdType(7), model.ScopeTypeTypeACPowerTotal
	link := model.ElectricalConnectionIdType(1)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionParameterDescriptionListDataType{
		ElectricalConnectionParameterDescriptionData: []model.ElectricalConnectionParameterDescriptionDataType{
			{ElectricalConnectionId: &link, ParameterId: &parameter, ScopeType: &scope},
		},
	})
	lowest, highest := model.NumberType(1400), model.NumberType(amps*1000)
	got.peer.Send(vehicle, reply, &model.ElectricalConnectionPermittedValueSetListDataType{
		ElectricalConnectionPermittedValueSetData: []model.ElectricalConnectionPermittedValueSetDataType{{
			ElectricalConnectionId: &link, ParameterId: &parameter,
			PermittedValueSet: []model.ScaledNumberSetType{{Range: []model.ScaledNumberRangeType{{
				Min: &model.ScaledNumberType{Number: &lowest}, Max: &model.ScaledNumberType{Number: &highest},
			}}}},
		}},
	})
}

func TestPairedTwoChargersKeepTheirOwnVehicle(t *testing.T) {
	got := openMonitoredSite(t)
	first, second := []uint{1}, []uint{2}
	firstVehicle, secondVehicle := []uint{1, 1}, []uint{2, 1}
	var supports []eebusfacade.MonitoredSupportForTest
	for _, pair := range [][2][]uint{{first, firstVehicle}, {second, secondVehicle}} {
		got.peer.Add(model.EntityTypeTypeEVSE, pair[0]...)
		got.peer.Add(model.EntityTypeTypeEV, pair[1]...)
		supports = append(supports,
			eebusfacade.MonitoredSupportForTest{Entity: pair[0], Actor: model.UseCaseActorTypeEVSE,
				UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 2},
			eebusfacade.MonitoredSupportForTest{Entity: pair[1], Actor: model.UseCaseActorTypeEV,
				UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
			eebusfacade.MonitoredSupportForTest{Entity: pair[1], Actor: model.UseCaseActorTypeEV,
				UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
		)
	}
	got.peer.Announce(supports...)
	pairedCharger(got, first, firstVehicle, 16, 3600, 3)
	pairedCharger(got, second, secondVehicle, 10, 2300, 1)
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected", "connected"},
		"connector evse.ac.connected_phases":   {"1 one", "3 one"},
		"phase evse.ac.current":                {"16 ampere", "1e1 ampere"},
		"phase evse.ac.active_power":           {"23e2 watt", "36e2 watt"},
		"charging_session evse.energy.session": {"414e4 joule", "648e4 joule"},
		"connector evse.status.charging":       {"charging", "charging"},
		"connector evse.status.state":          {"plugged_in_charging", "plugged_in_charging"},
		"vehicle evse.vehicle.identifier":      {"synthetic-vehicle-10", "synthetic-vehicle-16"},
		"vehicle evse.vehicle.maximum_power":   {"16e3 watt", "1e4 watt"},
	})

	got.peer.Remove(secondVehicle...)
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected", "disconnected"},
		"phase evse.ac.current":                {"16 ampere"},
		"charging_session evse.energy.session": {"648e4 joule"},
	})

	got.peer.Remove(firstVehicle...)
	got.require(map[string][]string{
		"connector evse.status.connection": {"disconnected", "disconnected"},
	})
	got.disconnect()
	if facts := got.read(); len(facts) != 0 {
		t.Fatalf("facts after disconnect = %q", facts)
	}
}

func TestFlatVehicleStaysAmbiguousWithAnUnqualifiedCharger(t *testing.T) {
	got := openMonitoredSite(t)
	publish := got.runtime.notice
	publishCheckpoint := func(send func()) {
		t.Helper()
		var latest eebusfacade.RemoteSourceNotice
		got.runtime.notice = func(notice eebusfacade.RemoteSourceNotice) { latest = notice }
		send()
		got.runtime.notice = publish
		if latest.Generation == 0 {
			t.Fatal("fixture did not qualify a source notice")
		}
		publish(latest)
	}
	first, other, vehicle := []uint{1}, []uint{2}, []uint{3}
	got.peer.Add(model.EntityTypeTypeEVSE, first...)
	got.peer.Add(model.EntityTypeTypeEVSE, other...)
	got.peer.Add(model.EntityTypeTypeEV, vehicle...)
	got.peer.Announce(
		eebusfacade.MonitoredSupportForTest{Entity: first, Actor: model.UseCaseActorTypeEVSE,
			UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 2},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
	)
	publishCheckpoint(func() { pairedCharger(got, first, vehicle, 16, 3600, 3) })
	got.require(map[string][]string{
		"vehicle evse.vehicle.identifier":      {"synthetic-vehicle-16"},
		"connector evse.status.connection":     nil,
		"connector evse.status.charging":       nil,
		"connector evse.ac.connected_phases":   nil,
		"phase evse.ac.current":                nil,
		"charging_session evse.energy.session": nil,
	})

	got.peer.Remove(other...)
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected"},
		"connector evse.status.charging":       {"charging"},
		"charging_session evse.energy.session": {"648e4 joule"},
	})

	got.peer.Remove(vehicle...)
	got.peer.Add(model.EntityTypeTypeEVSE, other...)
	nested := []uint{2, 1}
	got.peer.Add(model.EntityTypeTypeEV, nested...)
	got.peer.Announce(
		eebusfacade.MonitoredSupportForTest{Entity: nested, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
		eebusfacade.MonitoredSupportForTest{Entity: nested, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
	)
	publishCheckpoint(func() { pairedCharger(got, other, nested, 10, 2000, 1) })
	got.require(map[string][]string{
		"connector evse.status.connection":     {"connected", "disconnected"},
		"phase evse.ac.current":                {"1e1 ampere"},
		"charging_session evse.energy.session": {"36e5 joule"},
	})
	got.peer.Remove(nested...)
	got.require(map[string][]string{
		"connector evse.status.connection":     {"disconnected", "disconnected"},
		"charging_session evse.energy.session": nil,
	})
}

func TestPairedMixedPeerPublishesAndWithdrawsItsQualifiedValues(t *testing.T) {
	got := openMonitoredSite(t)
	peer, pair, disconnect := eebusfacade.NewMonitoringPairingForTest(t, got.ski, got.runtime.notice)
	got.peer = peer
	zone, grid := []uint{1}, []uint{3}
	station, vehicle, inverter, battery := []uint{4}, []uint{4, 1}, []uint{5}, []uint{6}
	for _, entity := range []struct {
		kind model.EntityTypeType
		addr []uint
	}{
		{model.EntityTypeTypeHeatingZone, zone}, {model.EntityTypeTypeGridConnectionPointOfPremises, grid},
		{model.EntityTypeTypeEVSE, station}, {model.EntityTypeTypeEV, vehicle},
		{model.EntityTypeTypeInverter, inverter}, {model.EntityTypeTypeBattery, battery},
	} {
		got.peer.Add(entity.kind, entity.addr...)
	}
	got.peer.Announce(
		eebusfacade.MonitoredSupportForTest{Entity: grid, Actor: model.UseCaseActorTypeGridConnectionPoint,
			UseCase: model.UseCaseNameTypeMonitoringOfGridConnectionPoint, Scenarios: 7},
		eebusfacade.MonitoredSupportForTest{Entity: station, Actor: model.UseCaseActorTypeEVSE,
			UseCase: model.UseCaseNameTypeEVSECommissioningAndConfiguration, Scenarios: 2},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenarios: 8},
		eebusfacade.MonitoredSupportForTest{Entity: vehicle, Actor: model.UseCaseActorTypeEV,
			UseCase: model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging, Scenarios: 3},
		eebusfacade.MonitoredSupportForTest{Entity: inverter, Actor: model.UseCaseActorTypeMonitoredUnit,
			UseCase: model.UseCaseNameTypeMonitoringOfPowerConsumption, Scenarios: 5},
		eebusfacade.MonitoredSupportForTest{Entity: battery, Actor: model.UseCaseActorTypeBattery,
			UseCase: model.UseCaseNameTypeMonitoringOfBattery, Scenarios: 2},
	)
	eebusfacade.SendMonitoringTemperatureForTest(peer, 7, model.EntityTypeTypeHvacRoom,
		model.CommodityTypeTypeAir, model.ScopeTypeTypeRoomAirTemperature, 200)
	eebusfacade.SendMonitoringTemperatureForTest(peer, 2, model.EntityTypeTypeDHWCircuit,
		model.CommodityTypeTypeDomestichotwater, model.ScopeTypeTypeDhwTemperature, 480)
	got.peer.Send(grid, reply, descriptions(power(1, model.ScopeTypeTypeACPowerTotal)))
	got.peer.Send(grid, reply, wired(model.ElectricalConnectionPhaseNameTypeA, 1))
	got.peer.Send(grid, reply, connected(""))
	got.peer.Send(grid, reply, values(1, 1500))
	key, name, kind, unit := model.DeviceConfigurationKeyIdType(1), model.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor,
		model.DeviceConfigurationKeyValueTypeTypeScaledNumber, model.UnitOfMeasurementTypepct
	got.peer.Send(grid, reply, &model.DeviceConfigurationKeyValueDescriptionListDataType{
		DeviceConfigurationKeyValueDescriptionData: []model.DeviceConfigurationKeyValueDescriptionDataType{{
			KeyId: &key, KeyName: &name, ValueType: &kind, Unit: &unit,
		}},
	})
	curtailment := func(percent float64) *model.DeviceConfigurationKeyValueListDataType {
		return &model.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{
				KeyId: &key, Value: &model.DeviceConfigurationKeyValueValueType{ScaledNumber: model.NewScaledNumberType(percent)},
			}},
		}
	}
	got.peer.Send(grid, reply, curtailment(70))
	pairedCharger(got, station, vehicle, 16, 3600, 3)
	got.peer.Send(inverter, reply, descriptions(frequency(1)))
	got.peer.Send(inverter, reply, values(1, 50))
	got.peer.Send(battery, reply, descriptions(measured(
		1, model.MeasurementTypeTypePercentage, model.ScopeTypeTypeStateOfCharge, model.UnitOfMeasurementTypepct)))
	got.peer.Send(battery, reply, values(1, 67))

	if facts := got.read(); len(facts) != 0 {
		t.Fatalf("facts before pairing = %q", facts)
	}
	pair()
	got.require(map[string][]string{
		"zone thermal.measurement.air_temperature":                   {"29315e-2 kelvin"},
		"domestic_hot_water thermal.measurement.dhw_temperature":     {"32115e-2 kelvin"},
		"grid_connection infrastructure.power.pcc":                   {"15e2 watt"},
		"grid_connection infrastructure.limit.pv_curtailment_factor": {"7e-1 ratio"},
		"connector evse.status.connection":                           {"connected"},
		"connector evse.status.charging":                             {"charging"},
		"charging_session evse.energy.session":                       {"648e4 joule"},
		"inverter pv.ac.frequency":                                   {"5e1 hertz"},
		"battery_pack storage.state.soc":                             {"67e-2 ratio"},
	})
	got.peer.Send(grid, notify, curtailment(60))
	got.require(map[string][]string{
		"grid_connection infrastructure.limit.pv_curtailment_factor": {"6e-1 ratio"},
	})
	disconnect()
	if facts := got.read(); len(facts) != 0 {
		t.Fatalf("facts after disconnect = %q", facts)
	}
}

func TestPairedSecondConnectorWritesOnlyItsNativeLoadControl(t *testing.T) {
	got := openMonitoredSite(t)
	peer := eebusfacade.NewChargerLimitPeerForTest(t, got.ski, got.runtime.notice)
	ctx := context.Background()
	cut, err := got.site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	const operationID = "evse.operation.set_allocated_current_phase"
	phaseIDs := make(map[semreg.ResourceID]string)
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if resource.Anchor.Slot != nil && strings.HasSuffix(*resource.Anchor.Slot, "/connector/phase/a") {
				phaseIDs[resource.ResourceID] = *resource.Anchor.Slot
			}
		}
	}
	if len(phaseIDs) != 2 {
		t.Fatalf("connector phase subjects = %v", phaseIDs)
	}
	var target semdriver.SettingRoute
	routes := 0
	for _, route := range cut.SettingRoutes {
		slot := phaseIDs[route.For.Subject.ID]
		if route.Operation.ID != operationID || slot == "" {
			continue
		}
		routes++
		if strings.HasSuffix(slot, "/2/connector/phase/a") {
			target = route
		}
	}
	if routes != 2 || target.For.Subject.ID == "" {
		t.Fatalf("want one allocation route per connector and a route for the second connector, got %+v", cut.SettingRoutes)
	}
	for _, snapshot := range cut.Snapshots {
		for _, capability := range snapshot.Capabilities {
			if capability.InstanceID != target.Route.CapabilityInstance {
				continue
			}
			active := true
			result, err := got.session.ScopedOperations().Invoke(ctx, semdriver.OperationRequest{
				AssetID: snapshot.AssetID, BindingID: capability.BindingID, CapabilityInstanceID: capability.InstanceID,
				Operation: target.Operation, ExpectedSemanticRevision: snapshot.Revisions.Semantic,
				ExpectedCapabilityRevision: snapshot.Revisions.Capabilities, ExpectedCapabilityInstanceRevision: capability.Revision,
				ExpectedDriverGeneration: capability.DriverGeneration, ExpectedSourceEpochID: capability.SourceEpochID,
				Preconditions: []operation.Precondition{}, Timeout: time.Second,
				Arguments: []semreg.TypedField{
					{ID: "evse.limit.allocated_current_phase", Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
						Number: semreg.Decimal{Coefficient: "12"}, Unit: "unit.ampere",
					}}},
					{ID: "evse.limit.allocated_current_phase_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &active}},
				},
			})
			if err != nil || result.Delivery != operation.DeliverySent {
				t.Fatalf("second connector delivery = %+v, %v", result, err)
			}
			peer.RequireOnlyActive(2)
			return
		}
	}
	t.Fatal("second connector capability missing")
}

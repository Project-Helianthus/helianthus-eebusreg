package driver

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/eebusraw"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// retainedRuntime delivers offline notices and counts every call that could
// reach a peer or the native snapshot.
type retainedRuntime struct {
	pairingRuntime
	calls atomic.Int64
}

func (runtime *retainedRuntime) Snapshot() (eebusruntime.SnapshotV1, error) {
	runtime.calls.Add(1)
	return runtime.pairingRuntime.Snapshot()
}

func (runtime *retainedRuntime) FeaturesGet(ctx context.Context, read eebusraw.ReadAuthorizationV1, request eebusraw.FeaturesGetRequestV1) (eebusraw.FeaturesGetDataV1, *eebusraw.ErrorV1) {
	runtime.calls.Add(1)
	return runtime.pairingRuntime.FeaturesGet(ctx, read, request)
}

func (runtime *retainedRuntime) FeaturesDataGet(ctx context.Context, read eebusraw.ReadAuthorizationV1, request eebusraw.FeatureDataGetRequestV1) (eebusraw.FeatureDataGetDataV1, *eebusraw.ErrorV1) {
	runtime.calls.Add(1)
	return runtime.pairingRuntime.FeaturesDataGet(ctx, read, request)
}

// retainedMembers is the registry of the managed session. It declares each
// member there and keeps the declarations of the retained points for the test.
type retainedMembers struct {
	semdriver.ObservedNativeRegistry
	mu           sync.Mutex
	nodes        map[semdriver.NodeRef]semdriver.NodeSpec
	points       map[string]retainedDeclaration
	declarations int
}

type retainedDeclaration struct {
	node   semdriver.NodeSpec
	member semdriver.MemberSpec
	read   semdriver.ObservedReader
}

func (members *retainedMembers) Node(spec semdriver.NodeSpec) (semdriver.NodeRef, error) {
	ref, err := members.ObservedNativeRegistry.Node(spec)
	members.mu.Lock()
	defer members.mu.Unlock()
	members.declarations++
	if err == nil {
		members.nodes[ref] = spec
	}
	return ref, err
}

func (members *retainedMembers) ObserveMember(ref semdriver.NodeRef, spec semdriver.MemberSpec, read semdriver.ObservedReader) error {
	if err := members.ObservedNativeRegistry.ObserveMember(ref, spec, read); err != nil {
		return err
	}
	members.mu.Lock()
	defer members.mu.Unlock()
	members.declarations++
	members.points[string(ref.ID)+"/"+string(spec.Local)] = retainedDeclaration{node: members.nodes[ref], member: spec, read: read}
	return nil
}

type retainedSession struct {
	*declarationSession
	members *retainedMembers
}

func (session *retainedSession) Native() pairingNativeSurface { return session.members }

type retainedSite struct {
	t        *testing.T
	session  *retainedSession
	instance *peerInstance
	runtime  *retainedRuntime
}

const retainedInstance = "energy.manager"

func openRetainedSite(t *testing.T, remotes ...string) *retainedSite {
	t.Helper()
	site := newRetainedSite(t, remotes...)
	ctx := context.Background()
	if err := site.instance.Start(ctx, site.session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { site.instance.Stop(ctx) })
	if site.runtime.sourceNotice == nil {
		t.Fatal("the managed instance installed no source callback")
	}
	return site
}

func newRetainedSite(t *testing.T, remotes ...string) *retainedSite {
	t.Helper()
	ctx := context.Background()
	config := runtimeConfig(filepath.Join(t.TempDir(), "state"), "test-interface", "192.0.2.10:4711", nil)
	for _, ski := range remotes {
		config.Remotes = append(config.Remotes, eebusruntime.Remote{SKI: ski})
	}
	factory := NewFactory()
	plans, err := factory.Plan(driverConfig(retainedInstance, config))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans = %+v, %v", plans, err)
	}
	created, err := factory.Construct(ctx, plans[0])
	if err != nil {
		t.Fatal(err)
	}
	managed := hostsession.Open(t, Kind, retainedInstance, factory.Descriptor())
	observed, ok := managed.Native().(semdriver.ObservedNativeRegistry)
	if !ok {
		t.Fatal("the managed session takes no observed members")
	}
	site := &retainedSite{t: t, instance: created.(*peerInstance), runtime: &retainedRuntime{}, session: &retainedSession{
		declarationSession: &declarationSession{Session: managed},
		members: &retainedMembers{
			ObservedNativeRegistry: observed, nodes: map[semdriver.NodeRef]semdriver.NodeSpec{}, points: map[string]retainedDeclaration{},
		},
	}}
	site.instance.runtime, site.instance.admin = site.runtime, &pairingAdmin{revision: 7}
	return site
}

// hostPoint is what a host reads of one point: the labels of the declaration
// and the state of its observation.
type hostPoint struct {
	device, point, index, quantity, unit string
	value                                string
	status                               string
	received                             int64
}

type hostReading struct {
	hostPoint
	freshness semreg.Freshness
	age       time.Duration
}

var (
	hostDeviceClass = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	hostQuantities  = map[semreg.DefinitionID][2]string{
		"unit.celsius": {"temperature", "celsius"}, "unit.joule": {"energy", "joule"}, "unit.watt": {"power", "watt"},
		"unit.percent": {"ratio", "percent"}, "unit.count": {"count", "count"}, "unit.hertz": {"frequency", "hertz"},
		"unit.ampere": {"current", "ampere"}, "unit.volt": {"voltage", "volt"},
	}
)

// The state in which a host shows an observation. It shows a value only for a
// current one and exports that value only when it is also fresh.
const (
	hostCurrent     = "current"
	hostStale       = "stale"
	hostAbsent      = "absent"
	hostUnavailable = "unavailable"
)

// read applies the host contract for retained points to each declaration. A
// declaration that a host would refuse fails the test.
func (site *retainedSite) read() map[string]hostReading {
	site.t.Helper()
	members := site.session.members
	members.mu.Lock()
	declared := maps.Clone(members.points)
	members.mu.Unlock()
	points := map[string]hostReading{}
	for reference, point := range declared {
		member := point.member
		device, class := strings.CutPrefix(string(point.node.Kind), "native.device.")
		quantity, known := hostQuantities[member.Units]
		schema := semdriver.SchemaRef("eebusreg.retained_point.number")
		if quantity[0] == "temperature" {
			schema = "eebusreg.retained_point.temperature"
		}
		if point.node.Contract != "eebusreg.retained_point" || !class || !hostDeviceClass.MatchString(device) || !known ||
			member.Mode != "retained" || member.Local == "" || member.Schema != schema ||
			point.node.Parent == nil || *point.node.Parent != members.Root() {
			site.t.Fatalf("the host refuses %+v on %+v", member, point.node)
		}
		if number, err := strconv.ParseUint(member.Channel, 10, 64); err != nil || strconv.FormatUint(number, 10) != member.Channel {
			site.t.Fatalf("channel %q of %s is not an index", member.Channel, member.Local)
		}
		reading := hostReading{hostPoint: hostPoint{
			device: device, point: string(member.Local), index: member.Channel, quantity: quantity[0], unit: quantity[1],
		}}
		value, err := point.read(context.Background())
		site.observe(&reading, value, err)
		points[reference] = reading
	}
	return points
}

func (site *retainedSite) observe(reading *hostReading, value semdriver.NativeObservation, failure error) {
	site.t.Helper()
	reading.freshness = value.Freshness
	switch {
	case failure != nil:
		reading.status = hostUnavailable
	case value.Absent:
		reading.status = hostAbsent
	case value.Freshness == semreg.FreshnessStale:
		reading.status = hostStale
	default:
		reading.status, reading.value = hostCurrent, string(value.Encoded)
	}
	held := reading.status == hostCurrent || reading.status == hostStale
	if value.Derived || held != (value.ReceivedAt != nil) || held != (value.Age != nil) || reading.status != hostCurrent && value.Encoded != nil {
		site.t.Fatalf("observation of %s = %+v, %v", reading.point, value, failure)
	}
	if !held {
		return
	}
	received, err := strconv.ParseInt(string(value.ReceivedAt.UnixNanoseconds), 10, 64)
	if err != nil || value.ReceivedAt.ClockID != "clock.utc" {
		site.t.Fatalf("receipt of %s = %+v", reading.point, value.ReceivedAt)
	}
	age, err := strconv.ParseInt(string(*value.Age), 10, 64)
	if err != nil {
		site.t.Fatal(err)
	}
	reading.received, reading.age = received, time.Duration(age)
}

func (site *retainedSite) references() []string {
	site.t.Helper()
	var references []string
	for reference := range site.read() {
		references = append(references, reference)
	}
	slices.Sort(references)
	return references
}

func (site *retainedSite) labels() map[string]hostReading {
	site.t.Helper()
	labels := map[string]hostReading{}
	for _, reading := range site.read() {
		label := reading.device + " " + reading.point + " " + reading.index
		if _, taken := labels[label]; taken {
			site.t.Fatalf("two points share the labels %q", label)
		}
		labels[label] = reading
	}
	return labels
}

func (site *retainedSite) expect(label, value string, status string, freshness semreg.Freshness, received time.Time) {
	site.t.Helper()
	got, declared := site.labels()[label]
	if !declared {
		site.t.Fatalf("point %q is not declared", label)
	}
	wanted := int64(0)
	if !received.IsZero() {
		wanted = received.UnixNano()
	}
	if got.value != value || got.status != status || got.freshness != freshness || got.received != wanted {
		site.t.Fatalf("point %q = %+v, want value %q, status %s, freshness %q and receipt %d", label, got, value, status, freshness, wanted)
	}
}

type retainedValue struct {
	address                  []uint64
	entityType, actor        string
	field, phase, text, unit string
}

var (
	retainedPeer    = strings.Repeat("a", 40)
	retainedSibling = strings.Repeat("b", 40)
)

func retainedNotice(ski string, generation uint64) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: generation}
}

func retainedStop(ski string, generation uint64) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: generation}
}

func withMonitored(notice eebusfacade.RemoteSourceNotice, at time.Time, values ...retainedValue) eebusfacade.RemoteSourceNotice {
	notice.Monitored.Device, notice.Monitored.Generation = "synthetic-peer", notice.Generation
	notice.Monitored.Entities = nil
	for _, value := range values {
		index := -1
		for position := range notice.Monitored.Entities {
			if slices.Equal(notice.Monitored.Entities[position].Entity, value.address) {
				index = position
			}
		}
		if index < 0 {
			index = len(notice.Monitored.Entities)
			notice.Monitored.Entities = slices.Grow(notice.Monitored.Entities, 1)[:index+1]
			entity := &notice.Monitored.Entities[index]
			entity.Entity, entity.EntityType, entity.Actor = value.address, value.entityType, value.actor
		}
		entity := &notice.Monitored.Entities[index]
		last := len(entity.Readings)
		entity.Readings = slices.Grow(entity.Readings, 1)[:last+1]
		reading := &entity.Readings[last]
		reading.Field, reading.Phase, reading.Text, reading.Unit = value.field, value.phase, value.text, value.unit
		reading.Selector, reading.Carrier, reading.ObservedAt = "value/"+value.field+"/"+value.phase, "notify", at
	}
	return notice
}

func withRetainedHeating(notice eebusfacade.RemoteSourceNotice, at time.Time, values ...retainedValue) eebusfacade.RemoteSourceNotice {
	fixtures := make([]heatingFixture, len(values))
	for index, value := range values {
		fixtures[index] = heatingValueFixture(value.address[0], value.entityType, value.field, value.text, value.unit)
		fixtures[index].generation, fixtures[index].observed = notice.Generation, at
	}
	return withHeating(notice, fixtures...)
}

func retainedAggregate(entity uint64, kind, actor, field string, coefficient int64, at time.Time) eebusfacade.QualifiedAggregateEnergy {
	return eebusfacade.QualifiedAggregateEnergy{
		Device: "synthetic-peer", Entity: []uint64{entity}, EntityType: kind, Actor: actor, Field: field, Unit: "Wh",
		ObservedAt: at, Carrier: "notify",
		Direction: eebusfacade.AggregateDirection{Session: 4, PositiveDirection: "consume", MeasurementID: 3, Coefficient: coefficient},
	}
}

func gridPower(text string) retainedValue {
	return retainedValue{[]uint64{3}, "GridConnectionPointOfPremises", "GridConnectionPoint", "power", "", text, "W"}
}

const gridPowerLabel = "grid_connection_point_of_premises power 3"

type retainedFamily struct {
	name   string
	notice func(eebusfacade.RemoteSourceNotice, time.Time) eebusfacade.RemoteSourceNotice
	want   []hostPoint
}

func retainedFamilies() []retainedFamily {
	const gridType, gridActor = "GridConnectionPointOfPremises", "GridConnectionPoint"
	const gridClass, unitActor = "grid_connection_point_of_premises", "MonitoredUnit"
	grid, unit, inverter, station, vehicle := []uint64{3}, []uint64{1}, []uint64{5}, []uint64{4}, []uint64{4, 1}
	type notice = eebusfacade.RemoteSourceNotice
	return []retainedFamily{
		{"grid feed-in limitation", func(source notice, at time.Time) notice {
			source.Configuration = []eebusfacade.QualifiedConfigurationValue{
				{Device: "synthetic-peer", Entity: grid, EntityType: gridType, Actor: gridActor, Feature: 5, Key: 7,
					Field: "powerLimitationFactor", Unit: "%", Generation: 4, ObservedAt: at, Carrier: "reply", Coefficient: 6125, Scale: -2},
				{Device: "synthetic-peer", Entity: []uint64{9}, EntityType: "CEM", Actor: gridActor, Feature: 5, Key: 7,
					Field: "powerLimitationFactor", Unit: "%", Generation: 4, ObservedAt: at, Carrier: "reply", Coefficient: 60},
			}
			return source
		}, []hostPoint{
			{device: gridClass, point: "powerLimitationFactor", index: "3", quantity: "ratio", unit: "percent", value: "61.25"},
			{device: "cem", point: "powerLimitationFactor", index: "9", quantity: "ratio", unit: "percent", value: "60"},
		}},
		{"aggregate energy", func(source notice, at time.Time) notice {
			source.AggregateEnergy = []eebusfacade.QualifiedAggregateEnergy{
				retainedAggregate(6, "BatterySystem", "BatterySystem", "energyCharged", 4, at),
				retainedAggregate(6, "BatterySystem", "BatterySystem", "energyDischarged", -3, at),
				retainedAggregate(7, "PVSystem", "PVSystem", "yieldTotal", -2, at),
				retainedAggregate(3, gridType, gridActor, "energyFeedIn", 12, at),
			}
			return source
		}, []hostPoint{
			{device: "battery_system", point: "energyCharged", index: "6", quantity: "energy", unit: "joule", value: "14400"},
			{device: "battery_system", point: "energyDischarged", index: "6", quantity: "energy", unit: "joule", value: "-10800"},
			{device: "pv_system", point: "yieldTotal", index: "7", quantity: "energy", unit: "joule", value: "-7200"},
			{device: gridClass, point: "energyFeedIn", index: "3", quantity: "energy", unit: "joule", value: "43200"},
		}},
		{"battery state of charge", func(source notice, at time.Time) notice {
			source.BatterySOC = []eebusfacade.QualifiedBatterySOC{{
				Device: "synthetic-peer", Entity: []uint64{6}, Feature: 7, Measurement: 9, Generation: 4,
				ObservedAt: at, Carrier: "notify", Coefficient: 6739, Scale: -2,
			}}
			return source
		}, []hostPoint{
			{device: "battery", point: "stateOfCharge", index: "6", quantity: "ratio", unit: "percent", value: "67.39"},
		}},
		{"room setpoint", func(source notice, at time.Time) notice {
			setpoint := roomSetpointFixture()
			setpoint.Entity, setpoint.Generation, setpoint.ObservedAt = []uint64{13}, 4, at
			source.RoomSetpoints = []eebusfacade.QualifiedRoomSetpoint{setpoint}
			return source
		}, []hostPoint{
			{device: "hvac_room", point: "room_temperature_setpoint", index: "13", quantity: "temperature", unit: "celsius", value: "21.5"},
		}},
		{"heating", func(source notice, at time.Time) notice {
			return withRetainedHeating(source, at,
				retainedValue{address: []uint64{1}, entityType: "DHWCircuit", field: "dhw_temperature", text: "485e-1", unit: "degC"},
				retainedValue{address: []uint64{1}, entityType: "DHWCircuit", field: "dhw_temperature_setpoint", text: "500e-1", unit: "degC"},
				retainedValue{address: []uint64{1}, entityType: "DHWCircuit", field: "dhw_mode", text: "on"},
				retainedValue{address: []uint64{1}, entityType: "DHWCircuit", field: "one_time_dhw", text: "true"},
				retainedValue{address: []uint64{2}, entityType: "HeatingZone", field: "air_temperature", text: "201e-1", unit: "degC"},
				retainedValue{address: []uint64{2}, entityType: "HeatingZone", field: "temperature_setpoint", text: "211e-1", unit: "degC"},
				retainedValue{address: []uint64{2}, entityType: "HeatingZone", field: "name", text: "Zone 1"},
				retainedValue{address: []uint64{5}, entityType: "HVACRoom", field: "room_air_temperature", text: "201e-1", unit: "degC"},
				retainedValue{address: []uint64{8}, entityType: "TemperatureSensor", field: "outdoor_air_temperature", text: "0e0", unit: "degC"})
		}, []hostPoint{
			{device: "dhw_circuit", point: "dhw_temperature", index: "1", quantity: "temperature", unit: "celsius", value: "48.5"},
			{device: "dhw_circuit", point: "dhw_temperature_setpoint", index: "1", quantity: "temperature", unit: "celsius", value: "50"},
			{device: "hvac_room", point: "room_air_temperature", index: "5", quantity: "temperature", unit: "celsius", value: "20.1"},
			{device: "temperature_sensor", point: "outdoor_air_temperature", index: "8", quantity: "temperature", unit: "celsius", value: "0"},
		}},
		{"grid connection", func(source notice, at time.Time) notice {
			return withMonitored(source, at,
				gridPower("0"),
				retainedValue{grid, gridType, gridActor, "energyConsumed", "", "90", "Wh"},
				retainedValue{grid, gridType, gridActor, "currentPerPhase", "a", "6", "A"},
				retainedValue{grid, gridType, gridActor, "currentPerPhase", "b", "7", "A"},
				retainedValue{grid, gridType, gridActor, "voltagePerPhase", "ab", "401.5", "V"},
				retainedValue{grid, gridType, gridActor, "frequency", "", "50.02", "Hz"})
		}, []hostPoint{
			{device: gridClass, point: "power", index: "3", quantity: "power", unit: "watt", value: "0"},
			{device: gridClass, point: "energyConsumed", index: "3", quantity: "energy", unit: "joule", value: "324000"},
			{device: gridClass, point: "currentPerPhase.a", index: "3", quantity: "current", unit: "ampere", value: "6"},
			{device: gridClass, point: "currentPerPhase.b", index: "3", quantity: "current", unit: "ampere", value: "7"},
			{device: gridClass, point: "voltagePerPhase.ab", index: "3", quantity: "voltage", unit: "volt", value: "401.5"},
			{device: gridClass, point: "frequency", index: "3", quantity: "frequency", unit: "hertz", value: "50.02"},
		}},
		{"monitored unit", func(source notice, at time.Time) notice {
			return withMonitored(source, at,
				retainedValue{unit, "HeatPumpAppliance", unitActor, "power", "", "1840", "W"},
				retainedValue{unit, "HeatPumpAppliance", unitActor, "powerPerPhase", "c", "610", "W"},
				retainedValue{unit, "HeatPumpAppliance", unitActor, "energyConsumed", "", "0.5", "Wh"},
				retainedValue{unit, "HeatPumpAppliance", unitActor, "energyProduced", "", "0", "Wh"},
				retainedValue{unit, "HeatPumpAppliance", unitActor, "currentPerPhase", "c", "2.6", "A"},
				retainedValue{unit, "HeatPumpAppliance", unitActor, "voltagePerPhase", "c", "233", "V"},
				retainedValue{unit, "HeatPumpAppliance", unitActor, "frequency", "", "49.9", "Hz"})
		}, []hostPoint{
			{device: "heat_pump_appliance", point: "power", index: "1", quantity: "power", unit: "watt", value: "1840"},
			{device: "heat_pump_appliance", point: "powerPerPhase.c", index: "1", quantity: "power", unit: "watt", value: "610"},
			{device: "heat_pump_appliance", point: "energyConsumed", index: "1", quantity: "energy", unit: "joule", value: "1800"},
			{device: "heat_pump_appliance", point: "energyProduced", index: "1", quantity: "energy", unit: "joule", value: "0"},
			{device: "heat_pump_appliance", point: "currentPerPhase.c", index: "1", quantity: "current", unit: "ampere", value: "2.6"},
			{device: "heat_pump_appliance", point: "voltagePerPhase.c", index: "1", quantity: "voltage", unit: "volt", value: "233"},
			{device: "heat_pump_appliance", point: "frequency", index: "1", quantity: "frequency", unit: "hertz", value: "49.9"},
		}},
		{"inverter", func(source notice, at time.Time) notice {
			return withMonitored(source, at,
				retainedValue{inverter, "Inverter", unitActor, "power", "", "-2400", "W"},
				retainedValue{inverter, "Inverter", unitActor, "frequency", "", "50", "Hz"})
		}, []hostPoint{
			{device: "inverter", point: "power", index: "5", quantity: "power", unit: "watt", value: "-2400"},
			{device: "inverter", point: "frequency", index: "5", quantity: "frequency", unit: "hertz", value: "50"},
		}},
		{"charging", func(source notice, at time.Time) notice {
			return withMonitored(source, at,
				retainedValue{station, "EVSE", "EVSE", "power", "", "3700", "W"},
				retainedValue{station, "EVSE", "EVSE", "operatingState", "", "normalOperation", ""},
				retainedValue{vehicle, "EV", "EV", "connected", "", "true", ""},
				retainedValue{vehicle, "EV", "EV", "identification", "", "1234", ""},
				retainedValue{vehicle, "EV", "EV", "phasesConnected", "", "3", ""},
				retainedValue{vehicle, "EV", "EV", "currentPerPhase", "a", "16", "A"},
				retainedValue{vehicle, "EV", "EV", "powerPerPhase", "a", "3680", "W"},
				retainedValue{vehicle, "EV", "EV", "energyCharged", "", "2000", "Wh"},
				retainedValue{vehicle, "EV", "EV", "stateOfCharge", "", "55", "%"},
				retainedValue{vehicle, "EV", "EV", "stateOfHealth", "", "97.5", "%"},
				retainedValue{vehicle, "EV", "EV", "nominalCapacity", "", "60000", "Wh"},
				retainedValue{vehicle, "EV", "EV", "travelRange", "", "231000", "m"},
				retainedValue{vehicle, "EV", "EV", "minimumChargingPower", "", "1380", "W"},
				retainedValue{vehicle, "EV", "EV", "maximumChargingPower", "", "11000", "W"},
				retainedValue{vehicle, "EV", "EV", "standbyChargingPower", "", "5", "W"})
		}, []hostPoint{
			{device: "evse", point: "power", index: "4", quantity: "power", unit: "watt", value: "3700"},
			{device: "ev", point: "entity_4.phasesConnected", index: "1", quantity: "count", unit: "count", value: "3"},
			{device: "ev", point: "entity_4.currentPerPhase.a", index: "1", quantity: "current", unit: "ampere", value: "16"},
			{device: "ev", point: "entity_4.powerPerPhase.a", index: "1", quantity: "power", unit: "watt", value: "3680"},
			{device: "ev", point: "entity_4.energyCharged", index: "1", quantity: "energy", unit: "joule", value: "7.2e+06"},
			{device: "ev", point: "entity_4.stateOfCharge", index: "1", quantity: "ratio", unit: "percent", value: "55"},
			{device: "ev", point: "entity_4.stateOfHealth", index: "1", quantity: "ratio", unit: "percent", value: "97.5"},
			{device: "ev", point: "entity_4.nominalCapacity", index: "1", quantity: "energy", unit: "joule", value: "2.16e+08"},
			{device: "ev", point: "entity_4.minimumChargingPower", index: "1", quantity: "power", unit: "watt", value: "1380"},
			{device: "ev", point: "entity_4.maximumChargingPower", index: "1", quantity: "power", unit: "watt", value: "11000"},
			{device: "ev", point: "entity_4.standbyChargingPower", index: "1", quantity: "power", unit: "watt", value: "5"},
		}},
		{"aggregated photovoltaic and battery data", func(source notice, at time.Time) notice {
			return withMonitored(source, at,
				retainedValue{[]uint64{7}, "PVSystem", "PVSystem", "nominalPeakPower", "", "10000", "W"},
				retainedValue{[]uint64{7}, "PVSystem", "PVSystem", "power", "", "-4200", "W"},
				retainedValue{[]uint64{6}, "BatterySystem", "BatterySystem", "power", "", "-2500", "W"},
				retainedValue{[]uint64{6}, "BatterySystem", "BatterySystem", "stateOfCharge", "", "64", "%"})
		}, []hostPoint{
			{device: "pv_system", point: "nominalPeakPower", index: "7", quantity: "power", unit: "watt", value: "10000"},
			{device: "pv_system", point: "power", index: "7", quantity: "power", unit: "watt", value: "-4200"},
			{device: "battery_system", point: "power", index: "6", quantity: "power", unit: "watt", value: "-2500"},
			{device: "battery_system", point: "stateOfCharge", index: "6", quantity: "ratio", unit: "percent", value: "64"},
		}},
	}
}

func TestRetainedPointsOfEachPeerFamily(t *testing.T) {
	for _, family := range retainedFamilies() {
		t.Run(family.name, func(t *testing.T) {
			site := openRetainedSite(t, retainedPeer)
			if early := site.read(); len(early) != 0 {
				t.Fatalf("points before the first observation: %+v", early)
			}
			at := time.Now().Add(-time.Minute)
			site.runtime.sourceNotice(family.notice(retainedNotice(retainedPeer, 4), at))
			want := map[hostPoint]bool{}
			for _, point := range family.want {
				point.status, point.received = hostCurrent, at.UnixNano()
				want[point] = true
			}
			got := map[hostPoint]bool{}
			for _, reading := range site.read() {
				got[reading.hostPoint] = true
				if reading.freshness != semreg.FreshnessFresh || reading.age < time.Minute || reading.age > 2*time.Minute {
					t.Errorf("point %+v has freshness %q and age %s", reading.hostPoint, reading.freshness, reading.age)
				}
			}
			if len(want) == 0 || !maps.Equal(got, want) {
				t.Errorf("points = %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestRetainedPointFamiliesCoverEachDeclaredField(t *testing.T) {
	covered := map[string]bool{}
	for _, family := range retainedFamilies() {
		for _, point := range family.want {
			name := point.point
			if strings.HasPrefix(name, "entity_") {
				_, name, _ = strings.Cut(name, ".")
			}
			field, _, _ := strings.Cut(name, ".")
			covered[field] = true
		}
	}
	for field := range retainedFields {
		if !covered[field] {
			t.Errorf("no family exercises %s", field)
		}
	}
	for field := range covered {
		if _, listed := retainedFields[field]; !listed {
			t.Errorf("%s is not a declared field", field)
		}
	}
}

func TestRetainedPointStatesDifferFromARealZero(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	at := time.Now().Add(-time.Minute)
	send := site.runtime.sourceNotice
	send(withMonitored(retainedNotice(retainedPeer, 4), at, gridPower("0")))
	site.expect(gridPowerLabel, "0", hostCurrent, semreg.FreshnessFresh, at)

	later := at.Add(time.Second)
	for _, invalid := range []string{"", "none", "1e999"} {
		send(withMonitored(retainedNotice(retainedPeer, 4), later, gridPower(invalid)))
		site.expect(gridPowerLabel, "", hostCurrent, semreg.FreshnessUnknown, later)
	}
	send(withMonitored(retainedNotice(retainedPeer, 4), later, gridPower("5"), gridPower("6")))
	site.expect(gridPowerLabel, "", hostCurrent, semreg.FreshnessUnknown, later)
	send(withMonitored(retainedNotice(retainedPeer, 4), later, gridPower("5"), gridPower("50e-1")))
	site.expect(gridPowerLabel, "5", hostCurrent, semreg.FreshnessFresh, later)

	share := gridPower("")
	share.field, share.unit = "stateOfCharge", "%"
	for text, want := range map[string]string{"0": "0", "100": "100", "-1": "", "100.5": ""} {
		share.text = text
		send(withMonitored(retainedNotice(retainedPeer, 4), later, gridPower("5"), share))
		freshness := semreg.FreshnessFresh
		if want == "" {
			freshness = semreg.FreshnessUnknown
		}
		site.expect("grid_connection_point_of_premises stateOfCharge 3", want, hostCurrent, freshness, later)
	}

	frequency := gridPower("50")
	frequency.field, frequency.unit = "frequency", "Hz"
	send(withMonitored(retainedNotice(retainedPeer, 4), later, frequency))
	site.expect(gridPowerLabel, "", hostAbsent, "", time.Time{})
	site.expect("grid_connection_point_of_premises frequency 3", "50", hostCurrent, semreg.FreshnessFresh, later)

	send(withMonitored(retainedNotice(retainedPeer, 4), later, gridPower("0"), frequency))
	send(retainedStop(retainedPeer, 4))
	site.expect(gridPowerLabel, "", hostStale, semreg.FreshnessStale, later)

	if err := site.instance.monitoring.revoke(context.Background(), retainedPeer); err != nil {
		t.Fatal(err)
	}
	site.expect(gridPowerLabel, "", hostAbsent, "", time.Time{})
}

func TestRetainedPointsKeepReconnectGenerationsApart(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	first := time.Now().Add(-time.Hour)
	second := first.Add(time.Minute)
	send := func(notice eebusfacade.RemoteSourceNotice) {
		if notice.Kind == eebusfacade.RemoteSourceQualifiedReadings {
			notice.PairingLineage = [32]byte{1}
		}
		site.runtime.sourceNotice(notice)
	}
	frequency := gridPower("50")
	frequency.field, frequency.unit = "frequency", "Hz"
	const frequencyLabel = "grid_connection_point_of_premises frequency 3"
	send(withMonitored(retainedNotice(retainedPeer, 4), first, gridPower("100"), frequency))
	references := site.references()
	send(retainedStop(retainedPeer, 4))
	send(withMonitored(retainedNotice(retainedPeer, 4), second, gridPower("999")))
	site.expect(gridPowerLabel, "", hostStale, semreg.FreshnessStale, first)

	send(retainedNotice(retainedPeer, 5))
	site.expect(gridPowerLabel, "", hostStale, semreg.FreshnessStale, first)
	send(withMonitored(retainedNotice(retainedPeer, 5), second, gridPower("200")))
	site.expect(gridPowerLabel, "200", hostCurrent, semreg.FreshnessFresh, second)
	site.expect(frequencyLabel, "", hostStale, semreg.FreshnessStale, first)
	send(withMonitored(retainedNotice(retainedPeer, 4), second, gridPower("999")))
	send(retainedStop(retainedPeer, 4))
	site.expect(gridPowerLabel, "200", hostCurrent, semreg.FreshnessFresh, second)
	if after := site.references(); !slices.Equal(after, references) {
		t.Fatalf("the reconnect changed the point identities from %v to %v", references, after)
	}

	// A new generation that starts without a stop notice ends the earlier one.
	send(retainedNotice(retainedPeer, 6))
	site.expect(gridPowerLabel, "", hostStale, semreg.FreshnessStale, second)
}

func TestRetainedPointsRequireAnAdmittedPairing(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	at := time.Now().Add(-time.Minute)
	paired := func(ski string, generation uint64, lineage byte, text string) eebusfacade.RemoteSourceNotice {
		notice := withMonitored(retainedNotice(ski, generation), at, gridPower(text))
		notice.PairingLineage = [32]byte{lineage}
		return notice
	}
	send := site.runtime.sourceNotice
	send(paired(retainedPeer, 4, 1, "10"))
	site.expect(gridPowerLabel, "10", hostCurrent, semreg.FreshnessFresh, at)
	send(paired(retainedPeer, 4, 2, "20"))
	site.expect(gridPowerLabel, "10", hostCurrent, semreg.FreshnessFresh, at)
	send(withMonitored(retainedNotice(retainedPeer, 5), at, gridPower("30")))
	site.expect(gridPowerLabel, "10", hostCurrent, semreg.FreshnessFresh, at)

	send(retainedNotice(retainedPeer, 4))
	site.expect(gridPowerLabel, "", hostAbsent, "", time.Time{})
	if err := site.instance.monitoring.revoke(context.Background(), retainedPeer); err != nil {
		t.Fatal(err)
	}
	send(paired(retainedPeer, 5, 1, "40"))
	site.expect(gridPowerLabel, "", hostAbsent, "", time.Time{})
	send(paired(retainedPeer, 5, 3, "50"))
	site.expect(gridPowerLabel, "50", hostCurrent, semreg.FreshnessFresh, at)
}

func TestRetainedPointsKeepPeersAndEntitiesApart(t *testing.T) {
	unlisted := strings.Repeat("c", 40)
	const unlistedLabel = "ev peer_83ba021acb570beb.entity_4.powerPerPhase.a 1"
	site := openRetainedSite(t, retainedPeer, retainedSibling)
	at := time.Now().Add(-time.Minute)
	send := site.runtime.sourceNotice
	charge := func(text string, address ...uint64) retainedValue {
		return retainedValue{address, "EV", "EV", "powerPerPhase", "a", text, "W"}
	}
	phase := charge("13", 4, 1)
	phase.phase = "b"
	field := charge("14", 4, 1)
	field.field, field.unit = "currentPerPhase", "A"
	kind := charge("15", 4, 2)
	kind.entityType, kind.actor = "Inverter", "MonitoredUnit"
	// The unlisted peer arrives first and takes no place of the listed ones.
	send(withMonitored(retainedNotice(unlisted, 4), at, charge("31", 4, 1)))
	send(withMonitored(retainedNotice(retainedSibling, 4), at, charge("21", 4, 1)))
	send(withMonitored(retainedNotice(retainedPeer, 4), at,
		charge("11", 4, 1), charge("12", 5, 1), phase, field, kind, charge("16", 4, 3), charge("17", 1), charge("18", 4, 1, 1)))
	want := map[string]string{
		"ev entity_4.powerPerPhase.a 1":       "11",
		"ev entity_5.powerPerPhase.a 1":       "12",
		"ev entity_4.powerPerPhase.b 1":       "13",
		"ev entity_4.currentPerPhase.a 1":     "14",
		"inverter entity_4.powerPerPhase.a 2": "15",
		"ev entity_4.powerPerPhase.a 3":       "16",
		"ev powerPerPhase.a 1":                "17",
		"ev entity_4_1.powerPerPhase.a 1":     "18",
		"ev p2.entity_4.powerPerPhase.a 1":    "21",
		unlistedLabel:                         "31",
	}
	check := func() {
		t.Helper()
		points := site.read()
		got := map[string]string{}
		for reference, reading := range points {
			got[reading.device+" "+reading.point+" "+reading.index] = reading.value
			for _, ski := range []string{retainedPeer, retainedSibling, unlisted} {
				if strings.Contains(reference, ski) || strings.Contains(reading.point, ski) {
					t.Errorf("point %s names a peer", reading.point)
				}
			}
		}
		if len(points) != len(want) || !maps.Equal(got, want) {
			t.Fatalf("points = %v, want %v", got, want)
		}
	}
	check()

	send(retainedStop(retainedSibling, 4))
	want["ev p2.entity_4.powerPerPhase.a 1"] = ""
	check()
	if err := site.instance.monitoring.revoke(context.Background(), unlisted); err != nil {
		t.Fatal(err)
	}
	want[unlistedLabel] = ""
	check()
	if status := site.labels()["ev p2.entity_4.powerPerPhase.a 1"].status; status != hostStale {
		t.Fatalf("the disconnected sibling is %s", status)
	}
}

func TestRetainedPointLabelsDoNotDependOnTheOrderOfUnlistedPeers(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	power := map[string]string{retainedPeer: "11", retainedSibling: "21"}
	labels := func(order ...string) map[string]string {
		site := openRetainedSite(t, strings.Repeat("c", 40))
		for _, ski := range order {
			site.runtime.sourceNotice(withMonitored(retainedNotice(ski, 4), at, gridPower(power[ski])))
		}
		labels := map[string]string{}
		for label, reading := range site.labels() {
			labels[label] = reading.value
		}
		if len(labels) != len(order) {
			t.Fatalf("labels = %v, want one for each of %d peers", labels, len(order))
		}
		return labels
	}
	first := labels(retainedPeer, retainedSibling)
	if restarted := labels(retainedSibling, retainedPeer); !maps.Equal(restarted, first) {
		t.Fatalf("a restart changed the labels from %v to %v", first, restarted)
	}
	for label, value := range labels(retainedSibling) {
		if first[label] != value {
			t.Fatalf("alone, the peer has the label %q, want one of %v", label, first)
		}
	}
}

func TestRetainedPointsShowRoomReadingsOnlyOnTheirRoom(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	at := time.Now().Add(-time.Minute)
	notice := retainedNotice(retainedPeer, 4)
	var values []retainedValue
	// Two zones and two rooms without a link: the notice pairs them by position.
	for index, text := range []string{"201e-1", "223e-1"} {
		zone, room := []uint64{uint64(index) + 1}, []uint64{uint64(index) + 5}
		values = append(values,
			retainedValue{address: zone, entityType: "HeatingZone", field: "air_temperature", text: text, unit: "degC"},
			retainedValue{address: zone, entityType: "HeatingZone", field: "temperature_setpoint", text: "215e-1", unit: "degC"},
			retainedValue{address: room, entityType: "HVACRoom", field: "room_air_temperature", text: text, unit: "degC"})
		setpoint := roomSetpointFixture()
		setpoint.Device, setpoint.Entity, setpoint.Generation, setpoint.ObservedAt = "synthetic-heating-device", room, 4, at
		notice.RoomSetpoints = append(notice.RoomSetpoints, setpoint)
	}
	site.runtime.sourceNotice(withRetainedHeating(notice, at, values...))
	got := map[string]string{}
	for label, reading := range site.labels() {
		got[label] = reading.value
	}
	want := map[string]string{
		"hvac_room room_air_temperature 5": "20.1", "hvac_room room_temperature_setpoint 5": "21.5",
		"hvac_room room_air_temperature 6": "22.3", "hvac_room room_temperature_setpoint 6": "21.5",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("points = %v, want %v", got, want)
	}
}

func TestRetainedPointsLeaveUndocumentedValuesOut(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	at := time.Now()
	unit, kind, phase, field := gridPower("1"), gridPower("1"), gridPower("1"), gridPower("1")
	unit.unit, kind.entityType, kind.address, phase.phase, field.field = "kW", "_n:vendor_unit", []uint64{8}, "x", "unknown"
	for name, value := range map[string]retainedValue{"unit": unit, "entity type": kind, "phase": phase, "field": field} {
		site.runtime.sourceNotice(withMonitored(retainedNotice(retainedPeer, 4), at, value))
		if points := site.read(); len(points) != 0 {
			t.Errorf("an undocumented %s has points %+v", name, points)
		}
	}
}

func TestRetainedPointReadsUseOnlyHeldValues(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	at := time.Now().Add(-time.Minute)
	site.runtime.sourceNotice(withMonitored(retainedNotice(retainedPeer, 4), at, gridPower("7")))
	members := site.session.members
	if len(members.points) != 1 {
		t.Fatalf("points = %+v, want the grid power", members.points)
	}
	var read semdriver.ObservedReader
	for _, point := range members.points {
		read = point.read
	}
	published := func() []semreg.SnapshotID {
		cut, err := site.session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		var snapshots []semreg.SnapshotID
		for _, snapshot := range cut.Snapshots {
			snapshots = append(snapshots, snapshot.SnapshotID)
		}
		return snapshots
	}
	before, begins, declarations := published(), site.session.begins, members.declarations
	calls, admin := site.runtime.calls.Load(), len(site.instance.admin.(*pairingAdmin).calls)

	// Each publication, notice and trust change needs these locks. A read that
	// waits for one of them does not return.
	site.instance.monitoring.mu.Lock()
	site.instance.mu.Lock()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		var readers sync.WaitGroup
		defer readers.Wait()
		for range 4 {
			readers.Add(1)
			go func() {
				defer readers.Done()
				for range 250 {
					value, err := read(context.Background())
					if err != nil || string(value.Encoded) != "7" || value.Freshness != semreg.FreshnessFresh {
						t.Errorf("held read = %+v, %v", value, err)
						return
					}
				}
			}()
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Error("a retained read waits for a lock of the driver")
	}
	site.instance.mu.Unlock()
	site.instance.monitoring.mu.Unlock()
	<-finished
	if made := site.runtime.calls.Load() - calls; made != 0 || len(site.instance.admin.(*pairingAdmin).calls) != admin {
		t.Fatalf("retained reads made %d runtime calls", made)
	}
	if after := published(); !slices.Equal(after, before) || site.session.begins != begins || members.declarations != declarations {
		t.Fatalf("retained reads changed the publication from %v to %v", before, after)
	}
}

func TestRetainedPointsStayCoherentDuringUpdates(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	start := time.Now().Add(-time.Hour)
	send := func(number int) {
		at := start.Add(time.Duration(number) * time.Second)
		site.runtime.sourceNotice(withMonitored(retainedNotice(retainedPeer, 4), at, gridPower(strconv.Itoa(number))))
	}
	send(0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for number := range 20 {
			send(number)
		}
	}()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		reading := site.labels()[gridPowerLabel]
		number, err := strconv.Atoi(reading.value)
		if err != nil || reading.received != start.Add(time.Duration(number)*time.Second).UnixNano() {
			t.Fatalf("torn observation %+v", reading)
		}
	}
	site.expect(gridPowerLabel, "19", hostCurrent, semreg.FreshnessFresh, start.Add(19*time.Second))
}

func TestRetainedPointsEndWithTheInstance(t *testing.T) {
	site := openRetainedSite(t, retainedPeer)
	at := time.Now().Add(-time.Minute)
	site.runtime.sourceNotice(withMonitored(retainedNotice(retainedPeer, 4), at, gridPower("7")))
	points := site.instance.monitoring.points
	site.instance.FenceWithdrawal()
	site.expect(gridPowerLabel, "", hostUnavailable, "", time.Time{})
	site.runtime.sourceNotice(withMonitored(retainedNotice(retainedPeer, 5), at, gridPower("8")))
	site.expect(gridPowerLabel, "", hostUnavailable, "", time.Time{})
	if len(points.samples) != 0 {
		t.Fatalf("the withdrawn instance holds %+v", points.samples)
	}
}

type retainedFailingSession struct{ *declarationSession }

func (session retainedFailingSession) Publisher() semdriver.Publisher { return session }

func (retainedFailingSession) Begin(context.Context) (semdriver.PublicationTransaction, error) {
	return nil, errors.New("synthetic publication failure")
}

type retainedStartupRuntime struct {
	*retainedRuntime
	notices []eebusfacade.RemoteSourceNotice
}

func (runtime retainedStartupRuntime) Start(ctx context.Context) error {
	if err := runtime.retainedRuntime.Start(ctx); err != nil {
		return err
	}
	for _, notice := range runtime.notices {
		runtime.sourceNotice(notice)
	}
	return nil
}

type retainedStartupSession struct {
	*retainedSession
	firstPublication func() error
}

func (session *retainedStartupSession) Publisher() semdriver.Publisher { return session }

func (session *retainedStartupSession) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	if check := session.firstPublication; check != nil {
		session.firstPublication = nil
		if err := check(); err != nil {
			return nil, err
		}
	}
	return session.retainedSession.Begin(ctx)
}

func TestRetainedPointsRespectQueuedDisconnectDuringStartupPublication(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "publication succeeds"
		if failure {
			name = "publication fails"
		}
		t.Run(name, func(t *testing.T) {
			site := newRetainedSite(t, retainedPeer, retainedSibling)
			at := time.Now().Add(-time.Minute)
			reading := withMonitored(retainedNotice(retainedPeer, 4), at, gridPower("7"))
			reading.PairingLineage = [32]byte{1}
			sibling := withMonitored(retainedNotice(retainedSibling, 4), at, gridPower("8"))
			sibling.PairingLineage = [32]byte{2}
			site.instance.runtime = retainedStartupRuntime{site.runtime, []eebusfacade.RemoteSourceNotice{
				reading, retainedStop(retainedPeer, 4), sibling,
			}}
			publicationFailure := errors.New("synthetic startup publication failure")
			var during hostReading
			session := &retainedStartupSession{retainedSession: site.session, firstPublication: func() error {
				during = site.labels()[gridPowerLabel]
				if failure {
					return publicationFailure
				}
				return nil
			}}
			ctx := context.Background()
			err := site.instance.Start(ctx, session)
			if err == nil {
				t.Cleanup(func() { site.instance.Stop(ctx) })
			}
			if during.status != hostStale || during.freshness != semreg.FreshnessStale || during.value != "" || during.received != at.UnixNano() {
				t.Errorf("reading at the publication boundary = %+v, want stale with receipt %d", during, at.UnixNano())
			}
			if failure {
				if !errors.Is(err, publicationFailure) {
					t.Fatalf("startup returned %v, want %v", err, publicationFailure)
				}
				if site.instance.started {
					t.Error("the instance is still started after the publication failure")
				}
				site.expect(gridPowerLabel, "", hostUnavailable, "", time.Time{})
				if _, ok := site.labels()["grid_connection_point_of_premises p2.power 3"]; ok {
					t.Error("startup replay declared the sibling after the publication failure")
				}
				return
			}
			if err != nil {
				t.Fatalf("startup returned %v", err)
			}
			site.expect(gridPowerLabel, "", hostStale, semreg.FreshnessStale, at)
			site.expect("grid_connection_point_of_premises p2.power 3", "8", hostCurrent, semreg.FreshnessFresh, at)
			reconnected := withMonitored(retainedNotice(retainedPeer, 5), at.Add(time.Second), gridPower("9"))
			reconnected.PairingLineage = reading.PairingLineage
			site.runtime.sourceNotice(reconnected)
			site.expect(gridPowerLabel, "9", hostCurrent, semreg.FreshnessFresh, at.Add(time.Second))
		})
	}
}

func TestRetainedPointsDoNotDependOnPromotion(t *testing.T) {
	key := retainedKey{peer: retainedPeer, class: "grid_connection_point_of_premises", name: "power", index: "3"}
	for name, lineage := range map[string][32]byte{"with a pairing lineage": {1}, "without a pairing lineage": {}} {
		t.Run(name, func(t *testing.T) {
			managed, _ := composedMonitoring(t)
			monitoring := new(peerMonitoring)
			if err := monitoring.start(retainedFailingSession{&declarationSession{Session: managed}}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(monitoring.close)
			notice := withMonitored(retainedNotice(retainedPeer, 4), time.Now(), gridPower("7"))
			notice.PairingLineage = lineage
			if err := monitoring.source(notice); err == nil {
				t.Fatal("the synthetic publication failure was not reported")
			}
			got, err := monitoring.points.observe(key, time.Now())
			if err != nil || string(got.Encoded) != "7" || !monitoring.points.declared[key] {
				t.Fatalf("point after a failed publication = %+v, %v", got, err)
			}
			got.Encoded[0] = 'x'
			if again, err := monitoring.points.observe(key, time.Now()); err != nil || string(again.Encoded) != "7" {
				t.Fatalf("a reader changed the held value to %q, %v", again.Encoded, err)
			}
		})
	}
}

func TestRetainedPointsCompareRepeatedReadingsExactly(t *testing.T) {
	const label = "grid_connection_point_of_premises powerLimitationFactor 3"
	at := time.Now().Add(-time.Minute)
	type limit struct {
		coefficient int64
		scale       int8
	}
	half, equal, above := limit{50, 0}, limit{500, -1}, limit{50_000_000_000_000_001, -15}
	for name, test := range map[string]struct {
		limits    []limit
		value     string
		freshness semreg.Freshness
	}{
		"equal":              {[]limit{half, equal}, "50", semreg.FreshnessFresh},
		"rounded together":   {[]limit{half, above}, "", semreg.FreshnessUnknown},
		"last pair is equal": {[]limit{half, above, above}, "", semreg.FreshnessUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			site := openRetainedSite(t, retainedPeer)
			notice := retainedNotice(retainedPeer, 4)
			for index, limit := range test.limits {
				notice.Configuration = append(notice.Configuration, eebusfacade.QualifiedConfigurationValue{
					Device: "synthetic-peer", Entity: []uint64{3}, EntityType: "GridConnectionPointOfPremises", Actor: "GridConnectionPoint",
					Feature: 5, Key: uint64(index) + 7, Field: "powerLimitationFactor", Unit: "%", Generation: 4, ObservedAt: at,
					Carrier: "reply", Coefficient: limit.coefficient, Scale: limit.scale,
				})
			}
			site.runtime.sourceNotice(notice)
			site.expect(label, test.value, hostCurrent, test.freshness, at)
		})
	}
}

func TestRetainedPointsNeedObservedMembers(t *testing.T) {
	session := &gridMonitoringSession{}
	session.root = semdriver.NodeRef{Bridge: "bridge.grid", ID: "resource.grid-driver"}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	if points := newRetainedPoints(session, nil); points != nil {
		t.Fatalf("points without a registry = %+v", points)
	}
}

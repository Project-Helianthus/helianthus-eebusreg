package driver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/big"
	"slices"
	"strconv"
	"sync"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	retainedPointContract    semdriver.SchemaRef  = "eebusreg.retained_point"
	retainedPointNumber      semdriver.SchemaRef  = retainedPointContract + ".number"
	retainedPointTemperature semdriver.SchemaRef  = retainedPointContract + ".temperature"
	retainedPointMode        semdriver.AccessMode = "retained"
)

var errRetainedPointsClosed = errors.New("retained points are withdrawn")

type retainedForm struct {
	native []string
	schema semdriver.SchemaRef
	unit   semreg.DefinitionID
	factor int64
	limit  int64
}

// retainedFields leaves out the temperature and the setpoint of a heating zone.
// A zone reports neither: the driver copies them from a room, which it can select
// by position alone. The room has its own points for both readings.
var retainedFields = func() map[string]retainedForm {
	fields := map[string]retainedForm{}
	add := func(form retainedForm, names ...string) {
		if form.schema == "" {
			form.schema = retainedPointNumber
		}
		if form.factor == 0 {
			form.factor = 1
		}
		for _, name := range names {
			fields[name] = form
		}
	}
	add(retainedForm{native: []string{"W"}, unit: "unit.watt"},
		"power", "powerPerPhase", "nominalPeakPower", "minimumChargingPower", "maximumChargingPower", "standbyChargingPower")
	add(retainedForm{native: []string{"A"}, unit: "unit.ampere"}, "currentPerPhase")
	add(retainedForm{native: []string{"V"}, unit: "unit.volt"}, "voltagePerPhase")
	add(retainedForm{native: []string{"Hz"}, unit: "unit.hertz"}, "frequency")
	add(retainedForm{native: []string{"Wh"}, unit: "unit.joule", factor: 3600},
		"energyConsumed", "energyProduced", "energyFeedIn", "energyCharged", "energyDischarged", "yieldTotal", "nominalCapacity")
	add(retainedForm{native: []string{"%", "pct"}, unit: "unit.percent", limit: 100},
		"powerLimitationFactor", "stateOfCharge", "stateOfHealth")
	add(retainedForm{native: []string{""}, unit: "unit.count"}, "phasesConnected")
	add(retainedForm{native: []string{"degC"}, unit: "unit.celsius", schema: retainedPointTemperature},
		"dhw_temperature", "dhw_temperature_setpoint", "outdoor_air_temperature", "room_air_temperature", "room_temperature_setpoint")
	return fields
}()

var retainedClasses = map[string]string{
	"Battery":                       "battery",
	"BatterySystem":                 "battery_system",
	"CEM":                           "cem",
	"Compressor":                    "compressor",
	"DHWCircuit":                    "dhw_circuit",
	"EV":                            "ev",
	"EVSE":                          "evse",
	"ElectricalImmersionHeater":     "electrical_immersion_heater",
	"GridConnectionPointOfPremises": "grid_connection_point_of_premises",
	"HVACRoom":                      "hvac_room",
	"HeatPumpAppliance":             "heat_pump_appliance",
	"HeatingZone":                   "heating_zone",
	"Inverter":                      "inverter",
	"PVSystem":                      "pv_system",
	"SmartEnergyAppliance":          "smart_energy_appliance",
	"SubMeterElectricity":           "sub_meter_electricity",
	"TemperatureSensor":             "temperature_sensor",
}

var retainedPhases = []string{"", "a", "b", "c", "ab", "bc", "ac", "abc", "neutral", "ground", "none"}

type retainedKey struct {
	peer, class, name, index string
}

type retainedSample struct {
	number     []byte
	received   int64
	generation uint64
	stale      bool
}

// retainedGeneration is the newest connection generation of one peer that the
// points know. A generation that ended takes no further values, whether or not
// its semantic withdrawal was published.
type retainedGeneration struct {
	number uint64
	ended  bool
}

type retainedPoints struct {
	registry semdriver.ObservedNativeRegistry
	places   map[string]int
	declared map[retainedKey]bool

	mu          sync.Mutex
	samples     map[retainedKey]retainedSample
	generations map[string]retainedGeneration
	closed      bool
}

func configuredPeerPlaces(config eebusruntime.Config) map[string]int {
	places := map[string]int{}
	for _, remote := range config.Remotes {
		ski := normalizeSKI(remote.SKI)
		if _, listed := places[ski]; !listed && ski != "" {
			places[ski] = len(places) + 1
		}
	}
	return places
}

func newRetainedPoints(session semdriver.Session, places map[string]int) *retainedPoints {
	registry, ok := session.Native().(semdriver.ObservedNativeRegistry)
	if !ok {
		return nil
	}
	points := &retainedPoints{
		registry: registry, places: places,
		declared: map[retainedKey]bool{}, samples: map[retainedKey]retainedSample{},
		generations: map[string]retainedGeneration{},
	}
	return points
}

func (points *retainedPoints) hold(remote inbound.Remote, stale bool) {
	if points == nil {
		return
	}
	peer := normalizeSKI(remote.SKI)
	current := map[retainedKey]retainedSample{}
	forms := map[retainedKey]retainedForm{}
	exact := map[retainedKey]*big.Rat{}
	for _, entity := range remote.Entities {
		for _, reading := range entity.Readings {
			key, form, ok := retainedReading(peer, entity, reading)
			if !ok {
				continue
			}
			number, value := form.encode(reading.Text)
			sample := retainedSample{number: number, received: reading.ObservedUnix, generation: remote.Generation, stale: stale}
			if other, repeated := current[key]; repeated {
				// The received values decide, because two of them can round to one encoding.
				if other.number == nil || number == nil || exact[key].Cmp(value) != 0 {
					sample.number = nil
				}
				sample.received = max(sample.received, other.received)
			}
			current[key], forms[key], exact[key] = sample, form, value
		}
	}
	points.mu.Lock()
	known := points.generations[peer]
	if remote.Generation < known.number || remote.Generation == known.number && known.ended {
		points.mu.Unlock()
		return
	}
	points.generations[peer] = retainedGeneration{number: remote.Generation}
	for key, sample := range points.samples {
		if key.peer != peer {
			continue
		}
		if sample.generation == remote.Generation {
			delete(points.samples, key)
			continue
		}
		sample.stale = true
		points.samples[key] = sample
	}
	maps.Copy(points.samples, current)
	points.mu.Unlock()
	keys := make([]retainedKey, 0, len(current))
	for key := range current {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(left, right retainedKey) int {
		return cmp.Or(cmp.Compare(left.class, right.class), cmp.Compare(left.index, right.index), cmp.Compare(left.name, right.name))
	})
	failed := 0
	for _, key := range keys {
		if err := points.declare(key, forms[key]); err != nil {
			failed++
		}
	}
	if failed > 0 {
		slog.Warn("eeBUS retained point declaration failed", "points", failed)
	}
}

func (points *retainedPoints) stop(ski string, generation uint64) {
	if points == nil {
		return
	}
	peer := normalizeSKI(ski)
	points.mu.Lock()
	defer points.mu.Unlock()
	if generation >= points.generations[peer].number {
		points.generations[peer] = retainedGeneration{number: generation, ended: true}
	}
	for key, sample := range points.samples {
		if key.peer == peer && sample.generation <= generation {
			sample.stale = true
			points.samples[key] = sample
		}
	}
}

func (points *retainedPoints) withdraw(ski string) {
	if points == nil {
		return
	}
	peer := normalizeSKI(ski)
	points.mu.Lock()
	defer points.mu.Unlock()
	points.generations[peer] = retainedGeneration{number: points.generations[peer].number, ended: true}
	maps.DeleteFunc(points.samples, func(key retainedKey, _ retainedSample) bool { return key.peer == peer })
}

// unpair removes every value of a peer whose live connection has no pairing,
// also the stale values of earlier connections. The connection can report again
// after the peer is paired again, so its generation does not end here.
func (points *retainedPoints) unpair(ski string, generation uint64) {
	if points == nil {
		return
	}
	peer := normalizeSKI(ski)
	points.mu.Lock()
	defer points.mu.Unlock()
	known := points.generations[peer]
	if generation < known.number {
		return
	}
	if generation > known.number {
		points.generations[peer] = retainedGeneration{number: generation}
	}
	maps.DeleteFunc(points.samples, func(key retainedKey, _ retainedSample) bool { return key.peer == peer })
}

func (points *retainedPoints) close() {
	if points == nil {
		return
	}
	points.mu.Lock()
	defer points.mu.Unlock()
	points.closed = true
	clear(points.samples)
}

func (points *retainedPoints) declare(key retainedKey, form retainedForm) error {
	if points.declared[key] {
		return nil
	}
	name := points.peerPrefix(key.peer) + key.name
	identity := fmt.Sprintf("%q/%q/%q/%q", key.peer, key.class, key.name, key.index)
	root := points.registry.Root()
	node, err := points.registry.Node(semdriver.NodeSpec{
		Parent: &root, Kind: semreg.DefinitionID("native.device." + key.class), Contract: retainedPointContract,
		Local: semdriver.NodeID(fmt.Sprintf("point.%x", sha256.Sum256([]byte(identity)))),
	})
	if err != nil {
		return err
	}
	if err := points.registry.ObserveMember(node, semdriver.MemberSpec{
		Local: semdriver.MemberID(name), Schema: form.schema, Units: form.unit,
		Mode: retainedPointMode, Channel: key.index, Scope: "instance",
	}, func(context.Context) (semdriver.NativeObservation, error) {
		return points.observe(key, time.Now())
	}); err != nil {
		return err
	}
	points.declared[key] = true
	return nil
}

// peerPrefix returns the part of a point name that tells the peers apart. A peer
// outside the configured remotes has no place, and the order in which such peers
// report can change with each start, so its prefix depends on the peer alone.
func (points *retainedPoints) peerPrefix(peer string) string {
	place, configured := points.places[peer]
	switch {
	case !configured:
		digest := sha256.Sum256([]byte(peer))
		return fmt.Sprintf("peer_%x.", digest[:8])
	case place > 1:
		return fmt.Sprintf("p%d.", place)
	}
	return ""
}

func (points *retainedPoints) observe(key retainedKey, now time.Time) (semdriver.NativeObservation, error) {
	points.mu.Lock()
	sample, held := points.samples[key]
	closed := points.closed
	points.mu.Unlock()
	if closed {
		return semdriver.NativeObservation{}, errRetainedPointsClosed
	}
	if !held {
		return semdriver.NativeObservation{Absent: true}, nil
	}
	age := semreg.Uint64(strconv.FormatInt(max(now.UnixNano()-sample.received, 0), 10))
	observation := semdriver.NativeObservation{
		Age: &age, Freshness: semreg.FreshnessFresh,
		ReceivedAt: &semreg.TimePoint{
			UnixNanoseconds: semreg.Int64(strconv.FormatInt(sample.received, 10)), ClockID: "clock.utc", UncertaintyNS: "0",
		},
	}
	switch {
	case sample.stale:
		observation.Freshness = semreg.FreshnessStale
	case sample.number == nil:
		observation.Freshness = semreg.FreshnessUnknown
	default:
		observation.Encoded = slices.Clone(sample.number)
	}
	return observation, nil
}

func retainedReading(peer string, entity inbound.Entity, reading inbound.Reading) (retainedKey, retainedForm, bool) {
	class, known := retainedClasses[entity.Type]
	form, listed := retainedFields[reading.Field]
	if !known || !listed || len(entity.Address) == 0 || !slices.Contains(form.native, reading.Unit) ||
		!slices.Contains(retainedPhases, reading.Phase) {
		return retainedKey{}, retainedForm{}, false
	}
	name := reading.Field
	if reading.Phase != "" {
		name += "." + reading.Phase
	}
	last := len(entity.Address) - 1
	if last > 0 {
		parent := "entity"
		for _, number := range entity.Address[:last] {
			parent += "_" + strconv.FormatUint(number, 10)
		}
		name = parent + "." + name
	}
	return retainedKey{peer: peer, class: class, name: name, index: strconv.FormatUint(entity.Address[last], 10)}, form, true
}

// encode returns the encoding of a reading and its exact value, or nothing for
// a reading that is not a documented number.
func (form retainedForm) encode(text string) ([]byte, *big.Rat) {
	value, ok := new(big.Rat).SetString(text)
	if !ok || form.limit > 0 && (value.Sign() < 0 || value.Cmp(big.NewRat(form.limit, 1)) > 0) {
		return nil, nil
	}
	number, _ := value.Mul(value, big.NewRat(form.factor, 1)).Float64()
	if math.IsInf(number, 0) {
		return nil, nil
	}
	return strconv.AppendFloat(nil, number, 'g', -1, 64), value
}

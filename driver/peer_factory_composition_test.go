package driver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const compositionDevice = "synthetic-composite"

type composedReading struct {
	address                  []uint64
	entityType, actor        string
	field, phase, text, unit string
}

func composedElectrical() []composedReading {
	grid, station, vehicle := []uint64{3}, []uint64{4}, []uint64{4, 1}
	inverter, battery := []uint64{5}, []uint64{6}
	gridType, gridActor := "GridConnectionPointOfPremises", "GridConnectionPoint"
	return []composedReading{
		{grid, gridType, gridActor, "power", "", "15e2", "W"},
		{grid, gridType, gridActor, "energyConsumed", "", "90e0", "Wh"},
		{grid, gridType, gridActor, "currentPerPhase", "a", "6e0", "A"},
		{station, "EVSE", "EVSE", "power", "", "37e2", "W"},
		{station, "EVSE", "EVSE", "operatingState", "", "normalOperation", ""},
		{vehicle, "EV", "EV", "connected", "", "true", ""},
		{vehicle, "EV", "EV", "chargeState", "", "normalOperation", ""},
		{vehicle, "EV", "EV", "currentPerPhase", "a", "16e0", "A"},
		{vehicle, "EV", "EV", "energyCharged", "", "2e3", "Wh"},
		{vehicle, "EV", "EV", "stateOfCharge", "", "55e0", "%"},
		{vehicle, "EV", "EV", "phasesConnected", "", "3e0", ""},
		{inverter, "Inverter", "MonitoredUnit", "frequency", "", "50e0", "Hz"},
		{inverter, "Inverter", "MonitoredUnit", "currentPerPhase", "c", "4e0", "A"},
		{battery, "Battery", "Battery", "power", "", "24e2", "W"},
		{battery, "Battery", "Battery", "powerPerPhase", "b", "23e2", "W"},
		{battery, "Battery", "Battery", "currentPerPhase", "b", "10e0", "A"},
		{battery, "Battery", "Battery", "voltagePerPhase", "b", "231e0", "V"},
		{battery, "Battery", "Battery", "energyConsumed", "", "11e0", "Wh"},
		{battery, "Battery", "Battery", "energyProduced", "", "12e0", "Wh"},
		{battery, "Battery", "Battery", "frequency", "", "49e0", "Hz"},
	}
}

func compositionNotice(ski string, heating, electrical bool) eebusfacade.RemoteSourceNotice {
	notice := eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 4}
	if heating {
		values := []composedReading{
			{address: []uint64{1}, entityType: "HeatingZone", field: "air_temperature", text: "20", unit: "degC"},
			{address: []uint64{2}, entityType: "DHWCircuit", field: "dhw_temperature", text: "48", unit: "degC"},
		}
		notice.Heating = slices.Grow(notice.Heating, len(values))[:len(values)]
		for index, value := range values {
			got := &notice.Heating[index]
			got.Device, got.Entity, got.EntityType = compositionDevice, value.address, value.entityType
			got.Field, got.Text, got.Unit, got.Carrier = value.field, value.text, value.unit, "notify"
			got.Feature, got.Generation, got.ObservedAt = 1, 4, time.Unix(4, 0)
		}
	}
	if !electrical {
		return notice
	}
	if heating {
		notice.Configuration = []eebusfacade.QualifiedConfigurationValue{{
			Device: compositionDevice, Entity: []uint64{3}, Actor: "GridConnectionPoint",
			EntityType: "GridConnectionPointOfPremises", Feature: 5, Key: 7, Field: "powerLimitationFactor",
			Unit: "%", Generation: 4, ObservedAt: time.Unix(4, 0), Carrier: "reply", Coefficient: 70,
		}}
	}
	notice.Monitored.Device, notice.Monitored.Generation = compositionDevice, 4
	entities := make(map[string]int)
	for _, value := range composedElectrical() {
		key := fmt.Sprint(value.address)
		index, exists := entities[key]
		if !exists {
			index = len(entities)
			entities[key] = index
			notice.Monitored.Entities = slices.Grow(notice.Monitored.Entities, 1)[:index+1]
			entity := &notice.Monitored.Entities[index]
			entity.Entity, entity.EntityType, entity.Actor = value.address, value.entityType, value.actor
		}
		entity := &notice.Monitored.Entities[index]
		at := len(entity.Readings)
		entity.Readings = slices.Grow(entity.Readings, 1)[:at+1]
		reading := &entity.Readings[at]
		reading.Field, reading.Phase, reading.Text, reading.Unit = value.field, value.phase, value.text, value.unit
		reading.Selector, reading.Carrier, reading.ObservedAt = "value/"+value.field+"/"+value.phase, "notify", time.Unix(4, 0)
	}
	notice.BatterySOC = []eebusfacade.QualifiedBatterySOC{{
		Device: compositionDevice, Entity: []uint64{6}, Feature: 7, Measurement: 9, Generation: 4,
		ObservedAt: time.Unix(4, 0), Carrier: "notify", Coefficient: 67,
	}}
	return notice
}

type composed struct {
	facts     map[string][]string
	resources []string
}

func readComposed(t *testing.T, session semdriver.Session) composed {
	t.Helper()
	cut, err := session.SemanticInput().Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := composed{facts: map[string][]string{}}
	for _, snapshot := range cut.Snapshots {
		kinds := map[string]string{}
		for _, resource := range snapshot.Resources {
			kinds[string(resource.ResourceID)] = strings.TrimPrefix(string(resource.Kind), "resource.")
			if resource.State == semreg.ResourceCurrent {
				out.resources = append(out.resources, string(resource.Kind)+" "+string(resource.ResourceID))
			}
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
				value := "no-value"
				switch got := candidate.Value; {
				case got == nil:
				case got.Quantity != nil:
					value = fmt.Sprintf("%se%d", got.Quantity.Number.Coefficient, got.Quantity.Number.Exponent10)
				case got.Symbol != nil:
					value = got.Symbol.Token
				}
				out.facts[key] = append(out.facts[key], value)
			}
		}
	}
	for key := range out.facts {
		slices.Sort(out.facts[key])
	}
	slices.Sort(out.resources)
	return out
}

func composedMonitoring(t *testing.T) (semdriver.Session, *peerMonitoring) {
	t.Helper()
	session := hostsession.Open(t, Kind, "composition", NewFactory().Descriptor())
	monitoring := new(peerMonitoring)
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(monitoring.close)
	return session, monitoring
}

func TestManagedHeatingAndElectricalValuesStandSideBySide(t *testing.T) {
	ski := strings.Repeat("a", 40)
	want := map[string][]string{
		"zone thermal.measurement.air_temperature":                   {"29315e-2"},
		"domestic_hot_water thermal.measurement.dhw_temperature":     {"32115e-2"},
		"grid_connection infrastructure.limit.pv_curtailment_factor": {"7e-1"},
		"grid_connection infrastructure.power.pcc":                   {"15e2"},
		"meter infrastructure.energy.import":                         {"396e2", "324e3"},
		"meter infrastructure.energy.export":                         {"432e2"},
		"evse evse.ac.total_active_power":                            {"37e2"},
		"evse evse.status.fault":                                     {"clear"},
		"evse evse.status.readiness":                                 {"ready"},
		"connector evse.status.connection":                           {"connected"},
		"connector evse.status.charging":                             {"charging"},
		"connector evse.status.state":                                {"plugged_in_charging"},
		"connector evse.ac.connected_phases":                         {"3e0"},
		"charging_session evse.energy.session":                       {"72e5"},
		"vehicle evse.vehicle.state_of_charge":                       {"55e-2"},
		"phase evse.ac.current":                                      {"16e0"},
		"inverter pv.ac.frequency":                                   {"5e1"},
		"phase pv.ac.current":                                        {"4e0"},
		"battery_pack storage.state.soc":                             {"67e-2"},
		"phase infrastructure.ac.active_power":                       {"23e2"},
		"phase infrastructure.ac.current":                            {"1e1", "6e0"},
		"phase infrastructure.ac.voltage":                            {"231e0"},
	}
	_, alone := composedMonitoring(t)
	if err := alone.source(compositionNotice(ski, false, true)); err != nil {
		t.Fatal(err)
	}
	electricalResources := readComposed(t, alone.session).resources

	var resources []string
	for _, order := range []struct {
		name  string
		first *eebusfacade.RemoteSourceNotice
	}{
		{name: "together"},
		{name: "heating first", first: ptr(compositionNotice(ski, true, false))},
		{name: "electrical first", first: ptr(compositionNotice(ski, false, true))},
	} {
		t.Run(order.name, func(t *testing.T) {
			session, monitoring := composedMonitoring(t)
			if order.first != nil {
				if err := monitoring.source(*order.first); err != nil {
					t.Fatal(err)
				}
			}
			if err := monitoring.source(compositionNotice(ski, true, true)); err != nil {
				t.Fatal(err)
			}
			got := readComposed(t, session)
			for key := range want {
				slices.Sort(want[key])
			}
			if !maps.EqualFunc(got.facts, want, slices.Equal[[]string]) {
				t.Errorf("semantic read = %q", got.facts)
				for key, values := range want {
					if !slices.Equal(got.facts[key], values) {
						t.Errorf("%s = %q, want %q", key, got.facts[key], values)
					}
				}
			}
			for _, resource := range electricalResources {
				if !slices.Contains(got.resources, resource) {
					t.Errorf("electrical resource changed beside heating: %s of %q", resource, got.resources)
				}
			}
			if resources == nil {
				resources = got.resources
			} else if !slices.Equal(got.resources, resources) {
				t.Errorf("resources depend on the order of arrival: %q, want %q", got.resources, resources)
			}
			stopped := eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 4}
			if err := monitoring.source(stopped); err != nil {
				t.Fatal(err)
			}
			if after := readComposed(t, session); len(after.facts) != 0 {
				t.Errorf("values survived the disconnect: %q", after.facts)
			}
		})
	}
}

func ptr[T any](value T) *T { return &value }

// retainedOutageSession refuses each publication while its outage lasts.
type retainedOutageSession struct {
	*declarationSession
	outage bool
}

func (session *retainedOutageSession) Publisher() semdriver.Publisher { return session }

func (session *retainedOutageSession) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	if session.outage {
		return nil, errors.New("synthetic publication failure")
	}
	return session.declarationSession.Begin(ctx)
}

func TestRetainedPointsKeepAnEndedGenerationOutAfterAFailedPublication(t *testing.T) {
	key := retainedKey{peer: retainedPeer, class: "grid_connection_point_of_premises", name: "power", index: "3"}
	first := time.Now().Add(-time.Minute)
	second := first.Add(time.Second)
	for name, lineage := range map[string][32]byte{"with a pairing lineage": {1}, "without a pairing lineage": {}} {
		reading := func(generation uint64, text string, at time.Time) eebusfacade.RemoteSourceNotice {
			notice := withMonitored(retainedNotice(retainedPeer, generation), at, gridPower(text))
			notice.PairingLineage = lineage
			return notice
		}
		for _, test := range []struct {
			name      string
			end       func(*peerMonitoring) error
			value     string
			freshness semreg.Freshness
			received  time.Time
		}{
			{"disconnect", func(monitoring *peerMonitoring) error {
				return monitoring.source(retainedStop(retainedPeer, 4))
			}, "", semreg.FreshnessStale, first},
			{"trust revocation", func(monitoring *peerMonitoring) error {
				return monitoring.revoke(context.Background(), retainedPeer)
			}, "", "", time.Time{}},
			{"next connection", func(monitoring *peerMonitoring) error {
				return monitoring.source(reading(5, "9", second))
			}, "9", semreg.FreshnessFresh, second},
		} {
			t.Run(test.name+" "+name, func(t *testing.T) {
				managed, _ := composedMonitoring(t)
				session := &retainedOutageSession{declarationSession: &declarationSession{Session: managed}}
				monitoring := new(peerMonitoring)
				if err := monitoring.start(session); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(monitoring.close)
				check := func(value string, freshness semreg.Freshness, received time.Time) {
					t.Helper()
					got, err := monitoring.points.observe(key, time.Now())
					if err != nil || string(got.Encoded) != value || got.Freshness != freshness || got.Absent != received.IsZero() {
						t.Fatalf("point = %+v, %v, want value %q and freshness %q", got, err, value, freshness)
					}
					if !received.IsZero() && string(got.ReceivedAt.UnixNanoseconds) != strconv.FormatInt(received.UnixNano(), 10) {
						t.Fatalf("receipt = %+v, want %d", got.ReceivedAt, received.UnixNano())
					}
				}
				if err := monitoring.source(reading(4, "7", first)); err != nil {
					t.Fatal(err)
				}
				check("7", semreg.FreshnessFresh, first)
				session.outage = true
				if err := test.end(monitoring); err == nil {
					t.Fatal("the synthetic publication failure was not reported")
				}
				check(test.value, test.freshness, test.received)

				// These notices were in flight when the generation ended.
				if err := monitoring.source(reading(4, "8", second)); err == nil {
					t.Fatal("the synthetic publication failure was not reported")
				}
				check(test.value, test.freshness, test.received)
				session.outage = false
				if err := monitoring.source(reading(4, "8", second)); err != nil {
					t.Fatal(err)
				}
				check(test.value, test.freshness, test.received)

				if test.received.IsZero() {
					return
				}
				if err := monitoring.source(reading(6, "10", second)); err != nil {
					t.Fatal(err)
				}
				check("10", semreg.FreshnessFresh, second)
			})
		}
	}
}

func TestRetainedPointsFollowAPairingAfterAFailedRevocation(t *testing.T) {
	key := retainedKey{peer: retainedPeer, class: "grid_connection_point_of_premises", name: "power", index: "3"}
	at := time.Now().Add(-time.Minute)
	paired := func(generation uint64, lineage byte, text string) eebusfacade.RemoteSourceNotice {
		notice := withMonitored(retainedNotice(retainedPeer, generation), at, gridPower(text))
		notice.PairingLineage = [32]byte{lineage}
		return notice
	}
	type site struct {
		*testing.T
		session    *retainedOutageSession
		monitoring *peerMonitoring
	}
	open := func(t *testing.T) site {
		t.Helper()
		managed, _ := composedMonitoring(t)
		opened := site{t, &retainedOutageSession{declarationSession: &declarationSession{Session: managed}}, new(peerMonitoring)}
		if err := opened.monitoring.start(opened.session); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(opened.monitoring.close)
		return opened
	}
	send := func(site site, notice eebusfacade.RemoteSourceNotice) {
		site.Helper()
		if err := site.monitoring.source(notice); (err != nil) != site.session.outage {
			site.Fatalf("notice during outage %t returned %v", site.session.outage, err)
		}
	}
	revoke := func(site site) {
		site.Helper()
		if err := site.monitoring.revoke(context.Background(), retainedPeer); (err != nil) != site.session.outage {
			site.Fatalf("revocation during outage %t returned %v", site.session.outage, err)
		}
	}
	point := func(site site, value string, freshness semreg.Freshness) {
		site.Helper()
		got, err := site.monitoring.points.observe(key, time.Now())
		if err != nil || string(got.Encoded) != value || got.Freshness != freshness || got.Absent != (freshness == "") {
			site.Fatalf("point = %+v, %v, want value %q and freshness %q", got, err, value, freshness)
		}
	}
	published := func(site site, want ...string) {
		site.Helper()
		if got := readComposed(site.T, site.session).facts["grid_connection infrastructure.power.pcc"]; !slices.Equal(got, want) {
			site.Fatalf("published power = %q, want %q", got, want)
		}
	}

	t.Run("paired again after the outage", func(t *testing.T) {
		site := open(t)
		send(site, paired(4, 1, "7"))
		site.session.outage = true
		revoke(site)
		site.session.outage = false
		send(site, paired(5, 1, "8"))
		point(site, "", "")
		published(site)
		send(site, paired(5, 2, "9"))
		point(site, "9", semreg.FreshnessFresh)
		published(site, "9e0")
	})
	t.Run("paired again during the outage", func(t *testing.T) {
		site := open(t)
		send(site, paired(4, 1, "7"))
		site.session.outage = true
		revoke(site)
		send(site, paired(5, 1, "8"))
		send(site, withMonitored(retainedNotice(retainedPeer, 5), at, gridPower("8")))
		point(site, "", "")
		send(site, paired(5, 2, "9"))
		point(site, "9", semreg.FreshnessFresh)
		send(site, retainedStop(retainedPeer, 5))
		point(site, "", semreg.FreshnessStale)
		site.session.outage = false
		send(site, paired(5, 2, "10"))
		point(site, "", semreg.FreshnessStale)
		published(site)
		send(site, paired(6, 2, "11"))
		point(site, "11", semreg.FreshnessFresh)
		published(site, "11e0")
	})
	t.Run("revoked twice during the outage", func(t *testing.T) {
		site := open(t)
		send(site, paired(4, 1, "7"))
		site.session.outage = true
		revoke(site)
		send(site, paired(5, 2, "9"))
		revoke(site)
		point(site, "", "")
		site.session.outage = false
		for _, lineage := range []byte{1, 2} {
			send(site, paired(6, lineage, "10"))
			point(site, "", "")
			published(site)
		}
		send(site, paired(6, 3, "11"))
		point(site, "11", semreg.FreshnessFresh)
		published(site, "11e0")
	})
	// These trust changes arrive only as a notice without a pairing, because the
	// revocation was stored but its request did not succeed.
	t.Run("trust ended on a connection that was not published", func(t *testing.T) {
		site := open(t)
		send(site, paired(4, 1, "7"))
		site.session.outage = true
		send(site, paired(5, 1, "8"))
		point(site, "8", semreg.FreshnessFresh)
		site.session.outage = false
		send(site, retainedNotice(retainedPeer, 5))
		point(site, "", "")
	})
	t.Run("trust ended before a repeated withdrawal", func(t *testing.T) {
		site := open(t)
		send(site, paired(4, 1, "7"))
		site.session.outage = true
		revoke(site)
		send(site, paired(5, 2, "8"))
		point(site, "8", semreg.FreshnessFresh)
		send(site, retainedNotice(retainedPeer, 5))
		point(site, "", "")
	})
	t.Run("trust ended with a reading of an earlier connection", func(t *testing.T) {
		site := open(t)
		frequency := gridPower("50")
		frequency.field, frequency.unit = "frequency", "Hz"
		earlier := key
		earlier.name = "frequency"
		expect := func(value string, freshness semreg.Freshness) {
			t.Helper()
			got, err := site.monitoring.points.observe(earlier, time.Now())
			if err != nil || string(got.Encoded) != value || got.Freshness != freshness || got.Absent != (freshness == "") {
				t.Fatalf("frequency = %+v, %v, want value %q and freshness %q", got, err, value, freshness)
			}
		}
		both := withMonitored(retainedNotice(retainedPeer, 4), at, gridPower("7"), frequency)
		both.PairingLineage = [32]byte{1}
		send(site, both)
		expect("50", semreg.FreshnessFresh)
		send(site, paired(5, 1, "8"))
		point(site, "8", semreg.FreshnessFresh)
		expect("", semreg.FreshnessStale)

		// A late notice of the earlier connection does not end the trust of this one.
		send(site, retainedNotice(retainedPeer, 4))
		point(site, "8", semreg.FreshnessFresh)
		expect("", semreg.FreshnessStale)

		send(site, retainedNotice(retainedPeer, 5))
		point(site, "", "")
		expect("", "")

		// The same connection reports again after the peer is paired again.
		send(site, paired(5, 1, "9"))
		point(site, "9", semreg.FreshnessFresh)
		expect("", "")
	})
}

// retainedStallSession reports each publication that begins during a stall and
// holds it until the stall is released.
type retainedStallSession struct {
	*declarationSession
	stall *retainedStall
	fail  bool
}

type retainedStall struct{ began, release chan struct{} }

func (session *retainedStallSession) Publisher() semdriver.Publisher { return session }

func (session *retainedStallSession) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	if session.stall != nil {
		session.stall.began <- struct{}{}
		<-session.stall.release
	}
	if session.fail {
		return nil, errors.New("synthetic publication failure")
	}
	return session.declarationSession.Begin(ctx)
}

func TestRetainedPointsDoNotWaitForAStalledPublication(t *testing.T) {
	key := retainedKey{peer: retainedPeer, class: "grid_connection_point_of_premises", name: "power", index: "3"}
	first := time.Now().Add(-time.Minute)
	second := first.Add(time.Second)
	paired := func(generation uint64, lineage byte, text string, at time.Time) eebusfacade.RemoteSourceNotice {
		notice := withMonitored(retainedNotice(retainedPeer, generation), at, gridPower(text))
		notice.PairingLineage = [32]byte{lineage}
		return notice
	}
	absent := withMonitored(retainedNotice(retainedPeer, 4), second)
	absent.PairingLineage = [32]byte{1}
	for _, test := range []struct {
		name      string
		revoked   bool // the withdrawal of an earlier pairing is not published yet
		notice    eebusfacade.RemoteSourceNotice
		value     string
		freshness semreg.Freshness
	}{
		{"next reading", false, paired(4, 1, "8", second), "8", semreg.FreshnessFresh},
		{"next connection", false, paired(5, 1, "8", second), "8", semreg.FreshnessFresh},
		{"reading no longer reported", false, absent, "", ""},
		{"next reading before a repeated withdrawal", true, paired(5, 2, "8", second), "8", semreg.FreshnessFresh},
		{"disconnect before a repeated withdrawal", true, retainedStop(retainedPeer, 5), "", semreg.FreshnessStale},
	} {
		t.Run(test.name, func(t *testing.T) {
			managed, _ := composedMonitoring(t)
			session := &retainedStallSession{declarationSession: &declarationSession{Session: managed}}
			monitoring := new(peerMonitoring)
			if err := monitoring.start(session); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(monitoring.close)
			if err := monitoring.source(paired(4, 1, "7", first)); err != nil {
				t.Fatal(err)
			}
			if test.revoked {
				session.fail = true
				if err := monitoring.revoke(context.Background(), retainedPeer); err == nil {
					t.Fatal("the synthetic publication failure was not reported")
				}
				if err := monitoring.source(paired(5, 2, "7", first)); err == nil {
					t.Fatal("the synthetic publication failure was not reported")
				}
				session.fail = false
			}
			point := func() (semdriver.NativeObservation, error) { return monitoring.points.observe(key, time.Now()) }
			if got, err := point(); err != nil || string(got.Encoded) != "7" || got.Freshness != semreg.FreshnessFresh {
				t.Fatalf("point before the stall = %+v, %v", got, err)
			}

			stall := &retainedStall{began: make(chan struct{}, 8), release: make(chan struct{})}
			session.stall = stall
			finished := make(chan error, 1)
			go func() { finished <- monitoring.source(test.notice) }()
			select {
			case <-stall.began:
			case <-time.After(10 * time.Second):
				t.Error("no publication began")
			}
			got, err := point()
			close(stall.release)
			if failure := <-finished; failure != nil {
				t.Error(failure)
			}
			if err != nil || string(got.Encoded) != test.value || got.Freshness != test.freshness || got.Absent != (test.freshness == "") {
				t.Fatalf("point during the stall = %+v, %v, want value %q and freshness %q", got, err, test.value, test.freshness)
			}
			if again, err := point(); err != nil || string(again.Encoded) != test.value || again.Freshness != test.freshness {
				t.Fatalf("point after the stall = %+v, %v, want value %q and freshness %q", again, err, test.value, test.freshness)
			}
		})
	}
}

func TestRetainedPointsEndWhileAnotherPeerPublishes(t *testing.T) {
	ended := retainedKey{peer: retainedPeer, class: "grid_connection_point_of_premises", name: "power", index: "3"}
	sibling := retainedKey{peer: retainedSibling, class: "heat_pump_appliance", name: "power", index: "1"}
	at := time.Now().Add(-time.Minute)
	siblingPower := func(text string, at time.Time) eebusfacade.RemoteSourceNotice {
		return withMonitored(retainedNotice(retainedSibling, 4), at,
			retainedValue{[]uint64{1}, "HeatPumpAppliance", "MonitoredUnit", "power", "", text, "W"})
	}
	for _, test := range []struct {
		name string
		end  func(*peerMonitoring) error
		is   func(semdriver.NativeObservation, error) bool
	}{
		{"disconnect", func(monitoring *peerMonitoring) error {
			return monitoring.source(retainedStop(retainedPeer, 4))
		}, func(got semdriver.NativeObservation, err error) bool {
			return err == nil && got.Freshness == semreg.FreshnessStale && got.Encoded == nil &&
				string(got.ReceivedAt.UnixNanoseconds) == strconv.FormatInt(at.UnixNano(), 10)
		}},
		{"trust revocation", func(monitoring *peerMonitoring) error {
			return monitoring.revoke(context.Background(), retainedPeer)
		}, func(got semdriver.NativeObservation, err error) bool {
			return err == nil && got.Absent
		}},
		{"instance withdrawal", func(monitoring *peerMonitoring) error {
			monitoring.close()
			return nil
		}, func(_ semdriver.NativeObservation, err error) bool {
			return errors.Is(err, errRetainedPointsClosed)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			managed, _ := composedMonitoring(t)
			session := &retainedStallSession{declarationSession: &declarationSession{Session: managed}}
			monitoring := new(peerMonitoring)
			if err := monitoring.start(session); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(monitoring.close)
			points := monitoring.points
			for _, notice := range []eebusfacade.RemoteSourceNotice{
				withMonitored(retainedNotice(retainedPeer, 4), at, gridPower("7")), siblingPower("17", at),
			} {
				if err := monitoring.source(notice); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := points.observe(ended, time.Now()); err != nil || string(got.Encoded) != "7" || got.Freshness != semreg.FreshnessFresh {
				t.Fatalf("point before the stall = %+v, %v", got, err)
			}

			// The sibling holds the shared publication before the peer ends.
			stall := &retainedStall{began: make(chan struct{}, 8), release: make(chan struct{})}
			session.stall = stall
			published, finished := make(chan error, 1), make(chan error, 1)
			go func() {
				published <- monitoring.source(siblingPower("18", at.Add(time.Second)))
			}()
			select {
			case <-stall.began:
			case <-time.After(10 * time.Second):
				t.Fatal("no publication began")
			}
			go func() { finished <- test.end(monitoring) }()
			got, err := points.observe(ended, time.Now())
			for deadline := time.Now().Add(5 * time.Second); !test.is(got, err) && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond)
				got, err = points.observe(ended, time.Now())
			}
			if !test.is(got, err) {
				t.Errorf("point of the ended peer during the stall = %+v, %v", got, err)
			}
			if test.name != "instance withdrawal" {
				if other, err := points.observe(sibling, time.Now()); err != nil || string(other.Encoded) != "18" || other.Freshness != semreg.FreshnessFresh {
					t.Errorf("point of the sibling during the stall = %+v, %v", other, err)
				}
			}
			close(stall.release)
			for _, result := range []chan error{published, finished} {
				if err := <-result; err != nil {
					t.Error(err)
				}
			}
			if got, err := points.observe(ended, time.Now()); !test.is(got, err) {
				t.Errorf("point of the ended peer after the stall = %+v, %v", got, err)
			}
		})
	}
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

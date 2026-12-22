package driver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type heatingFixture struct {
	entity                                uint64
	entityType, device, field, text, unit string
	generation                            uint64
	observed                              time.Time
}

func heatingValueFixture(entity uint64, entityType, field, text, unit string) heatingFixture {
	return heatingFixture{
		entity: entity, entityType: entityType, device: "synthetic-heating-device", field: field, text: text, unit: unit,
		generation: 4, observed: time.Unix(1, 0),
	}
}

func withHeating(notice eebusfacade.RemoteSourceNotice, fixtures ...heatingFixture) eebusfacade.RemoteSourceNotice {
	notice.Heating = slices.Grow(notice.Heating[:0:0], len(fixtures))[:len(fixtures)]
	for index, fixture := range fixtures {
		value := &notice.Heating[index]
		if fixture.entity != 0 {
			value.Entity = []uint64{fixture.entity}
		}
		value.EntityType, value.Device, value.Field = fixture.entityType, fixture.device, fixture.field
		value.Text, value.Unit, value.Feature, value.Selector = fixture.text, fixture.unit, 1, 2
		value.Generation, value.ObservedAt, value.Carrier = fixture.generation, fixture.observed, "reply"
	}
	return notice
}

func TestManagedHeatingDriverWithdrawsWithThePeer(t *testing.T) {
	ski := strings.Repeat("a", 40)
	values := []heatingFixture{
		heatingValueFixture(1, "DHWCircuit", "dhw_temperature", "485e-1", "degC"),
		heatingValueFixture(1, "DHWCircuit", "dhw_temperature_setpoint", "500e-1", "degC"),
		heatingValueFixture(1, "DHWCircuit", "dhw_mode", "on", ""),
		heatingValueFixture(1, "DHWCircuit", "one_time_dhw", "true", ""),
		heatingValueFixture(2, "HeatingZone", "air_temperature", "201e-1", "degC"),
		heatingValueFixture(2, "HeatingZone", "temperature_setpoint", "211e-1", "degC"),
		heatingValueFixture(2, "HeatingZone", "zone_mode", "auto", ""),
		heatingValueFixture(5, "HVACRoom", "room_air_temperature", "201e-1", "degC"),
		heatingValueFixture(5, "HVACRoom", "room_mode", "auto", ""),
		heatingValueFixture(8, "TemperatureSensor", "outdoor_air_temperature", "75e-1", "degC"),
	}
	notice := withHeating(eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: 4,
	}, values...)
	for name, end := range map[string]func(*testing.T, *peerMonitoring){
		"replaced by a newer generation": func(t *testing.T, monitoring *peerMonitoring) {
			if err := monitoring.source(eebusfacade.RemoteSourceNotice{Kind: notice.Kind, SKI: ski, Generation: 5}); err != nil {
				t.Fatal(err)
			}
		},
		"disconnected": func(t *testing.T, monitoring *peerMonitoring) {
			stopped := eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceGenerationStopped, SKI: ski, Generation: 4}
			if err := monitoring.source(stopped); err != nil {
				t.Fatal(err)
			}
		},
		"revoked": func(t *testing.T, monitoring *peerMonitoring) {
			if err := monitoring.revoke(context.Background(), ski); err != nil {
				t.Fatal(err)
			}
		},
		"no longer reported": func(t *testing.T, monitoring *peerMonitoring) {
			if err := monitoring.source(eebusfacade.RemoteSourceNotice{Kind: notice.Kind, SKI: ski, Generation: 4}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			session := &gridMonitoringSession{}
			session.root.Bridge, session.root.ID = "bridge.heating", "resource.heating-driver"
			session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
			monitoring := &peerMonitoring{}
			if err := monitoring.start(session); err != nil {
				t.Fatal(err)
			}
			if err := monitoring.source(notice); err != nil {
				t.Fatal(err)
			}
			var published []semreg.CandidateID
			for _, fact := range session.batch.FactUpserts {
				published = append(published, fact.CandidateID)
			}
			if len(published) != len(values) {
				t.Fatalf("published %d facts, want %d: %+v", len(published), len(values), session.batch.FactUpserts)
			}
			end(t, monitoring)
			for _, candidate := range published {
				if !slices.Contains(session.batch.FactWithdrawals, candidate) {
					t.Errorf("fact %s was not withdrawn", candidate)
				}
			}
		})
	}
}

func TestManagedHeatingDriverIgnoresForeignValues(t *testing.T) {
	current := heatingValueFixture(1, "DHWCircuit", "dhw_temperature", "485e-1", "degC")
	for name, change := range map[string]func(*heatingFixture){
		"other generation":    func(value *heatingFixture) { value.generation = 3 },
		"no device":           func(value *heatingFixture) { value.device = "" },
		"other device":        func(value *heatingFixture) { value.device = "other-device" },
		"no entity":           func(value *heatingFixture) { value.entity = 0 },
		"no observation time": func(value *heatingFixture) { value.observed = time.Time{} },
		"other entity type":   func(value *heatingFixture) { value.entityType = "HeatingZone" },
	} {
		t.Run(name, func(t *testing.T) {
			foreign := current
			foreign.field, foreign.text = "dhw_mode", "on"
			change(&foreign)
			remote := configurationRemote("fixture", 4, nil)
			appendHeating(&remote, withHeating(eebusfacade.RemoteSourceNotice{}, current, foreign))
			if len(remote.Entities) != 1 || len(remote.Entities[0].Readings) != 1 || len(remote.Readings) != 0 ||
				remote.Entities[0].Readings[0].Field != current.field {
				t.Fatalf("remote = %+v, want only the current value", remote)
			}
		})
	}
}

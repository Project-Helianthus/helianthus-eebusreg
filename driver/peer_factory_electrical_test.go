package driver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type monitoredFixture struct {
	address                                     []uint64
	entityType, actor, field, phase, text, unit string
	rank, selector, carrier, direction          string
	observed                                    time.Time
}

func monitoredPower() monitoredFixture {
	return monitoredFixture{
		address: []uint64{3}, entityType: "GridConnectionPointOfPremises", actor: "GridConnectionPoint",
		field: "power", text: "15e2", unit: "W", selector: "measurement/1", carrier: "notify", direction: "consume",
		observed: time.Unix(1, 0),
	}
}

func monitoredNotice(ski, device string, generation uint64, fixtures ...monitoredFixture) eebusfacade.RemoteSourceNotice {
	notice := eebusfacade.RemoteSourceNotice{Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: ski, Generation: generation}
	notice.Monitored.Device, notice.Monitored.Generation = device, generation
	notice.Monitored.Entities = slices.Grow(notice.Monitored.Entities, len(fixtures))[:len(fixtures)]
	for index, fixture := range fixtures {
		entity := &notice.Monitored.Entities[index]
		entity.Entity, entity.EntityType, entity.Actor = fixture.address, fixture.entityType, fixture.actor
		entity.Readings = slices.Grow(entity.Readings, 1)[:1]
		reading := &entity.Readings[0]
		reading.Field, reading.Phase, reading.Text, reading.Unit = fixture.field, fixture.phase, fixture.text, fixture.unit
		reading.Rank, reading.Selector, reading.Carrier = fixture.rank, fixture.selector, fixture.carrier
		reading.EnergyDirection, reading.ObservedAt = fixture.direction, fixture.observed
	}
	return notice
}

func monitoredSession(t *testing.T) (*gridMonitoringSession, *peerMonitoring) {
	t.Helper()
	session := &gridMonitoringSession{}
	session.root.Bridge, session.root.ID = "bridge.electrical", "resource.electrical-driver"
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	monitoring := &peerMonitoring{}
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	return session, monitoring
}

func TestManagedMonitoredValuesWithdrawWithThePeer(t *testing.T) {
	ski := strings.Repeat("a", 40)
	notice := monitoredNotice(ski, "synthetic-grid-device", 4, monitoredPower())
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
			session, monitoring := monitoredSession(t)
			if err := monitoring.source(notice); err != nil {
				t.Fatal(err)
			}
			facts := session.batch.FactUpserts
			if len(facts) != 1 || facts[0].Key.FactID != "infrastructure.power.pcc" || facts[0].Value == nil ||
				facts[0].Value.Quantity == nil || facts[0].Value.Quantity.Unit != "unit.watt" ||
				facts[0].Value.Quantity.Number != (semreg.Decimal{Coefficient: "15", Exponent10: 2}) {
				t.Fatalf("published power = %+v", facts)
			}
			published := facts[0].CandidateID
			end(t, monitoring)
			if !slices.Contains(session.batch.FactWithdrawals, published) {
				t.Fatalf("power was not withdrawn: %+v", session.batch)
			}
		})
	}
}

func TestManagedMonitoredHandoffChecksEveryOwnerField(t *testing.T) {
	ski := strings.Repeat("a", 40)
	base := func() eebusfacade.RemoteSourceNotice {
		return monitoredNotice(ski, "synthetic-grid-device", 4, monitoredPower())
	}
	remote := func() inbound.Remote { return inbound.Remote{SKI: ski, Generation: 4} }

	got := remote()
	appendMonitored(&got, base())
	if len(got.Entities) != 1 || len(got.Entities[0].Readings) != 1 {
		t.Fatalf("handed over = %+v", got)
	}
	reading := got.Entities[0].Readings[0]
	want := inbound.Reading{
		Field: "power", Text: "15e2", Unit: "W", Carrier: "notify", Generation: 4, ObservedUnix: time.Unix(1, 0).UnixNano(),
		Feature: "ski/" + ski + "/measurement/1", EnergyDirection: "consume", WithdrawOnStop: true, WithdrawOnAbsence: true,
	}
	if got.Device != "synthetic-grid-device" || got.Entities[0].Type != "GridConnectionPointOfPremises" ||
		got.Entities[0].Actor != "GridConnectionPoint" || !slices.Equal(got.Entities[0].Address, []uint64{3}) ||
		reading.Field != want.Field || reading.Text != want.Text || reading.Unit != want.Unit || reading.Carrier != want.Carrier ||
		reading.Generation != want.Generation || reading.ObservedUnix != want.ObservedUnix || reading.Feature != want.Feature ||
		reading.EnergyDirection != want.EnergyDirection || !reading.WithdrawOnStop || !reading.WithdrawOnAbsence {
		t.Fatalf("handed over = %+v", got)
	}

	for name, change := range map[string]func(*inbound.Remote, *eebusfacade.RemoteSourceNotice){
		"generation": func(_ *inbound.Remote, notice *eebusfacade.RemoteSourceNotice) { notice.Monitored.Generation = 3 },
		"no device":  func(_ *inbound.Remote, notice *eebusfacade.RemoteSourceNotice) { notice.Monitored.Device = "" },
		"other device": func(remote *inbound.Remote, _ *eebusfacade.RemoteSourceNotice) {
			remote.Device = "synthetic-other-device"
		},
		"no entity address": func(_ *inbound.Remote, notice *eebusfacade.RemoteSourceNotice) {
			notice.Monitored.Entities[0].Entity = nil
		},
		"no observation time": func(_ *inbound.Remote, notice *eebusfacade.RemoteSourceNotice) {
			notice.Monitored.Entities[0].Readings[0].ObservedAt = time.Time{}
		},
		"other entity type at the address": func(remote *inbound.Remote, _ *eebusfacade.RemoteSourceNotice) {
			remote.Entities = []inbound.Entity{{Type: "Inverter", Address: []uint64{3}}}
		},
		"other actor at the address": func(remote *inbound.Remote, _ *eebusfacade.RemoteSourceNotice) {
			remote.Entities = []inbound.Entity{{Type: "GridConnectionPointOfPremises", Actor: "Battery", Address: []uint64{3}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, notice := remote(), base()
			change(&got, &notice)
			appendMonitored(&got, notice)
			for _, entity := range got.Entities {
				if len(entity.Readings) != 0 {
					t.Fatalf("foreign reading handed over: %+v", got)
				}
			}
		})
	}
}

func TestManagedMonitoredRankIsKept(t *testing.T) {
	ski := strings.Repeat("a", 40)
	fixture := monitoredPower()
	fixture.entityType, fixture.rank = "CEM", "relayed"
	got := inbound.Remote{SKI: ski, Generation: 1}
	appendMonitored(&got, monitoredNotice(ski, "synthetic-grid-device", 1, fixture))
	if len(got.Entities) != 1 || got.Entities[0].Readings[0].Rank != "relayed" {
		t.Fatalf("handed over = %+v", got)
	}
}

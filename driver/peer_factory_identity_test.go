package driver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type identitySession struct {
	roomSetpointSession
	scope     semdriver.ResourceScope
	allocated map[semdriver.NodeKey]semreg.ResourceID
	claims    []semdriver.ManufacturerSerialClaim
	refusal   error
	staged    int
}

func newIdentitySession() *identitySession {
	session := &identitySession{
		scope:     semdriver.ResourceScope{Installation: "installation.synthetic", Driver: Kind, Instance: "instance.claim", Bridge: "bridge.claim"},
		allocated: map[semdriver.NodeKey]semreg.ResourceID{},
	}
	session.root = semdriver.NodeRef{Bridge: "bridge.claim", ID: "resource.claim-driver"}
	session.PairingSessionSurface = eebusservicebridge.NewPairingSessionSurface(session)
	return session
}

func (session *identitySession) ResourceIdentity() semdriver.ResourceIdentity { return session }
func (session *identitySession) Scope() semdriver.ResourceScope               { return session.scope }
func (session *identitySession) Publisher() semdriver.Publisher               { return session }
func (session *identitySession) Allocate(key semdriver.NodeKey) (semreg.ResourceID, error) {
	if session.refusal != nil {
		return "", session.refusal
	}
	if id, ok := session.allocated[key]; ok {
		return id, nil
	}
	id := semreg.ResourceID("resource.claim-ledger/" + string(key.Kind) + "/" + key.Anchor.Slot)
	session.allocated[key] = id
	return id, nil
}
func (session *identitySession) AdmitManufacturerSerial(claim semdriver.ManufacturerSerialClaim) error {
	session.claims = append(session.claims, claim)
	return nil
}
func (session *identitySession) Begin(context.Context) (semdriver.PublicationTransaction, error) {
	return session, nil
}
func (session *identitySession) Stage(batch semreg.PublicationBatch) error {
	session.staged++
	session.batch = batch
	return nil
}

func identityNotice(manufacturer, serial string) eebusfacade.RemoteSourceNotice {
	return eebusfacade.RemoteSourceNotice{
		Kind: eebusfacade.RemoteSourceQualifiedReadings, SKI: strings.Repeat("b", 40), Generation: 4,
		Manufacturer: manufacturer, Serial: serial,
		RoomSetpoints: []eebusfacade.QualifiedRoomSetpoint{roomSetpointFixture()},
	}
}

func deliverIdentity(t *testing.T, notice eebusfacade.RemoteSourceNotice) (*identitySession, *peerMonitoring, error) {
	t.Helper()
	session := newIdentitySession()
	monitoring := &peerMonitoring{}
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	return session, monitoring, monitoring.source(notice)
}

// Dropping the manufacturer or the serial from the handoff loses the claim,
// swapping them fails the exact comparison, and naming another node fails the
// comparison with the identity the host allocated for the device.
func TestStatedManufacturerAndSerialBecomeTheClaimOfTheDevice(t *testing.T) {
	both, _, err := deliverIdentity(t, identityNotice("Synthetic Maker", "SYNTHETIC-7"))
	if err != nil {
		t.Fatal(err)
	}
	if len(both.claims) != 1 || both.claims[0].Manufacturer != "Synthetic Maker" || both.claims[0].Serial != "SYNTHETIC-7" {
		t.Fatalf("claims = %+v", both.claims)
	}
	roots := 0
	for key, id := range both.allocated {
		if id == both.claims[0].Member.ID {
			roots++
			if key.Anchor.Parent != "" || key.Driver != Kind || key.Instance != "instance.claim" {
				t.Fatalf("claim member key = %+v", key)
			}
		}
	}
	if roots != 1 || both.claims[0].Member.Bridge != "bridge.claim" {
		t.Fatalf("claim member = %+v of %+v", both.claims[0].Member, both.allocated)
	}
	if len(both.batch.FactUpserts) == 0 {
		t.Fatal("no published values")
	}
	for _, stated := range []struct{ manufacturer, serial string }{{"Synthetic Maker", ""}, {"", "SYNTHETIC-7"}, {"", ""}} {
		partial, _, err := deliverIdentity(t, identityNotice(stated.manufacturer, stated.serial))
		if err != nil {
			t.Fatal(err)
		}
		if len(partial.claims) != 0 || len(partial.batch.FactUpserts) != len(both.batch.FactUpserts) {
			t.Fatalf("%+v: claims %+v, %d of %d values", stated, partial.claims, len(partial.batch.FactUpserts), len(both.batch.FactUpserts))
		}
	}
}

func TestAFailedAllocationIsTheStatusOfTheDriver(t *testing.T) {
	session := newIdentitySession()
	session.refusal = errors.New("synthetic ledger refusal")
	monitoring := &peerMonitoring{}
	if err := monitoring.start(session); err != nil {
		t.Fatal(err)
	}
	instance := &peerInstance{config: eebusruntime.Config{Enabled: true}, started: true, monitoring: monitoring}
	err := monitoring.source(identityNotice("Synthetic Maker", "SYNTHETIC-7"))
	if !errors.Is(err, session.refusal) || session.staged != 0 || len(session.claims) != 0 {
		t.Fatalf("error %v, %d batches, claims %+v", err, session.staged, session.claims)
	}
	want := operatorReadiness{processReady, readinessDegraded, degradedResourceIdentityUnavailable}
	if got := instance.readiness(); got != want {
		t.Fatalf("readiness = %+v, want %+v", got, want)
	}
	session.refusal = nil
	later := identityNotice("Synthetic Maker", "SYNTHETIC-7")
	later.RoomSetpoints[0].ObservedAt = later.RoomSetpoints[0].ObservedAt.Add(time.Second)
	if err := monitoring.source(later); err != nil {
		t.Fatal(err)
	}
	if got := instance.readiness(); got.Degraded == degradedResourceIdentityUnavailable || session.staged == 0 {
		t.Fatalf("readiness after recovery = %+v, %d batches", got, session.staged)
	}
}

// The scope check compares the driver kind and the instance key. Each row
// changes one of them.
func TestASessionForAnotherInstanceIsRefused(t *testing.T) {
	session := newIdentitySession()
	if err := checkResourceScope(session, "instance.claim"); err != nil {
		t.Fatal(err)
	}
	if err := checkResourceScope(session, "instance.other"); err == nil {
		t.Fatal("another instance was accepted")
	}
	session.scope.Driver = "synthetic-other-driver"
	if err := checkResourceScope(session, "instance.claim"); err == nil {
		t.Fatal("another driver was accepted")
	}
}

// The real host requires a parent for every component and episode, and admits a
// claim only for a node of its ledger.
func TestTheHostAdmitsEveryElectricalResourceAndTheClaim(t *testing.T) {
	session := hostsession.Open(t, Kind, "instance.ledger", NewFactory().Descriptor())
	scope := session.(semdriver.ResourceIdentitySession).ResourceIdentity().Scope()
	publisher, err := inbound.New(inbound.Scope{Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge)})
	if err != nil {
		t.Fatal(err)
	}
	reading := func(field, text, unit, phase string) inbound.Reading {
		return inbound.Reading{Field: field, Phase: phase, Text: text, Unit: unit, Rank: "producer", Carrier: "notify", Generation: 4, ObservedUnix: 500}
	}
	current := reading("currentPerPhase", "10", "A", "a")
	entity := func(kind string, address uint64, readings ...inbound.Reading) inbound.Entity {
		return inbound.Entity{Type: kind, Address: []uint64{address}, Readings: readings}
	}
	result, err := publisher.Apply(context.Background(), session, []inbound.Remote{{
		Device: "device.synthetic", SKI: "ski.synthetic", Ready: true, Generation: 4,
		Manufacturer: "Synthetic Maker", Serial: "SYNTHETIC-7",
		Entities: []inbound.Entity{
			entity("EVSE", 1, current), entity("EV", 2, reading("connected", "true", "", "")),
			entity("GridConnectionPointOfPremises", 3, current), entity("Inverter", 4, current), entity("PVSystem", 5),
			entity("BatterySystem", 6), {Type: "Battery", Actor: "Battery", Address: []uint64{7}}, entity("HeatPumpAppliance", 8, current),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, node := range result.Nodes {
		kinds[string(node.Key.Kind)] = true
	}
	for _, kind := range []string{
		"resource.charging_station", "resource.evse", "resource.connector", "resource.charging_session", "resource.phase",
		"resource.vehicle", "resource.grid_connection", "resource.meter", "resource.inverter", "resource.pv_system",
		"resource.storage_system", "resource.battery_pack",
	} {
		if !kinds[kind] {
			t.Errorf("the host has no %s: %v", kind, kinds)
		}
	}
}

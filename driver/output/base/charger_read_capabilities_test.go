package base

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func chargerDefinition(id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: evsePack, ID: semreg.DefinitionID(id), Version: evsePack.Version}
}

func TestChargerReadIsNotAnOutputOperation(t *testing.T) {
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	for _, entry := range catalog.Elements() {
		if entry.Capability == nil || entry.Ref.Owner.Pack != evsePack {
			continue
		}
		read := entry.Capability.Operation == nil
		if read {
			reads++
		}
		if got := isChargerRead(chargerDefinition(string(entry.Ref.ID))); got != read {
			t.Errorf("%s is a read = %v, want %v", entry.Ref.ID, got, read)
		}
	}
	if reads == 0 {
		t.Fatal("the catalog declares no charger read")
	}
	foreign := chargerDefinition("evse.capability.read.evse")
	foreign.Pack.ID = "helianthus.pack.thermal"
	unknown := chargerDefinition("evse.capability.read.unlisted")
	if isChargerRead(foreign) || isChargerRead(unknown) {
		t.Error("a capability the charger pack does not declare is a read")
	}

	resource := semreg.ResourceID("point")
	var services []semreg.ServiceInstance
	var capabilities []semreg.CapabilityInstance
	for _, id := range []string{"evse.capability.read.connector", capabilityAllocatedCurrent} {
		service := semreg.ServiceInstanceID("service." + id)
		services = append(services, semreg.ServiceInstance{InstanceID: service, Resource: &resource})
		capabilities = append(capabilities, semreg.CapabilityInstance{
			InstanceID: semreg.CapabilityInstanceID(id), ServiceInstance: service, Definition: chargerDefinition(id),
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		})
	}
	if got := operationsFor(string(resource), services, capabilities); len(got) != 1 || got[0].Name != operationAllocatedCurrent {
		t.Fatalf("operations = %+v, want only the current setting", got)
	}
}

// chargerReads returns the capability of each charging point with an available
// read, and the availability its power fact states.
func (site *observationSite) chargerReads(t *testing.T) (map[string]semreg.CapabilityInstanceID, map[string]semreg.Availability) {
	t.Helper()
	reads, stated := map[string]semreg.CapabilityInstanceID{}, map[string]semreg.Availability{}
	for _, snapshot := range site.capture(t).Snapshots {
		resources := map[semreg.ServiceInstanceID]string{}
		for _, service := range snapshot.Services {
			if service.Definition == chargerDefinition("evse.service.evse") && service.Availability == semreg.AvailabilityAvailable {
				resources[service.InstanceID] = string(*service.Resource)
			}
		}
		for _, capability := range snapshot.Capabilities {
			if resource := resources[capability.ServiceInstance]; resource != "" && capability.Availability == semreg.AvailabilityAvailable &&
				capability.Definition == chargerDefinition("evse.capability.read.evse") {
				reads[resource] = capability.InstanceID
			}
		}
		for _, fact := range snapshot.Facts {
			if string(fact.Key.FactID) == chargerTotalPower {
				stated[dimensionText(fact.Key, "evse.dimension.evse")] = fact.Candidates[0].Quality.Availability
			}
		}
	}
	return reads, stated
}

// An observation that becomes unavailable keeps its value and its read. The read
// ends with the observation, and a returning one has a new capability.
func TestChargerReadFollowsItsPublishedObservation(t *testing.T) {
	site := openObservationSite(t)
	remote := inbound.Remote{Device: observedPeerDevice, SKI: observedPeerSKI, Ready: true, Generation: 4, MultipleChargers: true}
	for index, power := range []string{"3711", "4857"} {
		remote.Entities = append(remote.Entities, inbound.Entity{Type: "EVSE", Actor: "EVSE", Address: []uint64{uint64(index + 1)},
			Readings: []inbound.Reading{{Field: "power", Text: power, Unit: "W", Rank: "producer", Carrier: "notify", Generation: 4,
				ObservedUnix: 4, WithdrawOnAbsence: index == 1}}})
	}
	apply := func() {
		t.Helper()
		if _, err := site.publisher.Apply(site.ctx, site.session, []inbound.Remote{remote}); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	points := site.chargingPoints(t)
	kept, ended := points["1"], points["2"]
	before, stated := site.chargerReads(t)
	if len(before) != 2 || before[kept] == "" || before[ended] == "" || before[kept] == before[ended] || len(stated) != 2 {
		t.Fatalf("reads of %v = %v with facts %v", points, before, stated)
	}
	apply()
	if again, _ := site.chargerReads(t); !maps.Equal(again, before) {
		t.Fatalf("an unchanged observation changed the reads from %v to %v", before, again)
	}

	readings := remote.Entities[1].Readings
	remote.Entities[0].Readings, remote.Entities[1].Readings = nil, nil
	apply()
	silent, stated := site.chargerReads(t)
	if len(silent) != 1 || silent[kept] != before[kept] || len(stated) != 1 || stated[kept] != semreg.AvailabilityUnavailable {
		t.Fatalf("silent peer: reads %v, facts %v; want the unavailable value of %s", silent, stated, kept)
	}

	remote.Entities[1].Readings = readings
	apply()
	back, _ := site.chargerReads(t)
	if len(back) != 2 || back[kept] != before[kept] || back[ended] == "" || back[ended] == before[ended] {
		t.Fatalf("returned observation: reads %v, before %v", back, before)
	}
}

// A peer can lose and regain its last readings any number of times in one host
// session. The registry limits the services, capabilities and bindings of a
// snapshot, so the ended ones must leave it.
func TestReturningChargerReadsKeepTheSnapshotSize(t *testing.T) {
	site := openObservationSite(t)
	reading := func(field, phase, text, unit string) inbound.Reading {
		return inbound.Reading{Field: field, Phase: phase, Text: text, Unit: unit, Rank: "producer", Carrier: "notify", Generation: 4,
			ObservedUnix: 4, WithdrawOnAbsence: true}
	}
	entities := func(power, vehicle []inbound.Reading) []inbound.Entity {
		return []inbound.Entity{
			{Type: "EVSE", Actor: "EVSE", Address: []uint64{1}, Readings: power},
			{Type: "EV", Actor: "EV", Address: []uint64{1, 1}, Readings: vehicle},
			{Type: "EVSE", Actor: "EVSE", Address: []uint64{2}, Readings: []inbound.Reading{reading("power", "", "4857", "W")}},
		}
	}
	publish := func(list []inbound.Entity) {
		t.Helper()
		remote := inbound.Remote{Device: observedPeerDevice, SKI: observedPeerSKI, Ready: true, Generation: 4, MultipleChargers: true, Entities: list}
		if _, err := site.publisher.Apply(site.ctx, site.session, []inbound.Remote{remote}); err != nil {
			t.Fatal(err)
		}
	}
	reporting := entities([]inbound.Reading{reading("power", "", "3711", "W")}, []inbound.Reading{
		reading("phasesConnected", "", "3", ""), reading("currentPerPhase", "a", "16", "A"), reading("stateOfCharge", "", "55", "%")})
	// held returns the size of the registry, and the native resource of each
	// available read, whose binding must also carry the facts of its resource.
	held := func() ([3]int, map[string]semreg.EvidenceRef) {
		t.Helper()
		var size [3]int
		reads := map[string]semreg.EvidenceRef{}
		for _, snapshot := range site.capture(t).Snapshots {
			size[0] += len(snapshot.Services)
			size[1] += len(snapshot.Capabilities)
			size[2] += len(snapshot.Bindings)
			bindings, services := map[semreg.NativeBindingID]semreg.NativeBinding{}, map[semreg.ServiceInstanceID]semreg.ServiceInstance{}
			for _, binding := range snapshot.Bindings {
				bindings[binding.BindingID] = binding
			}
			for _, service := range snapshot.Services {
				services[service.InstanceID] = service
			}
			for _, capability := range snapshot.Capabilities {
				if !isChargerRead(capability.Definition) || capability.Availability != semreg.AvailabilityAvailable {
					continue
				}
				if !slices.ContainsFunc(snapshot.Facts, func(fact semreg.FactEnvelope) bool {
					return slices.ContainsFunc(fact.Candidates, func(candidate semreg.FactCandidate) bool {
						return candidate.BindingID != nil && *candidate.BindingID == capability.BindingID
					})
				}) {
					t.Fatalf("%s has no fact on its binding", capability.Definition.ID)
				}
				reads[string(*services[capability.ServiceInstance].Resource)] = bindings[capability.BindingID].NativeResource
			}
		}
		return size, reads
	}

	publish(reporting)
	_, first := held()
	if len(first) != 5 {
		t.Fatalf("reads = %v, want those of two charging points, a connector, a phase and a vehicle", first)
	}
	var size [3]int
	for cycle := range 3 {
		publish(entities(nil, nil))
		if _, silent := held(); len(silent) != 1 {
			t.Fatalf("cycle %d: reads of the silent peer = %v, want the one of the sibling", cycle, silent)
		}
		publish(reporting)
		got, reads := held()
		if cycle == 0 {
			size = got
		}
		if got != size {
			t.Fatalf("cycle %d: services, capabilities and bindings = %v, want %v", cycle, got, size)
		}
		if !maps.Equal(reads, first) {
			t.Fatalf("cycle %d: reads name native resources %v, want %v", cycle, reads, first)
		}
	}
}

// recordingSession keeps the batches staged on a real session and can refuse a commit.
type recordingSession struct {
	semdriver.ResourceIdentitySession
	refuse  error
	batches []semreg.PublicationBatch
}

type recordingPublisher struct {
	semdriver.Publisher
	session *recordingSession
}

type recordingTransaction struct {
	semdriver.PublicationTransaction
	session *recordingSession
}

func (s *recordingSession) Publisher() semdriver.Publisher {
	return recordingPublisher{s.ResourceIdentitySession.Publisher(), s}
}

func (p recordingPublisher) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.Publisher.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return recordingTransaction{tx, p.session}, nil
}

func (tx recordingTransaction) Stage(batch semreg.PublicationBatch) error {
	tx.session.batches = append(tx.session.batches, batch)
	return tx.PublicationTransaction.Stage(batch)
}

func (tx recordingTransaction) Commit(ctx context.Context) error {
	if tx.session.refuse != nil {
		return tx.session.refuse
	}
	return tx.PublicationTransaction.Commit(ctx)
}

// A charging session ends in one commit with its read service. A refused commit
// changes nothing and is repeated whole, a committed withdrawal is not repeated,
// and a charging point that never had a read has no service to withdraw.
func TestEndedChargerReadIsWithdrawnOnceWithItsResource(t *testing.T) {
	site := openObservationSite(t)
	session := &recordingSession{ResourceIdentitySession: site.session.(semdriver.ResourceIdentitySession)}
	reading := func(field, text, unit string) inbound.Reading {
		return inbound.Reading{Field: field, Text: text, Unit: unit, Rank: "producer", Carrier: "notify", Generation: 4,
			ObservedUnix: 4, WithdrawOnAbsence: true}
	}
	remote := inbound.Remote{Device: observedPeerDevice, SKI: observedPeerSKI, Ready: true, Generation: 4, MultipleChargers: true,
		Entities: []inbound.Entity{
			{Type: "EVSE", Actor: "EVSE", Address: []uint64{1}, Readings: []inbound.Reading{reading("power", "3711", "W")}},
			{Type: "EV", Actor: "EV", Address: []uint64{1, 1}, Readings: []inbound.Reading{
				reading("connected", "true", ""), reading("chargeState", "normalOperation", ""), reading("energyCharged", "2000", "Wh")}},
			{Type: "EVSE", Actor: "EVSE", Address: []uint64{2}},
		}}
	apply := func() (semreg.PublicationBatch, error) {
		t.Helper()
		_, err := site.publisher.Apply(site.ctx, session, []inbound.Remote{remote})
		return session.batches[len(session.batches)-1], err
	}
	names := func(services map[semreg.ServiceInstanceID]string) []string {
		var out []string
		for _, name := range services {
			out = append(out, name)
		}
		slices.Sort(out)
		return out
	}
	available := func() map[semreg.ServiceInstanceID]string {
		t.Helper()
		out := map[semreg.ServiceInstanceID]string{}
		for _, snapshot := range site.capture(t).Snapshots {
			for _, service := range snapshot.Services {
				if service.Definition.Pack == evsePack && service.Availability == semreg.AvailabilityAvailable {
					out[service.InstanceID] = string(service.Definition.ID)
				}
			}
		}
		return out
	}

	first, err := apply()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ServiceWithdrawals) != 0 || len(first.CapabilityWithdrawals) != 0 {
		t.Fatalf("first publication withdrew %v and %v", first.ServiceWithdrawals, first.CapabilityWithdrawals)
	}
	before := available()
	if got := names(before); !slices.Equal(got, []string{"evse.service.connector", "evse.service.evse", "evse.service.session"}) {
		t.Fatalf("read services = %v", got)
	}
	var ended []semreg.ServiceInstanceID
	var chargingSession semreg.ResourceID
	for _, service := range first.ServiceUpserts {
		if service.Definition != chargerDefinition("evse.service.evse") {
			ended = append(ended, service.InstanceID)
		}
		if service.Definition == chargerDefinition("evse.service.session") {
			chargingSession = *service.Resource
		}
	}

	remote.Entities = []inbound.Entity{remote.Entities[0], remote.Entities[2]}
	session.refuse = errors.New("synthetic refusal")
	refused, err := apply()
	if !errors.Is(err, session.refuse) {
		t.Fatalf("refused commit = %v", err)
	}
	if got := available(); !maps.Equal(got, before) {
		t.Fatalf("a refused commit changed the services from %v to %v", before, got)
	}
	session.refuse = nil
	committed, err := apply()
	if err != nil {
		t.Fatal(err)
	}
	for when, batch := range map[string]semreg.PublicationBatch{"refused": refused, "committed": committed} {
		if !slices.Equal(batch.ServiceWithdrawals, ended) || len(batch.CapabilityWithdrawals) != len(ended) {
			t.Errorf("%s batch withdrew services %v and capabilities %v, want %v with their reads", when,
				batch.ServiceWithdrawals, batch.CapabilityWithdrawals, ended)
		}
		if !slices.ContainsFunc(batch.ResourceUpserts, func(resource semreg.Resource) bool {
			return resource.ResourceID == chargingSession && resource.State != semreg.ResourceCurrent
		}) {
			t.Errorf("%s batch keeps the charging session %s", when, chargingSession)
		}
	}
	if got := names(available()); !slices.Equal(got, []string{"evse.service.evse"}) {
		t.Fatalf("read services after the session = %v", got)
	}

	remote.Entities = remote.Entities[:1]
	again, err := apply()
	if err != nil {
		t.Fatal(err)
	}
	if len(again.ServiceWithdrawals) != 0 || len(again.CapabilityWithdrawals) != 0 {
		t.Fatalf("a later publication withdrew %v and %v again", again.ServiceWithdrawals, again.CapabilityWithdrawals)
	}
}

// statedIdentity lets a publisher state another scope than its host.
type statedIdentity struct {
	semdriver.ResourceIdentity
	stated semdriver.ResourceScope
}

type statedSession struct {
	*recordingSession
	stated semdriver.ResourceScope
}

func (s statedSession) ResourceIdentity() semdriver.ResourceIdentity {
	return statedIdentity{s.recordingSession.ResourceIdentity(), s.stated}
}

func (i statedIdentity) Scope() semdriver.ResourceScope { return i.stated }

func (i statedIdentity) Allocate(key semdriver.NodeKey) (semreg.ResourceID, error) {
	host := i.ResourceIdentity.Scope()
	key.Installation, key.Driver, key.Instance = host.Installation, host.Driver, host.Instance
	return i.ResourceIdentity.Allocate(key)
}

// The staged read names its installation, its instance and its charging point.
func TestChargerReadNamesItsScopeAndChargingPoint(t *testing.T) {
	seen := map[semreg.CapabilityInstanceID]string{}
	for _, scope := range [][2]string{{"installation-one", "one"}, {"installation-one", "two"}, {"installation-two", "one"}} {
		site := openObservationSite(t)
		session := &recordingSession{ResourceIdentitySession: site.session.(semdriver.ResourceIdentitySession)}
		stated := session.ResourceIdentity().Scope()
		stated.Installation, stated.Instance = scope[0], semdriver.InstanceKey(scope[1])
		publisher, err := inbound.New(inbound.Scope{Installation: scope[0], Instance: scope[1], Bridge: string(stated.Bridge)})
		if err != nil {
			t.Fatal(err)
		}
		site.publisher, site.session = publisher, statedSession{session, stated}
		site.publishPeer(t, "3711", "4857")
		reads := session.batches[len(session.batches)-1].CapabilityUpserts
		if len(reads) != 2 {
			t.Fatalf("%v staged %d reads, want one for each charging point", scope, len(reads))
		}
		for _, read := range reads {
			if other, taken := seen[read.InstanceID]; taken {
				t.Errorf("%s and %v both stage read %s", other, scope, read.InstanceID)
			}
			seen[read.InstanceID] = scope[0] + "/" + scope[1]
		}
	}
}

// awaitStation publishes the station right after a new notification of the peer
// and waits until the reader keeps want. The registry evaluates every reading at
// each commit and drops one of the peer after two seconds, so a commit on a slow
// machine can come too late. Such an attempt starts again from the previous
// counters: only its last commit, the one of the station, can lead to want.
func (site *observationSite) awaitStation(t *testing.T, reader *observationReader, binding *eebusruntime.OutputBinding,
	want map[string][]peerMeasurement, powers []string, energy map[string]string,
) {
	t.Helper()
	before := site.energy
	for deadline := time.Now().Add(observationDeadline / 3); ; {
		site.publishPeer(t, powers...)
		site.publishStation(t, energy)
		got, kept := reader.keeps(t, binding, want)
		if kept {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the reader got %v, want %v", got, want)
		}
		site.publishStation(t, before)
	}
}

func (reader *observationReader) readAll(t *testing.T, binding *eebusruntime.OutputBinding, want map[string][]peerMeasurement) map[string][]peerMeasurement {
	t.Helper()
	got := map[string][]peerMeasurement{}
	for id := range want {
		got[id] = reader.read(t, binding.EntityAddress(id))
	}
	return got
}

// keeps reports that want is served for one second without a break. The output
// writes one resource after the other, so a single match can be a state between
// two of them.
func (reader *observationReader) keeps(t *testing.T, binding *eebusruntime.OutputBinding, want map[string][]peerMeasurement) (map[string][]peerMeasurement, bool) {
	t.Helper()
	var got map[string][]peerMeasurement
	var since time.Time
	for deadline := time.Now().Add(observationDeadline / 6); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		got = reader.readAll(t, binding, want)
		switch {
		case !maps.EqualFunc(got, want, slices.Equal[[]peerMeasurement]):
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= time.Second:
			return got, true
		}
	}
	return got, false
}

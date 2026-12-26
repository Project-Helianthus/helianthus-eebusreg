package eebusruntime

import (
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

const (
	stationSourceID      = "source:driver:01"
	stationBindingID     = "binding:driver:01"
	stationSecondBinding = "binding:driver:02"
	meterSourceID        = "source:meter:01"
	secondMeterSourceID  = "source:meter:02"
)

var (
	noCurrent       = [3]string{"0", "0", "0"}
	onA             = [3]string{"10", "0", "0"}
	onAAndB         = [3]string{"10", "10", "0"}
	nominalReadings = [3]string{"230", "230", "230"}
)

type voltageReading struct {
	source   string
	binding  string
	volts    [3]string
	declared bool
}

type sessionCharger struct {
	volts      [3]string
	amperes    [3]string
	connection string
	session    string
	others     []voltageReading
	noPhases   bool
	// unavailable withdraws the allocated-current capability.
	unavailable bool
}

func connectedCharger(amperes [3]string) sessionCharger {
	return sessionCharger{volts: nominalReadings, amperes: amperes, connection: "connected", session: "resource:session:01"}
}

func meterReading(source, volts string) voltageReading {
	return voltageReading{source: source, binding: "binding:of:" + source, volts: [3]string{volts, volts, volts}}
}

func sessionChargerCapture(t *testing.T, charger sessionCharger) operations.Capture {
	t.Helper()
	const (
		asset     = "asset:site:01"
		evseID    = "resource:evse:01"
		connector = "resource:connector:01"
		service   = "service:connector:01"
	)
	kernel, err := semreg.NewGraphPublicationKernel(asset, routerCatalog(t), evse.New(), energymanagement.New())
	if err != nil {
		t.Fatal(err)
	}
	const configSource, configEpoch = "source:configuration:01", "source-epoch:configuration:01"
	config := routerBatch(asset, configSource, configEpoch, "1", "1", "0")
	config.SourceUpserts = []semreg.SourceDescriptor{routerSource(configSource, configEpoch)}
	config.ResourceUpserts = routerEVSEResources(asset, evseID, connector)
	if charger.session != "" {
		episode := routerResource(charger.session, "resource.charging_session", "session-"+charger.session, evseID, false)
		episode.Anchor.Class = semreg.AnchorEpisode
		config.ResourceUpserts = append(config.ResourceUpserts, episode)
		sort.Slice(config.ResourceUpserts, func(i, j int) bool {
			return config.ResourceUpserts[i].ResourceID < config.ResourceUpserts[j].ResourceID
		})
	}
	config.RelationUpserts = []semreg.RelationInstance{routerConnectorRelation(evseID, connector)}
	snapshot := routerApply(t, kernel, config)

	byBinding := map[string][]semreg.FactCandidate{}
	add := func(source, binding, fact, dimension, subject, value, unit string) *semreg.FactCandidate {
		id := "candidate:" + binding + ":" + fact + ":" + subject
		epoch := "source-epoch:of:" + source
		byBinding[binding] = append(byBinding[binding], routerMeasuredFact(id, fact, dimension, subject, value, unit, binding, source, epoch, "1"))
		return &byBinding[binding][len(byBinding[binding])-1]
	}
	phases := []string{"resource:phase:a", "resource:phase:b", "resource:phase:c"}
	add(stationSourceID, stationBindingID, "evse.limit.configured_current", "evse.dimension.evse", evseID, "32", "unit.ampere")
	for index, phase := range phases {
		if charger.volts[index] != "" {
			add(stationSourceID, stationBindingID, "evse.ac.voltage", "evse.dimension.phase", phase, charger.volts[index], "unit.volt")
		}
		if charger.amperes[index] != "" {
			add(stationSourceID, stationBindingID, "evse.ac.current", "evse.dimension.phase", phase, charger.amperes[index], "unit.ampere")
		}
	}
	if charger.connection != "" {
		state := add(stationSourceID, stationBindingID, "evse.status.connection", "evse.dimension.connector", connector, "1", "unit.ampere")
		state.Value = &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "evse.status.connection", Token: charger.connection, Known: true}}
	}
	var declared []semreg.FactCandidate
	bindingSource := map[string]string{stationBindingID: stationSourceID}
	for _, other := range charger.others {
		for index, phase := range phases {
			if other.volts[index] == "" {
				continue
			}
			if !other.declared {
				bindingSource[other.binding] = other.source
				add(other.source, other.binding, "evse.ac.voltage", "evse.dimension.phase", phase, other.volts[index], "unit.volt")
				continue
			}
			fact := routerMeasuredFact("candidate:declared:"+phase, "evse.ac.voltage", "evse.dimension.phase", phase, other.volts[index], "unit.volt", stationBindingID, stationSourceID, "source-epoch:of:"+stationSourceID, "1")
			proof := routerEvidence("certification-" + phase)
			proof.Kind = semreg.EvidenceKindCertification
			fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
			fact.Origin = semreg.OriginRef{OriginID: semreg.OriginID("origin:declared:" + phase), Kind: semreg.OriginDeclared, Evidence: []semreg.EvidenceRef{proof}}
			fact.Evidence = []semreg.EvidenceRef{proof}
			declared = append(declared, fact)
		}
	}

	sources := []string{stationSourceID}
	for _, source := range bindingSource {
		if !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	sort.Strings(sources[1:])
	for _, source := range sources {
		epoch := "source-epoch:of:" + source
		batch := routerBatch(asset, source, epoch, "1", "1", string(snapshot.Revisions.Semantic))
		batch.SourceUpserts = []semreg.SourceDescriptor{routerSource(source, epoch)}
		var bindings []string
		for binding, owner := range bindingSource {
			if owner == source {
				bindings = append(bindings, binding)
			}
		}
		sort.Strings(bindings)
		for _, binding := range bindings {
			batch.BindingUpserts = append(batch.BindingUpserts, routerBinding(asset, binding, source, epoch, "1"))
			linked := semreg.ResourceID(evseID)
			batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, semreg.IdentityLink{
				AssetID: asset, BindingID: semreg.NativeBindingID(binding), State: semreg.LinkQualified,
				Basis: []semreg.EvidenceRef{routerEvidence("link-" + binding)}, Revision: "1", Resource: &linked,
			})
			batch.FactUpserts = append(batch.FactUpserts, byBinding[binding]...)
		}
		if source == stationSourceID {
			batch.FactUpserts = append(batch.FactUpserts, declared...)
			batch.RelationUpserts = routerPhaseRelations(connector, stationBindingID, source, epoch)
			if charger.noPhases {
				batch.RelationUpserts = batch.RelationUpserts[:0]
			}
			if charger.session != "" {
				relation := routerPhaseRelations(connector, stationBindingID, source, epoch)[0]
				relation.Definition = semreg.PackElement(routerRef("helianthus.pack.evse", "evse.relation.connector_session"))
				relation.To = semreg.ResourceID(charger.session)
				batch.RelationUpserts = append(batch.RelationUpserts, relation)
			}
			subject := semreg.ResourceID(connector)
			batch.ServiceUpserts = []semreg.ServiceInstance{{
				InstanceID: service, AssetID: asset, Definition: routerRef("helianthus.pack.evse", "evse.service.connector"),
				BindingID: stationBindingID, SourceEpochID: semreg.SourceEpochID(epoch), DriverGeneration: "1",
				Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &subject,
			}}
			batch.CapabilityUpserts = []semreg.CapabilityInstance{{
				InstanceID: "cap:connector:01", AssetID: asset, ServiceInstance: service,
				Definition: routerRef("helianthus.pack.evse", "evse.capability.set_allocated_current"), BindingID: stationBindingID,
				SourceEpochID: semreg.SourceEpochID(epoch), DriverGeneration: "1",
				Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
				Constraints:        []semreg.TypedField{routerQuantity("evse.limit.allocated_current", "15", "unit.ampere")},
				ActivationEvidence: []semreg.EvidenceRef{routerEvidence("activation-cap")}, Revision: "1",
			}}
			if charger.unavailable {
				batch.CapabilityUpserts = batch.CapabilityUpserts[:0]
			}
		}
		sort.Slice(batch.FactUpserts, func(i, j int) bool { return batch.FactUpserts[i].CandidateID < batch.FactUpserts[j].CandidateID })
		snapshot = routerApply(t, kernel, batch)
	}
	return routerMeasure(snapshot)
}

func (f *followFixture) observe(t *testing.T, charger sessionCharger) {
	t.Helper()
	f.feed.captures[deviceChargerResource] = sessionChargerCapture(t, charger)
	f.binding.Apply(LensResult{Family: "charger", ResourceID: deviceChargerResource, LensAdmitted: true, RuntimeEnabled: true})
	requireMissingInput(t, f.binding.MonitoringLoss(deviceChargerResource), "")
}

func (f *followFixture) write(t *testing.T, watts float64, amperes string, declared bool) {
	t.Helper()
	limit := f.limit(t, deviceChargerResource)
	limit.handle(eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	answer := limit.handle(expiryEvent(limit.address, limit.kind, watts, true, time.Now().Add(10*time.Second)))
	if !answer.Approve {
		t.Fatalf("manager write of %v W refused: %+v", watts, answer)
	}
	if outcome := expiryReceive(t, f.port.outcomes); outcome.Declared != declared {
		t.Fatalf("declared %t, want %t: %+v", outcome.Declared, declared, outcome)
	}
	f.requireManagerSent(t, amperes)
}

func (f *followFixture) release(t *testing.T) {
	t.Helper()
	f.managerWrite(t, deviceChargerResource, 0, false, 0)
	expiryReceive(t, f.port.calls)
}

func TestPowerLimitRestingCarKeepsThePhasesOfItsSession(t *testing.T) {
	t.Run("rests under the limit", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.observe(t, connectedCharger(onA))
		fixture.write(t, 3000, "13", false)
		resting := connectedCharger(noCurrent)
		fixture.observe(t, resting)
		fixture.requireQuiet(t, deviceChargerResource)
		higher := resting
		higher.volts = [3]string{"231", "231", "231"}
		fixture.observe(t, higher)
		fixture.requireFollowed(t, "12")
		fixture.observe(t, resting)
		fixture.requireFollowed(t, "13")
		fixture.write(t, 3500, "15", false)
	})
	t.Run("drew before the manager wrote", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.observe(t, connectedCharger(onA))
		fixture.observe(t, connectedCharger(noCurrent))
		fixture.write(t, 3000, "13", false)
		fixture.observe(t, connectedCharger(noCurrent))
		fixture.requireQuiet(t, deviceChargerResource)
	})
	t.Run("drew after a release", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.observe(t, connectedCharger(noCurrent))
		fixture.write(t, 3000, "0", false)
		fixture.release(t)
		fixture.observe(t, connectedCharger(onA))
		fixture.observe(t, connectedCharger(noCurrent))
		fixture.write(t, 3000, "13", false)
	})
}

func TestPowerLimitWithoutAConnectionStateCountsFromTheEffectiveLimit(t *testing.T) {
	silent := func(amperes [3]string) sessionCharger {
		charger := connectedCharger(amperes)
		charger.connection, charger.session = "", ""
		return charger
	}
	fixture := newFollowFixture(t)
	fixture.observe(t, silent(onA))
	fixture.observe(t, silent(noCurrent))
	fixture.write(t, 3000, "0", false)
	fixture.observe(t, silent(onA))
	fixture.requireFollowed(t, "13")
	fixture.observe(t, silent(noCurrent))
	fixture.requireQuiet(t, deviceChargerResource)
	fixture.release(t)
	fixture.observe(t, silent(noCurrent))
	fixture.write(t, 3000, "0", false)
}

func TestPowerLimitKeepsKnownSessionWithoutConnectionState(t *testing.T) {
	fixture := newFollowFixture(t)
	drawing := connectedCharger(onA)
	drawing.connection = ""
	resting := drawing
	resting.amperes = noCurrent
	fixture.observe(t, drawing)
	fixture.observe(t, resting)
	fixture.write(t, 3000, "13", false)
	fixture.observe(t, resting)
	fixture.requireQuiet(t, deviceChargerResource)
	fixture.release(t)
	fixture.write(t, 3000, "13", false)
}

func TestPowerLimitRefusedWriteCountsNoPhasesWithoutAConnectionState(t *testing.T) {
	silent := func(amperes [3]string) sessionCharger {
		charger := connectedCharger(amperes)
		charger.connection, charger.session = "", ""
		return charger
	}
	fixture := newFollowFixture(t)
	fixture.observe(t, silent(onA))
	limit := fixture.limit(t, deviceChargerResource)
	limit.handle(eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	fixture.port.status = operations.RouteResultRefused
	if answer := limit.handle(expiryEvent(limit.address, limit.kind, 3000, true, time.Now().Add(10*time.Second))); answer.Approve {
		t.Fatalf("refused write approved: %+v", answer)
	}
	expiryReceive(t, fixture.port.outcomes)
	fixture.requireManagerSent(t, "13")
	fixture.port.status = operations.RouteResultProtocolAck
	fixture.observe(t, silent(noCurrent))
	fixture.write(t, 3000, "0", false)
}

func TestPowerLimitCarSeenOnMorePhasesCountsThem(t *testing.T) {
	fixture := newFollowFixture(t)
	fixture.observe(t, connectedCharger(noCurrent))
	fixture.write(t, 3000, "0", false)
	fixture.observe(t, connectedCharger(onA))
	fixture.requireFollowed(t, "13")
	fixture.observe(t, connectedCharger(onAAndB))
	fixture.requireFollowed(t, "6")
	fixture.observe(t, connectedCharger(noCurrent))
	fixture.requireQuiet(t, deviceChargerResource)
	fixture.write(t, 3500, "7", false)
}

func TestPowerLimitNewSessionStartsWithoutPhases(t *testing.T) {
	next := func(amperes [3]string) sessionCharger {
		charger := connectedCharger(amperes)
		charger.session = "resource:session:02"
		return charger
	}
	t.Run("during the limit", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.observe(t, connectedCharger(onA))
		fixture.write(t, 3000, "13", false)
		fixture.observe(t, next(noCurrent))
		fixture.requireFollowed(t, "0")
	})
	t.Run("before the limit", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.observe(t, connectedCharger(onA))
		fixture.observe(t, next(noCurrent))
		fixture.write(t, 3000, "0", false)
	})
	t.Run("after a disconnect", func(t *testing.T) {
		fixture := newFollowFixture(t)
		fixture.observe(t, connectedCharger(onA))
		gone := connectedCharger(noCurrent)
		gone.connection = "disconnected"
		fixture.observe(t, gone)
		fixture.observe(t, connectedCharger(noCurrent))
		fixture.write(t, 3000, "0", false)
	})
}

func TestPowerLimitSilentIdlePhaseStillFollowsMorePhases(t *testing.T) {
	silentC := func(amperes [3]string) sessionCharger {
		charger := connectedCharger(amperes)
		charger.volts[2], charger.amperes[2] = "", ""
		return charger
	}
	fixture := newFollowFixture(t)
	fixture.observe(t, silentC(onA))
	fixture.write(t, 3000, "13", false)
	fixture.observe(t, silentC(onAAndB))
	fixture.requireFollowed(t, "6")
}

func TestPowerLimitDisconnectWithoutTheCapabilityForgetsThePhases(t *testing.T) {
	charger := func(amperes [3]string, connection string) sessionCharger {
		charger := connectedCharger(amperes)
		charger.connection, charger.session = connection, ""
		return charger
	}
	fixture := newFollowFixture(t)
	fixture.observe(t, charger(onA, "connected"))
	fixture.write(t, 3000, "13", false)
	gone := charger(noCurrent, "disconnected")
	gone.unavailable = true
	fixture.feed.captures[deviceChargerResource] = sessionChargerCapture(t, gone)
	fixture.binding.Apply(LensResult{Family: "charger", ResourceID: deviceChargerResource, LensAdmitted: true, RuntimeEnabled: true})
	if limit := fixture.binding.byResource[deviceChargerResource].powerLimit; limit != nil {
		t.Fatalf("limit served without the capability: %v", limit)
	}
	fixture.observe(t, charger(noCurrent, "connected"))
	fixture.write(t, 3000, "0", false)
}

func TestPowerLimitVoltageOrder(t *testing.T) {
	ownBinding := meterReading(stationSourceID, "240")
	ownBinding.binding = stationSecondBinding
	declaredValue := meterReading(stationSourceID, "200")
	declaredValue.declared = true
	phaseAOnly := meterReading(meterSourceID, "200")
	phaseAOnly.volts = [3]string{"200", "", ""}
	phaseBOnly := meterReading(secondMeterSourceID, "210")
	phaseBOnly.volts = [3]string{"", "210", ""}
	none := [3]string{}
	for name, test := range map[string]struct {
		station  [3]string
		amperes  [3]string
		others   []voltageReading
		watts    float64
		want     string
		declared bool
	}{
		"one other source":                   {none, onA, []voltageReading{meterReading(meterSourceID, "200")}, 3000, "15", false},
		"no source":                          {none, onA, nil, 3000, "13", true},
		"two other sources":                  {none, onA, []voltageReading{meterReading(meterSourceID, "200"), meterReading(secondMeterSourceID, "200")}, 3000, "13", true},
		"station before the other source":    {nominalReadings, onA, []voltageReading{meterReading(meterSourceID, "200")}, 3000, "13", false},
		"station on another binding":         {none, onA, []voltageReading{ownBinding, meterReading(meterSourceID, "200")}, 3000, "12", false},
		"station reads zero":                 {[3]string{"0", "0", "0"}, onA, []voltageReading{meterReading(meterSourceID, "200")}, 3000, "15", false},
		"other source reads zero":            {none, onA, []voltageReading{meterReading(meterSourceID, "0")}, 3000, "13", true},
		"a source reading zero is no second": {none, onA, []voltageReading{meterReading(meterSourceID, "200"), meterReading(secondMeterSourceID, "0")}, 3000, "15", false},
		"a declared value is not measured":   {none, onA, []voltageReading{declaredValue}, 3000, "13", true},
		"second source on an idle phase":     {none, onA, []voltageReading{phaseAOnly, phaseBOnly}, 3000, "15", false},
		"second source on an active phase":   {none, noCurrent, []voltageReading{phaseAOnly, phaseBOnly}, 6900, "10", true},
		"other source on one active phase":   {none, noCurrent, []voltageReading{phaseAOnly}, 6600, "10", true},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newFollowFixture(t)
			charger := connectedCharger(test.amperes)
			charger.volts, charger.others = test.station, test.others
			fixture.observe(t, charger)
			fixture.write(t, test.watts, test.want, test.declared)
		})
	}
}

func TestPowerLimitFollowingComputationUsesTheVoltageOrder(t *testing.T) {
	fixture := newFollowFixture(t)
	station := connectedCharger(onA)
	lost := station
	lost.volts = [3]string{}
	metered := lost
	metered.others = []voltageReading{meterReading(meterSourceID, "200")}

	fixture.observe(t, station)
	fixture.write(t, 3000, "13", false)
	fixture.observe(t, metered)
	fixture.requireFollowed(t, "15")
	fixture.observe(t, lost)
	fixture.requireFollowed(t, "13")
	fixture.observe(t, station)
	fixture.requireQuiet(t, deviceChargerResource)
}

func TestPowerLimitMissingPhaseCountKeepsTheLastCurrent(t *testing.T) {
	fixture := newFollowFixture(t)
	fixture.observe(t, connectedCharger(onA))
	fixture.write(t, 3000, "13", false)
	unrelated := connectedCharger(onA)
	unrelated.noPhases = true
	fixture.feed.captures[deviceChargerResource] = sessionChargerCapture(t, unrelated)
	fixture.binding.Apply(LensResult{Family: "charger", ResourceID: deviceChargerResource, LensAdmitted: true, RuntimeEnabled: true})
	requireMissingInput(t, fixture.binding.MonitoringLoss(deviceChargerResource), "active phases")
	fixture.requireQuiet(t, deviceChargerResource)

	limit := fixture.limit(t, deviceChargerResource)
	limit.handle(eebusfacade.PowerLimitEvent{Address: limit.address, Kind: limit.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat})
	if answer := limit.handle(expiryEvent(limit.address, limit.kind, 3500, true, time.Now().Add(10*time.Second))); answer.Approve {
		t.Fatalf("manager write without phase relations approved: %+v", answer)
	}
	if outcome := expiryReceive(t, fixture.port.outcomes); outcome.Reason != "active phases" {
		t.Fatalf("manager write without phase relations returned %+v, want active phases", outcome)
	}
	fixture.requireQuiet(t, deviceChargerResource)

	restored := connectedCharger(noCurrent)
	restored.volts = [3]string{}
	fixture.observe(t, restored)
	fixture.requireQuiet(t, deviceChargerResource)
	fixture.write(t, 3500, "15", true)
}

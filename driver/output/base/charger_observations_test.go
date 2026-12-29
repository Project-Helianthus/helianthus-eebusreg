package base

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge/hostsession"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/outputpeer"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	observedStation     = semreg.ResourceID("resource:station:native")
	stationCharged      = "evse.energy.station_lifetime_charged"
	stationDischarged   = "evse.energy.station_lifetime_discharged"
	chargerTotalPower   = "evse.ac.total_active_power"
	observedPeerDevice  = "synthetic-chargers"
	observedKind        = semdriver.DriverKind("eebusreg")
	observationDeadline = 30 * time.Second
)

var (
	observedPeerSKI = strings.Repeat("d", 40)
	evsePack        = semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}
)

// TestStationAndPeerChargerObservationsAreServedSeparately feeds one registry
// from a station that reports only its lifetime energy and from a paired device
// with two charging points. A second offline device reads the served values.
func TestStationAndPeerChargerObservationsAreServedSeparately(t *testing.T) {
	site := openObservationSite(t)
	site.publishPeer(t, "3711", "4857")
	site.publishStation(t, map[string]string{stationCharged: "7200000", stationDischarged: "3600000"})

	points := site.chargingPoints(t)
	if len(points) != 2 {
		t.Fatalf("charging points of the peer: %v", points)
	}
	for id, power := range map[string]string{points["1"]: "3711", points["2"]: "4857"} {
		if got := site.stated(t, id, chargerTotalPower); !slices.Equal(got, []string{power}) {
			t.Fatalf("the registry holds %v for %s, want the reading of its own point %s", got, id, power)
		}
	}

	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	site.feed(t, binding)
	reader := newObservationReader(t, device)

	station := []peerMeasurement{{"acEnergyConsumed", "Wh", 2000}, {"acEnergyProduced", "Wh", -1000}}
	first, second := []peerMeasurement{{"acPowerTotal", "W", 3711}}, []peerMeasurement{{"acPowerTotal", "W", 4857}}
	want := map[string][]peerMeasurement{string(observedStation): station, points["1"]: first, points["2"]: second}
	reader.await(t, binding, want)

	addresses := map[string]bool{}
	for id := range want {
		addresses[binding.EntityAddress(id)] = true
		if parent := binding.ParentAddress(id); parent != "" {
			t.Fatalf("%s was served under %s, and no relation states a parent", id, parent)
		}
	}
	if len(addresses) != 3 {
		t.Fatalf("three resources share addresses: %v", addresses)
	}
	if own := site.peerStation(t); len(reader.read(t, binding.EntityAddress(own))) != 0 {
		t.Fatal("the station of the peer took a reading of its charging points")
	}
	for id, power := range map[string]string{points["1"]: "3711", points["2"]: "4857"} {
		if got := site.stated(t, id, chargerTotalPower); !slices.Equal(got, []string{power}) {
			t.Fatalf("serving %s changed the registry to %v", id, got)
		}
	}

	site.publishPeer(t, "3711", "")
	want[points["2"]] = nil
	reader.await(t, binding, want)

	site.publishStation(t, map[string]string{stationDischarged: "3600000"})
	want[string(observedStation)] = station[1:]
	reader.await(t, binding, want)

	site.publishPeer(t, "2950", "4100")
	want[points["1"]], want[points["2"]] = []peerMeasurement{{"acPowerTotal", "W", 2950}}, []peerMeasurement{{"acPowerTotal", "W", 4100}}
	reader.await(t, binding, want)

	site.stopPeer(t)
	want[points["1"]], want[points["2"]] = nil, nil
	reader.await(t, binding, want)

	site.publishStation(t, nil)
	want[string(observedStation)] = nil
	reader.await(t, binding, want)
}

func TestStationCountersSurviveOmittedSupplier(t *testing.T) {
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	t.Cleanup(output.dropState)
	session := newOutputSession(nil)
	reader := newObservationReader(t, device)
	station := lensResource("station", kindStation, "asset-station")
	const chargeSupplier = "asset-charge"

	charged := peerMeasurement{"acEnergyConsumed", "Wh", 2000}
	discharged := peerMeasurement{"acEnergyProduced", "Wh", -1000}
	updated := peerMeasurement{"acEnergyProduced", "Wh", -1500}
	for _, step := range []struct {
		name               string
		omitChargeSupplier bool
		charge, discharge  string
		want               []peerMeasurement
	}{
		{name: "both counters", charge: "72", discharge: "36", want: []peerMeasurement{charged, discharged}},
		{name: "charge supplier omitted and discharge updated", omitChargeSupplier: true, discharge: "54", want: []peerMeasurement{charged, updated}},
		{name: "charge supplier still omitted and discharge withdrawn", omitChargeSupplier: true, want: []peerMeasurement{charged}},
		{name: "charge supplier returns without its counter"},
		{name: "later omission cannot revive a withdrawn counter", omitChargeSupplier: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			ref := cutRef(step.name, graph.CutComplete)
			if step.omitChargeSupplier {
				ref.Completeness = graph.CutPartial
				ref.NotIncluded = oneGap(chargeSupplier, graph.NotIncludedSourceUnavailable)
			}
			roots := graph.LensResult{Cut: ref, Resources: []graph.LensResource{station}}
			energy := roots
			stationSnapshot := semreg.Snapshot{AssetID: station.AssetID, Resources: []semreg.Resource{station.Resource}}
			chargeSnapshot := semreg.Snapshot{AssetID: chargeSupplier}
			if step.charge != "" {
				fact := stationLensFact("station")
				fact.AssetID = chargeSupplier
				fact.Candidates[0].Value = quantityPointer(step.charge, 5, "unit.joule")
				energy.Facts = append(energy.Facts, fact)
				chargeSnapshot.Facts = []semreg.FactEnvelope{{Key: fact.Key, Candidates: fact.Candidates}}
			}
			if step.discharge != "" {
				fact := stationLensFact("station")
				fact.Definition.ID, fact.Key.FactID = stationDischarged, stationDischarged
				fact.Candidates[0].Value = quantityPointer(step.discharge, 5, "unit.joule")
				energy.Facts = append(energy.Facts, fact)
				stationSnapshot.Facts = []semreg.FactEnvelope{{Key: fact.Key, Candidates: fact.Candidates}}
			}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, roots)
			script.setLens(ref, lensEnergy, energy)
			cut := semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{stationSnapshot}}
			if !step.omitChargeSupplier {
				cut.Snapshots = append(cut.Snapshots, chargeSnapshot)
			}
			if err := output.applyCut(context.Background(), script, cut, session, true); err != nil {
				t.Fatal(err)
			}
			address := binding.EntityAddress("station")
			if address == "" {
				t.Fatal("station is no longer admitted")
			}
			if got := reader.read(t, address); !slices.Equal(got, step.want) {
				t.Errorf("station measurements %v, want %v", got, step.want)
			}
		})
	}
}

// TestStationEnergyKeepsTheScopeOfItsFact changes one field of the fact at a
// time. Only the energy of the station itself reaches the station.
func TestStationEnergyKeepsTheScopeOfItsFact(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*graph.LensFact)
		want   []string
	}{
		{"charged", func(*graph.LensFact) {}, []string{stationCharged}},
		{"discharged", func(fact *graph.LensFact) {
			fact.Definition.ID, fact.Key.FactID = stationDischarged, stationDischarged
		}, []string{stationDischarged}},
		{"subject", func(fact *graph.LensFact) { fact.Subject = "station-other" }, nil},
		{"dimension value", func(fact *graph.LensFact) { fact.Key.Dimensions[0].Value = textValue("station-other") }, nil},
		{"dimension id", func(fact *graph.LensFact) { fact.Key.Dimensions[0].ID = "evse.dimension.meter" }, nil},
		{"definition", func(fact *graph.LensFact) { fact.Definition.ID = "evse.energy.lifetime" }, nil},
		{"definition version", func(fact *graph.LensFact) { fact.Definition.Version = "2.0.0" }, nil},
		{"definition pack", func(fact *graph.LensFact) { fact.Definition.Pack.ID = "helianthus.pack.pv" }, nil},
		{"definition pack version", func(fact *graph.LensFact) { fact.Definition.Pack.Version = "2.0.0" }, nil},
		{"key fact", func(fact *graph.LensFact) { fact.Key.FactID = "evse.energy.lifetime" }, nil},
		{"key pack", func(fact *graph.LensFact) { fact.Key.PackID = "helianthus.pack.pv" }, nil},
		{"key pack version", func(fact *graph.LensFact) { fact.Key.PackVersion = "2.0.0" }, nil},
		{"session energy", func(fact *graph.LensFact) {
			fact.Definition.ID, fact.Key.FactID = "evse.energy.session", "evse.energy.session"
		}, nil},
		{"configured limit", func(fact *graph.LensFact) {
			fact.Definition.ID, fact.Key.FactID = "evse.limit.configured_current", "evse.limit.configured_current"
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			ref := cutRef("cut-station", graph.CutComplete)
			fact := stationLensFact("station")
			row.change(&fact)
			script := newFeedScript(ref)
			page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{lensResource("station", "resource.charging_station", "asset-station")}}
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, page)
			page.Facts = []graph.LensFact{fact}
			script.setLens(ref, lensEnergy, page)
			result, ok := resultByID(mustPrepare(t, script, ref, true).results, "station")
			if !ok || !slices.Equal(result.Elements, row.want) {
				t.Fatalf("station elements %v, want %v", result.Elements, row.want)
			}
		})
	}
}

// TestUnlinkedChargerIsReadFromItsOwnEntry varies what decides whether a
// charging point of the snapshots is read beside the lens roots.
func TestUnlinkedChargerIsReadFromItsOwnEntry(t *testing.T) {
	charger := func(change func(*semreg.Snapshot)) semreg.Snapshot {
		snapshot := semreg.Snapshot{AssetID: "asset-peer", Resources: []semreg.Resource{lensResource("point", "resource.evse", "").Resource}}
		change(&snapshot)
		return snapshot
	}
	for _, row := range []struct {
		name    string
		change  func(*semreg.Snapshot)
		omitted bool
		reached bool
		want    int
	}{
		{name: "current charging point", change: func(*semreg.Snapshot) {}, want: 1},
		{name: "reached from a root", change: func(*semreg.Snapshot) {}, reached: true},
		{name: "omitted asset", change: func(*semreg.Snapshot) {}, omitted: true},
		{name: "retired", change: func(s *semreg.Snapshot) { s.Resources[0].State = semreg.ResourceRetired }},
		{name: "another kind", change: func(s *semreg.Snapshot) { s.Resources[0].Kind = "resource.connector" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			ref := cutRef("cut-point", graph.CutComplete)
			if row.omitted {
				ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-peer", Reason: graph.NotIncludedExcluded}}
			}
			var reached []graph.LensResource
			if row.reached {
				reached = []graph.LensResource{lensResource("point", "resource.evse", "asset-peer")}
			}
			script := newFeedScript(ref)
			pages, err := readUnlinkedChargers(context.Background(), script, ref, reached, []semreg.Snapshot{charger(row.change)})
			if err != nil {
				t.Fatal(err)
			}
			requests := script.Requests()
			if len(pages) != 2*row.want || len(requests) != 2*row.want {
				t.Fatalf("%d pages of %d requests, want %d charging points in two lenses", len(pages), len(requests), row.want)
			}
			for _, request := range requests {
				if request.Entry.Kind != graph.EntryResource || request.Entry.Resource != "point" || request.Direction != graph.DirectionOutgoing {
					t.Fatalf("request %+v", request)
				}
			}
		})
	}
}

func TestStandaloneChargerServesMeasurementsWithoutPowerLimit(t *testing.T) {
	const pointID, connectorID, asset = "point", "connector", "asset-charger"
	point := lensResource(pointID, kindEVSE, asset)
	connector := lensResource(connectorID, "resource.connector", asset)
	service := serviceOn("connector-service", connectorID)
	service.Qualification, service.Availability = semreg.QualificationQualified, semreg.AvailabilityAvailable
	capability := capabilityOn("allocated-current", string(service.InstanceID), capabilityAllocatedCurrent, true)
	capability.Definition.Pack, capability.Definition.Version = evsePack, evsePack.Version
	snapshot := semreg.Snapshot{
		AssetID: asset, Resources: []semreg.Resource{point.Resource, connector.Resource},
		Services: []semreg.ServiceInstance{service}, Capabilities: []semreg.CapabilityInstance{capability},
		Relations: []semreg.RelationInstance{{
			Definition: semreg.PackElement(semreg.DefinitionRef{Pack: evsePack, ID: relationConnector, Version: evsePack.Version}),
			From:       pointID, To: connectorID, State: semreg.LinkQualified,
		}},
	}
	fallbacks := []eebusruntime.OutputPowerLimitFallback{{
		Resource: pointID, Direction: eebusruntime.PowerLimitDirectionConsumption,
		Power: *quantityPointer("3", 3, "unit.watt").Quantity,
	}}
	for _, linked := range []bool{false, true} {
		name := "standalone"
		if linked {
			name = "reached from a station"
		}
		t.Run(name, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			output := New(binding, true, fallbacks)
			t.Cleanup(output.dropState)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			session := newOutputSession(&callBoundSettingPort{})
			session.ctx = ctx
			binding.RetainSession(retainedOutputSession{retainedSettingSession{session}, ctx}, fallbacks)
			ref := cutRef(name, graph.CutComplete)
			page := chargingPointPage(point, 3711)
			feed := chargerEntryFeed{feedScript: newFeedScript(ref), points: map[semreg.ResourceID]graph.LensResult{pointID: page}}
			if linked {
				station := lensResource("station", kindStation, asset)
				page.Cut = ref
				page.Resources = append(page.Resources, station)
				page.Relations = []graph.LensRelation{containsRelation("station", pointID, asset)}
				feed.setLens(ref, lensHierarchy, page)
			}
			if err := output.applyCut(ctx, feed, semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{snapshot}}, session, true); err != nil {
				t.Fatal(err)
			}
			address := binding.EntityAddress(pointID)
			want := []peerMeasurement{{"acPowerTotal", "W", 3711}}
			if got := newObservationReader(t, device).read(t, address); !slices.Equal(got, want) {
				t.Errorf("peer measurements %v, want %v", got, want)
			}
			if got := node.HasUseCaseSupport(address, model.UseCaseActorTypeControllableSystem, model.UseCaseNameTypeLimitationOfPowerConsumption); got != linked {
				t.Errorf("Limitation of Power Consumption advertised = %t, want %t (losses: %v)", got, linked, binding.MonitoringLoss(pointID))
			}
		})
	}
}

func TestStandaloneChargerVehicleServesMeasurementsWithoutWriteAdmission(t *testing.T) {
	const pointID, connectorID, vehicleID, phaseID, asset = "point", "connector", "vehicle", "phase-a", "asset-charger"
	point := lensResource(pointID, kindEVSE, asset)
	connector := lensResource(connectorID, "resource.connector", asset)
	vehicle := lensResource(vehicleID, "resource.vehicle", asset)
	phase := lensResource(phaseID, "resource.phase", asset)
	slot := "connector/phase/a"
	phase.Resource.Anchor.Slot = &slot
	service := serviceOn("phase-service", phaseID)
	service.Qualification, service.Availability = semreg.QualificationQualified, semreg.AvailabilityAvailable
	capability := capabilityOn("phase-limit", string(service.InstanceID), "evse.capability.set_allocated_current_phase", true)
	capability.Definition.Pack, capability.Definition.Version = evsePack, evsePack.Version
	snapshot := semreg.Snapshot{
		AssetID: asset, Resources: []semreg.Resource{point.Resource, connector.Resource, vehicle.Resource, phase.Resource},
		Services: []semreg.ServiceInstance{service}, Capabilities: []semreg.CapabilityInstance{capability},
	}
	current := powerFact(phaseID, phaseID, "6", string(evsePack.Version))
	current.AssetID = asset
	current.Definition.ID = "evse.ac.current"
	current.Key.PackID, current.Key.PackVersion, current.Key.FactID = evsePack.ID, evsePack.Version, current.Definition.ID
	current.Candidates[0].Value = quantityPointer("6", 0, "unit.ampere")

	for _, row := range []struct {
		name   string
		rooted bool
	}{
		{name: "standalone charger"},
		{name: "charger reached from a station", rooted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			output := New(binding, true, nil)
			t.Cleanup(output.dropState)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			session := newOutputSession(&callBoundSettingPort{})
			session.ctx = ctx
			binding.RetainSession(retainedOutputSession{retainedSettingSession{session}, ctx}, nil)

			ref := cutRef(row.name, graph.CutComplete)
			page := graph.LensResult{
				Cut: ref, Resources: []graph.LensResource{point, connector, vehicle},
				Relations: []graph.LensRelation{
					namedRelation(relationConnector, pointID, connectorID, asset),
					namedRelation(relationVehicle, connectorID, vehicleID, asset),
				},
			}
			feed := chargerEntryFeed{feedScript: newFeedScript(ref), points: map[semreg.ResourceID]graph.LensResult{pointID: page}}
			feed.setLens(ref, lensEnergy, graph.LensResult{
				Cut: ref, Resources: []graph.LensResource{phase}, Facts: []graph.LensFact{current},
				Relations: []graph.LensRelation{namedRelation(relationPhase, connectorID, phaseID, asset)},
			})
			if row.rooted {
				page.Resources = append(page.Resources, lensResource("station", kindStation, asset))
				page.Relations = append(page.Relations, containsRelation("station", pointID, asset))
				feed.setLens(ref, lensComposition, page)
			}
			if err := output.applyCut(ctx, feed, semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{snapshot}}, session, true); err != nil {
				t.Fatal(err)
			}
			if got, want := binding.ParentAddress(vehicleID), binding.EntityAddress(pointID); want == "" || got != want {
				t.Fatalf("vehicle parent %q, want served charging point %q", got, want)
			}
			for _, id := range []string{vehicleID, phaseID} {
				_, capture, write := session.SettingFor(id)
				if got := capture.Snapshot.AssetID != ""; got != row.rooted {
					t.Errorf("%s has a setting capture = %t, want %t", id, got, row.rooted)
				}
				if got := write != nil; got != row.rooted {
					t.Errorf("%s has a write route = %t, want %t", id, got, row.rooted)
				}
			}
			entity := publicationEntity(t, device, binding.EntityAddress(vehicleID))
			measurements := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
			requirePublicationData(t, measurements, 6)
			loadControl := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeLoadControl, model.RoleTypeServer)
			advertised := loadControl != nil && slices.ContainsFunc(loadControl.Information().Description.SupportedFunction, func(function model.FunctionPropertyType) bool {
				return function.Function != nil && *function.Function == model.FunctionTypeLoadControlLimitListData &&
					function.PossibleOperations != nil && function.PossibleOperations.Write != nil
			})
			if advertised != row.rooted {
				t.Errorf("vehicle advertises writable phase limits = %t, want %t", advertised, row.rooted)
			}
		})
	}
}

// TestChargingPointKeepsStationWhenItsSourceIsOmitted keeps the controls of the
// point and its vehicle announced during the omission, and sends no write that
// rests on the station link the cut does not state.
func TestChargingPointKeepsStationWhenItsSourceIsOmitted(t *testing.T) {
	const pointID, connectorID, vehicleID, phaseID, asset = "point", "connector", "vehicle", "phase-a", "asset-points"
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	fallbacks := []eebusruntime.OutputPowerLimitFallback{{
		Resource: pointID, Direction: eebusruntime.PowerLimitDirectionConsumption,
		Power: *quantityPointer("3", 3, "unit.watt").Quantity,
	}}
	output := New(binding, true, fallbacks)
	t.Cleanup(output.dropState)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	port := &countedSettingPort{}
	session := newOutputSession(port)
	session.ctx = ctx
	served := &recordedVehicleSession{chargerOutputSession: output.chargerSession(retainedOutputSession{retainedSettingSession{session}, ctx})}
	binding.RetainSession(served, fallbacks)
	station := lensResource("station", kindStation, "asset-station")
	point := lensResource(pointID, kindEVSE, asset)
	standalone := lensResource("standalone", kindEVSE, asset)
	connector := lensResource(connectorID, "resource.connector", asset)
	vehicle := lensResource(vehicleID, "resource.vehicle", asset)
	phase := lensResource(phaseID, "resource.phase", asset)
	slot := "connector/phase/a"
	phase.Resource.Anchor.Slot = &slot
	services := []semreg.ServiceInstance{serviceOn("connector-service", connectorID), serviceOn("phase-service", phaseID)}
	for index := range services {
		services[index].Qualification, services[index].Availability = semreg.QualificationQualified, semreg.AvailabilityAvailable
	}
	capabilities := []semreg.CapabilityInstance{
		capabilityOn("allocated-current", "connector-service", capabilityAllocatedCurrent, true),
		capabilityOn("phase-limit", "phase-service", "evse.capability.set_allocated_current_phase", true),
	}
	for index := range capabilities {
		capabilities[index].Definition.Pack, capabilities[index].Definition.Version = evsePack, evsePack.Version
	}
	current := powerFact(phaseID, phaseID, "6", string(evsePack.Version))
	current.AssetID = asset
	current.Definition.ID = "evse.ac.current"
	current.Key.PackID, current.Key.PackVersion, current.Key.FactID = evsePack.ID, evsePack.Version, current.Definition.ID
	current.Candidates[0].Value = quantityPointer("6", 0, "unit.ampere")

	for _, cut := range []struct {
		name    string
		omitted bool
		linked  bool
		power   int
	}{
		{name: "linked", linked: true, power: 3711},
		{name: "station source omitted", omitted: true, power: 4200},
		{name: "station source restored", linked: true, power: 4500},
		{name: "link removed", power: 4857},
	} {
		t.Run(cut.name, func(t *testing.T) {
			ref := cutRef(cut.name, graph.CutComplete)
			pointPage := chargingPointPage(point, cut.power)
			pointPage.Resources = append(pointPage.Resources, connector, vehicle)
			pointPage.Relations = []graph.LensRelation{
				namedRelation(relationConnector, pointID, connectorID, asset),
				namedRelation(relationVehicle, connectorID, vehicleID, asset),
			}
			feed := chargerEntryFeed{points: map[semreg.ResourceID]graph.LensResult{point.Resource.ResourceID: pointPage}}
			pointSnapshot := semreg.Snapshot{
				AssetID: asset, EvaluatedAt: packTime(int64(cut.power)),
				Resources: []semreg.Resource{point.Resource, connector.Resource, vehicle.Resource, phase.Resource},
				Services:  services, Capabilities: capabilities,
				Relations: []semreg.RelationInstance{{
					Definition: semreg.PackElement(semreg.DefinitionRef{Pack: evsePack, ID: relationConnector, Version: evsePack.Version}),
					From:       pointID, To: connectorID, State: semreg.LinkQualified,
				}},
			}
			if cut.omitted {
				ref.Completeness = graph.CutPartial
				ref.NotIncluded = oneGap(string(station.AssetID), graph.NotIncludedSourceUnavailable)
				pointSnapshot.Resources = append(pointSnapshot.Resources, standalone.Resource)
				feed.points[standalone.Resource.ResourceID] = chargingPointPage(standalone, 2950)
			}
			feed.feedScript = newFeedScript(ref)
			feed.setLens(ref, lensEnergy, graph.LensResult{
				Cut: ref, Resources: []graph.LensResource{phase}, Facts: []graph.LensFact{current},
				Relations: []graph.LensRelation{namedRelation(relationPhase, connectorID, phaseID, asset)},
			})
			snapshots := []semreg.Snapshot{pointSnapshot}
			if !cut.omitted {
				roots := graph.LensResult{Cut: ref, Resources: []graph.LensResource{station}}
				if cut.linked {
					roots.Resources = append(roots.Resources, pointPage.Resources...)
					roots.Facts = pointPage.Facts
					roots.Relations = append([]graph.LensRelation{containsRelation("station", pointID, string(station.AssetID))}, pointPage.Relations...)
				}
				feed.setLens(ref, lensHierarchy, roots)
				snapshots = append(snapshots, semreg.Snapshot{AssetID: station.AssetID, Resources: []semreg.Resource{station.Resource}})
			}
			if err := output.applyCut(ctx, feed, semdriver.SemanticCut{Ref: ref, Snapshots: snapshots}, session, true); err != nil {
				t.Fatal(err)
			}
			if cut.omitted {
				if !binding.EntityPresent("standalone") || binding.ParentAddress("standalone") != "" {
					t.Error("new charging point without a stated parent must be served at the top level")
				}
				if _, capture, write := session.SettingFor("standalone"); capture.Snapshot.AssetID != "" || write != nil {
					t.Error("new charging point gained setting admission during station omission")
				}
			}
			wantParent := ""
			if cut.linked || cut.omitted {
				wantParent = binding.EntityAddress("station")
				if !binding.EntityPresent("station") || !node.NestedUnder(binding.EntityAddress("point"), wantParent) {
					t.Error("charging point is not nested under its station on the node")
				}
			}
			if got := binding.ParentAddress("point"); got != wantParent {
				t.Errorf("charging point parent %q, want %q", got, wantParent)
			}
			entity := publicationEntity(t, device, binding.EntityAddress("point"))
			requirePublicationData(t, entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer), float64(cut.power))
			wantControl, wantWrite := cut.linked || cut.omitted, cut.linked
			if got := node.HasUseCaseSupport(binding.EntityAddress(pointID), model.UseCaseActorTypeControllableSystem, model.UseCaseNameTypeLimitationOfPowerConsumption); got != wantControl {
				t.Errorf("Limitation of Power Consumption advertised = %t, want %t", got, wantControl)
			}
			for _, id := range []string{pointID, vehicleID, phaseID} {
				_, capture, write := session.SettingFor(id)
				if (write != nil) != wantWrite || wantWrite && capture.Snapshot.EvaluatedAt != pointSnapshot.EvaluatedAt {
					t.Errorf("%s write route present = %t with evaluation time %v, want presence %t with evaluation time %v when present",
						id, write != nil, capture.Snapshot.EvaluatedAt, wantWrite, pointSnapshot.EvaluatedAt)
				}
			}
			vehicleEntity := publicationEntity(t, device, binding.EntityAddress(vehicleID))
			loadControl := vehicleEntity.FeatureOfTypeAndRole(model.FeatureTypeTypeLoadControl, model.RoleTypeServer)
			phaseWrite := loadControl != nil && slices.ContainsFunc(loadControl.Information().Description.SupportedFunction, func(function model.FunctionPropertyType) bool {
				return function.Function != nil && *function.Function == model.FunctionTypeLoadControlLimitListData &&
					function.PossibleOperations != nil && function.PossibleOperations.Write != nil
			})
			if phaseWrite != wantControl {
				t.Errorf("vehicle advertises writable phase limits = %t, want %t", phaseWrite, wantControl)
			}
			for name, write := range servedChargerWrites(served, pointID, phaseID) {
				if (write != nil) != wantControl {
					t.Errorf("%s has a handler = %t, want %t", name, write != nil, wantControl)
				}
				if write == nil {
					continue
				}
				before := port.calls.Load()
				outcome, err := write()
				if err != nil {
					t.Fatal(err)
				}
				if sent := port.calls.Load() - before; (sent == 1) != wantWrite || (outcome.Reply == operations.ReplyACK) != wantWrite {
					t.Errorf("%s reached the owner %d times with outcome %+v, want dispatch %t", name, sent, outcome, wantWrite)
				}
				if !wantWrite && !outcome.Held {
					t.Errorf("%s was refused without being held: %+v", name, outcome)
				}
			}
		})
	}
}

type chargerEntryFeed struct {
	*feedScript
	points map[semreg.ResourceID]graph.LensResult
}

func (feed chargerEntryFeed) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	if page, ok := feed.points[request.Entry.Resource]; ok && (request.Lens == lensHierarchy || request.Lens == lensComposition) {
		page.Cut = ref
		return page, nil
	}
	return feed.feedScript.RetrieveLens(ctx, ref, request)
}

func chargingPointPage(point graph.LensResource, power int) graph.LensResult {
	fact := powerFact(string(point.Resource.ResourceID), "", strconv.Itoa(power), string(evsePack.Version))
	fact.AssetID = point.AssetID
	fact.Definition.ID = chargerTotalPower
	fact.Key = semreg.FactKey{PackID: evsePack.ID, PackVersion: evsePack.Version, FactID: chargerTotalPower,
		Dimensions: []semreg.Dimension{{ID: "evse.dimension.evse", Value: textValue(string(point.Resource.ResourceID))}},
	}
	return graph.LensResult{Resources: []graph.LensResource{point}, Facts: []graph.LensFact{fact}}
}

// TestUnlinkedChargerOfAnotherCutAppliesNothing answers the read of the
// charging point from another cut.
func TestUnlinkedChargerOfAnotherCutAppliesNothing(t *testing.T) {
	ref := cutRef("cut-point", graph.CutComplete)
	script := newFeedScript(ref)
	script.setLens(ref, lensHierarchy, graph.LensResult{Cut: ref})
	script.setLens(ref, lensComposition, graph.LensResult{Cut: ref})
	other := pointOfAnotherCut{script}
	snapshot := semreg.Snapshot{AssetID: "asset-peer", Resources: []semreg.Resource{lensResource("point", "resource.evse", "").Resource}}
	prepared, err := prepareCut(context.Background(), other, ref, true, snapshot)
	if !errors.Is(err, errCutMismatch) || len(prepared.results) != 0 {
		t.Fatalf("results %v, error %v", prepared.results, err)
	}
	if len(prepared.omissions) != 1 || prepared.omissions[0].Asset != "asset-gone" {
		t.Fatalf("omissions %v", prepared.omissions)
	}
}

type pointOfAnotherCut struct{ *feedScript }

func (feed pointOfAnotherCut) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	page, err := feed.feedScript.RetrieveLens(ctx, ref, request)
	if request.Entry.Kind == graph.EntryResource {
		page.Cut = cutRef("cut-other", graph.CutComplete)
		page.Cut.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-gone", Reason: graph.NotIncludedSourceUnavailable}}
	}
	return page, err
}

func stationLensFact(station string) graph.LensFact {
	return graph.LensFact{
		AssetID:    "asset-station",
		Definition: semreg.DefinitionRef{Pack: evsePack, ID: stationCharged, Version: evsePack.Version},
		Key: semreg.FactKey{
			PackID: evsePack.ID, PackVersion: evsePack.Version, FactID: stationCharged,
			Dimensions: []semreg.Dimension{{ID: "evse.dimension.asset", Value: textValue(station)}},
		},
		Subject:    semreg.ResourceID(station),
		Candidates: []semreg.FactCandidate{{CandidateID: "cand-station", Value: quantityPointer("36", 5, "unit.joule"), Quality: promotedQuality()}},
	}
}

type observationSite struct {
	ctx       context.Context
	session   semdriver.Session
	publisher *inbound.Publisher
	revision  int
	energy    map[string]string
}

func openObservationSite(t *testing.T) *observationSite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*observationDeadline)
	t.Cleanup(cancel)
	session := hostsession.Open(t, observedKind, "synthetic", semdriver.Descriptor{Kinds: []semdriver.DriverKind{observedKind}})
	scope := session.(semdriver.ResourceIdentitySession).ResourceIdentity().Scope()
	publisher, err := inbound.New(inbound.Scope{Installation: scope.Installation, Instance: string(scope.Instance), Bridge: string(scope.Bridge)})
	if err != nil {
		t.Fatal(err)
	}
	return &observationSite{ctx: ctx, session: session, publisher: publisher}
}

func (site *observationSite) publishPeer(t *testing.T, powers ...string) {
	t.Helper()
	remote := inbound.Remote{Device: observedPeerDevice, SKI: observedPeerSKI, Ready: true, Generation: 4, MultipleChargers: true}
	for index, power := range powers {
		entity := inbound.Entity{Type: "EVSE", Actor: "EVSE", Address: []uint64{uint64(index + 1)}}
		if power != "" {
			entity.Readings = []inbound.Reading{{Field: "power", Text: power, Unit: "W", Rank: "producer", Carrier: "notify",
				Generation: remote.Generation, ObservedUnix: time.Now().UnixNano(), WithdrawOnStop: true, WithdrawOnAbsence: true}}
		}
		remote.Entities = append(remote.Entities, entity)
	}
	if _, err := site.publisher.Apply(site.ctx, site.session, []inbound.Remote{remote}); err != nil {
		t.Fatal(err)
	}
}

func (site *observationSite) stopPeer(t *testing.T) {
	t.Helper()
	if _, err := site.publisher.StopGeneration(site.ctx, site.session, observedPeerSKI, 4); err != nil {
		t.Fatal(err)
	}
}

// publishStation commits the station and its counters with a binding and
// evidence of its own. A counter left out is withdrawn.
func (site *observationSite) publishStation(t *testing.T, energy map[string]string) {
	t.Helper()
	site.revision++
	revision := semreg.Uint64(strconv.Itoa(site.revision))
	now := strconv.FormatInt(time.Now().UnixNano(), 10)
	at := semreg.TimePoint{UnixNanoseconds: semreg.Int64(now), ClockID: "clock.utc", UncertaintyNS: "0"}
	tick := semreg.MonotonicPoint{ClockEpochID: "epoch.observation", Nanoseconds: semreg.Uint64(now)}
	proof := semreg.EvidenceRef{
		Owner: "owner.test", Kind: "evidence.test", Contract: "test.evidence/v1",
		Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("synthetic station")))),
		Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
	origin := semreg.OriginRef{OriginID: "origin:station", Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{proof}}
	slot := "station"
	tx, err := site.session.Publisher().Begin(site.ctx)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := site.session.Prepare(func(batch *semreg.PublicationBatch) {
		batch.ResourceUpserts = []semreg.Resource{{
			ResourceID: observedStation, Kind: "resource.charging_station", State: semreg.ResourceCurrent, Revision: "1", Origin: origin,
			Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{proof}},
		}}
		binding, station := semreg.NativeBindingID("binding:station"), observedStation
		batch.BindingUpserts = []semreg.NativeBinding{{
			BindingID: binding, AssetID: batch.AssetID, SourceID: batch.SourceID, SourceEpochID: batch.SourceEpochID,
			DriverGeneration: batch.DriverGeneration, NativeResource: proof, State: semreg.BindingCurrent, Revision: "1",
		}}
		batch.IdentityLinkUpserts = []semreg.IdentityLink{{
			AssetID: batch.AssetID, BindingID: binding, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{proof}, Revision: "1", Resource: &station,
		}}
		native := semreg.OriginRef{OriginID: "origin:energy", Kind: semreg.OriginNativeObservation, SourceID: &batch.SourceID,
			SourceEpochID: &batch.SourceEpochID, BindingID: &binding, Evidence: []semreg.EvidenceRef{proof}}
		for _, element := range []string{stationCharged, stationDischarged} {
			candidate := semreg.CandidateID("candidate:" + element)
			coefficient, reported := energy[element]
			if !reported {
				if _, published := site.energy[element]; published {
					batch.FactWithdrawals = append(batch.FactWithdrawals, candidate)
				}
				continue
			}
			subject := string(observedStation)
			value := quantityValue(strings.TrimSuffix(coefficient, "00000"), 5, "unit.joule")
			batch.FactUpserts = append(batch.FactUpserts, semreg.FactCandidate{
				CandidateID: candidate, Value: &value, Origin: native, Evidence: []semreg.EvidenceRef{proof}, Revision: revision,
				BindingID: &binding, SourceEpochID: &batch.SourceEpochID, DriverGeneration: &batch.DriverGeneration,
				Key: semreg.FactKey{PackID: evsePack.ID, PackVersion: evsePack.Version, FactID: semreg.DefinitionID(element),
					Dimensions: []semreg.Dimension{{ID: "evse.dimension.asset", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}}}},
				Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted,
					Validity: semreg.ValidityGood, Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessFresh, Reasons: []semreg.DefinitionID{"declared_by_specification"}},
				Times:           semreg.Times{PhenomenonAt: &at, SourceAt: &at, ReceivedAt: at, ReceiptMonotonic: tick, EvaluatedAt: at, EvaluateMonotonic: tick},
				FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy.station", Version: "1.0.0", FreshForNS: "600000000000", RetainForNS: "1200000000000", MaxWallUncertaintyNS: "0"},
			})
		}
	})
	if err == nil {
		err = tx.Stage(batch)
	}
	if err == nil {
		err = tx.Commit(site.ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	site.energy = energy
}

func (site *observationSite) capture(t *testing.T) semdriver.SemanticCut {
	t.Helper()
	cut, err := site.session.SemanticInput().Capture(site.ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return cut
}

func (site *observationSite) peerResources(t *testing.T, kind string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, snapshot := range site.capture(t).Snapshots {
		for _, resource := range snapshot.Resources {
			if string(resource.Kind) == kind && resource.Anchor.Slot != nil && strings.HasPrefix(*resource.Anchor.Slot, "device/"+observedPeerDevice) {
				found[(*resource.Anchor.Slot)[strings.LastIndex(*resource.Anchor.Slot, "/")+1:]] = string(resource.ResourceID)
			}
		}
	}
	return found
}

func (site *observationSite) chargingPoints(t *testing.T) map[string]string {
	t.Helper()
	return site.peerResources(t, "resource.evse")
}

func (site *observationSite) peerStation(t *testing.T) string {
	t.Helper()
	for _, id := range site.peerResources(t, "resource.charging_station") {
		return id
	}
	t.Fatal("the peer has no station")
	return ""
}

// stated returns every candidate the registry holds for one element, so a
// second candidate made from the served value shows.
func (site *observationSite) stated(t *testing.T, resource, element string) []string {
	t.Helper()
	var values []string
	for _, snapshot := range site.capture(t).Snapshots {
		for _, fact := range snapshot.Facts {
			if string(fact.Key.FactID) != element || dimensionText(fact.Key, "evse.dimension.evse") != resource {
				continue
			}
			for _, candidate := range fact.Candidates {
				values = append(values, candidate.Value.Quantity.Number.Coefficient)
			}
		}
	}
	return values
}

func (site *observationSite) feed(t *testing.T, binding *eebusruntime.OutputBinding) {
	t.Helper()
	ctx, cancel := context.WithCancel(site.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = New(binding, true, nil).StartOutput(ctx, site.session.SemanticInput(), site.session.ScopedOperations())
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

type peerMeasurement struct {
	scope, unit string
	value       float64
}

// observationReader is a device of its own on the offline wire. It is not the
// device whose charging points the registry holds.
type observationReader struct {
	device   spineapi.DeviceLocalInterface
	client   *model.FeatureAddressType
	receiver interface{ HandleShipPayloadMessage([]byte) }
	wire     *outputpeer.FrameCapture
	counter  uint64
}

func newObservationReader(t *testing.T, device spineapi.DeviceLocalInterface) *observationReader {
	t.Helper()
	const name = "synthetic-reader"
	reader := &observationReader{device: device, wire: &outputpeer.FrameCapture{}}
	reader.receiver = device.SetupRemoteDevice(name, reader.wire)
	remote := device.RemoteDeviceForSki(name)
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	client := spine.NewFeatureRemote(entity.NextFeatureId(), entity, model.FeatureTypeTypeMeasurement, model.RoleTypeClient)
	entity.AddFeature(client)
	remote.AddEntity(entity)
	reader.client = client.Address()
	t.Cleanup(func() { device.RemoveRemoteDeviceConnection(name) })
	reader.wire.Drain()
	return reader
}

// request reads one declared function over the wire. ok is false for an error result.
func (reader *observationReader) request(t *testing.T, server spineapi.FeatureLocalInterface, function model.FunctionType) (model.CmdType, bool) {
	t.Helper()
	reader.counter++
	frame, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": map[string]any{"specificationVersion": "1.3.0", "addressSource": reader.client, "addressDestination": server.Address(),
			"msgCounter": reader.counter, "cmdClassifier": "read"},
		"payload": map[string]any{"cmd": []any{map[string]any{string(function): struct{}{}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	reader.receiver.HandleShipPayloadMessage(frame)
	for _, raw := range reader.wire.Drain() {
		var answer model.Datagram
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		header := answer.Datagram.Header
		if header.CmdClassifier == nil || *header.CmdClassifier != model.CmdClassifierTypeReply || len(answer.Datagram.Payload.Cmd) != 1 {
			continue
		}
		return answer.Datagram.Payload.Cmd[0], true
	}
	return model.CmdType{}, false
}

// discovers reports that detailed discovery offers both measurement functions
// of the server for reading.
func (reader *observationReader) discovers(t *testing.T, server spineapi.FeatureLocalInterface) bool {
	t.Helper()
	management := reader.device.NodeManagement()
	answer, ok := reader.request(t, management, model.FunctionTypeNodeManagementDetailedDiscoveryData)
	if !ok || answer.NodeManagementDetailedDiscoveryData == nil {
		return false
	}
	readable := map[model.FunctionType]bool{}
	for _, feature := range answer.NodeManagementDetailedDiscoveryData.FeatureInformation {
		if feature.Description == nil || feature.Description.FeatureAddress.String() != server.Address().String() {
			continue
		}
		for _, function := range feature.Description.SupportedFunction {
			readable[*function.Function] = function.PossibleOperations.Read != nil && function.PossibleOperations.Write == nil
		}
	}
	return readable[model.FunctionTypeMeasurementDescriptionListData] && readable[model.FunctionTypeMeasurementListData]
}

func (reader *observationReader) read(t *testing.T, address string) []peerMeasurement {
	t.Helper()
	if address == "" {
		return nil
	}
	server := publicationEntity(t, reader.device, address).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	if server == nil {
		return nil
	}
	if !reader.discovers(t, server) {
		return nil
	}
	descriptions, described := reader.request(t, server, model.FunctionTypeMeasurementDescriptionListData)
	values, valued := reader.request(t, server, model.FunctionTypeMeasurementListData)
	if !described || !valued || descriptions.MeasurementDescriptionListData == nil || values.MeasurementListData == nil {
		return nil
	}
	var readings []peerMeasurement
	for _, description := range descriptions.MeasurementDescriptionListData.MeasurementDescriptionData {
		for _, value := range values.MeasurementListData.MeasurementData {
			if *value.MeasurementId == *description.MeasurementId {
				readings = append(readings, peerMeasurement{string(*description.ScopeType), string(*description.Unit), value.Value.GetValue()})
			}
		}
	}
	slices.SortFunc(readings, func(a, b peerMeasurement) int { return strings.Compare(a.scope, b.scope) })
	return readings
}

func (reader *observationReader) await(t *testing.T, binding *eebusruntime.OutputBinding, want map[string][]peerMeasurement) {
	t.Helper()
	var got map[string][]peerMeasurement
	for deadline := time.Now().Add(observationDeadline / 3); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		got = map[string][]peerMeasurement{}
		for id := range want {
			got[id] = reader.read(t, binding.EntityAddress(id))
		}
		if maps.EqualFunc(got, want, slices.Equal[[]peerMeasurement]) {
			return
		}
	}
	t.Fatalf("the reader got %v, want %v", got, want)
}

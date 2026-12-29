package base

import (
	"context"
	"math"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestPackCapturedSourceRetiresEndedMeasurements(t *testing.T) {
	const asset, pack = "asset:pack", "resource:pack"
	for _, step := range []struct {
		name         string
		completeness graph.Completeness
		omitted      []string
	}{
		{name: "unrelated omission", completeness: graph.CutComplete, omitted: []string{"asset:unrelated"}},
		{name: "partial capture", completeness: graph.CutPartial},
		{name: "omitted supplier", completeness: graph.CutComplete, omitted: []string{asset}},
	} {
		t.Run(step.name, func(t *testing.T) {
			feed := newPackFeed(t)
			shapes := []packShape{{asset: asset, id: pack, values: []packValue{
				{element: packCurrent, unit: "unit.ampere", coefficient: "4"},
				{element: packVoltage, unit: "unit.volt", coefficient: "52"},
			}}}
			initial := feed.commit(t, graph.CutComplete, shapes)
			initial.Snapshots = feed.members[initial.Ref.CutID]
			run := feed.start(t, initial)
			peer := newPackPeer(run.device)
			want := map[string][]packReading{pack: {{scope: "dcCurrent", unit: "A", value: 4}, {scope: "dcVoltage", unit: "V", value: 52}}}
			requirePacks(t, run, peer, want)
			address := run.binding.EntityAddress(pack)

			voltage := shapes[0].values[1]
			voltage.coefficient = "53"
			for _, values := range [][]packValue{{voltage}, nil} {
				shapes[0].values = values
				cut := feed.commit(t, step.completeness, shapes, step.omitted...)
				cut.Snapshots = feed.members[cut.Ref.CutID]
				page, err := feed.RetrieveLens(context.Background(), cut.Ref, lensRequest(lensEnergy, 0,
					graph.EntryPoint{Kind: graph.EntryResource, Resource: pack}))
				if err != nil {
					t.Fatal(err)
				}
				for _, fact := range page.Facts {
					if fact.Subject == pack && (fact.Key.FactID == packCurrent || len(values) == 0) {
						t.Fatalf("the energy lens still holds ended fact %s", fact.Key.FactID)
					}
				}
				run.advance(t, cut)
				if !slices.Contains(step.omitted, asset) {
					want[pack][0] = packReading{scope: "dcCurrent", unit: "A", unknown: true}
					want[pack][1].value = 53
					if len(values) == 0 {
						want[pack][1] = packReading{scope: "dcVoltage", unit: "V", unknown: true}
					}
				}
				requirePacks(t, run, peer, want)
				if got := run.binding.EntityAddress(pack); got != address {
					t.Fatalf("pack moved from %s to %s", address, got)
				}
			}
		})
	}
}

func TestPackObservationsReachPairedPeer(t *testing.T) {
	feed := newPackFeed(t)
	shapes, want := packTransports()
	run := feed.start(t, feed.commit(t, graph.CutComplete, shapes))
	peer := newPackPeer(run.device)

	requirePacks(t, run, peer, want)
	line, _ := lineByID(run.output.Reason(), "resource:pack-linked-can-b")
	if !slices.Equal(line.Losses, []string{packCurrent}) {
		t.Fatalf("pack without a stated direction lost %v", line.Losses)
	}
	first := run.binding.EntityAddress("resource:pack-can")
	server := publicationEntity(t, run.device, first).FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	wire := subscribePublication(t, run.device, server)

	shapes[1].values[0].coefficient = "-8"
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	want["resource:pack-can"][2].value = -8
	requirePacks(t, run, peer, want)
	wire.requireFunctions(t, model.FunctionTypeMeasurementListData)
	requirePublishedValue(t, wire.commands[0].MeasurementListData, -8)

	shapes[1].values = shapes[1].values[1:]
	run.advance(t, feed.commit(t, graph.CutPartial, shapes))
	requirePacks(t, run, peer, want)
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	want["resource:pack-can"][2] = packReading{scope: "dcCurrent", unit: "A", unknown: true}
	requirePacks(t, run, peer, want)
	line, _ = lineByID(run.output.Reason(), "resource:pack-can")
	if !slices.Equal(line.Losses, []string{packCurrent}) {
		t.Fatalf("withdrawn current lost %v", line.Losses)
	}

	remaining := slices.Delete(slices.Clone(shapes), 1, 2)
	run.advance(t, feed.commit(t, graph.CutPartial, remaining))
	requirePacks(t, run, peer, want)
	run.advance(t, feed.commit(t, graph.CutComplete, remaining, "asset:can"))
	requirePacks(t, run, peer, want)
	for _, held := range [][]packValue{shapes[1].values[:1], nil} {
		silent := slices.Clone(shapes)
		silent[1].values = held
		run.advance(t, feed.commit(t, graph.CutComplete, silent, "asset:unread"))
		requirePacks(t, run, peer, want)
	}
	run.advance(t, feed.commit(t, graph.CutComplete, remaining))
	withdrawnPack := want["resource:pack-can"]
	delete(want, "resource:pack-can")
	requirePacks(t, run, peer, want)
	if !withdrawn(run.output.Reason(), "resource:pack-can") {
		t.Fatalf("withdrawal reason %+v", run.output.Reason())
	}

	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	want["resource:pack-can"] = slices.Delete(withdrawnPack, 2, 3)
	requirePacks(t, run, peer, want)
	if got := run.binding.EntityAddress("resource:pack-can"); got != first {
		t.Fatalf("readmitted pack moved from %s to %s", first, got)
	}
	shapes[1].values = nil
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	delete(want, "resource:pack-can")
	requirePacks(t, run, peer, want)
}

// A peer subscribed to discovery acts on the first addition of an entity it
// does not know. That very notification carries both servers, and a read issued
// while it is handled returns every reading. A pack that cannot be added yet is
// not announced and leaves no entity.
func TestPackAnnouncementCarriesItsServers(t *testing.T) {
	const pack, address = "resource:pack-can", "b"
	added, removed := model.NetworkManagementStateChangeTypeAdded, model.NetworkManagementStateChangeTypeRemoved
	functions := map[model.FeatureTypeType][]model.FunctionType{
		model.FeatureTypeTypeMeasurement: {model.FunctionTypeMeasurementDescriptionListData, model.FunctionTypeMeasurementListData},
		model.FeatureTypeTypeElectricalConnection: {
			model.FunctionTypeElectricalConnectionCharacteristicListData, model.FunctionTypeElectricalConnectionDescriptionListData,
			model.FunctionTypeElectricalConnectionParameterDescriptionListData,
		},
	}
	feed := newPackFeed(t)
	shapes, want := packTransports()
	run := feed.start(t, feed.commit(t, graph.CutComplete, shapes[:1]))
	peer := newPackPeer(run.device)
	if err := run.node.AddEntity("Inverter", address, ""); err != nil {
		t.Fatal(err)
	}
	subscribeDiscovery(t, peer)

	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	entity := publicationEntity(t, run.device, address).Address().Entity
	line, _ := lineByID(run.output.Reason(), pack)
	if !slices.Equal(line.Losses, []string{"existing_node"}) || run.binding.EntityPresent(pack) ||
		len(packAnnouncements(&peer.publicationWire, entity)) != 0 || len(run.device.Entity(entity).Features()) != 0 {
		t.Fatalf("a pack without a free address lost %v and left %+v", line.Losses, peer.commands)
	}
	if err := run.node.RemoveEntity(address); err != nil {
		t.Fatal(err)
	}
	peer.commands = nil
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	events := packAnnouncements(&peer.publicationWire, entity)
	requireAnnouncedStates(t, "added", events, added)
	requireAnnouncedServers(t, "first", events[0], run.device, entity, functions)
	for _, shape := range shapes[1:] {
		requireReadings(t, shape.id+" when announced", peer.immediate[run.binding.EntityAddress(shape.id)], want[shape.id])
	}

	announced := len(peer.commands)
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	if len(peer.commands) != announced {
		t.Fatalf("an unchanged pack was announced or written again: %+v", peer.commands[announced:])
	}
	shapes[1].values[0].coefficient, want[pack][2].value = "-8", -8
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	if len(peer.commands) != announced+1 {
		t.Fatalf("one changed value was notified as %+v", peer.commands[announced:])
	}
	requirePublishedValue(t, peer.commands[announced].MeasurementListData, -8)
	requirePacks(t, run, peer, want)

	run.advance(t, feed.commit(t, graph.CutComplete, slices.Delete(slices.Clone(shapes), 1, 2)))
	requireAnnouncedStates(t, "withdrawn", packAnnouncements(&peer.publicationWire, entity), added, removed)
	shapes[1].values[0].coefficient, want[pack][2].value = "9", 9
	run.advance(t, feed.commit(t, graph.CutComplete, shapes))
	events = packAnnouncements(&peer.publicationWire, entity)
	requireAnnouncedStates(t, "restored", events, added, removed, added)
	requireAnnouncedServers(t, "restored", events[2], run.device, entity, functions)
	requireReadings(t, "restored pack when announced", peer.immediate[address], want[pack])
	requirePacks(t, run, peer, want)
}

func subscribeDiscovery(t *testing.T, peer *packPeer) {
	t.Helper()
	entity := spine.NewEntityRemote(peer.remote, model.EntityTypeTypeDeviceInformation, []model.AddressEntityType{0})
	peer.remote.AddEntity(entity)
	kind := model.FeatureTypeTypeNodeManagement
	client := spine.NewFeatureRemote(0, entity, kind, model.RoleTypeSpecial)
	entity.AddFeature(client)
	manager := peer.device.SubscriptionManager()
	if err := manager.AddSubscription(peer.remote, model.SubscriptionManagementRequestCallType{
		ClientAddress: client.Address(), ServerAddress: peer.device.NodeManagement().Address(), ServerFeatureType: &kind,
	}); err != nil {
		t.Fatal(err)
	}
	peer.test, peer.immediate = t, map[string][]packReading{}
	t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(peer.remote) })
}

// packAnnouncement is one discovery notification about an entity.
type packAnnouncement struct {
	state   model.NetworkManagementStateChangeType
	servers map[string]*model.NetworkManagementFeatureDescriptionDataType
}

// packAnnouncements returns every discovery notification about the entity in
// the order the peer received them.
func packAnnouncements(wire *publicationWire, entity []model.AddressEntityType) []packAnnouncement {
	var events []packAnnouncement
	for _, command := range wire.commands {
		discovery := command.NodeManagementDetailedDiscoveryData
		if discovery == nil {
			continue
		}
		for _, row := range discovery.EntityInformation {
			if !slices.Equal(row.Description.EntityAddress.Entity, entity) {
				continue
			}
			event := packAnnouncement{state: *row.Description.LastStateChange, servers: map[string]*model.NetworkManagementFeatureDescriptionDataType{}}
			for _, feature := range discovery.FeatureInformation {
				if *feature.Description.Role == model.RoleTypeServer {
					event.servers[feature.Description.FeatureAddress.String()] = feature.Description
				}
			}
			events = append(events, event)
		}
	}
	return events
}

func requireAnnouncedStates(t *testing.T, step string, events []packAnnouncement, want ...model.NetworkManagementStateChangeType) {
	t.Helper()
	var got []model.NetworkManagementStateChangeType
	for _, event := range events {
		got = append(got, event.state)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s pack was announced as %v, want %v", step, got, want)
	}
}

func requireAnnouncedServers(t *testing.T, step string, event packAnnouncement, device spineapi.DeviceLocalInterface,
	entity []model.AddressEntityType, want map[model.FeatureTypeType][]model.FunctionType,
) {
	t.Helper()
	servers := event.servers
	if event.state != model.NetworkManagementStateChangeTypeAdded || len(servers) != len(want) {
		t.Fatalf("%s announcement of the pack is %s with servers %v", step, event.state, servers)
	}
	for kind, functions := range want {
		address := device.Entity(entity).FeatureOfTypeAndRole(kind, model.RoleTypeServer).Address().String()
		server := servers[address]
		if server == nil || *server.FeatureType != kind {
			t.Fatalf("%s pack was announced without %s at %s: %v", step, kind, address, servers)
		}
		var readable []model.FunctionType
		for _, function := range server.SupportedFunction {
			if function.PossibleOperations.Read != nil && function.PossibleOperations.Write == nil {
				readable = append(readable, *function.Function)
			}
		}
		slices.Sort(readable)
		if !slices.Equal(readable, functions) {
			t.Fatalf("%s pack was announced with %s functions %v, want %v", step, kind, readable, functions)
		}
	}
}

func TestPackObservationExpiryClearsTheValue(t *testing.T) {
	feed := newPackFeed(t)
	shapes, _ := packTransports()
	shapes = shapes[2:3]
	run := feed.start(t, feed.commit(t, graph.CutComplete, shapes))
	peer := newPackPeer(run.device)
	want := map[string][]packReading{shapes[0].id: {
		{scope: "dcCurrent", unit: "A", value: -12.5}, {scope: "dcVoltage", unit: "V", value: 53.1},
		{scope: "loadCycleCount", unit: "1", value: 41},
	}}
	requirePacks(t, run, peer, want)
	shapes[0].values[1].expired = true
	run.advance(t, feed.commit(t, graph.CutPartial, shapes))
	want[shapes[0].id][1] = packReading{scope: "dcVoltage", unit: "V", unknown: true}
	requirePacks(t, run, peer, want)
}

func TestPackObservationsKeepBatteryTopologySeparate(t *testing.T) {
	const battery, other, first, second = "resource:battery", "resource:battery-other", "resource:pack-a", "resource:pack-b"
	for _, tc := range []struct {
		name  string
		links [][2]string
		state semreg.LinkState
		soc   map[string]float64
	}{
		{name: "no relation", soc: map[string]float64{}},
		{name: "one pack each", links: [][2]string{{battery, first}, {other, second}}, soc: map[string]float64{battery: 61, other: 83}},
		{name: "two packs of one battery", links: [][2]string{{battery, first}, {battery, second}}, soc: map[string]float64{}},
		{name: "one pack of two batteries", links: [][2]string{{battery, first}, {other, first}}, soc: map[string]float64{}},
		{name: "unqualified relation", links: [][2]string{{battery, first}}, state: semreg.LinkCandidate, soc: map[string]float64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := cutRef("pack-topology", graph.CutComplete)
			page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{
				lensResource("storage", "resource.storage_system", "asset-storage"),
				lensResource("inverter", "resource.inverter", "asset-storage"),
				lensResource(battery, "resource.battery", "asset-storage"),
				lensResource(other, "resource.battery", "asset-storage"),
				lensResource(first, "resource.battery_pack", "asset-a"),
				lensResource(second, "resource.battery_pack", "asset-b"),
			}, Relations: []graph.LensRelation{
				containsRelation("storage", "inverter", "asset-storage"),
				containsRelation("inverter", battery, "asset-storage"),
				containsRelation("inverter", other, "asset-storage"),
			}}
			for _, link := range tc.links {
				relation := qualifiedRelation("", link[0], link[1], "asset-storage", graph.CoreContains)
				relation.Definition, relation.Orientation = batteryPack, graph.OrientationAsCore
				if tc.state != "" {
					relation.State = tc.state
				}
				page.Relations = append(page.Relations, relation)
			}
			energy := page
			energy.Facts = []graph.LensFact{
				packLensFact(first, packSOC, "61", -2, "unit.ratio"), packLensFact(first, packCurrent, "4", 0, "unit.ampere"),
				packLensFact(second, packSOC, "83", -2, "unit.ratio"), packLensFact(second, packCurrent, "-6", 0, "unit.ampere"),
			}
			script := &publicationFeed{feedScript: newFeedScript(ref), entered: make(chan struct{}), next: make(chan semdriver.Changes)}
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, page)
			script.setLens(ref, lensEnergy, energy)
			run := startPacks(t, script, script)
			peer := newPackPeer(run.device)
			for id, value := range map[string][2]float64{first: {61, 4}, second: {83, -6}} {
				entity := publicationEntity(t, run.device, run.binding.EntityAddress(id))
				if len(entity.Address().Entity) != 1 || peer.monitorsBattery(t, entity) {
					t.Fatalf("%s is presented at %v as a monitored battery", id, entity.Address().Entity)
				}
				requireReadings(t, id, peer.readings(t, entity), []packReading{
					{scope: "stateOfCharge", unit: "pct", value: value[0]}, {scope: "dcCurrent", unit: "A", value: value[1]},
				})
			}
			for _, id := range []string{battery, other} {
				entity := publicationEntity(t, run.device, run.binding.EntityAddress(id))
				if len(entity.Address().Entity) != 3 || !peer.monitorsBattery(t, entity) {
					t.Fatalf("%s lost its battery monitoring at %v", id, entity.Address().Entity)
				}
				var want []packReading
				if value, bound := tc.soc[id]; bound {
					want = []packReading{{scope: "stateOfCharge", unit: "pct", value: value}}
				}
				requireReadings(t, id, peer.readings(t, entity), want)
			}
		})
	}
}

// packPeer reads the node with SPINE datagrams. Once subscribed to discovery it
// keeps, by entity letter, what it read while it handled the last announcement.
type packPeer struct {
	publicationWire
	test      *testing.T
	immediate map[string][]packReading

	device  spineapi.DeviceLocalInterface
	remote  spineapi.DeviceRemoteInterface
	entity  spineapi.EntityRemoteInterface
	clients map[model.FeatureTypeType]spineapi.FeatureRemoteInterface
	reply   model.CmdType
	counter model.MsgCounterType
}

func newPackPeer(device spineapi.DeviceLocalInterface) *packPeer {
	peer := &packPeer{device: device, clients: map[model.FeatureTypeType]spineapi.FeatureRemoteInterface{}}
	peer.remote = spine.NewDeviceRemote(device, "synthetic-pack-reader", peer)
	address := model.AddressDeviceType("synthetic-pack-reader")
	peer.remote.UpdateDevice(&model.NetworkManagementDeviceDescriptionDataType{DeviceAddress: &model.DeviceAddressType{Device: &address}})
	peer.entity = spine.NewEntityRemote(peer.remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	peer.remote.AddEntity(peer.entity)
	return peer
}

func (peer *packPeer) Reply(_ *model.HeaderType, _ *model.FeatureAddressType, data model.CmdType) error {
	peer.reply = data
	return nil
}

// Notify reads and subscribes to each announced measurement server at once. It
// runs on the goroutine that adds the entity, so a failure must not end the test.
func (peer *packPeer) Notify(from, to *model.FeatureAddressType, command model.CmdType) (*model.MsgCounterType, error) {
	if discovery := command.NodeManagementDetailedDiscoveryData; discovery != nil {
		for _, feature := range discovery.FeatureInformation {
			kind, server := feature.Description.FeatureType, feature.Description.FeatureAddress
			if *kind != model.FeatureTypeTypeMeasurement {
				continue
			}
			letter := string(rune('a' + server.Entity[0] - 2))
			peer.immediate[letter] = peer.readings(peer.test, peer.device.Entity(server.Entity))
			if err := peer.device.SubscriptionManager().AddSubscription(peer.remote, model.SubscriptionManagementRequestCallType{
				ClientAddress: peer.clients[*kind].Address(), ServerAddress: server, ServerFeatureType: kind,
			}); err != nil {
				peer.test.Error(err)
			}
		}
	}
	return peer.publicationWire.Notify(from, to, command)
}

func (peer *packPeer) read(t *testing.T, server spineapi.FeatureLocalInterface, command model.CmdType) model.CmdType {
	t.Helper()
	client := peer.clients[server.Type()]
	if client == nil {
		client = spine.NewFeatureRemote(peer.entity.NextFeatureId(), peer.entity, server.Type(), model.RoleTypeClient)
		peer.entity.AddFeature(client)
		peer.clients[server.Type()] = client
	}
	peer.counter++
	counter, classifier := peer.counter, model.CmdClassifierTypeRead
	peer.reply = model.CmdType{}
	if err := peer.device.ProcessCmd(model.DatagramType{
		Header:  model.HeaderType{AddressDestination: server.Address(), AddressSource: client.Address(), CmdClassifier: &classifier, MsgCounter: &counter},
		Payload: model.PayloadType{Cmd: []model.CmdType{command}},
	}, peer.remote); err != nil {
		t.Error(err)
	}
	return peer.reply
}

func (peer *packPeer) discover(t *testing.T) map[model.EntityTypeType][][]model.AddressEntityType {
	t.Helper()
	reply := peer.read(t, peer.device.NodeManagement(), model.CmdType{NodeManagementDetailedDiscoveryData: &model.NodeManagementDetailedDiscoveryDataType{}})
	if reply.NodeManagementDetailedDiscoveryData == nil {
		t.Fatal("peer received no discovery")
	}
	found := map[model.EntityTypeType][][]model.AddressEntityType{}
	for _, row := range reply.NodeManagementDetailedDiscoveryData.EntityInformation {
		found[*row.Description.EntityType] = append(found[*row.Description.EntityType], row.Description.EntityAddress.Entity)
	}
	return found
}

func (peer *packPeer) monitorsBattery(t *testing.T, entity spineapi.EntityLocalInterface) bool {
	t.Helper()
	reply := peer.read(t, peer.device.NodeManagement(), model.CmdType{NodeManagementUseCaseData: &model.NodeManagementUseCaseDataType{}})
	if reply.NodeManagementUseCaseData == nil {
		return false
	}
	return slices.ContainsFunc(reply.NodeManagementUseCaseData.UseCaseInformation, func(row model.UseCaseInformationDataType) bool {
		return row.Address != nil && slices.Equal(row.Address.Entity, entity.Address().Entity) &&
			slices.ContainsFunc(row.UseCaseSupport, func(support model.UseCaseSupportType) bool {
				return support.UseCaseName != nil && *support.UseCaseName == model.UseCaseNameTypeMonitoringOfBattery
			})
	})
}

func (peer *packPeer) readings(t *testing.T, entity spineapi.EntityLocalInterface) []packReading {
	t.Helper()
	server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	if server == nil {
		t.Errorf("entity %v serves no measurement", entity.Address().Entity)
		return nil
	}
	descriptions := peer.read(t, server, model.CmdType{MeasurementDescriptionListData: &model.MeasurementDescriptionListDataType{}}).MeasurementDescriptionListData
	values := peer.read(t, server, model.CmdType{MeasurementListData: &model.MeasurementListDataType{}}).MeasurementListData
	if descriptions == nil || values == nil {
		return nil
	}
	var readings []packReading
	for _, description := range descriptions.MeasurementDescriptionData {
		for _, row := range values.MeasurementData {
			if *row.MeasurementId != *description.MeasurementId {
				continue
			}
			reading := packReading{scope: string(*description.ScopeType), unit: string(*description.Unit), unknown: row.Value == nil}
			if row.Value != nil {
				reading.value = row.Value.GetValue()
			} else if row.ValueState == nil || *row.ValueState != model.MeasurementValueStateTypeError {
				t.Errorf("missing value has state %v", row.ValueState)
			}
			readings = append(readings, reading)
		}
	}
	return readings
}

func requireReadings(t *testing.T, id string, got, want []packReading) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b packReading) bool {
		return a.scope == b.scope && a.unit == b.unit && a.unknown == b.unknown && math.Abs(a.value-b.value) < 1e-9
	}) {
		t.Fatalf("%s reads %+v, want %+v", id, got, want)
	}
}

func requirePacks(t *testing.T, run *packRun, peer *packPeer, want map[string][]packReading) {
	t.Helper()
	found := peer.discover(t)
	if len(found[model.EntityTypeTypeBattery]) != len(want) {
		t.Fatalf("peer discovers %v, want %d battery packs", found, len(want))
	}
	for _, kind := range []model.EntityTypeType{model.EntityTypeTypeInverter, model.EntityTypeTypeElectricalStorage, model.EntityTypeTypePVESHybrid} {
		if len(found[kind]) != 0 {
			t.Fatalf("packs without topology created %s at %v", kind, found[kind])
		}
	}
	for id, readings := range want {
		entity := publicationEntity(t, run.device, run.binding.EntityAddress(id))
		if !slices.ContainsFunc(found[model.EntityTypeTypeBattery], func(path []model.AddressEntityType) bool {
			return len(path) == 1 && slices.Equal(path, entity.Address().Entity)
		}) {
			t.Fatalf("%s at %v is not discovered: %v", id, entity.Address().Entity, found)
		}
		if peer.monitorsBattery(t, entity) {
			t.Fatalf("%s announces Monitoring of Battery", id)
		}
		requireReadings(t, id, peer.readings(t, entity), readings)
	}
}

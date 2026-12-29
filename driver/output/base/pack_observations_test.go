package base

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type packValue struct {
	element, unit string
	coefficient   string
	exponent      int32
	unstated      bool
	expired       bool
}

type packShape struct {
	asset  string
	id     string
	values []packValue
}

type packReading struct {
	scope, unit string
	value       float64
	unknown     bool
}

const (
	packCurrent = "storage.pack.current"
	packVoltage = "storage.pack.voltage"
	packPower   = "storage.pack.power"
	packSOC     = "storage.state.soc"
)

// packTransports has one synthetic source for each storage transport. The
// linked source reports two modules, each with a pack of its own, and states no
// direction for the current of the second. The readings are what a peer gets.
func packTransports() ([]packShape, map[string][]packReading) {
	amps, volts := "unit.ampere", "unit.volt"
	return []packShape{
			{asset: "asset:rs485", id: "resource:pack-rs485", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "-1"},
				{element: packVoltage, unit: volts, coefficient: "52"},
				{element: packSOC, unit: "unit.ratio", coefficient: "75", exponent: -2},
				{element: "storage.temperature.pack", unit: "unit.kelvin", coefficient: "29815", exponent: -2},
			}},
			{asset: "asset:can", id: "resource:pack-can", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "7"},
				{element: packVoltage, unit: volts, coefficient: "512", exponent: -1},
				{element: packPower, unit: "unit.watt", coefficient: "3584", exponent: -1},
				{element: "storage.state.soh", unit: "unit.ratio", coefficient: "97", exponent: -2},
			}},
			{asset: "asset:pcs-can", id: "resource:pack-pcs-can", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "-125", exponent: -1},
				{element: packVoltage, unit: volts, coefficient: "531", exponent: -1},
				{element: "storage.state.cycle_count", unit: "unit.one", coefficient: "41"},
			}},
			{asset: "asset:linked-can", id: "resource:pack-linked-can-a", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "32", exponent: -1},
				{element: packVoltage, unit: volts, coefficient: "505", exponent: -1},
			}},
			{asset: "asset:linked-can", id: "resource:pack-linked-can-b", values: []packValue{
				{element: packCurrent, unit: amps, coefficient: "-9", unstated: true},
				{element: packVoltage, unit: volts, coefficient: "497", exponent: -1},
			}},
		}, map[string][]packReading{
			"resource:pack-rs485": {
				{scope: "stateOfCharge", unit: "pct", value: 75}, {scope: "dcCurrent", unit: "A", value: -1},
				{scope: "dcVoltage", unit: "V", value: 52}, {scope: "componentTemperature", unit: "degC", value: 25},
			},
			"resource:pack-can": {
				{scope: "stateOfHealth", unit: "pct", value: 97}, {scope: "dcPower", unit: "W", value: 358.4},
				{scope: "dcCurrent", unit: "A", value: 7}, {scope: "dcVoltage", unit: "V", value: 51.2},
			},
			"resource:pack-pcs-can": {
				{scope: "dcCurrent", unit: "A", value: -12.5}, {scope: "dcVoltage", unit: "V", value: 53.1},
				{scope: "loadCycleCount", unit: "1", value: 41},
			},
			"resource:pack-linked-can-a": {
				{scope: "dcCurrent", unit: "A", value: 3.2}, {scope: "dcVoltage", unit: "V", value: 50.5},
			},
			"resource:pack-linked-can-b": {
				{scope: "dcCurrent", unit: "A", unknown: true}, {scope: "dcVoltage", unit: "V", value: 49.7},
			},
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

// packReadFailure answers the energy lens of one pack with an error or a page.
type packReadFailure struct {
	*feedScript
	pack string
	page *graph.LensResult
	err  error
}

func (input *packReadFailure) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	if request.Lens != lensEnergy || string(request.Entry.Resource) != input.pack || (input.page == nil && input.err == nil) {
		return input.feedScript.RetrieveLens(ctx, ref, request)
	}
	if input.err != nil {
		return graph.LensResult{}, input.err
	}
	return *input.page, nil
}

// An unavailable energy lens preserves prior energy readings while the peer
// can still read new composition temperatures. Every cut keeps the sibling
// pack and room setting independent of that failure.
func TestPackReadFailureKeepsUnrelatedSettings(t *testing.T) {
	const failing, sibling, unread = "resource:pack-a", "resource:pack-b", "battery pack lens read failed"
	thermal := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	setTemperature := semreg.DefinitionRef{Pack: thermal, ID: "thermal.room.operation_set_temperature", Version: "1.0.0"}
	setpoint := []semreg.TypedField{{ID: "thermal.room.setpoint_temperature_setpoint", Value: quantityValue("294", 0, "unit.kelvin")}}
	snapshot := settingSnapshot("room", "11", "12", "13", "14", thermal)
	input := &packReadFailure{feedScript: newFeedScript(graph.CutRef{}), pack: failing}
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	output := New(newFeedBinding(t, t.TempDir(), node), true, nil)
	t.Cleanup(output.dropState)
	port := &settingPort{}
	session := newOutputSession(port)
	peer := newPackPeer(device)
	// Each reply replaces the resources of the failing pack's complete energy
	// page. The page still has a reading for the pack.
	withoutPack := []graph.LensResource{lensResource(sibling, batteryPackKind, "asset-b")}
	otherKind := []graph.LensResource{lensResource(failing, "resource.battery_module", "asset-a")}
	notCurrent := []graph.LensResource{lensResource(failing, batteryPackKind, "asset-a")}
	notCurrent[0].Resource.State = "superseded"
	address := ""
	for index, step := range []struct {
		name, current, note string
		cut                 semreg.Digest
		reply               []graph.LensResource
		err                 error
		failing, sibling    float64
		silent, unlisted    bool
		withdrawn           bool
		temperature         int
		wantTemperature     int
		unknownCurrent      bool
	}{
		{name: "first reply without the pack", current: "3", reply: withoutPack, note: unread, sibling: 3},
		{name: "read", current: "4", failing: 4, sibling: 4, temperature: 24, wantTemperature: 24},
		{name: "read error", current: "5", err: errors.New("synthetic pack read failure"), note: unread, failing: 4, sibling: 5, temperature: 25, wantTemperature: 25},
		{name: "read again", current: "6", failing: 6, sibling: 6, temperature: 26, wantTemperature: 26},
		{name: "page of another cut", current: "7", cut: cutRef("pack-other", graph.CutComplete).CutID, note: unread, failing: 6, sibling: 7, wantTemperature: 26},
		{name: "reply without the pack", current: "8", reply: withoutPack, note: unread, failing: 6, sibling: 8, temperature: 28, wantTemperature: 28},
		{name: "reply with a pack that is not current", current: "9", reply: notCurrent, note: unread, failing: 6, sibling: 9, wantTemperature: 28},
		{name: "reply with another kind", current: "11", reply: otherKind, note: unread, failing: 6, sibling: 11, wantTemperature: 28},
		{name: "reply without resources", current: "12", reply: []graph.LensResource{}, note: unread, failing: 6, sibling: 12, wantTemperature: 28},
		{name: "refreshed", current: "13", failing: 13, sibling: 13, temperature: 33, wantTemperature: 33},
		{name: "valid page omits current", current: "13", silent: true, sibling: 13, temperature: 34, wantTemperature: 34, unknownCurrent: true},
		{name: "pack without a reading", current: "14", silent: true, sibling: 14, withdrawn: true},
		{name: "reading returned", current: "15", failing: 15, sibling: 15},
		{name: "pack no longer listed", current: "16", unlisted: true, sibling: 16, withdrawn: true},
		{name: "listed again", current: "17", failing: 17, sibling: 17},
		{name: "cancelled", current: "18", err: context.Canceled},
	} {
		ref := cutRef("pack-"+step.name, graph.CutComplete)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{
			lensResource(failing, batteryPackKind, "asset-a"), lensResource(sibling, batteryPackKind, "asset-b"),
			lensResource("room", "resource.room", string(snapshot.AssetID)),
		}}
		energy := page
		energy.Facts = []graph.LensFact{
			packLensFact(failing, packCurrent, step.current, 0, "unit.ampere"), packLensFact(sibling, packCurrent, step.current, 0, "unit.ampere"),
		}
		input.setLens(ref, lensEnergy, energy)
		if step.unlisted {
			page.Resources = page.Resources[1:]
		}
		input.setLens(ref, lensHierarchy, page)
		if step.temperature != 0 {
			kelvin := strconv.Itoa(27315 + step.temperature*100)
			page.Facts = []graph.LensFact{packLensFact(failing, "storage.temperature.pack", kelvin, -2, "unit.kelvin")}
		}
		input.setLens(ref, lensComposition, page)
		input.page, input.err = nil, step.err
		if step.err == nil {
			input.page = &energy
		}
		if step.reply != nil {
			energy.Resources = step.reply
		}
		if step.cut != "" {
			energy.Cut.CutID = step.cut
		}
		if step.silent {
			energy.Facts = energy.Facts[1:]
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if errors.Is(step.err, context.Canceled) {
			cancel()
		}
		err := output.applyCut(ctx, input, semdriver.SemanticCut{Ref: ref, Snapshots: []semreg.Snapshot{snapshot}}, session, true)
		if !errors.Is(err, ctx.Err()) {
			t.Fatalf("%s: applying the cut returned %v, want %v", step.name, err, ctx.Err())
		}
		if ctx.Err() != nil {
			continue
		}
		_, _, write := session.settingFor("room")
		if write == nil {
			t.Fatalf("%s: the room has no admitted setting", step.name)
		}
		outcome, err := write(ctx, setTemperature, setpoint, operations.Budget{Timeout: time.Second}, "HVACController", "CRHT-sc1")
		if err != nil || outcome.Reply != operations.ReplyACK || len(port.requests) != index+1 {
			t.Fatalf("%s: room write %+v, error %v, %d requests", step.name, outcome, err, len(port.requests))
		}
		reason := output.Reason()
		if reason.Note != step.note || withdrawn(reason, failing) != step.withdrawn {
			t.Fatalf("%s: reason %+v, want note %q and withdrawal %t", step.name, reason, step.note, step.withdrawn)
		}
		want := map[string][]packReading{sibling: {{scope: "dcCurrent", unit: "A", value: step.sibling}}}
		present := output.binding.EntityPresent(failing)
		if present != (step.failing != 0 || step.wantTemperature != 0) {
			t.Fatalf("%s: pack is served: %t", step.name, present)
		}
		if present {
			if step.failing != 0 || step.unknownCurrent {
				want[failing] = append(want[failing], packReading{scope: "dcCurrent", unit: "A", value: step.failing, unknown: step.unknownCurrent})
			}
			if step.wantTemperature != 0 {
				want[failing] = append(want[failing], packReading{scope: "componentTemperature", unit: "degC", value: float64(step.wantTemperature)})
			}
			got := output.binding.EntityAddress(failing)
			if address == "" {
				address = got
			}
			if got != address {
				t.Fatalf("%s: pack moved from %s to %s", step.name, address, got)
			}
		}
		for id, readings := range want {
			entity := publicationEntity(t, device, output.binding.EntityAddress(id))
			requireReadings(t, step.name+" "+id, peer.readings(t, entity), readings)
		}
	}
}

func TestPackTemperatureOnlyWhenEnergyReadFails(t *testing.T) {
	const pack = "resource:temperature-only-pack"
	input := &packReadFailure{feedScript: newFeedScript(graph.CutRef{}), pack: pack}
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	output := New(binding, true, nil)
	t.Cleanup(output.dropState)
	session := newOutputSession(nil)
	peer := newPackPeer(device)
	for _, step := range []struct {
		name, kelvin string
		celsius      float64
		energy       bool
	}{
		{name: "discover during failure", kelvin: "29815", celsius: 25},
		{name: "refresh during failure", kelvin: "29915", celsius: 26},
		{name: "restore energy page", kelvin: "30015", celsius: 27, energy: true},
	} {
		ref := cutRef(step.name, graph.CutComplete)
		page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{lensResource(pack, batteryPackKind, "asset-a")}}
		input.setLens(ref, lensHierarchy, page)
		energy := page
		energy.Facts = []graph.LensFact{packLensFact(pack, packCurrent, "4", 0, "unit.ampere")}
		input.setLens(ref, lensEnergy, energy)
		page.Facts = []graph.LensFact{packLensFact(pack, "storage.temperature.pack", step.kelvin, -2, "unit.kelvin")}
		input.setLens(ref, lensComposition, page)
		input.err = nil
		if !step.energy {
			input.err = errors.New("synthetic pack read failure")
		}
		if err := output.applyCut(context.Background(), input, semdriver.SemanticCut{Ref: ref}, session, true); err != nil {
			t.Fatalf("%s: applying the cut returned %v", step.name, err)
		}
		want := []packReading{{scope: "componentTemperature", unit: "degC", value: step.celsius}}
		if step.energy {
			want = append([]packReading{{scope: "dcCurrent", unit: "A", value: 4}}, want...)
		}
		requirePacks(t, &packRun{binding: binding, device: device}, peer, map[string][]packReading{pack: want})
	}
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

// Each case changes one part of the identity of the only observation. None of
// them may serve a value or an entity for the pack.
func TestPackObservationRequiresExactIdentity(t *testing.T) {
	const pack = "resource:pack-a"
	for _, tc := range []struct {
		name   string
		mutate func(*graph.LensResource, *graph.LensFact)
		served bool
	}{
		{name: "exact", served: true},
		{name: "resource kind", mutate: func(r *graph.LensResource, _ *graph.LensFact) { r.Resource.Kind = "resource.battery_module" }},
		{name: "resource state", mutate: func(r *graph.LensResource, _ *graph.LensFact) { r.Resource.State = "superseded" }},
		{name: "resource asset", mutate: func(r *graph.LensResource, _ *graph.LensFact) { r.AssetID = "asset-omitted" }},
		{name: "fact asset", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.AssetID = "asset-omitted" }},
		{name: "subject", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Subject = "resource:pack-b" }},
		{name: "definition pack", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.Pack.ID = "helianthus.pack.pv" }},
		{name: "definition pack version", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.Pack.Version = "1.0.0" }},
		{name: "definition element", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.ID = "storage.capacity.remaining" }},
		{name: "definition version", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Definition.Version = "1.0.0" }},
		{name: "key pack", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.PackID = "helianthus.pack.pv" }},
		{name: "key pack version", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.PackVersion = "1.0.0" }},
		{name: "key element", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.FactID = packVoltage }},
		{name: "dimension", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.Dimensions[0].ID = "storage.dimension.module" }},
		{name: "dimension value", mutate: func(_ *graph.LensResource, f *graph.LensFact) {
			f.Key.Dimensions[0].Value = textValue("resource:pack-b")
		}},
		{name: "dimension kind", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.Dimensions[0].Value.Kind = semreg.ValueSymbol }},
		{name: "no dimension", mutate: func(_ *graph.LensResource, f *graph.LensFact) { f.Key.Dimensions = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := cutRef("pack-identity", graph.CutComplete)
			ref.NotIncluded = oneGap("asset-omitted", graph.NotIncludedSourceUnavailable)
			resource := lensResource(pack, "resource.battery_pack", "asset-a")
			fact := packLensFact(pack, packCurrent, "4", 0, "unit.ampere")
			if tc.mutate != nil {
				tc.mutate(&resource, &fact)
			}
			page := graph.LensResult{Cut: ref, Resources: []graph.LensResource{resource}}
			script := newFeedScript(ref)
			script.setLens(ref, lensHierarchy, page)
			script.setLens(ref, lensComposition, page)
			page.Facts = []graph.LensFact{fact}
			script.setLens(ref, lensEnergy, page)
			prepared := mustPrepare(t, script, ref, true)
			result, served := resultByID(prepared.results, pack)
			if served != tc.served {
				t.Fatalf("results = %+v, want served %t", prepared.results, tc.served)
			}
			if !tc.served {
				return
			}
			if result.Family != "battery" || result.ParentResourceID != "" || result.ContainsCited || len(result.Facts) != 1 {
				t.Fatalf("pack result %+v", result)
			}
			got := result.Facts[0]
			if got.Element != packCurrent || got.Pack != pack || got.Unit != "unit.ampere" || got.Value.Coefficient != "4" {
				t.Fatalf("pack observation %+v", got)
			}
			if prepared.assets[pack] != "asset-a" {
				t.Fatalf("pack source %q", prepared.assets[pack])
			}
		})
	}
}

func packLensFact(pack, element, coefficient string, exponent int32, unit string) graph.LensFact {
	fact := powerFact(pack, "", coefficient, "1.1.0")
	fact.AssetID = "asset-source"
	fact.Definition = semreg.DefinitionRef{Pack: storagePack, ID: semreg.DefinitionID(element), Version: storagePack.Version}
	fact.Key = semreg.FactKey{PackID: storagePack.ID, PackVersion: storagePack.Version, FactID: semreg.DefinitionID(element),
		Dimensions: []semreg.Dimension{{ID: "storage.dimension.pack", Value: textValue(pack)}}}
	fact.Candidates[0].Value = quantityPointer(coefficient, exponent, unit)
	return fact
}

// packFeed publishes through the SemReg kernel and answers from its own graph
// lenses, so relations, planes and freshness are the ones SemReg derives.
type packFeed struct {
	*publicationFeed
	store   *graph.CutStore
	catalog *graph.Catalog
	storage semreg.PackValidator
	members map[semreg.Digest][]semreg.Snapshot
}

type packRun struct {
	node    *eebusfacade.OutputNode
	binding *eebusruntime.OutputBinding
	output  *Output
	device  spineapi.DeviceLocalInterface
	feed    *publicationFeed
}

func newPackFeed(t *testing.T) *packFeed {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	feed := &packFeed{
		publicationFeed: &publicationFeed{
			feedScript: newFeedScript(graph.CutRef{}), entered: make(chan struct{}), next: make(chan semdriver.Changes),
		},
		store: graph.NewCutStore(nil), catalog: catalog, members: map[semreg.Digest][]semreg.Snapshot{},
	}
	for _, source := range graph.AcceptedPackMetadata() {
		if source.Validator.Pack() == storagePack {
			feed.storage = source.Validator
		}
	}
	if feed.storage == nil {
		t.Fatal("SemReg has no storage pack at the pinned version")
	}
	return feed
}

func (feed *packFeed) RetrieveLens(_ context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	request.CutID, request.Members, request.NotIncluded = &ref.CutID, feed.members[ref.CutID], ref.NotIncluded
	return graph.RetrieveLens(feed.store, feed.catalog, request, semreg.EvaluationContext{EvaluatedAt: packTime(2000), EvaluateMonotonic: packTick(2000)})
}

// commit publishes every shape from its own source and assembles one cut.
func (feed *packFeed) commit(t *testing.T, completeness graph.Completeness, shapes []packShape, omitted ...string) semdriver.SemanticCut {
	t.Helper()
	assets := map[string][]packShape{}
	for _, shape := range shapes {
		assets[shape.asset] = append(assets[shape.asset], shape)
	}
	var members []semreg.Snapshot
	for asset, owned := range assets {
		members = append(members, feed.publish(t, asset, owned))
	}
	slices.SortFunc(members, func(a, b semreg.Snapshot) int { return cmp.Compare(a.AssetID, b.AssetID) })
	cut, err := graph.AssembleCut(members, feed.catalog, completeness)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.store.Retain(cut, members, feed.catalog); err != nil {
		t.Fatal(err)
	}
	feed.members[cut.ID()] = members
	ref := graph.CutRef{CutID: cut.ID(), Completeness: completeness}
	for _, asset := range omitted {
		ref.NotIncluded = append(ref.NotIncluded, oneGap(asset, graph.NotIncludedSourceUnavailable)...)
	}
	return semdriver.SemanticCut{Ref: ref}
}

func (feed *packFeed) publish(t *testing.T, asset string, packs []packShape) semreg.Snapshot {
	t.Helper()
	source, epoch, generation := semreg.SourceID("source:"+asset), semreg.SourceEpochID("epoch:"+asset), semreg.Uint64("1")
	batch := semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1, BatchID: semreg.BatchID("batch:" + asset), AssetID: semreg.AssetID(asset),
		SourceID: source, SourceEpochID: epoch, DriverGeneration: generation, Sequence: "1", ExpectedSemanticRevision: "0",
		ObservedAt: packTime(1000),
		SourceUpserts: []semreg.SourceDescriptor{{
			SourceID: source, SourceEpochID: epoch, ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: packEvidence(asset), StartedAt: packTime(0), State: semreg.SourceCurrent, Revision: "1",
		}},
		SourceRetirements: []semreg.SourceEpochID{}, FactWithdrawals: []semreg.CandidateID{},
		ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{},
		GenerationFences: []semreg.GenerationFence{}, FactUpserts: []semreg.FactCandidate{},
	}
	class, _ := feed.catalog.ResourceKindClass("resource.battery_pack")
	for _, pack := range packs {
		id, slot, binding := semreg.ResourceID(pack.id), pack.id, semreg.NativeBindingID("binding:"+pack.id)
		batch.ResourceUpserts = append(batch.ResourceUpserts, semreg.Resource{
			ResourceID: id, Kind: "resource.battery_pack", State: semreg.ResourceCurrent, Revision: "1",
			Anchor: semreg.ResourceAnchor{Class: class, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{packEvidence(pack.id)}},
			Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + pack.id), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{packEvidence(pack.id)}},
		})
		batch.BindingUpserts = append(batch.BindingUpserts, semreg.NativeBinding{
			BindingID: binding, AssetID: batch.AssetID, SourceID: source, SourceEpochID: epoch, DriverGeneration: generation,
			NativeResource: packEvidence("native:" + pack.id), State: semreg.BindingCurrent, Revision: "1",
		})
		batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, semreg.IdentityLink{
			AssetID: batch.AssetID, BindingID: binding, State: semreg.LinkQualified,
			Basis: []semreg.EvidenceRef{packEvidence("link:" + pack.id)}, Revision: "1", Resource: &id,
		})
		for _, value := range pack.values {
			candidate := semreg.CandidateID("candidate:" + pack.id + ":" + value.element)
			lens := packLensFact(pack.id, value.element, value.coefficient, value.exponent, value.unit)
			quality := promotedQuality()
			quality.Reasons = []semreg.DefinitionID{}
			if value.unstated {
				quality.Reasons = append(quality.Reasons, semreg.ReasonDirectionUnstated)
			}
			policy := semreg.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000", RetainForNS: "100000", MaxWallUncertaintyNS: "0"}
			if value.expired {
				policy.FreshForNS, policy.RetainForNS = "100", "200"
			}
			batch.FactUpserts = append(batch.FactUpserts, semreg.FactCandidate{
				CandidateID: candidate, Key: lens.Key, Value: lens.Candidates[0].Value, Quality: quality, FreshnessPolicy: policy,
				Times:     semreg.Times{ReceivedAt: packTime(1000), ReceiptMonotonic: packTick(1000), EvaluatedAt: packTime(1000), EvaluateMonotonic: packTick(1000)},
				BindingID: &binding, SourceEpochID: &epoch, DriverGeneration: &generation, Revision: "1",
				Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + string(candidate)), Kind: semreg.OriginNativeObservation,
					SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []semreg.EvidenceRef{packEvidence("origin:" + string(candidate))}},
				Evidence: []semreg.EvidenceRef{packEvidence(string(candidate))},
			})
		}
	}
	slices.SortFunc(batch.FactUpserts, func(a, b semreg.FactCandidate) int { return cmp.Compare(a.CandidateID, b.CandidateID) })
	kernel, err := semreg.NewGraphPublicationKernel(batch.AssetID, feed.catalog, feed.storage)
	if err != nil {
		t.Fatal(err)
	}
	if batch.BatchDigest, err = batch.ComputedDigest(); err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := kernel.Apply(batch, packTick(1000))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func packTime(offset int64) semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(1700000000000000000+offset, 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
}

func packTick(offset int64) semreg.MonotonicPoint {
	return semreg.MonotonicPoint{ClockEpochID: "clock-epoch:synthetic", Nanoseconds: semreg.Uint64(strconv.FormatInt(offset, 10))}
}

func packEvidence(label string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte("pack-observation:" + label))
	return semreg.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone}
}

func (feed *packFeed) start(t *testing.T, cut semdriver.SemanticCut) *packRun {
	t.Helper()
	feed.current = cut
	return startPacks(t, feed, feed.publicationFeed)
}

func startPacks(t *testing.T, input semdriver.SemanticInput, feed *publicationFeed) *packRun {
	t.Helper()
	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	run := &packRun{node: node, binding: binding, output: New(binding, true, nil), device: device, feed: feed}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run.output.StartOutput(ctx, input, nil) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	run.settled(t)
	return run
}

func (run *packRun) settled(t *testing.T) {
	t.Helper()
	select {
	case <-run.feed.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("output did not settle the cut")
	}
	if note := run.output.Reason().Note; note != "" {
		t.Fatalf("output note %q", note)
	}
}

func (run *packRun) advance(t *testing.T, cut semdriver.SemanticCut) {
	t.Helper()
	select {
	case run.feed.next <- semdriver.Changes{Commits: []semdriver.SemanticCut{cut}}:
	case <-time.After(10 * time.Second):
		t.Fatal("output did not take the cut")
	}
	run.settled(t)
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

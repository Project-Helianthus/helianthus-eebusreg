package eebusruntime_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusservicebridge"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type vehicleOwnerRecorder struct {
	semdriver.ScopedOperations
	requests chan semdriver.OperationRequest
}

func (r *vehicleOwnerRecorder) Invoke(_ context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	r.requests <- request
	return semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}, nil
}

func (p *vehicleReader) installSettingClient(t *testing.T, actor string, kinds []string) []vehicleWireAddress {
	t.Helper()
	return p.installVehicleClients(t, actor, 1, 1, kinds)
}

func (p *vehicleReader) installVehicleClients(t *testing.T, entityType string, entity, firstFeature uint, kinds []string) []vehicleWireAddress {
	t.Helper()
	method := reflect.ValueOf(p.remote).MethodByName("AddEntityAndFeatures")
	arg := reflect.New(method.Type().In(1).Elem())
	var addresses []vehicleWireAddress
	var features []map[string]any
	for index, kind := range kinds {
		address := vehicleWireAddress{Device: p.name, Entity: []uint{entity}, Feature: firstFeature + uint(index)}
		addresses = append(addresses, address)
		features = append(features, map[string]any{"description": map[string]any{
			"featureAddress": address, "featureType": kind, "role": "client",
		}})
	}
	data, err := json.Marshal(map[string]any{
		"deviceInformation": map[string]any{"description": map[string]any{"deviceAddress": map[string]any{"device": p.name}}},
		"entityInformation": []any{map[string]any{"description": map[string]any{
			"entityAddress": map[string]any{"entity": []uint{entity}}, "entityType": entityType,
		}}},
		"featureInformation": features,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, arg.Interface()); err != nil {
		t.Fatal(err)
	}
	out := method.Call([]reflect.Value{reflect.ValueOf(false), arg})
	if !out[1].IsNil() {
		t.Fatalf("installing synthetic client: %v", out[1].Interface())
	}
	return addresses
}

func (p *vehicleReader) sendSetting(t *testing.T, source, dest vehicleWireAddress, classifier, function string, data any, accepted bool, filter ...json.RawMessage) {
	t.Helper()
	request := p.settingRequest(t, source, dest, classifier, function, data, filter...)
	results, stop := p.expectResult(p.counter)
	defer stop()
	p.receiver.HandleShipPayloadMessage(request)
	checkSettingResult(t, results, classifier, function, accepted)
}

func (p *vehicleReader) expectResult(counter uint64) (<-chan error, func()) {
	result := make(chan error, 1)
	p.resultMu.Lock()
	if p.results == nil {
		p.results = make(map[uint64]chan error)
	}
	p.results[counter] = result
	p.lastWaitedCounter = max(p.lastWaitedCounter, counter)
	p.resultMu.Unlock()
	return result, func() {
		p.resultMu.Lock()
		delete(p.results, counter)
		p.resultMu.Unlock()
	}
}

func (p *vehicleReader) deliverResult(counter uint64, err error) {
	p.resultMu.Lock()
	defer p.resultMu.Unlock()
	if result := p.results[counter]; result != nil {
		result <- err
		delete(p.results, counter)
	} else if counter > p.lastWaitedCounter && err != nil {
		// Direct reads and the read-only mode fixture inspect synchronous rejections.
		p.err = err
	}
}

func TestVehicleResultMatchesRequestCounter(t *testing.T) {
	type header struct {
		MsgCounter *uint64
	}
	type result struct {
		Description string
	}
	peer := &vehicleReader{}
	sender := &vehicleReadSender[header, struct{}, struct{}, result, struct{}, uint64, struct{}, struct{}]{peer: peer}
	firstCounter, secondCounter, thirdCounter := uint64(41), uint64(42), uint64(43)
	first := &header{MsgCounter: &firstCounter}
	second := &header{MsgCounter: &secondCounter}
	third := &header{MsgCounter: &thirdCounter}
	retired, stop := peer.expectResult(firstCounter)
	stop()
	current, stop := peer.expectResult(secondCounter)
	defer stop()
	next, stop := peer.expectResult(thirdCounter)
	defer stop()

	rejection := result{Description: "synthetic refusal"}
	_ = sender.ResultError(first, nil, &rejection)
	_ = sender.ResultSuccess(first, nil)
	if peer.err != nil {
		t.Fatalf("late rejection reached the direct-call result: %v", peer.err)
	}
	for _, result := range []<-chan error{retired, current, next} {
		select {
		case err := <-result:
			t.Fatalf("late result reached a waiter: %v", err)
		default:
		}
	}

	_ = sender.ResultError(second, nil, &rejection)
	select {
	case err := <-current:
		if err == nil || !strings.Contains(err.Error(), rejection.Description) {
			t.Fatalf("current result = %v, want %s", err, rejection.Description)
		}
	default:
		t.Fatal("current result was lost")
	}
	_ = sender.ResultSuccess(second, nil)
	_ = sender.ResultSuccess(third, nil)
	select {
	case err := <-current:
		t.Fatalf("duplicate result reached the waiter: %v", err)
	default:
	}
	select {
	case err := <-next:
		if err != nil {
			t.Fatalf("successful request received %v", err)
		}
	default:
		t.Fatal("successful result was lost")
	}
}

func (p *vehicleReader) settingRequest(t *testing.T, source, dest vehicleWireAddress, classifier, function string, data any, filter ...json.RawMessage) []byte {
	t.Helper()
	p.counter++
	command := map[string]any{function: data}
	if len(filter) != 0 && len(filter[0]) != 0 {
		command["filter"] = filter[0]
	}
	request, err := json.Marshal(map[string]any{"datagram": map[string]any{
		"header": map[string]any{
			"addressSource": source, "addressDestination": dest,
			"msgCounter": p.counter, "cmdClassifier": classifier, "ackRequest": true,
		},
		"payload": map[string]any{"cmd": []map[string]any{command}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func checkSettingResult(t *testing.T, results <-chan error, classifier, function string, accepted bool) {
	t.Helper()
	select {
	case err := <-results:
		if (err == nil) != accepted {
			t.Fatalf("peer %s for %s accepted=%v, got %v", classifier, function, accepted, err)
		}
	case <-time.After(familyPhaseTimeout):
		t.Fatalf("peer %s for %s produced no result", classifier, function)
	}
}

type vehicleTestFact struct {
	Element, Subject string
	Value            semreg.Value
	Dimensions       map[string]semreg.Value
}

func (row vehicleTestFact) lensFact() graph.LensFact {
	fact := vehicleFact(row.Element, "", &row.Value)
	fact.Subject = semreg.ResourceID(row.Subject)
	fact.Definition = vehicleDefinition(strings.TrimPrefix(row.Element, "evse."))
	fact.Key.PackID, fact.Key.PackVersion = fact.Definition.Pack.ID, fact.Definition.Pack.Version
	dimensions := make([]string, 0, len(row.Dimensions))
	for dimension := range row.Dimensions {
		dimensions = append(dimensions, dimension)
	}
	slices.Sort(dimensions)
	for _, dimension := range dimensions {
		fact.Key.Dimensions = append(fact.Key.Dimensions, semreg.Dimension{
			ID: semreg.DefinitionID("evse.dimension." + dimension), Value: row.Dimensions[dimension],
		})
	}
	return fact
}

type vehicleTestRead struct {
	Function, Path string
	Value          any
}

type vehicleTestWrite struct {
	Function, Operation, Resource string
	Payload, Filter               json.RawMessage
	Arguments                     []semreg.TypedField
	Accept                        bool
}

func TestOutputVehicleOrdinarySessionOwners(t *testing.T) {
	var fixture struct {
		Facts, UpdatedFacts        []vehicleTestFact
		InitialReads, UpdatedReads []vehicleTestRead
		Writes                     []vehicleTestWrite
	}
	raw, err := os.ReadFile("driver/output/ev/testdata/ordinary_session.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}

	input := newVehicleCutInput()
	owner := &vehicleOwnerRecorder{requests: make(chan semdriver.OperationRequest, 8)}
	input.ops = owner
	snapshots, readOnly := vehicleOwnerSnapshots()
	input.snapshots = map[semreg.Digest][]semreg.Snapshot{
		"admitted": snapshots, "tariff-delete-readback": snapshots, "owner-readback": snapshots, "read-only": readOnly,
	}
	deleteFacts := slices.Clone(fixture.Facts)
	for i, fact := range deleteFacts {
		if fact.Element == "evse.coordination.tariff.values_present" &&
			fact.Dimensions["coordination_tariff"].Quantity.Number == (semreg.Decimal{Coefficient: "1"}) {
			absent := false
			deleteFacts[i].Value.Boolean = &absent
		}
	}
	for _, cut := range []struct {
		name  semreg.Digest
		facts []vehicleTestFact
	}{
		{"admitted", fixture.Facts}, {"tariff-delete-readback", deleteFacts}, {"owner-readback", fixture.UpdatedFacts},
		{"read-only", nil}, {"partial-owner-gap", nil}, {"complete-owner-gap", nil},
	} {
		page, energy := input.pages["admitted"], input.energyPages["admitted"]
		if cut.name != "admitted" {
			page.Cut = graph.CutRef{CutID: cut.name, Completeness: graph.CutPartial}
			energy.Cut = page.Cut
			page.Facts, energy.Facts = nil, nil
		}
		if strings.HasSuffix(string(cut.name), "-owner-gap") {
			if cut.name == "complete-owner-gap" {
				page.Cut.Completeness = graph.CutComplete
			}
			page.Cut.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset-phase-1"}}
			energy.Cut = page.Cut
		}
		for _, row := range cut.facts {
			if row.Subject == "vehicle" {
				page.Facts = append(page.Facts, row.lensFact())
			} else {
				energy.Facts = append(energy.Facts, row.lensFact())
			}
		}
		input.pages[cut.name], input.energyPages[cut.name] = page, energy
	}
	service, _ := startVehicleOutput(t, input)
	input.settled(t)
	input.advance(t, "admitted")
	peer := newVehicleReader(t, service)
	vehicles := peer.discover(t)["EV"]
	if len(vehicles) != 1 {
		t.Fatalf("vehicle entities: %v", vehicles)
	}
	discovered := peer.evUseCases(t, vehicles[0])
	for _, name := range []string{
		"overloadProtectionByEvChargingCurrentCurtailment",
		"optimizationOfSelfConsumptionDuringEvCharging",
		"coordinatedEvCharging",
	} {
		if scenarios, announced := discovered[name]; announced {
			t.Errorf("%s advertises %v with mandatory scenarios missing", name, scenarios)
		}
	}
	discovery := peer.discovery(t)
	kinds := []string{"LoadControl", "TimeSeries", "IncentiveTable"}
	sources := peer.installSettingClient(t, "CEM", kinds)
	clients, servers := map[string]vehicleWireAddress{}, map[string]vehicleWireAddress{}
	for i, kind := range kinds {
		destination := discovery.server(t, vehicles[0], kind)
		clients[kind], servers[kind] = sources[i], destination
		management := vehicleNodeManagement()
		management.Device = sources[i].Device
		peer.sendSetting(t, management, vehicleNodeManagement(), "call", "nodeManagementBindingRequestCall", map[string]any{
			"bindingRequest": map[string]any{"clientAddress": sources[i], "serverAddress": destination, "serverFeatureType": kind},
		}, true)
	}
	management := vehicleNodeManagement()
	management.Device = peer.name
	var announcements []any
	for i, kind := range []string{"TimeSeries", "IncentiveTable"} {
		announcements = append(announcements, map[string]any{
			"actor": "CEM", "address": clients[kind], "useCaseSupport": []any{map[string]any{
				"useCaseName": "coordinatedEvCharging", "useCaseVersion": "1.0.1",
				"useCaseAvailable": true, "scenarioSupport": []int{i + 2},
			}},
		})
	}
	peer.receiver.HandleShipPayloadMessage(peer.settingRequest(t, management, vehicleNodeManagement(), "notify", "nodeManagementUseCaseData",
		map[string]any{"useCaseInformation": announcements}))

	assertDedicatedGuardSession(t, service, servers["LoadControl"], owner, fixture.Writes)
	checkVehicleReads(t, peer, servers, fixture.InitialReads)
	tariffServer := servers["IncentiveTable"]
	before := readVehicleTariffs(t, peer, tariffServer)
	t.Run("refuse nested tariff delete before dispatch", func(t *testing.T) {
		const function = "incentiveTableData"
		filter := json.RawMessage(`[{"cmdControl":{"delete":{}},"incentiveTableDataSelectors":{"tariff":{"tariffId":2,"tierId":3}}}]`)
		request := peer.settingRequest(t, clients["IncentiveTable"], tariffServer, "write", function,
			json.RawMessage(`{"incentiveTable":[]}`), filter)
		results, stop := peer.expectResult(peer.counter)
		defer stop()
		err := peer.receive(request)
		if err == nil {
			checkSettingResult(t, results, "write", function, false)
			t.Fatal("nested tariff selector reached command dispatch")
		}
		if !strings.Contains(err.Error(), "incentive table delete selector") {
			t.Fatalf("nested tariff selector returned %v", err)
		}
		select {
		case call := <-owner.requests:
			t.Fatalf("refused tariff selector invoked owner: %+v", call)
		default:
		}
		if got := readVehicleTariffs(t, peer, tariffServer); !reflect.DeepEqual(got, before) {
			t.Fatalf("refused tariff selector changed readback: got %+v, want %+v", got, before)
		}
	})
	for _, write := range append(curveSiblingWrites(t, fixture.Writes), fixture.Writes...) {
		kind := vehicleFunctionFeature[write.Function]
		peer.sendSetting(t, clients[kind], servers[kind], "write", write.Function, write.Payload, write.Accept, write.Filter)
		select {
		case request := <-owner.requests:
			if !write.Accept || request.Operation != vehicleDefinition("operation."+write.Operation) ||
				request.AssetID != semreg.AssetID("asset-"+write.Resource) || request.BindingID != semreg.NativeBindingID("binding-"+write.Resource) ||
				request.CapabilityInstanceID != semreg.CapabilityInstanceID(write.Resource+"-"+write.Operation) || !reflect.DeepEqual(request.Arguments, write.Arguments) {
				t.Fatalf("request for %s: %+v, expected %+v", write.Function, request, write)
			}
		default:
			if write.Accept {
				t.Fatalf("%s accepted without an owner request", write.Function)
			}
		}
	}
	checkVehicleReads(t, peer, servers, fixture.InitialReads)
	input.advance(t, "tariff-delete-readback")
	want := before
	want.values = before.values[1:] // Tariff 1 is first in the admitted fixture.
	if got := readVehicleTariffs(t, peer, tariffServer); !reflect.DeepEqual(got, want) {
		t.Fatalf("whole-tariff delete readback: got %+v, want %+v", got, want)
	}
	input.advance(t, "owner-readback")
	checkVehicleReads(t, peer, servers, fixture.UpdatedReads)
	for _, cut := range []semreg.Digest{"partial-owner-gap", "complete-owner-gap", "read-only"} {
		input.advance(t, cut)
		checkVehicleReads(t, peer, servers, fixture.UpdatedReads)
		for _, write := range fixture.Writes {
			if !write.Accept {
				continue
			}
			kind := vehicleFunctionFeature[write.Function]
			peer.sendSetting(t, clients[kind], servers[kind], "write", write.Function, write.Payload, false, write.Filter)
		}
	}
	select {
	case request := <-owner.requests:
		t.Fatalf("absent capability invoked %+v", request)
	default:
	}
	{
		readOnly := newVehicleCutInput()
		readOnly.pages["admitted"] = input.pages["admitted"]
		readOnly.energyPages["admitted"] = input.energyPages["admitted"]
		readOnly.snapshots = map[semreg.Digest][]semreg.Snapshot{"admitted": snapshots}
		service, _ := startVehicleOutput(t, readOnly)
		readOnly.settled(t)
		readOnly.advance(t, "admitted")
		peer := newVehicleReader(t, service)
		vehicles := peer.discover(t)["EV"]
		if len(vehicles) != 1 {
			t.Fatalf("read-only session vehicle entities: %v", vehicles)
		}
		discovery := peer.discovery(t)
		for _, kind := range kinds {
			servers[kind] = discovery.server(t, vehicles[0], kind)
		}
		checkVehicleReads(t, peer, servers, fixture.InitialReads)
		checkVehicleReads(t, peer, servers, []vehicleTestRead{
			{Function: "loadControlLimitListData", Path: "loadControlLimitData.0.isLimitChangeable", Value: false},
			{Function: "timeSeriesDescriptionListData", Path: "timeSeriesDescriptionData.1.timeSeriesWriteable", Value: false},
			{Function: "incentiveTableDescriptionData", Path: "incentiveTableDescription.0.tariffDescription.tariffWriteable", Value: false},
		})
	}
}

func curveSiblingWrites(t *testing.T, writes []vehicleTestWrite) []vehicleTestWrite {
	t.Helper()
	index := slices.IndexFunc(writes, func(write vehicleTestWrite) bool {
		return write.Operation == "change_vehicle_power_curve" && write.Accept
	})
	if index < 0 {
		t.Fatal("fixture is missing the accepted single-slot curve write")
	}
	const (
		changed = `{"timeSeriesSlotId":1,"duration":"PT600S","maxValue":{"number":39,"scale":2}}`
		prior   = `{"timeSeriesSlotId":1,"duration":"PT600S","maxValue":{"number":31,"scale":2}}`
		sibling = `{"timeSeriesSlotId":6,"duration":"PT600S","maxValue":{"number":33,"scale":2}}`
	)
	var cases []vehicleTestWrite
	for _, test := range []struct {
		slots  string
		accept bool
	}{
		{changed + "," + sibling, true},
		{changed + `,{"timeSeriesSlotId":6,"duration":"PT600S","maxValue":{"number":34,"scale":2}}`, false},
		{changed + "," + prior, false},
		{prior + "," + sibling, false},
		{changed + `,{"timeSeriesSlotId":7,"duration":"PT600S","maxValue":{"number":33,"scale":2}}`, false},
	} {
		write := writes[index]
		write.Payload = json.RawMessage(`{"timeSeriesData":[{"timeSeriesId":2,"timePeriod":{"startTime":"PT0S","endTime":"PT600S"},"timeSeriesSlot":[` + test.slots + `]}]}`)
		write.Filter = json.RawMessage(`[{"cmdControl":{"partial":{}}}]`)
		write.Accept = test.accept
		if !test.accept {
			write.Arguments = nil
		}
		cases = append(cases, write)
	}
	return cases
}

type vehicleTariffReadback struct {
	descriptions json.RawMessage
	values       []json.RawMessage
}

func readVehicleTariffs(t *testing.T, peer *vehicleReader, server vehicleWireAddress) vehicleTariffReadback {
	t.Helper()
	var result vehicleTariffReadback
	var data struct {
		Tables []json.RawMessage `json:"incentiveTable"`
	}
	peer.read(t, server, "incentiveTableDescriptionData", &result.descriptions)
	peer.read(t, server, "incentiveTableData", &data)
	result.values = data.Tables
	return result
}

var vehicleFunctionFeature = map[string]string{
	"loadControlLimitListData":      "LoadControl",
	"timeSeriesListData":            "TimeSeries",
	"timeSeriesDescriptionListData": "TimeSeries",
	"incentiveTableDescriptionData": "IncentiveTable",
	"incentiveTableData":            "IncentiveTable",
}

func vehicleDefinition(id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"},
		ID: semreg.DefinitionID("evse." + id), Version: "1.0.0"}
}

func checkVehicleReads(t *testing.T, peer *vehicleReader, servers map[string]vehicleWireAddress, reads []vehicleTestRead) {
	t.Helper()
	replies := map[string]map[string]any{}
	for _, read := range reads {
		reply := replies[read.Function]
		if reply == nil {
			peer.read(t, servers[vehicleFunctionFeature[read.Function]], read.Function, &reply)
			replies[read.Function] = reply
		}
		var got any = reply
		for _, part := range strings.Split(read.Path, ".") {
			switch item := got.(type) {
			case map[string]any:
				got = item[part]
			case []any:
				i, err := strconv.Atoi(part)
				if err != nil || i < 0 || i >= len(item) {
					t.Fatalf("%s path %s: missing index %s", read.Function, read.Path, part)
				}
				got = item[i]
			default:
				t.Fatalf("%s path %s: missing %s", read.Function, read.Path, part)
			}
		}
		if !reflect.DeepEqual(got, read.Value) {
			t.Fatalf("%s path %s: got %+v, want %+v", read.Function, read.Path, got, read.Value)
		}
	}
}

func assertDedicatedGuardSession(t *testing.T, service *eebusservicebridge.Service, server vehicleWireAddress, owner *vehicleOwnerRecorder, writes []vehicleTestWrite) {
	t.Helper()
	allocated := slices.IndexFunc(writes, func(write vehicleTestWrite) bool {
		return write.Accept && write.Operation == "set_allocated_current_phase"
	})
	if allocated < 0 {
		t.Fatal("addressed allocated-current fixture is missing")
	}
	guard := newVehicleReaderAt(t, service, "synthetic-guard")
	source := guard.installSettingClient(t, "CEM", []string{"LoadControl"})[0]
	write := writes[allocated]
	guard.sendSetting(t, source, server, "write", write.Function, write.Payload, false, write.Filter)
	management := vehicleNodeManagement()
	management.Device = source.Device
	announcement := guard.settingRequest(t, management, vehicleNodeManagement(), "notify", "nodeManagementUseCaseData", map[string]any{
		"useCaseInformation": []any{map[string]any{
			"actor": "EnergyGuard", "address": vehicleWireAddress{Entity: source.Entity, Feature: source.Feature}, "useCaseSupport": []any{map[string]any{
				"useCaseName": "overloadProtectionByEvChargingCurrentCurtailment", "useCaseVersion": "1.0.1",
				"useCaseAvailable": true, "scenarioSupport": []uint{1},
			}},
		}},
	})
	if err := guard.receive(announcement); err != nil {
		t.Fatalf("guard use-case advertisement: %v", err)
	}
	discovered, err := json.Marshal(reflect.ValueOf(guard.remote).MethodByName("UseCases").Call(nil)[0].Interface())
	if err != nil || !strings.Contains(string(discovered), "EnergyGuard") {
		t.Fatalf("guard use-case advertisement was not stored: %s (%v)", discovered, err)
	}
	guard.sendSetting(t, management, vehicleNodeManagement(), "call", "nodeManagementBindingRequestCall", map[string]any{
		"bindingRequest": map[string]any{"clientAddress": source, "serverAddress": server, "serverFeatureType": "LoadControl"},
	}, true)
	guard.sendSetting(t, source, server, "write", write.Function, write.Payload, true, write.Filter)
	select {
	case request := <-owner.requests:
		if request.Operation != vehicleDefinition("operation."+write.Operation) ||
			request.CapabilityInstanceID != semreg.CapabilityInstanceID(write.Resource+"-"+write.Operation) ||
			!reflect.DeepEqual(request.Arguments, write.Arguments) {
			t.Fatalf("Energy Guard routed the wrong operation or target: %+v", request)
		}
	default:
		t.Fatal("the independently bound Energy Guard did not reach the owner")
	}
	guard.sendSetting(t, management, vehicleNodeManagement(), "call", "nodeManagementBindingDeleteCall", map[string]any{
		"bindingDelete": map[string]any{"clientAddress": source, "serverAddress": server},
	}, true)
}

func vehicleOwnerSnapshots() ([]semreg.Snapshot, []semreg.Snapshot) {
	var snapshots, readOnly []semreg.Snapshot
	for resource, capabilities := range map[string][]string{
		"vehicle": {"read.vehicle_power_curve", "read.vehicle_charging_demand", "read.vehicle_charging_plan",
			"read.vehicle_tariff_description", "read.vehicle_incentives",
			"change_vehicle_power_curve", "change_vehicle_incentives", "change_vehicle_tariff_description"},
		"phase-1": {"set_allocated_current_phase", "set_recommended_current_phase"},
		"phase-2": {"set_allocated_current_phase"},
	} {
		id := semreg.ResourceID(resource)
		service := semreg.ServiceInstanceID("service-" + resource)
		asset := semreg.AssetID("asset-" + resource)
		kind := semreg.DefinitionID("resource.phase")
		if resource == "vehicle" {
			kind = "resource.vehicle"
		}
		snapshot := semreg.Snapshot{AssetID: asset, Resources: []semreg.Resource{{ResourceID: id, State: semreg.ResourceCurrent, Kind: kind}},
			Services: []semreg.ServiceInstance{{InstanceID: service, Resource: &id, Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable}}}
		onlyReads := snapshot
		for _, capability := range capabilities {
			instance := semreg.CapabilityInstance{
				AssetID: asset, ServiceInstance: service, BindingID: semreg.NativeBindingID("binding-" + resource),
				InstanceID: semreg.CapabilityInstanceID(resource + "-" + capability),
				Definition: vehicleDefinition("capability." + capability), Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			}
			snapshot.Capabilities = append(snapshot.Capabilities, instance)
			if strings.HasPrefix(capability, "read.") {
				onlyReads.Capabilities = append(onlyReads.Capabilities, instance)
			}
		}
		snapshots, readOnly = append(snapshots, snapshot), append(readOnly, onlyReads)
	}
	return snapshots, readOnly
}

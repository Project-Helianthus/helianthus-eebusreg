package base

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestOutputSettingRejectsQueuedWriteAfterCutRevocation(t *testing.T) {
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	ref := semreg.DefinitionRef{Pack: pack, ID: "thermal.room.operation_set_temperature", Version: "1.0.0"}
	arg := semreg.TypedField{ID: "thermal.room.setpoint_temperature_setpoint", Value: quantityValue("294", 0, "unit.kelvin")}
	snapshot := settingSnapshot("room", "11", "12", "13", "14", pack)
	assets := map[string]string{"room": string(snapshot.AssetID)}
	port := &blockingSettingPort{entered: make(chan struct{}, 2), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(port.release) })
	t.Cleanup(release)
	session := newOutputSession(port)
	session.retain(semdriver.SemanticCut{Snapshots: []semreg.Snapshot{snapshot}}, assets)
	_, setting := session.settingFor("room")
	if setting == nil {
		t.Fatal("missing admitted setting")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type reply struct {
		outcome operations.Outcome
		err     error
	}
	invoke := func(ctx context.Context, done chan<- reply) {
		outcome, err := setting.Write(ctx, ref, []semreg.TypedField{arg}, operations.Budget{Timeout: time.Minute}, "HVACController", "CRHT-sc1")
		done <- reply{outcome, err}
	}
	first, second := make(chan reply, 1), make(chan reply, 1)
	go invoke(ctx, first)
	select {
	case <-port.entered:
	case <-ctx.Done():
		t.Fatal("first write did not enter the owner")
	}
	waiting := make(chan struct{})
	go invoke(settingWaitContext{Context: ctx, onDone: sync.OnceFunc(func() { close(waiting) })}, second)
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("second write did not wait for the owner flight")
	}

	cut := semdriver.SemanticCut{Snapshots: []semreg.Snapshot{snapshot}}
	cut.Ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: snapshot.AssetID, Reason: graph.NotIncludedSourceUnavailable}}
	session.retain(cut, assets)
	release()
	firstReply, secondReply := <-first, <-second
	if firstReply.err != nil || firstReply.outcome.Reply != operations.ReplyACK || !firstReply.outcome.Sent {
		t.Errorf("first write %+v", firstReply)
	}
	if secondReply.err != nil || secondReply.outcome.Reply != operations.ReplyNACK || secondReply.outcome.Delivery != operation.DeliveryNotSent ||
		secondReply.outcome.Sent || secondReply.outcome.Reason != "setting target" {
		t.Errorf("revoked queued write %+v", secondReply)
	}
	if len(port.entered) != 0 {
		t.Error("revoked queued write reached the owner")
	}
}

type blockingSettingPort struct {
	semdriver.ScopedOperations
	entered chan struct{}
	release chan struct{}
}

func (p *blockingSettingPort) Invoke(ctx context.Context, _ semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.entered <- struct{}{}
	select {
	case <-p.release:
		return semdriver.OperationResult{Status: "protocol_ack", Delivery: operation.DeliverySent}, nil
	case <-ctx.Done():
		return semdriver.OperationResult{}, ctx.Err()
	}
}

// The shorter context deadline keeps the relay on this context. It reads Done
// when the second caller reaches the in-flight wait.
type settingWaitContext struct {
	context.Context
	onDone func()
}

func (ctx settingWaitContext) Done() <-chan struct{} {
	ctx.onDone()
	return ctx.Context.Done()
}

type settingPort struct {
	semdriver.ScopedOperations
	requests []semdriver.OperationRequest
}

func (p *settingPort) Invoke(_ context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.requests = append(p.requests, request)
	return semdriver.OperationResult{Status: "protocol_ack", Delivery: operation.DeliverySent}, nil
}

func TestOutputSettingFollowsScopedCut(t *testing.T) {
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	ref := semreg.DefinitionRef{Pack: pack, ID: "thermal.room.operation_set_temperature", Version: "1.0.0"}
	arg := semreg.TypedField{ID: "thermal.room.setpoint_temperature_setpoint", Value: quantityValue("294", 0, "unit.kelvin")}
	port := &settingPort{}
	session := newOutputSession(port)
	east := settingSnapshot("east", "11", "12", "13", "14", pack)
	west := settingSnapshot("west", "21", "22", "23", "24", pack)
	assets := map[string]string{"east": string(east.AssetID), "west": string(west.AssetID)}
	decoy := settingSnapshot("decoy", "31", "32", "33", "34", pack)
	decoy.Services[0].AssetID = east.AssetID
	decoy.Capabilities[0].AssetID = east.AssetID
	east.Resources = append(decoy.Resources, east.Resources...)
	east.Services = append(decoy.Services, east.Services...)
	east.Capabilities = append(decoy.Capabilities, east.Capabilities...)
	cut := semdriver.SemanticCut{Snapshots: []semreg.Snapshot{west, east}}
	session.retain(cut, assets)
	_, settingEast := session.settingFor("east")
	_, settingWest := session.settingFor("west")
	if settingEast == nil || settingWest == nil {
		t.Fatal("missing cut settings")
	}
	invoke := func(write settingWrite) operations.Outcome {
		t.Helper()
		result, err := write(context.Background(), ref, []semreg.TypedField{arg}, operations.Budget{Timeout: time.Second}, "HVACController", "CRHT-sc1")
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, write := range []settingWrite{settingEast.Write, settingWest.Write} {
		if result := invoke(write); result.Reply != operations.ReplyACK || !result.Sent {
			t.Fatalf("admitted write %+v", result)
		}
	}
	for index, snapshot := range []semreg.Snapshot{east, west} {
		capability := snapshot.Capabilities[len(snapshot.Capabilities)-1]
		want := semdriver.OperationRequest{
			AssetID: snapshot.AssetID, BindingID: capability.BindingID, CapabilityInstanceID: capability.InstanceID,
			ExpectedSemanticRevision: snapshot.Revisions.Semantic, ExpectedCapabilityRevision: snapshot.Revisions.Capabilities,
			ExpectedCapabilityInstanceRevision: capability.Revision, ExpectedSourceEpochID: capability.SourceEpochID,
			ExpectedDriverGeneration: capability.DriverGeneration, Operation: ref, Arguments: []semreg.TypedField{arg},
			Preconditions: []operation.Precondition{}, Timeout: time.Second,
		}
		if !reflect.DeepEqual(port.requests[index], want) {
			t.Errorf("request %+v, want %+v", port.requests[index], want)
		}
	}

	cut.Ref.NotIncluded = []graph.NotIncludedAsset{{AssetID: east.AssetID, Reason: graph.NotIncludedSourceUnavailable}}
	session.retain(cut, assets)
	if _, write := session.settingFor("east"); write != nil {
		t.Fatal("omitted resource still has a setting")
	}
	for _, write := range []settingWrite{settingEast.Write, settingWest.Write} {
		if result := invoke(write); result.Reply != operations.ReplyNACK || result.Delivery != operation.DeliveryNotSent {
			t.Fatalf("superseded write %+v", result)
		}
	}
	if len(port.requests) != 2 {
		t.Fatalf("sent %d requests including stale targets", len(port.requests))
	}

	retired := west
	retired.Resources = append([]semreg.Resource(nil), west.Resources...)
	retired.Resources[0].State = semreg.ResourceWithdrawn
	for _, cuts := range [][]semreg.Snapshot{{retired}, {west, west}, {east}} {
		session.retain(semdriver.SemanticCut{Snapshots: cuts}, assets)
		if _, write := session.settingFor("west"); write != nil {
			t.Fatal("unadmitted snapshot selected for west")
		}
	}
}

func settingSnapshot(id, semanticRev, capabilitiesRev, instanceRev, generation string, pack semreg.PackRef) semreg.Snapshot {
	resource := semreg.ResourceID(id)
	asset := semreg.AssetID("asset:" + id)
	service := semreg.ServiceInstanceID("service:" + id)
	return semreg.Snapshot{
		AssetID:   asset,
		Revisions: semreg.RevisionVector{Semantic: semreg.Uint64(semanticRev), Capabilities: semreg.Uint64(capabilitiesRev)},
		Resources: []semreg.Resource{{ResourceID: resource, Kind: "resource.room", State: semreg.ResourceCurrent}},
		Services: []semreg.ServiceInstance{{
			InstanceID: service, AssetID: asset, Resource: &resource, Qualification: semreg.QualificationQualified,
			Availability: semreg.AvailabilityAvailable,
		}},
		Capabilities: []semreg.CapabilityInstance{{
			AssetID: asset, InstanceID: semreg.CapabilityInstanceID("cap:" + id), ServiceInstance: service,
			BindingID: semreg.NativeBindingID("binding:" + id), SourceEpochID: semreg.SourceEpochID("epoch:" + id),
			DriverGeneration: semreg.Uint64(generation), Revision: semreg.Uint64(instanceRev),
			Definition:    semreg.DefinitionRef{Pack: pack, ID: "thermal.room.capability_set_temperature", Version: "1.0.0"},
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		}},
	}
}

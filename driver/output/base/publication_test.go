package base

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestCutWritesOnlyChangedFunctionsInEachPack(t *testing.T) {
	for _, tc := range []struct {
		family, parent, element, unit string
		start, changed                string
		exponent                      int32
		want                          float64
	}{
		{"inverter", "plant", "pv.ac.frequency", "unit.hertz", "49", "51", 0, 51},
		{"battery", "inverter", "storage.pack.voltage", "unit.volt", "54", "53", 0, 53},
		{"pv string", "inverter", "pv.string.voltage", "unit.volt", "46", "47", 0, 47},
		{"grid", "", "infrastructure.ac.frequency", "unit.hertz", "49", "51", 0, 51},
		{"charger", "", "evse.ac.frequency", "unit.hertz", "49", "51", 0, 51},
		{"ev", "charger", "evse.vehicle.state_of_charge", "unit.ratio", "51", "52", -2, 52},
		{"outdoor temperature", "", "thermal.measurement.outdoor_air_temperature", "unit.kelvin", "29315", "29415", -2, 21},
	} {
		t.Run(tc.family, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			resource := publicationResult(tc.family, "target", tc.parent)
			resource.Facts = []eebusruntime.LensFact{{
				Element: tc.element, Unit: tc.unit,
				Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: tc.start, Exponent: tc.exponent},
				Quality: eebusruntime.LensQuality{Assertion: "observed"},
			}}
			cut := []eebusruntime.LensResult{
				publicationResult("pv storage hybrid", "plant", ""),
				publicationResult("inverter", "inverter", "plant"),
				publicationResult("charger", "charger", ""),
				resource,
			}
			if tc.family == "pv string" {
				for _, item := range []struct{ element, unit string }{
					{"pv.string.power", "unit.watt"}, {"pv.string.current", "unit.ampere"},
				} {
					resource.Facts = append(resource.Facts, eebusruntime.LensFact{
						Element: item.element, Unit: item.unit, Value: eebusruntime.LensValue{Kind: "quantity", Coefficient: "2"},
						Quality: eebusruntime.LensQuality{Assertion: "observed"},
					})
				}
				cut[len(cut)-1] = resource
			}
			binding.ApplyCut(cut)
			entity := publicationEntity(t, device, binding.EntityAddress(resource.ResourceID))
			wire := subscribePublication(t, device, entity.Features()...)
			binding.ApplyCut(cut)
			wire.requireFunctions(t)
			resource.Facts[0].Value.Coefficient = tc.changed
			binding.ApplyCut(cut)
			wire.requireFunctions(t, model.FunctionTypeMeasurementListData)
			requirePublishedValue(t, wire.commands[0].MeasurementListData, tc.want)
		})
	}
}

func publicationResult(family, id, parent string) eebusruntime.LensResult {
	return eebusruntime.LensResult{
		Family: family, ResourceID: id, ParentResourceID: parent, ContainsCited: parent != "",
		LensAdmitted: true, RuntimeEnabled: true,
	}
}

func TestOutputFeedPublishesChangedValuesAcrossCommitsAndResync(t *testing.T) {
	start := cutRef("initial", graph.CutComplete)
	changed := cutRef("changed", graph.CutComplete)
	unrelated := cutRef("other-asset", graph.CutComplete)
	reversed := cutRef("reversed", graph.CutComplete)
	resync := cutRef("resync", graph.CutComplete)
	script := &publicationFeed{feedScript: newFeedScript(start), entered: make(chan struct{}), next: make(chan semdriver.Changes)}
	setPublicationPage(script, start, "49", "51")
	setPublicationPage(script, changed, "51", "51")
	setPublicationPage(script, unrelated, "51", "53")
	setPublicationPage(script, reversed, "49", "53")
	setPublicationPage(script, resync, "52", "53")

	node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
	binding := newFeedBinding(t, t.TempDir(), node)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- New(binding, true, nil).StartOutput(ctx, script, nil) }()
	defer func() {
		cancel()
		<-done
	}()
	wait := func() {
		t.Helper()
		select {
		case <-script.entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait()
	entity := publicationEntity(t, device, binding.EntityAddress("inverter"))
	server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	requirePublicationData(t, server, 49)
	wire := subscribePublication(t, device, server)

	for _, step := range []struct {
		ref   graph.CutRef
		value float64
		write bool
		sync  bool
	}{{changed, 51, true, false}, {unrelated, 51, false, false}, {reversed, 49, true, false}, {resync, 52, true, true}, {resync, 52, false, true}} {
		t.Run(string(step.ref.CutID), func(t *testing.T) {
			wire.commands = nil
			cut := semdriver.SemanticCut{Ref: step.ref}
			changes := semdriver.Changes{Commits: []semdriver.SemanticCut{cut}}
			if step.sync {
				script.mu.Lock()
				script.current = cut
				script.mu.Unlock()
				changes = semdriver.Changes{Resync: true}
			}
			select {
			case script.next <- changes:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			wait()
			requirePublicationData(t, server, step.value)
			if step.write {
				wire.requireFunctions(t, model.FunctionTypeMeasurementListData)
				requirePublishedValue(t, wire.commands[0].MeasurementListData, step.value)
			} else {
				wire.requireFunctions(t)
			}
		})
	}
}

type publicationFeed struct {
	*feedScript
	entered chan struct{}
	next    chan semdriver.Changes
}

func (feed *publicationFeed) Resume(ctx context.Context, _ semdriver.Cursor, filter semdriver.Filter) (semdriver.Changes, error) {
	if !reflect.DeepEqual(filter, semdriver.Filter{}) {
		return semdriver.Changes{}, fmt.Errorf("output resume filter is not empty: %+v", filter)
	}
	select {
	case feed.entered <- struct{}{}:
	case <-ctx.Done():
		return semdriver.Changes{}, ctx.Err()
	}
	select {
	case next := <-feed.next:
		return next, nil
	case <-ctx.Done():
		return semdriver.Changes{}, ctx.Err()
	}
}

func setPublicationPage(script *publicationFeed, ref graph.CutRef, hz, otherHz string) {
	page := graph.LensResult{Cut: ref,
		Resources: []graph.LensResource{
			lensResource("inverter", "resource.inverter", "asset-inverter"),
			lensResource("other", "resource.inverter", "asset-other"),
		},
	}
	for _, input := range []struct{ id, hz string }{{"inverter", hz}, {"other", otherHz}} {
		fact := powerFact(input.id, "", input.hz, "1.0.0")
		fact.Definition = semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.pv", Version: "1.0.0"}, ID: "pv.ac.frequency", Version: "1.0.0"}
		fact.Key = semreg.FactKey{PackID: "helianthus.pack.pv", PackVersion: "1.0.0", FactID: "pv.ac.frequency",
			Dimensions: []semreg.Dimension{{ID: "pv.dimension.inverter", Value: textValue(input.id)}}}
		fact.Candidates[0].Value = quantityPointer(input.hz, 0, "unit.hertz")
		page.Facts = append(page.Facts, fact)
	}
	script.setLens(ref, lensHierarchy, page)
	script.setLens(ref, lensComposition, page)
	script.setLens(ref, lensEnergy, page)
}

func publicationEntity(t *testing.T, device spineapi.DeviceLocalInterface, address string) spineapi.EntityLocalInterface {
	t.Helper()
	if len(address) == 1 {
		id := model.AddressEntityType(address[0]-'a') + 2
		for _, entity := range device.Entities() {
			path := entity.Address().Entity
			if len(path) != 0 && path[len(path)-1] == id {
				return entity
			}
		}
	}
	t.Fatalf("no local entity for address %q", address)
	return nil
}

type publicationWire struct {
	spineapi.SenderInterface
	commands []model.CmdType
}

func (wire *publicationWire) Notify(_, _ *model.FeatureAddressType, command model.CmdType) (*model.MsgCounterType, error) {
	if command.DeviceDiagnosisHeartbeatData == nil {
		wire.commands = append(wire.commands, command)
	}
	return nil, nil
}

func subscribePublication(t *testing.T, device spineapi.DeviceLocalInterface, servers ...spineapi.FeatureLocalInterface) *publicationWire {
	t.Helper()
	wire := &publicationWire{}
	remote := spine.NewDeviceRemote(device, "synthetic-publication-subscriber", wire)
	entity := spine.NewEntityRemote(remote, model.EntityTypeTypeCEM, []model.AddressEntityType{1})
	remote.AddEntity(entity)
	manager := device.SubscriptionManager()
	for _, server := range servers {
		if server.Role() != model.RoleTypeServer {
			continue
		}
		kind := server.Type()
		client := spine.NewFeatureRemote(entity.NextFeatureId(), entity, kind, model.RoleTypeClient)
		entity.AddFeature(client)
		if err := manager.AddSubscription(remote, model.SubscriptionManagementRequestCallType{
			ClientAddress: client.Address(), ServerAddress: server.Address(), ServerFeatureType: &kind,
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { manager.RemoveSubscriptionsForDevice(remote) })
	return wire
}

func (wire *publicationWire) requireFunctions(t *testing.T, want ...model.FunctionType) {
	t.Helper()
	got := make([]model.FunctionType, 0, len(wire.commands))
	for _, command := range wire.commands {
		if command.Function == nil {
			t.Fatal("notification has no function")
		}
		got = append(got, *command.Function)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("notified functions %v, want %v", got, want)
	}
}

func requirePublicationData(t *testing.T, server spineapi.FeatureLocalInterface, value float64) {
	t.Helper()
	values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
	descriptions, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementDescriptionListDataType](server, model.FunctionTypeMeasurementDescriptionListData)
	if descriptions == nil || len(descriptions.MeasurementDescriptionData) != 1 || values == nil || len(values.MeasurementData) != 1 {
		t.Fatalf("incomplete publication: descriptions %v, values %v", descriptions, values)
	}
	requirePublishedValue(t, values, value)
	if descriptions.MeasurementDescriptionData[0].MeasurementId == nil || values.MeasurementData[0].MeasurementId == nil ||
		*descriptions.MeasurementDescriptionData[0].MeasurementId != *values.MeasurementData[0].MeasurementId {
		t.Fatal("value and description refer to different measurements")
	}
}

func requirePublishedValue(t *testing.T, list *model.MeasurementListDataType, want float64) {
	t.Helper()
	if list == nil || !slices.ContainsFunc(list.MeasurementData, func(row model.MeasurementDataType) bool {
		return row.Value != nil && row.Value.GetValue() == want
	}) {
		t.Fatalf("published values %v, want %g", list, want)
	}
}

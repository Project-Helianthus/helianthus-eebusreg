package inbound

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// TestPhaseIdentity varies every field of the key the publisher hands to the
// host. Dropping or fixing installation, instance, driver kind or resource kind
// in nodeKey fails the field comparisons. Dropping device, entity address or
// phase name from the slot makes two fixtures that differ only in that field
// share one key. Dropping the parent leaves a component without its owner.
// Reversing entity order catches an arrival counter in the key.
func TestPhaseIdentity(t *testing.T) {
	first := phaseRemote("device.alpha", []Entity{phaseEntity(4, "a", "b"), phaseEntity(5, "a")})
	second := phaseRemote("device.beta", []Entity{phaseEntity(4, "a")})
	result, session := publish(t, electricalScope("instance.phase"), first, second)
	keys := phaseKeys(t, result, session)
	alphaA := phaseSlot("device.alpha", "4", "a")
	alphaB := phaseSlot("device.alpha", "4", "b")
	alphaOther := phaseSlot("device.alpha", "5", "a")
	betaA := phaseSlot("device.beta", "4", "a")
	if len(keys) != 4 {
		t.Fatalf("phase keys = %+v", keys)
	}
	ids := map[semreg.ResourceID]struct{}{}
	for _, slot := range []string{alphaA, alphaB, alphaOther, betaA} {
		key, ok := keys[slot]
		if !ok {
			t.Fatalf("no phase %s in %+v", slot, keys)
		}
		if key.Installation != "installation.synthetic" || key.Instance != "instance.phase" || key.Driver != driverKind ||
			key.Kind != "resource.phase" || key.Anchor.Parent == "" || key.Anchor.Scheme != "" || key.Anchor.Key != "" {
			t.Fatalf("key = %+v", key)
		}
		ids[session.allocated[key]] = struct{}{}
	}
	if len(ids) != 4 {
		t.Fatalf("phase identity collided: %+v", ids)
	}
	if keys[alphaA].Anchor.Parent != keys[alphaB].Anchor.Parent || keys[alphaA].Anchor.Parent == keys[alphaOther].Anchor.Parent ||
		keys[alphaA].Anchor.Parent == keys[betaA].Anchor.Parent {
		t.Fatalf("phase parents = %+v", keys)
	}

	_, other := publish(t, Scope{Installation: "installation.other", Instance: "instance.other", Bridge: "bridge.heating"}, first)
	for key := range other.allocated {
		if key.Installation != "installation.other" || key.Instance != "instance.other" || key.Driver != driverKind {
			t.Fatalf("scope is not part of the key: %+v", key)
		}
	}

	reversedRemote := phaseRemote("device.alpha", []Entity{phaseEntity(5, "a"), phaseEntity(4, "a", "b")})
	reversed, _ := publish(t, electricalScope("instance.phase"), second, reversedRemote)
	forward, backward := sortedKeyText(result), sortedKeyText(reversed)
	if strings.Join(forward, "|") != strings.Join(backward, "|") {
		t.Fatalf("discovery order changed identities\n%v\n%v", forward, backward)
	}
}

func TestEveryPublishedResourceIdentityIsAllocatedByTheHost(t *testing.T) {
	remote := phaseRemote("device.alpha", []Entity{phaseEntity(4, "a", "b"), phaseEntity(5, "a")})
	remote.Manufacturer, remote.Serial = "Synthetic Maker", "SYNTHETIC-1"
	result, session := publish(t, electricalScope("instance.phase"), remote)
	allocated := map[string]struct{}{}
	for _, id := range session.allocated {
		allocated[string(id)] = struct{}{}
	}
	for _, node := range result.Nodes {
		if session.allocated[node.Key] != node.ID {
			t.Fatalf("node %+v is not what the host allocated for its key", node)
		}
	}
	found := publishedResourceIDs(t, session, result)
	if len(found) < len(result.Nodes) || len(result.Nodes) == 0 {
		t.Fatalf("published identities = %v", found)
	}
	for _, id := range found {
		if _, ok := allocated[id]; !ok {
			t.Fatalf("published identity %s was not allocated", id)
		}
	}
	if len(session.serials) != 1 {
		t.Fatalf("claims = %+v", session.serials)
	}
	if _, ok := allocated[string(session.serials[0].Member.ID)]; !ok {
		t.Fatalf("claim member = %+v", session.serials[0].Member)
	}
}

func TestIdentitiesSurviveARestartAndAReconnect(t *testing.T) {
	remote := phaseRemote("device.alpha", []Entity{phaseEntity(4, "a", "b")})
	publisher, err := New(electricalScope("instance.phase"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	before, err := publisher.Apply(context.Background(), session, []Remote{remote})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.StopGeneration(context.Background(), session, remote.SKI, remote.Generation); err != nil {
		t.Fatal(err)
	}
	again := remote
	again.Generation++
	for i := range again.Entities {
		for j := range again.Entities[i].Readings {
			again.Entities[i].Readings[j].Generation = again.Generation
		}
	}
	reconnected, err := publisher.Apply(context.Background(), session, []Remote{again})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sortedKeyText(before), sortedKeyText(reconnected)) {
		t.Fatalf("reconnect changed identities\n%v\n%v", sortedKeyText(before), sortedKeyText(reconnected))
	}

	restarted, err := New(electricalScope("instance.phase"))
	if err != nil {
		t.Fatal(err)
	}
	ledger := newHost()
	ledger.allocated = maps.Clone(session.allocated)
	after, err := restarted.Apply(context.Background(), ledger, []Remote{again})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sortedKeyText(before), sortedKeyText(after)) || !maps.Equal(session.allocated, ledger.allocated) {
		t.Fatalf("restart changed identities\n%v\n%v", sortedKeyText(before), sortedKeyText(after))
	}
}

func TestAFailedAllocationPublishesNothing(t *testing.T) {
	remote := phaseRemote("device.alpha", []Entity{phaseEntity(4, "a")})
	remote.Manufacturer, remote.Serial = "Synthetic Maker", "SYNTHETIC-1"
	publisher, err := New(electricalScope("instance.phase"))
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("synthetic ledger refusal")
	for _, kind := range []semreg.DefinitionID{"resource.phase", ""} {
		session := newHost()
		session.refuse = func(key driver.NodeKey) error {
			if kind == "" || key.Kind == kind {
				return refused
			}
			return nil
		}
		result, err := publisher.Apply(context.Background(), session, []Remote{remote})
		requireIdentityFailure(t, err, refused)
		requireNothingPublished(t, session, result)
	}

	portless := newHost()
	result, err := publisher.Apply(context.Background(), struct{ driver.Session }{portless}, []Remote{remote})
	requireIdentityFailure(t, err, nil)
	requireNothingPublished(t, portless, result)

	session := newHost()
	result, err = publisher.Apply(context.Background(), session, []Remote{remote})
	if err != nil || len(result.Nodes) == 0 || len(session.batches) == 0 || len(session.serials) != 1 {
		t.Fatalf("publication after the failures: %v, %d nodes, %d batches", err, len(result.Nodes), len(session.batches))
	}
}

func requireIdentityFailure(t *testing.T, err, cause error) {
	t.Helper()
	var failure interface {
		error
		ResourceIdentityFailed()
	}
	if !errors.As(err, &failure) || !strings.Contains(err.Error(), "resource identity") || (cause != nil && !errors.Is(err, cause)) {
		t.Fatalf("error = %v", err)
	}
}

func requireNothingPublished(t *testing.T, session *host, result Result) {
	t.Helper()
	if len(result.Nodes) != 0 || len(session.batches) != 0 || len(session.samples) != 0 || len(session.serials) != 0 ||
		len(session.matches) != 0 || len(session.links) != 0 || len(session.sources) != 0 || len(session.routes) != 0 {
		t.Fatalf("published despite the failure: %d nodes, %d batches, %d samples, %d claims",
			len(result.Nodes), len(session.batches), len(session.samples), len(session.serials))
	}
}

var resourceIDText = regexp.MustCompile(`"resource\.(?:ledger-)?[0-9a-f]{64}"`)

func publishedResourceIDs(t *testing.T, session *host, result Result) []string {
	t.Helper()
	encoded, err := json.Marshal([]any{session.batches, session.sources, session.samples, session.links, session.serials, session.matches, session.routes, result.Nodes})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]struct{}{}
	for _, quoted := range resourceIDText.FindAllString(string(encoded), -1) {
		found[strings.Trim(quoted, `"`)] = struct{}{}
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func phaseKeys(t *testing.T, result Result, session *host) map[string]driver.NodeKey {
	t.Helper()
	keys := map[string]driver.NodeKey{}
	for _, node := range result.Nodes {
		if string(node.Key.Kind) != "resource.phase" {
			continue
		}
		if session.allocated[node.Key] != node.ID {
			t.Fatalf("node %+v is not what the host allocated for its key", node)
		}
		keys[node.Key.Anchor.Slot] = node.Key
	}
	return keys
}

func phaseRemote(device string, entities []Entity) Remote {
	return Remote{Device: device, SKI: "ski." + device, Ready: true, Generation: 4, Entities: entities}
}

func phaseEntity(address uint64, phases ...string) Entity {
	var readings []Reading
	for _, phase := range phases {
		readings = append(readings, measure("currentPerPhase", "10", "A", phase))
	}
	return Entity{Type: "HeatPumpAppliance", Address: []uint64{address}, Readings: readings}
}

func phaseSlot(device, entity, phase string) string {
	return "device/" + device + "/entity/" + entity + "/phase/" + phase
}

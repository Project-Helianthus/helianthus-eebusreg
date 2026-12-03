package inbound

import (
	"context"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestMixedPeerRetainsHeatingAndGridObservations(t *testing.T) {
	for _, carrier := range []string{"GridConnectionPointOfPremises", "CEM"} {
		t.Run(carrier, func(t *testing.T) { testMixedPeerObservations(t, carrier) })
	}
}

func testMixedPeerObservations(t *testing.T, carrier string) {
	t.Helper()
	heating := heatingRemote()
	grid := heating
	grid.Readings = nil
	factor := measure("powerLimitationFactor", "50", "%", "")
	factor.Feature = "device_configuration/5/key/3"
	if carrier == "CEM" {
		factor.Rank = "relayed"
	}
	grid.Entities = []Entity{{
		Type: carrier, Actor: "GridConnectionPoint", Address: []uint64{21},
		Readings: []Reading{factor},
	}}
	mixed := heating
	mixed.Entities = append(append([]Entity(nil), heating.Entities...), grid.Entities...)
	for _, initial := range []struct {
		name string
		cut  Remote
	}{
		{name: "heating first", cut: heating},
		{name: "grid first", cut: grid},
	} {
		t.Run(initial.name, func(t *testing.T) {
			publisher, err := New(heatingScope("instance.mixed"))
			if err != nil {
				t.Fatal(err)
			}
			session := newHost()
			apply := func(remote Remote) Result {
				t.Helper()
				result, err := publisher.Apply(context.Background(), session, []Remote{remote})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			const dhw = "thermal.measurement.dhw_temperature"
			const curtailment = "infrastructure.limit.pv_curtailment_factor"
			first := apply(initial.cut)
			previous := make(map[string]semreg.ResourceID, len(first.Nodes))
			for _, node := range first.Nodes {
				previous[string(node.Key.Kind)+":"+node.Key.Anchor.Slot] = node.ID
			}
			both := apply(mixed)
			requireFact(t, both, "resource.domestic_hot_water", dhw, "48.5")
			requireFact(t, both, "resource.grid_connection", curtailment, "50")
			for _, node := range both.Nodes {
				if prior, ok := previous[string(node.Key.Kind)+":"+node.Key.Anchor.Slot]; ok && prior != node.ID {
					t.Errorf("resource identity changed: %v → %v", prior, node.ID)
				}
				delete(previous, string(node.Key.Kind)+":"+node.Key.Anchor.Slot)
			}
			if len(previous) != 0 {
				t.Fatalf("mixed observations lost resources: %v", previous)
			}
			producers := map[semreg.DefinitionID]semreg.ResourceID{}
			for _, source := range session.sources {
				id := source.For.Key.FactID
				if id != dhw && id != curtailment {
					continue
				}
				if previous, ok := producers[id]; ok && previous != source.Producer.ID {
					t.Errorf("%s producer changed from %s to %s", id, previous, source.Producer.ID)
				}
				producers[id] = source.Producer.ID
			}
			if producers[dhw] == "" || producers[curtailment] == "" || producers[dhw] == producers[curtailment] {
				t.Fatalf("mixed observations do not retain distinct producers: %v", producers)
			}
			omitted := apply(heating)
			gridFact := requireFact(t, omitted, "resource.grid_connection", curtailment, "50")
			dhwFact := requireFact(t, omitted, "resource.domestic_hot_water", dhw, "48.5")
			if gridFact.Availability != "unavailable" || dhwFact.Availability != "available" {
				t.Errorf("a grid-only omission changed the heating observation: %s, %s", gridFact.Availability, dhwFact.Availability)
			}
		})
	}
}

func TestUnresolvedHeatingIdentityDoesNotOmitRetainedValues(t *testing.T) {
	publisher, err := New(heatingScope("instance.mixed"))
	if err != nil {
		t.Fatal(err)
	}
	session := newHost()
	remote := heatingRemote()
	if _, err := publisher.Apply(context.Background(), session, []Remote{remote}); err != nil {
		t.Fatal(err)
	}
	remote.Device = strings.Repeat("x", maxSlotBytes+1)
	result, err := publisher.Apply(context.Background(), session, []Remote{remote})
	if err != nil {
		t.Fatal(err)
	}
	retained := requireFact(t, result, "resource.domestic_hot_water", "thermal.measurement.dhw_temperature", "48.5")
	if retained.Availability != "available" {
		t.Fatalf("unresolved heating identity changed retained availability to %s", retained.Availability)
	}
}

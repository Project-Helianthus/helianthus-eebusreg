package eebusruntime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParticipationRejectsOpaqueWireSelection(t *testing.T) {
	configuration := participationFixture().Configuration
	encoded, err := json.Marshal(configuration)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	var bindings []map[string]json.RawMessage
	if err := json.Unmarshal(wire["bindings"], &bindings); err != nil {
		t.Fatal(err)
	}
	bindings[0]["selection"] = json.RawMessage(`"` + strings.Repeat("6", 32) + `"`)
	wire["bindings"], err = json.Marshal(bindings)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var actual ParticipationConfigurationV1
	if err := json.Unmarshal(encoded, &actual); err == nil && actual.Validate() == nil {
		t.Fatal("opaque wire selection was admitted")
	}
}

func TestParticipationRejectsLossWithoutTarget(t *testing.T) {
	contribution := participationFixture()
	contribution.Bindings[0].Losses = []ParticipationLossV1{{
		NativePath: "/observations/0", Code: ParticipationLossCodeV1Omitted,
	}}
	if err := contribution.Validate(); err == nil {
		t.Fatal("loss without target was admitted")
	}
}

func TestParticipationSelectionResolvesExactMember(t *testing.T) {
	configuration := participationFixture().Configuration
	pack := configuration.Bindings[0].Selection
	core := ParticipationSelection{
		ResourceID: "resource:fixture:vehicle", ElementID: "resource.vehicle", ElementVersion: "1.0.0",
	}
	for _, test := range []struct {
		name      string
		selection ParticipationSelection
		invalid   bool
	}{
		{name: "pack member", selection: pack},
		{name: "core member", selection: core},
		{name: "unsupported", selection: ParticipationSelection{
			ResourceID: pack.ResourceID, ElementID: "evse.portal.operation.set_allocated_current",
			ElementVersion: pack.ElementVersion, PackID: pack.PackID, PackVersion: pack.PackVersion,
		}, invalid: true},
		{name: "missing pack version", selection: ParticipationSelection{
			ResourceID: pack.ResourceID, ElementID: pack.ElementID,
			ElementVersion: pack.ElementVersion, PackID: pack.PackID,
		}, invalid: true},
		{name: "unknown element version", selection: ParticipationSelection{
			ResourceID: pack.ResourceID, ElementID: pack.ElementID,
			ElementVersion: "9.0.0", PackID: pack.PackID, PackVersion: pack.PackVersion,
		}, invalid: true},
		{name: "native resource path", selection: ParticipationSelection{
			ResourceID: "/native/0", ElementID: core.ElementID, ElementVersion: core.ElementVersion,
		}, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			configuration.Bindings[0].Selection = test.selection
			if err := configuration.Validate(); (err != nil) != test.invalid {
				t.Fatalf("configuration validation = %v, want invalid=%t", err, test.invalid)
			}
		})
	}
}

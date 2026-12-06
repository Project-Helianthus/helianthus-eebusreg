package manifestresult

import (
	"reflect"
	"testing"
)

func TestCompareResultFields(t *testing.T) {
	const caseID = "example-row"
	before, after, empty := "prior", "next=part", ""
	for _, tc := range []struct {
		name     string
		pinned   map[string]string
		observed map[string][]string
		old, new string
		fields   []string
		diffs    []difference
	}{
		{
			name:   "equal fields are sorted on both sides",
			pinned: map[string]string{"z": before, "a": empty}, observed: map[string][]string{"a": {empty}, "z": {before}},
			old: "a=\nz=prior\n", new: "a=\nz=prior\n", fields: []string{"a", "z"}, diffs: []difference{},
		},
		{
			name:   "changed value retains old and new",
			pinned: map[string]string{"changed": before}, observed: map[string][]string{"changed": {after}},
			old: "changed=prior\n", new: "changed=next=part\n", fields: []string{"changed"},
			diffs: []difference{{Case: caseID, Field: "changed", OldPresent: true, Old: &before, New: &after}},
		},
		{
			name:     "added empty value is present",
			observed: map[string][]string{"added": {empty}}, new: "added=\n", fields: []string{"added"},
			diffs: []difference{{Case: caseID, Field: "added", New: &empty}},
		},
		{
			name:   "removed empty value was present",
			pinned: map[string]string{"removed": empty}, old: "removed=\n", fields: []string{"removed"},
			diffs: []difference{{Case: caseID, Field: "removed", OldPresent: true, Old: &empty}},
		},
		{
			name:   "a repeated field retains its extra occurrence",
			pinned: map[string]string{"repeated": before}, observed: map[string][]string{"repeated": {before, after}},
			old: "repeated=prior\n", new: "repeated=prior\nrepeated=next=part\n", fields: []string{"repeated"},
			diffs: []difference{{Case: caseID, Field: "repeated", New: &after}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, new, fields, diffs := compareFields(caseID, tc.pinned, tc.observed)
			if old != tc.old || new != tc.new || !reflect.DeepEqual(fields, tc.fields) || !reflect.DeepEqual(diffs, tc.diffs) {
				t.Errorf("comparison = (%q, %q, %v, %+v), want (%q, %q, %v, %+v)",
					old, new, fields, diffs, tc.old, tc.new, tc.fields, tc.diffs)
			}
		})
	}
}

func TestMarkerObservationKeepsFieldValues(t *testing.T) {
	for _, tc := range []struct{ marker, field, value string }{
		{`field=reading expected=0 observed=-12`, "reading", "-12"},
		{`field=optional expected=nonempty observed=`, "optional", ""},
		{`{"field":"label","expected":"first","observed":"  second=part  "}`, "label", "  second=part  "},
		{`{"field":"slots","expected":[],"observed":[{"id":2}]}`, "slots", `[{"id":2}]`},
	} {
		name, value, err := markerObservation(tc.marker)
		if err != nil || name != tc.field || value != tc.value {
			t.Errorf("marker %q gave field %q, value %q, err %v", tc.marker, name, value, err)
		}
	}
}

// Package manifestresult writes comparison results for manifest witness tests.
package manifestresult

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type resultFile struct {
	Repository        string       `json:"repository"`
	Kind              string       `json:"kind"`
	Case              string       `json:"case"`
	Commit            string       `json:"commit"`
	DestinationCommit string       `json:"tested_destination_commit"`
	DonorCommit       string       `json:"tested_donor_sha"`
	OldStatus         int          `json:"old_status"`
	NewStatus         int          `json:"new_status"`
	OldOutput         string       `json:"old_output"`
	NewOutput         string       `json:"new_output"`
	Differences       []difference `json:"differences"`
	Compared          []string     `json:"compared"`
}

type difference struct {
	Case       string  `json:"case"`
	Field      string  `json:"field"`
	OldPresent bool    `json:"old_present"`
	Old        *string `json:"old"`
	New        *string `json:"new"`
}

// Result collects the observed fields for one witness case, including repeated values.
// A nil Result keeps witness logging enabled and skips result collection.
type Result struct {
	caseID, dir, pins, donor string
	observed                 map[string][]string
}

// New enables collection when result output and pinned fields are configured for caseID.
// It returns nil when the witness is running without a matching result request.
func New(caseID string) *Result {
	dir, pins := os.Getenv("BB05_RESULTS"), os.Getenv("MANIFEST_PINNED_FIELDS")
	if dir == "" || pins == "" || caseID == "" || caseID != os.Getenv("MANIFEST_CASE") {
		return nil
	}
	return &Result{caseID: caseID, dir: dir, pins: pins, donor: os.Getenv("BB05_DONOR_SHA"), observed: map[string][]string{}}
}

// Observe appends a value for field in the order the witness saw it.
func (r *Result) Observe(field, value string) {
	if r != nil {
		r.observed[field] = append(r.observed[field], value)
	}
}

// Logf formats a MANIFEST_FIELD marker for Log.
func (r *Result) Logf(t *testing.T, format string, args ...any) {
	t.Helper()
	r.Log(t, fmt.Sprintf(format, args...))
}

// Log prints a MANIFEST_FIELD marker and captures its observed value when collection is enabled.
func (r *Result) Log(t *testing.T, marker string) {
	t.Helper()
	t.Log(marker)
	if r == nil {
		return
	}
	field, observed, err := markerObservation(strings.TrimPrefix(marker, "MANIFEST_FIELD "))
	if err != nil {
		t.Fatal(err)
	}
	r.Observe(field, observed)
}

func markerObservation(payload string) (string, string, error) {
	if strings.HasPrefix(payload, "{") {
		var marker struct {
			Field    string
			Observed json.RawMessage
		}
		if err := json.Unmarshal([]byte(payload), &marker); err != nil {
			return "", "", err
		}
		if marker.Field != "" && len(marker.Observed) > 0 {
			if marker.Observed[0] != '"' {
				return marker.Field, string(marker.Observed), nil
			}
			var value string
			err := json.Unmarshal(marker.Observed, &value)
			return marker.Field, value, err
		}
	} else if field, rest, ok := strings.Cut(strings.TrimPrefix(payload, "field="), " expected="); ok {
		if _, observed, ok := strings.Cut(rest, " observed="); ok {
			return field, observed, nil
		}
	}
	return "", "", fmt.Errorf("invalid manifest field marker: %q", payload)
}

// Record schedules the result write at test cleanup so the result includes the test's failure status.
func (r *Result) Record(t *testing.T) {
	if r == nil {
		return
	}
	t.Cleanup(func() {
		var pinned map[string]string
		if err := json.Unmarshal([]byte(r.pins), &pinned); err != nil {
			t.Fatalf("decode manifest pins for %s: %v", r.caseID, err)
		}
		if len(pinned) == 0 {
			return
		}
		revision, err := exec.Command("git", "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatalf("read checkout revision: %v", err)
		}
		commit := strings.TrimSpace(string(revision))
		record := resultFile{Repository: "eebusreg", Kind: "row", Case: r.caseID,
			Commit: commit, DestinationCommit: commit, DonorCommit: r.donor}
		if t.Failed() {
			record.NewStatus = 1
		}
		record.OldOutput, record.NewOutput, record.Compared, record.Differences = compareFields(r.caseID, pinned, r.observed)
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(r.dir, "BB05.row."+r.caseID+".json")
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

func compareFields(caseID string, pinned map[string]string, observed map[string][]string) (string, string, []string, []difference) {
	keys := make(map[string]struct{}, len(pinned)+len(observed))
	for field := range pinned {
		keys[field] = struct{}{}
	}
	for field := range observed {
		keys[field] = struct{}{}
	}
	fields := make([]string, 0, len(keys))
	for field := range keys {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	differences := []difference{}
	var oldOutput, newOutput strings.Builder
	for _, field := range fields {
		old, present := pinned[field]
		values := observed[field]
		if present {
			fmt.Fprintf(&oldOutput, "%s=%s\n", field, old)
			if len(values) == 0 {
				differences = append(differences, difference{Case: caseID, Field: field, OldPresent: true, Old: &old})
			}
		}
		for i, value := range values {
			fmt.Fprintf(&newOutput, "%s=%s\n", field, value)
			if !present || i > 0 {
				differences = append(differences, difference{Case: caseID, Field: field, New: &value})
			} else if old != value {
				differences = append(differences, difference{Case: caseID, Field: field, OldPresent: true, Old: &old, New: &value})
			}
		}
	}
	return oldOutput.String(), newOutput.String(), fields, differences
}

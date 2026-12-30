package driver

import (
	"encoding/json"
	"testing"
)

func TestPeerPageViewsUseTheAdmittedRowLens(t *testing.T) {
	document, err := portalFactory(t).PortalContribution(portalEast)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Views []struct {
			ID   string          `json:"id"`
			Slot string          `json:"slot"`
			Lens json.RawMessage `json:"lens"`
		} `json:"views"`
	}
	if err := json.Unmarshal(document, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Views) != len(portalExpected) {
		t.Fatalf("page has %d views, want %d", len(page.Views), len(portalExpected))
	}
	for _, view := range page.Views {
		if view.Slot != "lens" || view.Lens != nil {
			t.Errorf("view %q encodes slot %q and lens %s, want slot %q and the row's lens by omission", view.ID, view.Slot, view.Lens, "lens")
		}
	}
}

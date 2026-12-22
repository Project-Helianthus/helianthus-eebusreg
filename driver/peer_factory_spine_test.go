package driver

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

func (world *consoleWorld) spine(t *testing.T, input map[string]string) spinePage {
	t.Helper()
	reply := world.operator(t, "spine", input)
	page := spinePage{}
	if err := json.Unmarshal(reply.Data, &page); err != nil || reply.Error != nil || reply.StateRevision != 21 {
		t.Fatalf("spine %v = %s: %v", input, reply.body, err)
	}
	return page
}

func (world *consoleWorld) children(t *testing.T, partner, snapshot, parent string) []spinePageNode {
	t.Helper()
	page := world.spine(t, map[string]string{"partner_id": partner, "request": "children", "snapshot_id": snapshot, "parent_node_id": parent})
	nodes := page.Nodes
	for page.NextCursor != "" {
		page = world.spine(t, map[string]string{"partner_id": partner, "request": "continue", "snapshot_id": snapshot, "parent_node_id": parent, "cursor": page.NextCursor})
		nodes = append(nodes, page.Nodes...)
	}
	return nodes
}

func opaqueText(text string) eebusruntime.OpaqueValueV1 {
	return eebusruntime.OpaqueValueV1{Scalar: &eebusruntime.OpaqueScalarV1{String: &text}}
}

func countKinds(nodes []spinePageNode) map[string]int {
	kinds := map[string]int{}
	for _, node := range nodes {
		kinds[node.Kind]++
	}
	return kinds
}

func TestTreeReturnsRootChildrenAndContinuation(t *testing.T) {
	world := newReadWorld(t)
	draft := world.runtime.snapshot
	draft.Opaque = []eebusruntime.OpaqueObservationV1{{Path: "/fixture", Source: "runtime", Value: opaqueText("opaque")}}
	world.runtime.snapshot = validSnapshot(t, draft)
	partner := world.partners(t, "connected")[0].PartnerID
	root := world.spine(t, map[string]string{"partner_id": partner, "request": "root"})
	if root.SnapshotHash != world.runtime.snapshot.Meta.DataHash || root.ParentNodeID != nil || len(root.Nodes) != 1 || root.Nodes[0].Kind != "device" || root.NextCursor != "" {
		t.Fatalf("root = %+v", root)
	}
	world.runtime.snapshotErr = fmt.Errorf("pages after the root must not read the runtime")
	first := world.spine(t, map[string]string{"partner_id": partner, "request": "children", "snapshot_id": root.SnapshotID, "parent_node_id": root.Nodes[0].NodeID})
	if len(first.Nodes) != spinePageSize || first.NextCursor == "" || *first.ParentNodeID != root.Nodes[0].NodeID {
		t.Fatalf("first child page = %+v", first)
	}
	children := world.children(t, partner, root.SnapshotID, root.Nodes[0].NodeID)
	if kinds := countKinds(children); kinds["entity"] != 9 || kinds["opaque"] != 1 || len(children) != 10 {
		t.Fatalf("device children = %v", kinds)
	}
	if !slices.IsSortedFunc(children, func(left, right spinePageNode) int {
		if left.SortKey < right.SortKey {
			return -1
		}
		return 1
	}) {
		t.Fatal("children are not sorted")
	}
	features := world.children(t, partner, root.SnapshotID, children[0].NodeID)
	if kinds := countKinds(features); kinds["feature"] != 2 || len(features) != 2 {
		t.Fatalf("entity children = %v", kinds)
	}
	claims := world.children(t, partner, root.SnapshotID, features[0].NodeID)
	claim := eebusruntime.UseCaseV1{}
	if len(claims) != 1 || claims[0].Kind != "use_case_claim" || json.Unmarshal(claims[0].Payload, &claim) != nil || claim.Name != "fixtureUseCase" {
		t.Fatalf("feature children = %+v", claims)
	}
	if nodes := world.children(t, partner, root.SnapshotID, claims[0].NodeID); len(nodes) != 0 {
		t.Fatalf("claim children = %+v", nodes)
	}
}

func TestTreeContinuationKeepsTheCursorScope(t *testing.T) {
	world := newReadWorld(t)
	draft := world.runtime.snapshot
	for index := range spinePageSize {
		device := draft.Devices[0]
		device.Address = fmt.Sprintf("root-device-%02d", index)
		draft.Devices = append(draft.Devices, device)
	}
	world.runtime.snapshot = validSnapshot(t, draft)
	partner := world.partners(t, "connected")[0].PartnerID
	root := world.spine(t, map[string]string{"partner_id": partner, "request": "root"})
	if len(root.Nodes) != spinePageSize || root.NextCursor == "" {
		t.Fatalf("root = %+v", root)
	}
	refused := func(input map[string]string) {
		t.Helper()
		input["partner_id"] = partner
		if reply := world.operator(t, "spine", input); reply.code() != "snapshot_expired" {
			t.Fatalf("spine %v = %s", input, reply.body)
		}
	}
	device := root.Nodes[0].NodeID
	refused(map[string]string{"request": "continue", "snapshot_id": root.SnapshotID, "parent_node_id": device, "cursor": root.NextCursor})
	children := world.spine(t, map[string]string{"partner_id": partner, "request": "children", "snapshot_id": root.SnapshotID, "parent_node_id": device})
	refused(map[string]string{"request": "continue", "snapshot_id": root.SnapshotID, "cursor": children.NextCursor})
	refused(map[string]string{"request": "children", "snapshot_id": root.SnapshotID, "parent_node_id": "unknown"})
	refused(map[string]string{"request": "children", "snapshot_id": "unknown", "parent_node_id": device})
	last := map[string]string{"partner_id": partner, "request": "continue", "snapshot_id": root.SnapshotID, "cursor": root.NextCursor}
	if page := world.spine(t, last); page.ParentNodeID != nil || len(page.Nodes) != 1 || page.NextCursor != "" {
		t.Fatalf("root continuation = %+v", page)
	}
	refused(last)
	world.clock.advance(spineSnapshotLife)
	refused(map[string]string{"request": "children", "snapshot_id": root.SnapshotID, "parent_node_id": device})
}

func TestTreeRefusesRequestsItCannotScope(t *testing.T) {
	world := newReadWorld(t)
	valid := world.runtime.snapshot
	trusted, connected := world.partners(t, "trusted")[0].PartnerID, world.partners(t, "connected")[0].PartnerID
	for _, input := range []string{
		``, `{"request":"root"}`, `{"partner_id":"x"}`, `{"partner_id":"x","request":"other"}`,
		`{"partner_id":"x","request":"root","cursor":"y"}`, `{"partner_id":"x","request":"children","snapshot_id":"y"}`,
		`{"partner_id":"x","request":"continue","snapshot_id":"y","cursor":""}`, `{"partner_id":"x","request":"root","extra":1}`,
	} {
		if code := world.operator(t, "spine", input).code(); code != "invalid_request" {
			t.Fatalf("spine %s = %q", input, code)
		}
	}
	second := valid.Devices[0]
	second.SKI, second.Address = "5555555555555555555555555555555555555555", "other-device"
	ambiguous := valid.Clone()
	ambiguous.Devices = append(ambiguous.Devices, second)
	ambiguous.Opaque = []eebusruntime.OpaqueObservationV1{{Path: "/fixture", Source: "runtime", Value: opaqueText("opaque")}}
	empty := valid.Clone()
	empty.Devices, empty.Entities, empty.Features, empty.UseCases = nil, nil, nil, nil
	for _, test := range []struct {
		name, partner, code string
		snapshot            eebusruntime.SnapshotV1
		err                 error
	}{
		{"unknown partner", "unknown", "snapshot_expired", valid, nil},
		{"trusted partner without a connection", trusted, "disconnected", valid, nil},
		{"connected partner without a device", connected, "spine_topology_unavailable", validSnapshot(t, empty), nil},
		{"unattributed opaque data", connected, "admin_boundary_unavailable", validSnapshot(t, ambiguous), nil},
		{"invalid snapshot", connected, "admin_boundary_unavailable", eebusruntime.SnapshotV1{}, nil},
		{"unavailable runtime", connected, "admin_boundary_unavailable", valid, fmt.Errorf("unavailable")},
	} {
		t.Run(test.name, func(t *testing.T) {
			world.runtime.snapshot, world.runtime.snapshotErr = test.snapshot, test.err
			if reply := world.operator(t, "spine", map[string]string{"partner_id": test.partner, "request": "root"}); reply.code() != test.code || string(reply.Data) != "null" {
				t.Fatalf("spine = %s; want %s", reply.body, test.code)
			}
		})
	}
	world.runtime.snapshot, world.runtime.snapshotErr = valid, nil
	for range maximumSpineSnapshots {
		world.spine(t, map[string]string{"partner_id": connected, "request": "root"})
	}
	if code := world.operator(t, "spine", map[string]string{"partner_id": connected, "request": "root"}).code(); code != "admin_boundary_unavailable" {
		t.Fatalf("root above the snapshot bound = %q", code)
	}
}

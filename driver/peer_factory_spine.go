package driver

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
)

const (
	spinePageSize         = 8
	maximumSpineSnapshots = 32
	maximumSpineCursors   = 256
	spineSnapshotLife     = 2 * time.Minute
)

var errSpineTopologyUnavailable = errors.New("partner has no raw device inventory")

type spineSnapshot struct {
	id        string
	hash      string
	revision  uint64
	partnerID string
	expiresAt time.Time
	nodes     map[string]spineNode
	children  map[string][]string
	cursors   map[string]spineCursor
}

type spineCursor struct {
	parentID string
	offset   int
}

type spineNode struct {
	id       string
	parentID string
	kind     string
	sortKey  string
	payload  json.RawMessage
}

type spinePage struct {
	SnapshotID   string          `json:"snapshot_id"`
	SnapshotHash string          `json:"snapshot_hash"`
	ParentNodeID *string         `json:"parent_node_id"`
	Nodes        []spinePageNode `json:"nodes"`
	NextCursor   string          `json:"next_cursor,omitempty"`
}

type spinePageNode struct {
	NodeID       string          `json:"node_id"`
	ParentNodeID *string         `json:"parent_node_id"`
	Kind         string          `json:"kind"`
	SortKey      string          `json:"sort_key"`
	Payload      json.RawMessage `json:"payload"`
}

type spineQuery struct {
	PartnerID  string  `json:"partner_id"`
	Request    string  `json:"request"`
	SnapshotID *string `json:"snapshot_id"`
	ParentID   *string `json:"parent_node_id"`
	Cursor     *string `json:"cursor"`
}

func (query spineQuery) valid() bool {
	for _, value := range []*string{query.SnapshotID, query.ParentID, query.Cursor} {
		if value != nil && *value == "" {
			return false
		}
	}
	if query.PartnerID == "" {
		return false
	}
	switch query.Request {
	case "root":
		return query.SnapshotID == nil && query.ParentID == nil && query.Cursor == nil
	case "children":
		return query.SnapshotID != nil && query.ParentID != nil && query.Cursor == nil
	case "continue":
		return query.SnapshotID != nil && query.Cursor != nil
	default:
		return false
	}
}

func (query spineQuery) parent() string {
	if query.ParentID == nil {
		return ""
	}
	return *query.ParentID
}

func (instance *peerInstance) operatorSpine(_ context.Context, raw []byte) ([]byte, error) {
	console, err := instance.operatorConsole()
	if err != nil {
		return nil, err
	}
	var query spineQuery
	if decodeOperatorInput(raw, &query) != nil || !query.valid() {
		return console.failure("invalid_request")
	}
	if !instance.operatorAvailable() {
		return console.failure(string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable))
	}
	if query.Request != "root" {
		return console.spineExistingPage(query)
	}
	instance.mu.Lock()
	runtime := instance.runtime
	instance.mu.Unlock()
	return console.spineRoot(query.PartnerID, runtime)
}

func (console *operatorConsole) spineRoot(partnerID string, runtime eebusruntime.Runtime) ([]byte, error) {
	partner, ok := console.resolveCurrentCapability(partnerID, capabilityPartner)
	if !ok {
		return console.failure(string(eebusruntime.AdminErrorCodeV1SnapshotExpired))
	}
	if partner.view != eebusruntime.AdminViewV1Connected {
		return console.failure(string(eebusruntime.AdminErrorCodeV1Disconnected))
	}
	unavailable := string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
	if runtime == nil {
		return console.failure(unavailable)
	}
	raw, err := runtime.Snapshot()
	if err != nil || raw.Validate() != nil {
		return console.failure(unavailable)
	}
	snapshot, err := console.buildSpineSnapshot(raw.Clone(), partnerID, partner.ski, partner.revision)
	if errors.Is(err, errSpineTopologyUnavailable) {
		return console.failure("spine_topology_unavailable")
	}
	if err != nil {
		return console.failure(unavailable)
	}
	console.spineMu.Lock()
	console.pruneSpineSnapshotsLocked()
	if len(console.spineSnapshots) >= maximumSpineSnapshots {
		console.spineMu.Unlock()
		return console.failure(unavailable)
	}
	console.spineSnapshots[snapshot.id] = snapshot
	page, err := console.spinePageLocked(snapshot, "", 0)
	console.spineMu.Unlock()
	if err != nil {
		return console.failure(unavailable)
	}
	return console.reply(snapshot.revision, page, "")
}

func (console *operatorConsole) spineExistingPage(query spineQuery) ([]byte, error) {
	page, revision, code := console.takeSpinePage(query)
	if code != "" {
		return console.failure(code)
	}
	return console.reply(revision, page, "")
}

func (console *operatorConsole) takeSpinePage(query spineQuery) (spinePage, uint64, string) {
	expired := string(eebusruntime.AdminErrorCodeV1SnapshotExpired)
	console.spineMu.Lock()
	defer console.spineMu.Unlock()
	console.pruneSpineSnapshotsLocked()
	snapshot, ok := console.spineSnapshots[*query.SnapshotID]
	if !ok || snapshot.partnerID != query.PartnerID {
		return spinePage{}, 0, expired
	}
	if query.ParentID != nil {
		if _, ok := snapshot.nodes[*query.ParentID]; !ok {
			return spinePage{}, 0, expired
		}
	}
	offset := 0
	if query.Request == "continue" {
		cursor, ok := snapshot.cursors[*query.Cursor]
		if !ok || cursor.parentID != query.parent() {
			return spinePage{}, 0, expired
		}
		delete(snapshot.cursors, *query.Cursor)
		offset = cursor.offset
	}
	page, err := console.spinePageLocked(snapshot, query.parent(), offset)
	if err != nil {
		return spinePage{}, 0, string(eebusruntime.AdminErrorCodeV1AdminBoundaryUnavailable)
	}
	return page, snapshot.revision, ""
}

func (console *operatorConsole) buildSpineSnapshot(raw eebusruntime.SnapshotV1, partnerID, ski string, revision uint64) (*spineSnapshot, error) {
	id, err := randomToken(console.random)
	if err != nil {
		return nil, err
	}
	result := &spineSnapshot{
		id: id, hash: raw.Meta.DataHash, revision: revision, partnerID: partnerID,
		expiresAt: console.now().Add(spineSnapshotLife),
		nodes:     map[string]spineNode{}, children: map[string][]string{}, cursors: map[string]spineCursor{},
	}
	deviceIDs, entityIDs, featureIDs := map[string]string{}, map[string]string{}, map[string]string{}
	for _, device := range raw.Devices {
		if device.SKI != ski {
			continue
		}
		if deviceIDs[device.Address], err = console.addSpineNode(result, "", "device", "device|"+device.Address, device); err != nil {
			return nil, err
		}
	}
	if len(deviceIDs) == 0 {
		return nil, errSpineTopologyUnavailable
	}
	for _, entity := range raw.Entities {
		parentID, exists := deviceIDs[entity.DeviceAddress]
		if !exists {
			continue
		}
		if entityIDs[entity.EntityAddress], err = console.addSpineNode(result, parentID, "entity", "entity|"+entity.EntityAddress, entity); err != nil {
			return nil, err
		}
	}
	for _, feature := range raw.Features {
		parentID, exists := entityIDs[feature.EntityAddress]
		if !exists {
			continue
		}
		if featureIDs[feature.FeatureAddress], err = console.addSpineNode(result, parentID, "feature", "feature|"+feature.FeatureAddress, feature); err != nil {
			return nil, err
		}
	}
	for index, useCase := range raw.UseCases {
		parentID, exists := featureIDs[useCase.ContextAddress]
		if !exists {
			if belongsToSpinePartner(useCase.ContextAddress, deviceIDs) {
				return nil, errors.New("use-case claim has no partner feature")
			}
			continue
		}
		sortKey := "use_case|" + useCase.ContextAddress + "|" + useCase.Name + "|" + useCase.Actor + "|" + strconv.Itoa(index)
		if _, err := console.addSpineNode(result, parentID, "use_case_claim", sortKey, useCase); err != nil {
			return nil, err
		}
	}
	included, unambiguous := topLevelOpaqueBelongsToPartner(raw, ski)
	if !unambiguous && len(raw.Opaque) != 0 {
		return nil, errors.New("top-level opaque ownership is ambiguous")
	}
	if included {
		parentID := firstSortedValue(deviceIDs)
		for index, opaque := range raw.Opaque {
			sortKey := "opaque|" + opaque.Path + "|" + opaque.Source + "|" + strconv.Itoa(index)
			if _, err := console.addSpineNode(result, parentID, "opaque", sortKey, opaque); err != nil {
				return nil, err
			}
		}
	}
	result.sortChildren()
	return result, nil
}

func (console *operatorConsole) addSpineNode(snapshot *spineSnapshot, parentID, kind, sortKey string, payload any) (string, error) {
	id, err := randomToken(console.random)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", errors.New("canonical payload is not JSON representable")
	}
	snapshot.nodes[id] = spineNode{id: id, parentID: parentID, kind: kind, sortKey: sortKey, payload: encoded}
	snapshot.children[parentID] = append(snapshot.children[parentID], id)
	return id, nil
}

func (snapshot *spineSnapshot) sortChildren() {
	for _, children := range snapshot.children {
		sort.Slice(children, func(left, right int) bool {
			leftNode, rightNode := snapshot.nodes[children[left]], snapshot.nodes[children[right]]
			if leftNode.sortKey == rightNode.sortKey {
				return leftNode.id < rightNode.id
			}
			return leftNode.sortKey < rightNode.sortKey
		})
	}
}

func topLevelOpaqueBelongsToPartner(raw eebusruntime.SnapshotV1, ski string) (bool, bool) {
	remotes := map[string]struct{}{}
	for _, device := range raw.Devices {
		if device.SKI != "" && device.SKI != raw.Meta.LocalSKI {
			remotes[device.SKI] = struct{}{}
		}
	}
	_, selected := remotes[ski]
	return selected && len(remotes) == 1, len(remotes) <= 1
}

func belongsToSpinePartner(contextAddress string, deviceIDs map[string]string) bool {
	for address := range deviceIDs {
		if contextAddress == address || strings.HasPrefix(contextAddress, address+":") {
			return true
		}
	}
	return false
}

func (console *operatorConsole) spinePageLocked(snapshot *spineSnapshot, parentID string, offset int) (spinePage, error) {
	children := snapshot.children[parentID]
	if offset < 0 || offset > len(children) {
		return spinePage{}, errors.New("invalid page offset")
	}
	end := min(offset+spinePageSize, len(children))
	page := spinePage{SnapshotID: snapshot.id, SnapshotHash: snapshot.hash, ParentNodeID: optionalNodeID(parentID), Nodes: make([]spinePageNode, 0, end-offset)}
	for _, id := range children[offset:end] {
		node := snapshot.nodes[id]
		page.Nodes = append(page.Nodes, spinePageNode{
			NodeID: node.id, ParentNodeID: optionalNodeID(node.parentID), Kind: node.kind, SortKey: node.sortKey, Payload: node.payload,
		})
	}
	if end < len(children) {
		if len(snapshot.cursors) >= maximumSpineCursors {
			return spinePage{}, errors.New("cursor capacity exhausted")
		}
		cursor, err := randomToken(console.random)
		if err != nil {
			return spinePage{}, err
		}
		snapshot.cursors[cursor] = spineCursor{parentID: parentID, offset: end}
		page.NextCursor = cursor
	}
	return page, nil
}

func (console *operatorConsole) pruneSpineSnapshotsLocked() {
	now := console.now()
	for id, snapshot := range console.spineSnapshots {
		if !now.Before(snapshot.expiresAt) {
			delete(console.spineSnapshots, id)
		}
	}
}

func optionalNodeID(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func firstSortedValue(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return values[keys[0]]
}

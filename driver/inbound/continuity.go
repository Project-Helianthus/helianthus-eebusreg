package inbound

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// continuity carries resource revisions across publications and across a restart
// of the host. The host keeps resources and stamps their origin with the new
// source epoch, so a changed record needs the following revision.
type continuity struct {
	loaded    bool
	retained  map[semreg.ResourceID]semreg.Resource
	relations []semreg.RelationInstance
	sent      map[semreg.ResourceID]semreg.Resource
	pending   map[semreg.ResourceID]semreg.Resource
}

func (c *continuity) load(ctx context.Context, session driver.Session) {
	if c.loaded || session == nil {
		return
	}
	input := session.SemanticInput()
	if input == nil {
		return
	}
	cut, err := input.Capture(ctx, driver.Filter{})
	if err != nil {
		return
	}
	c.loaded = true
	c.retained = map[semreg.ResourceID]semreg.Resource{}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			c.retained[resource.ResourceID] = resource
		}
		c.relations = append(c.relations, snapshot.Relations...)
	}
}

func (c *continuity) prior(id semreg.ResourceID, epoch semreg.SourceEpochID) (semreg.Resource, bool, bool) {
	if record, ok := c.sent[id]; ok {
		return record, true, true
	}
	record, ok := c.retained[id]
	current := ok && record.Origin.SourceEpochID != nil && *record.Origin.SourceEpochID == epoch
	return record, current, ok
}

// leaving returns the withdrawals of the current own resources that the linked
// units no longer show.
func (c *continuity) leaving(scope Scope, full, shown *world, units map[linkedUnit]bool) ([]semreg.Resource, []string, error) {
	ids := full.ids
	var records []semreg.Resource
	var devices []string
	for slot, node := range full.nodes {
		if _, kept := shown.nodes[slot]; kept || node.incomplete || node.kind == "" {
			continue
		}
		prior, _, known := c.prior(ids[slot], "")
		if !known || prior.State != semreg.ResourceCurrent {
			continue
		}
		record, err := resourceRecord(scope, node, ids[slot], ids[node.parentSlot])
		if err != nil {
			return nil, nil, err
		}
		record.State = semreg.ResourceWithdrawn
		records = append(records, record)
		devices = append(devices, node.device)
	}
	for id, node := range c.unreported(scope, full, shown, units) {
		var parent semreg.ResourceID
		if anchored := c.retained[id].Anchor.Parent; anchored != nil {
			parent = *anchored
		}
		record, err := resourceRecord(scope, node, id, parent)
		if err != nil {
			return nil, nil, err
		}
		record.State = semreg.ResourceWithdrawn
		records = append(records, record)
		devices = append(devices, node.device)
	}
	slices.SortFunc(records, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	return records, devices, nil
}

// unreported returns the current resources of linked units that the host retains
// and this process has not placed, such as the charging session of an earlier run.
// They are the ones in the slot of a linked entity, below it, or below a resource
// that is omitted.
func (c *continuity) unreported(scope Scope, full, shown *world, units map[linkedUnit]bool) map[semreg.ResourceID]placedNode {
	placed, gone := map[semreg.ResourceID]bool{}, map[semreg.ResourceID]bool{}
	var entities []string
	for slot, node := range full.nodes {
		placed[full.ids[slot]] = true
		if _, kept := shown.nodes[slot]; !kept {
			gone[full.ids[slot]] = true
		}
		ski := full.deviceSKI(node)
		for unit := range units {
			if unit.ski == ski {
				entities = append(entities, entitySlot(node.device, unit.entity))
			}
		}
	}
	out := map[semreg.ResourceID]placedNode{}
	for grown := true; grown; {
		grown = false
		for id := range c.retained {
			prior, _, _ := c.prior(id, "")
			if _, taken := out[id]; taken || placed[id] || prior.State != semreg.ResourceCurrent || prior.Anchor.Slot == nil {
				continue
			}
			slot := *prior.Anchor.Slot
			node := placedNode{kind: string(prior.Kind), slot: slot, device: deviceFromSlot(slot), anchor: prior.Anchor.Class}
			_, _, binding := deviceBinding(scope, node.device)
			// The host adds the source epoch to the binding of a retained record.
			if prior.Origin.BindingID == nil {
				continue
			}
			if own, _, _ := strings.Cut(string(*prior.Origin.BindingID), "@"); own != string(binding) {
				continue
			}
			below := false
			if parent := prior.Anchor.Parent; parent != nil {
				if anchor := c.retained[*parent].Anchor.Slot; anchor != nil {
					node.parentSlot = *anchor
				}
				below = gone[*parent]
			}
			if below || slices.ContainsFunc(entities, func(entity string) bool {
				return slot == entity || strings.HasPrefix(slot, entity+"/")
			}) {
				out[id], gone[id], grown = node, true, true
			}
		}
	}
	return out
}

// keepDevices keeps the device binding that the origin of a withdrawn resource names.
func (a *attachedBatch) keepDevices(scope Scope, devices []string) error {
	bindings := map[semreg.NativeBindingID]semreg.NativeBinding{}
	for _, binding := range a.bindings {
		bindings[binding.BindingID] = binding
	}
	for _, device := range devices {
		_, _, id := deviceBinding(scope, device)
		if err := putBinding(bindings, id, device); err != nil {
			return err
		}
	}
	a.bindings = sortedBindings(bindings)
	return nil
}

func (c *continuity) resources(upserts, leaving []semreg.Resource, epoch semreg.SourceEpochID) []semreg.Resource {
	c.pending = map[semreg.ResourceID]semreg.Resource{}
	out := make([]semreg.Resource, 0, len(upserts))
	for _, record := range upserts {
		prior, sameEpoch, known := c.prior(record.ResourceID, epoch)
		if known {
			if prior.State == semreg.ResourceRetired && record.State != semreg.ResourceRetired {
				continue
			}
			record.Revision = prior.Revision
			if !sameEpoch || !sameResource(prior, record) {
				record.Revision = following(prior.Revision)
			}
		}
		c.pending[record.ResourceID] = record
		out = append(out, record)
	}
	for _, record := range leaving {
		prior, _, _ := c.prior(record.ResourceID, epoch)
		record.Revision = following(prior.Revision)
		c.pending[record.ResourceID] = record
		out = append(out, record)
	}
	slices.SortFunc(out, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	return out
}

func (c *continuity) relationWithdrawals(leaving []semreg.Resource) []semreg.RelationKey {
	gone := map[semreg.ResourceID]bool{}
	for _, record := range leaving {
		gone[record.ResourceID] = true
	}
	var keys []semreg.RelationKey
	for _, relation := range c.relations {
		if gone[relation.From] || gone[relation.To] {
			keys = append(keys, semreg.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To})
		}
	}
	return keys
}

func (c *continuity) commit() {
	if c.sent == nil {
		c.sent = map[semreg.ResourceID]semreg.Resource{}
	}
	for id, record := range c.pending {
		c.sent[id] = record
	}
	c.pending = nil
}

func sameResource(prior, next semreg.Resource) bool {
	prior.Origin, next.Origin = semreg.OriginRef{}, semreg.OriginRef{}
	prior.Revision, next.Revision = "", ""
	return reflect.DeepEqual(prior, next)
}

func following(revision semreg.Uint64) semreg.Uint64 {
	value, _ := strconv.ParseUint(string(revision), 10, 64)
	return semreg.Uint64(strconv.FormatUint(value+1, 10))
}

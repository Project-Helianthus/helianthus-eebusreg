package inbound

import (
	"context"
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type commandingContext struct {
	offeringContext
	ski      string
	commands []scopedCommand
}

func (c commandingContext) VisitInboundCommands(ski, _ string, _ uint64, visit func(
	operation, feature string, entity, connector []uint64, phase string, series uint64, slot *uint64, observed int64,
	current, minimum, maximum *semreg.Quantity, execute func(context.Context, []semreg.TypedField) (bool, *uint))) {
	if ski != c.ski {
		return
	}
	for _, command := range c.commands {
		visit(command.Operation, command.Feature, command.Entity, command.Connector, command.Phase, command.Series, command.Slot,
			command.Observed, command.Current, command.Minimum, command.Maximum, command.Execute)
	}
}

type settingPeers struct {
	heating, charger Remote
	offers           []testOffer
	commands         []scopedCommand
}

func newSettingPeers() settingPeers {
	heating := waterRemote("device.heat", "synthetic-ski", "45", 4)
	zoneTemperature, zoneMode, roomMode := heat("temperature_setpoint", "21"), mode("zone_mode", "auto"), mode("room_mode", "auto")
	zoneTemperature.Feature, zoneMode.Feature, roomMode.Feature = "setpoint/3", "hvac/4", "hvac/5"
	oneTime := mode("one_time_dhw", "inactive")
	oneTime.Feature = "hvac/2"
	heating.Entities = append(heating.Entities,
		Entity{Type: "HeatingZone", Address: []uint64{5}, Readings: []Reading{zoneTemperature, zoneMode}},
		Entity{Type: "HVACRoom", Address: []uint64{6}, Readings: []Reading{roomMode}})
	heating.Readings = []Reading{oneTime}
	offer := func(operation, field string, entity []uint64, modes ...string) testOffer {
		return testOffer{ski: heating.SKI, operation: operation, field: field, entity: entity, modes: modes, execute: unusedWrite}
	}
	peers := settingPeers{
		heating: heating,
		charger: Remote{Device: "device.charger", SKI: "synthetic-ski-charger", Ready: true, Generation: 4, Entities: []Entity{
			{Type: "EVSE", Address: []uint64{1}}, {Type: "EV", Address: []uint64{1, 1}},
		}},
		offers: []testOffer{
			offer(offeredWaterTemperature, "dhw_temperature_setpoint", []uint64{4}),
			offer(offeredWaterMode, "dhw_mode", []uint64{4}, "auto", "off"),
			offer("thermal.operation.set_temperature", "temperature_setpoint", []uint64{5}),
			offer("thermal.operation.set_zone_mode", "zone_mode", []uint64{5}, "auto", "off"),
			offer("thermal.room.operation_set_zone_mode", "room_mode", []uint64{6}, "auto", "off"),
			offer("thermal.operation.set_overrun_one_time_dhw", "one_time_dhw", nil),
		},
	}
	for _, operationID := range []string{phaseAllocation, phaseRecommendation} {
		peers.commands = append(peers.commands, scopedCommand{
			Operation: operationID, Feature: "LoadControl/" + operationID, Entity: []uint64{1, 1}, Connector: []uint64{1}, Phase: "a",
			Current: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "1", Exponent10: 1}, Unit: "unit.ampere"},
			Execute: func(context.Context, []semreg.TypedField) (bool, *uint) { return false, nil },
		})
	}
	return peers
}

func (peers *settingPeers) context() commandingContext {
	return commandingContext{offeringContext{context.Background(), peers.offers}, peers.charger.SKI, peers.commands}
}

func (peers *settingPeers) reconnect(remote *Remote) {
	remote.Ready = true
	remote.Generation++
	for i := range remote.Readings {
		remote.Readings[i].Generation = remote.Generation
	}
	for _, entity := range remote.Entities {
		for i := range entity.Readings {
			entity.Readings[i].Generation = remote.Generation
		}
	}
}

func settingInstancesByOperation(t *testing.T, result Result) map[string]semreg.CapabilityInstanceID {
	t.Helper()
	out := map[string]semreg.CapabilityInstanceID{}
	for _, route := range result.Routes {
		id := string(route.Operation.ID)
		if _, duplicate := out[id]; duplicate {
			t.Fatalf("two routes for %s: %+v", id, result.Routes)
		}
		out[id] = route.Route.CapabilityInstance
	}
	return out
}

func sortedInstances(instances map[string]semreg.CapabilityInstanceID, operations ...string) []semreg.CapabilityInstanceID {
	out := make([]semreg.CapabilityInstanceID, 0, len(operations))
	for _, operationID := range operations {
		out = append(out, instances[operationID])
	}
	slices.Sort(out)
	return out
}

// Every setting capability follows the qualification of its own offer: it is
// withdrawn on disconnect or loss of the offer and a fresh instance is published
// on the next qualification. Offers of another peer or setting stay.
func TestEverySettingCapabilityFollowsItsQualification(t *testing.T) {
	heatingSettings := []string{
		offeredWaterTemperature, offeredWaterMode, "thermal.operation.set_temperature", "thermal.operation.set_zone_mode",
		"thermal.room.operation_set_zone_mode", "thermal.operation.set_overrun_one_time_dhw",
	}
	phaseSettings := []string{phaseAllocation, phaseRecommendation}
	for name, stopGeneration := range map[string]bool{"not ready": false, "generation stopped": true} {
		t.Run(name, func(t *testing.T) {
			publisher, session, peers := offeringPublisher(t), newHost(), newSettingPeers()
			publish := func(remotes ...Remote) (Result, semreg.PublicationBatch) {
				result, err := publisher.Apply(peers.context(), session, remotes)
				if err != nil {
					t.Fatal(err)
				}
				return result, session.batches[len(session.batches)-1]
			}
			disconnect := func(remote *Remote) (Result, semreg.PublicationBatch) {
				if !stopGeneration {
					remote.Ready = false
					return publish(*remote)
				}
				result, err := publisher.StopGeneration(context.Background(), session, remote.SKI, remote.Generation)
				if err != nil {
					t.Fatal(err)
				}
				return result, session.batches[len(session.batches)-1]
			}
			first, _ := publish(peers.heating, peers.charger)
			before := settingInstancesByOperation(t, first)
			for _, operationID := range append(slices.Clone(heatingSettings), phaseSettings...) {
				if before[operationID] == "" {
					t.Fatalf("no route for %s: %+v", operationID, first.Routes)
				}
			}

			stopped, batch := disconnect(&peers.charger)
			kept := settingInstancesByOperation(t, stopped)
			if len(kept) != len(heatingSettings) || !slices.Equal(batch.CapabilityWithdrawals, sortedInstances(before, phaseSettings...)) {
				t.Fatalf("charger disconnect: routes %v, withdrawals %v", kept, batch.CapabilityWithdrawals)
			}
			for _, operationID := range heatingSettings {
				if kept[operationID] != before[operationID] {
					t.Fatalf("%s changed with another peer: %v", operationID, kept)
				}
			}
			stopped, batch = disconnect(&peers.heating)
			if len(stopped.Routes) != 0 || len(batch.CapabilityUpserts) != 0 ||
				!slices.Equal(batch.CapabilityWithdrawals, sortedInstances(before, heatingSettings...)) {
				t.Fatalf("heating disconnect: routes %v, upserts %v, withdrawals %v", stopped.Routes, batch.CapabilityUpserts, batch.CapabilityWithdrawals)
			}

			peers.reconnect(&peers.heating)
			peers.reconnect(&peers.charger)
			next, batch := publish(peers.heating, peers.charger)
			after := settingInstancesByOperation(t, next)
			if len(after) != len(before) || len(batch.CapabilityUpserts) != len(before) || len(batch.CapabilityWithdrawals) != 0 {
				t.Fatalf("reconnect: routes %v, upserts %v, withdrawals %v", after, batch.CapabilityUpserts, batch.CapabilityWithdrawals)
			}
			for operationID, instance := range after {
				if instance == before[operationID] || !slices.ContainsFunc(batch.CapabilityUpserts, func(capability semreg.CapabilityInstance) bool {
					return capability.InstanceID == instance && capability.Availability == semreg.AvailabilityAvailable
				}) {
					t.Fatalf("%s did not get a fresh capability: %v", operationID, batch.CapabilityUpserts)
				}
			}

			peers.offers = slices.DeleteFunc(peers.offers, func(offer testOffer) bool { return offer.operation == offeredWaterMode })
			remaining, batch := publish(peers.heating, peers.charger)
			left := settingInstancesByOperation(t, remaining)
			if left[offeredWaterMode] != "" || len(left) != len(after)-1 ||
				!slices.Equal(batch.CapabilityWithdrawals, sortedInstances(after, offeredWaterMode)) {
				t.Fatalf("lost offer: routes %v, withdrawals %v", left, batch.CapabilityWithdrawals)
			}
			for operationID, instance := range left {
				if instance != after[operationID] {
					t.Fatalf("%s changed with another offer: %v", operationID, left)
				}
			}
		})
	}
}

package inbound

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const (
	offeredWaterTemperature = "thermal.operation.set_dhw_temperature"
	offeredWaterMode        = "thermal.operation.set_dhw_mode"
)

type testOffer struct {
	ski, operation, field string
	entity                []uint64
	modes                 []string
	minimum, maximum      string
	step                  string
	execute               func(context.Context, string) (bool, *uint)
}

type offeringContext struct {
	context.Context
	offers []testOffer
}

func (c offeringContext) VisitInboundSettings(ski, _ string, _ uint64, visit func(
	operation, field string, entity []uint64, modes []string, minimum, maximum, step string,
	execute func(context.Context, string) (bool, *uint))) {
	for _, offer := range c.offers {
		if offer.ski == ski {
			visit(offer.operation, offer.field, offer.entity, offer.modes, offer.minimum, offer.maximum, offer.step, offer.execute)
		}
	}
}

func waterRemote(device, ski, present string, addresses ...uint64) Remote {
	remote := Remote{Device: device, SKI: ski, Ready: true, Generation: 4}
	for _, address := range addresses {
		temperature, water := heat("dhw_temperature_setpoint", present), mode("dhw_mode", "auto")
		temperature.Feature, water.Feature = "setpoint/1", "hvac/2"
		remote.Entities = append(remote.Entities, Entity{Type: "DHWCircuit", Address: []uint64{address}, Readings: []Reading{temperature, water}})
	}
	return remote
}

func waterOffer(execute func(context.Context, string) (bool, *uint)) testOffer {
	return testOffer{ski: "synthetic-ski", operation: offeredWaterTemperature, field: "dhw_temperature_setpoint", entity: []uint64{4}, execute: execute}
}

func unusedWrite(context.Context, string) (bool, *uint) { return false, nil }

func offerPublish(t *testing.T, publisher *Publisher, session *host, offers []testOffer, remotes ...Remote) Result {
	t.Helper()
	result, err := publisher.Apply(offeringContext{context.Background(), offers}, session, remotes)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func offeringPublisher(t *testing.T) *Publisher {
	t.Helper()
	publisher, err := New(heatingScope("instance.setting"))
	if err != nil {
		t.Fatal(err)
	}
	return publisher
}

// An offered setting belongs to one device, one entity and one field.
func TestOfferedSettingKeepsItsDeviceEntityAndField(t *testing.T) {
	result := offerPublish(t, offeringPublisher(t), newHost(), []testOffer{waterOffer(unusedWrite)},
		waterRemote("device.heat", "synthetic-ski", "45", 4, 5),
		waterRemote("device.other", "synthetic-ski-other", "45", 4))
	route := onlyRoute(t, result, offeredWaterTemperature)
	if route.Owner.PathKey != "rank/producer/device/device.heat/entity/4/fact/thermal.setpoint.dhw_temperature_setpoint" {
		t.Fatalf("route owner = %s", route.Owner.PathKey)
	}
	if string(route.For.Key.FactID) != "thermal.setpoint.dhw_temperature_setpoint" || routeCount(result, offeredWaterMode) != 0 {
		t.Fatalf("routes = %+v", result.Routes)
	}
}

func TestOfferedSettingCarriesTheReportedLimits(t *testing.T) {
	for _, test := range []struct {
		name, minimum, maximum, step string
		routes                       int
		want                         []string
	}{
		{"all", "35", "60", "0.5", 1, []string{"30815e-2", "33315e-2", "5e-1"}},
		{"minimum", "35", "", "", 1, []string{"30815e-2", "", ""}},
		{"maximum", "", "60", "", 1, []string{"", "33315e-2", ""}},
		{"step", "", "", "0.5", 1, []string{"", "", "5e-1"}},
		{"none", "", "", "", 1, nil},
		{"reversed", "60", "35", "", 0, nil},
		{"zero step", "35", "60", "0", 0, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			offer := waterOffer(unusedWrite)
			offer.minimum, offer.maximum, offer.step = test.minimum, test.maximum, test.step
			result := offerPublish(t, offeringPublisher(t), newHost(), []testOffer{offer}, waterRemote("device.heat", "synthetic-ski", "45", 4))
			if got := routeCount(result, offeredWaterTemperature); got != test.routes {
				t.Fatalf("routes = %d, want %d", got, test.routes)
			}
			if test.routes == 0 {
				return
			}
			limits := onlyRoute(t, result, offeredWaterTemperature).Limits
			if test.want == nil {
				if limits != nil {
					t.Fatalf("limits = %+v, want none", limits)
				}
				return
			}
			var got []string
			for _, bound := range []*semreg.Quantity{limits.Min, limits.Max, limits.Step} {
				got = append(got, boundText(bound))
			}
			if limits.Origin != driver.LimitDeviceQuery || !slices.Equal(got, test.want) {
				t.Fatalf("limits = %s %v, want %v", limits.Origin, got, test.want)
			}
		})
	}
}

func boundText(quantity *semreg.Quantity) string {
	if quantity == nil {
		return ""
	}
	if quantity.Number.Exponent10 == 0 {
		return quantity.Number.Coefficient
	}
	return quantity.Number.Coefficient + "e" + strconv.Itoa(int(quantity.Number.Exponent10))
}

func writeRoute(t *testing.T, session *host, route driver.SettingRoute, value semreg.Value) driver.Completion {
	t.Helper()
	dispatch := dispatchFor(route, value)
	dispatch.Request.Operation = route.Operation
	completion, err := executorFor(t, session, route).Execute(context.Background(), dispatch)
	if err != nil {
		t.Fatal(err)
	}
	if err := completion.Validate(); err != nil {
		t.Fatal(err)
	}
	return completion
}

// A new value is sent as it was asked for, and the device's answer is the result.
func TestOfferedSettingSendsTheNewValueAndReportsTheAnswer(t *testing.T) {
	accepted, rejected := uint(0), uint(7)
	for _, test := range []struct {
		name      string
		delivered bool
		reply     *uint
		outcome   operation.Outcome
		ack       operation.AckState
	}{
		{"accepted", true, &accepted, operation.OutcomeAcknowledgedUnverified, operation.AckAccepted},
		{"refused", true, &rejected, operation.OutcomeNoEffect, operation.AckRejected},
		{"unanswered", true, nil, operation.OutcomeIndeterminate, ""},
		{"not sent", false, nil, operation.OutcomeFailedNoContact, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var sentValues []string
			offer := waterOffer(func(_ context.Context, value string) (bool, *uint) {
				sentValues = append(sentValues, value)
				return test.delivered, test.reply
			})
			session := newHost()
			result := offerPublish(t, offeringPublisher(t), session, []testOffer{offer}, waterRemote("device.heat", "synthetic-ski", "45", 4))
			route := onlyRoute(t, result, offeredWaterTemperature)
			completion := writeRoute(t, session, route, quantityValue("32315", -2, "unit.kelvin"))
			if !slices.Equal(sentValues, []string{"5e1"}) {
				t.Fatalf("sent %v, want the requested 50 degC", sentValues)
			}
			var ack operation.AckState
			if completion.Acknowledgement != nil {
				ack = completion.Acknowledgement.State
			}
			if completion.Outcome != test.outcome || ack != test.ack {
				t.Fatalf("completion = %s %q, want %s %q", completion.Outcome, ack, test.outcome, test.ack)
			}
		})
	}
}

func TestOfferedModeThatTheDeviceDoesNotListIsNotSent(t *testing.T) {
	var sentValues []string
	accepted := uint(0)
	offer := testOffer{ski: "synthetic-ski", operation: offeredWaterMode, field: "dhw_mode", entity: []uint64{4}, modes: []string{"auto", "off"},
		execute: func(_ context.Context, value string) (bool, *uint) {
			sentValues = append(sentValues, value)
			return true, &accepted
		}}
	session := newHost()
	result := offerPublish(t, offeringPublisher(t), session, []testOffer{offer}, waterRemote("device.heat", "synthetic-ski", "45", 4))
	route := onlyRoute(t, result, offeredWaterMode)
	symbol := func(token string) semreg.Value {
		return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "thermal.mode.dhw", Token: token, Known: true}}
	}
	if completion := writeRoute(t, session, route, symbol("on")); completion.Outcome != operation.OutcomeFailedNoContact {
		t.Fatalf("unlisted mode completion = %+v", completion)
	}
	writeRoute(t, session, route, symbol("off"))
	if !slices.Equal(sentValues, []string{"off"}) {
		t.Fatalf("sent %v, want only the listed mode", sentValues)
	}
}

// Publications do not declare a route again. A changed limit moves the setting
// to a new capability instance, and a changed value advances the revision.
func TestOfferedSettingDeclaresEachRouteOnce(t *testing.T) {
	publisher, session := offeringPublisher(t), newHost()
	offer := waterOffer(unusedWrite)
	offer.minimum, offer.maximum = "35", "60"
	publish := func(present string) semreg.PublicationBatch {
		offerPublish(t, publisher, session, []testOffer{offer}, waterRemote("device.heat", "synthetic-ski", present, 4))
		return session.batches[len(session.batches)-1]
	}
	first := publish("45")
	if len(session.routes) != 1 || len(first.CapabilityUpserts) != 1 || first.CapabilityUpserts[0].Revision != "1" {
		t.Fatalf("first publication: routes %d capabilities %+v", len(session.routes), first.CapabilityUpserts)
	}
	instance := first.CapabilityUpserts[0].InstanceID

	same := publish("45")
	if len(session.routes) != 1 || same.CapabilityUpserts[0].Revision != "1" {
		t.Fatalf("unchanged publication: routes %d revision %s", len(session.routes), same.CapabilityUpserts[0].Revision)
	}
	changed := publish("46")
	if len(session.routes) != 1 || changed.CapabilityUpserts[0].Revision != "2" || changed.CapabilityUpserts[0].InstanceID != instance ||
		len(changed.CapabilityWithdrawals) != 0 {
		t.Fatalf("changed value: routes %d capability %+v", len(session.routes), changed.CapabilityUpserts)
	}
	offer.maximum = "65"
	limited := publish("46")
	next := limited.CapabilityUpserts[0]
	if len(session.routes) != 2 || next.InstanceID == instance || next.Revision != "1" ||
		session.routes[1].Route.CapabilityInstance != next.InstanceID || boundText(session.routes[1].Limits.Max) != "33815e-2" ||
		!slices.Equal(limited.CapabilityWithdrawals, []semreg.CapabilityInstanceID{instance}) {
		t.Fatalf("changed limit: routes %+v capability %+v withdrawn %v", session.routes, next, limited.CapabilityWithdrawals)
	}
}

func declaredRoute() driver.SettingRoute {
	quantity := func(coefficient string) *semreg.Quantity {
		return &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient}, Unit: "unit.kelvin"}
	}
	return driver.SettingRoute{
		For:       driver.Element{Subject: driver.NodeRef{Bridge: "bridge.heating", ID: "resource.a"}, Key: factKey("thermal.setpoint.dhw_temperature_setpoint", "resource.a")},
		Operation: thermalRef(offeredWaterTemperature),
		Owner:     driver.SourceRef{PathKey: "path.a"},
		Route:     operation.Route{CapabilityInstance: "capability.a", ServiceInstance: "service.a", BindingID: "binding.a"},
		Limits:    &driver.ValueLimits{Origin: driver.LimitDeviceQuery, Min: quantity("1"), Max: quantity("2"), Step: quantity("3")},
	}
}

func declaredCapability(t *testing.T, instance semreg.CapabilityInstanceID) semreg.CapabilityInstance {
	t.Helper()
	proof, err := proofFor("capability", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	return semreg.CapabilityInstance{
		InstanceID: instance, AssetID: "asset.pending", ServiceInstance: "service.a",
		Definition: thermalRef("thermal.capability.set_dhw_temperature"), BindingID: "binding.a", SourceEpochID: "epoch.pending",
		DriverGeneration: "1", Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints: []semreg.TypedField{}, ActivationEvidence: []semreg.EvidenceRef{proof}, Revision: "1",
	}
}

func declare(t *testing.T, publisher *Publisher, routes ...driver.SettingRoute) declarations {
	t.Helper()
	capabilities := make([]semreg.CapabilityInstance, 0, len(routes))
	for _, route := range routes {
		capabilities = append(capabilities, declaredCapability(t, route.Route.CapabilityInstance))
	}
	out, err := publisher.declarations(routes, capabilities)
	if err != nil {
		t.Fatal(err)
	}
	publisher.recordDeclarations(out)
	return out
}

func TestDeclaredRouteIdentity(t *testing.T) {
	for name, change := range map[string]func(*driver.SettingRoute){
		"subject":    func(r *driver.SettingRoute) { r.For.Subject.ID = "resource.b" },
		"fact":       func(r *driver.SettingRoute) { r.For.Key.FactID = "thermal.setpoint.temperature_setpoint" },
		"operation":  func(r *driver.SettingRoute) { r.Operation = thermalRef(offeredWaterMode) },
		"binding":    func(r *driver.SettingRoute) { r.Route.BindingID = "binding.b" },
		"capability": func(r *driver.SettingRoute) { r.Route.CapabilityInstance = "capability.b" },
	} {
		t.Run(name, func(t *testing.T) {
			publisher := offeringPublisher(t)
			declare(t, publisher, declaredRoute())
			if again := declare(t, publisher, declaredRoute()); !again.known[0] || len(again.withdrawn) != 0 {
				t.Fatalf("unchanged route: %+v", again)
			}
			route := declaredRoute()
			change(&route)
			routes := []driver.SettingRoute{route}
			if route.Route.CapabilityInstance != declaredRoute().Route.CapabilityInstance {
				routes = append(routes, declaredRoute())
			}
			out := declare(t, publisher, routes...)
			if out.known[0] || len(out.withdrawn) != 0 || out.routes[0].Route.CapabilityInstance != route.Route.CapabilityInstance {
				t.Fatalf("another route: %+v", out)
			}
		})
	}
}

func TestDeclaredRouteContent(t *testing.T) {
	other := &semreg.Quantity{Number: semreg.Decimal{Coefficient: "9"}, Unit: "unit.kelvin"}
	for name, change := range map[string]func(*driver.SettingRoute){
		"path":      func(r *driver.SettingRoute) { r.Owner.PathKey = "path.b" },
		"service":   func(r *driver.SettingRoute) { r.Route.ServiceInstance = "service.b" },
		"origin":    func(r *driver.SettingRoute) { r.Limits.Origin = "catalog" },
		"minimum":   func(r *driver.SettingRoute) { r.Limits.Min = other },
		"maximum":   func(r *driver.SettingRoute) { r.Limits.Max = other },
		"step":      func(r *driver.SettingRoute) { r.Limits.Step = nil },
		"no limits": func(r *driver.SettingRoute) { r.Limits = nil },
	} {
		t.Run(name, func(t *testing.T) {
			publisher := offeringPublisher(t)
			declare(t, publisher, declaredRoute())
			route := declaredRoute()
			change(&route)
			changed := declare(t, publisher, route)
			instance := changed.routes[0].Route.CapabilityInstance
			if changed.known[0] || instance == "capability.a" ||
				!slices.Equal(changed.withdrawn, []semreg.CapabilityInstanceID{"capability.a"}) {
				t.Fatalf("changed route: %+v", changed)
			}
			back := declare(t, publisher, declaredRoute())
			restored := back.routes[0].Route.CapabilityInstance
			if back.known[0] || restored == "capability.a" || restored == instance ||
				!slices.Equal(back.withdrawn, []semreg.CapabilityInstanceID{instance}) {
				t.Fatalf("a withdrawn instance was used again: %+v", back)
			}
		})
	}
}

func TestDeclaredRouteIgnoresNewEvidence(t *testing.T) {
	publisher := offeringPublisher(t)
	declare(t, publisher, declaredRoute())
	route := declaredRoute()
	route.Limits.Evidence = []semreg.EvidenceRef{{}}
	if out := declare(t, publisher, route); !out.known[0] || len(out.withdrawn) != 0 {
		t.Fatalf("new evidence declared the route again: %+v", out)
	}
}

func TestOfferedSettingKeepsDeclaredLimitsAcrossGenerations(t *testing.T) {
	for _, change := range []struct {
		name, ski, minimum string
	}{
		{"same evidence", "synthetic-ski", "35"},
		{"new SKI", "replacement-ski", "35"},
		{"equal limit with new scale", "synthetic-ski", "350e-1"},
	} {
		t.Run(change.name, func(t *testing.T) {
			checkOfferedSettingAcrossGenerations(t, change.ski, change.minimum)
		})
	}
}

func TestTemperatureSettingWaitsForFreshQualificationAfterReconnect(t *testing.T) {
	water := waterOffer(unusedWrite)
	water.minimum, water.maximum = "35", "60"
	zone := testOffer{ski: water.ski, operation: "thermal.operation.set_temperature", field: "temperature_setpoint",
		entity: []uint64{5}, minimum: "5", maximum: "30", execute: unusedWrite}
	for _, stopped := range []struct {
		name           string
		stopGeneration bool
		availability   semreg.Availability
		freshness      semreg.Freshness
	}{
		{"not ready", false, semreg.AvailabilityUnavailable, semreg.FreshnessFresh},
		{"generation stopped", true, semreg.AvailabilityAvailable, semreg.FreshnessStale},
	} {
		t.Run(stopped.name, func(t *testing.T) {
			checkTemperatureSettingWithdrawal(t, water, zone, stopped.stopGeneration, stopped.availability, stopped.freshness)
		})
	}
}

func checkTemperatureSettingWithdrawal(t *testing.T, water, zone testOffer, stopGeneration bool, availability semreg.Availability, freshness semreg.Freshness) {
	t.Helper()
	publisher, session := offeringPublisher(t), newHost()
	remote := waterRemote("device.heat", water.ski, "45", 4)
	zoneReading := heat(zone.field, "21")
	zoneReading.Feature = "setpoint/3"
	remote.Entities = append(remote.Entities, Entity{Type: "HeatingZone", Address: zone.entity, Readings: []Reading{zoneReading}})
	offers := []testOffer{water, zone}
	first := offerPublish(t, publisher, session, offers, remote)
	former := map[semreg.DefinitionID]semreg.CapabilityInstanceID{}
	var withdrawals []semreg.CapabilityInstanceID
	for _, offer := range offers {
		route := onlyRoute(t, first, offer.operation)
		former[route.For.Key.FactID] = route.Route.CapabilityInstance
		withdrawals = append(withdrawals, route.Route.CapabilityInstance)
	}
	slices.Sort(withdrawals)

	var stopped Result
	if stopGeneration {
		var err error
		stopped, err = publisher.StopGeneration(context.Background(), session, remote.SKI, remote.Generation)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		remote.Ready = false
		stopped = offerPublish(t, publisher, session, nil, remote)
	}
	batch := session.batches[len(session.batches)-1]
	if len(stopped.Routes) != 0 || len(batch.CapabilityUpserts) != 0 || !slices.Equal(batch.CapabilityWithdrawals, withdrawals) {
		t.Fatalf("without fresh qualification: routes = %v, upserts = %v, withdrawals = %v", stopped.Routes, batch.CapabilityUpserts, batch.CapabilityWithdrawals)
	}
	for id := range former {
		index := slices.IndexFunc(batch.FactUpserts, func(candidate semreg.FactCandidate) bool { return candidate.Key.FactID == id })
		if index == -1 {
			t.Fatalf("%s observation was not retained", id)
		}
		if quality := batch.FactUpserts[index].Quality; quality.Availability != availability || quality.Freshness != freshness {
			t.Fatalf("%s observation quality = %+v, want %s and %s", id, quality, availability, freshness)
		}
	}
	remote.Ready = true
	remote.Generation++
	for _, entity := range remote.Entities {
		for i := range entity.Readings {
			entity.Readings[i].Generation = remote.Generation
		}
	}
	unqualified := offerPublish(t, publisher, session, nil, remote)
	batch = session.batches[len(session.batches)-1]
	if len(unqualified.Routes) != 0 || len(batch.CapabilityUpserts) != 0 || len(batch.CapabilityWithdrawals) != 0 {
		t.Fatalf("reconnect before qualification: routes = %v, upserts = %v, withdrawals = %v", unqualified.Routes, batch.CapabilityUpserts, batch.CapabilityWithdrawals)
	}

	next := offerPublish(t, publisher, session, offers, remote)
	batch = session.batches[len(session.batches)-1]
	if len(batch.CapabilityUpserts) != len(offers) || len(session.routes) != 2*len(offers) {
		t.Fatalf("requalified upserts = %v, declarations = %d", batch.CapabilityUpserts, len(session.routes))
	}
	for _, offer := range offers {
		route := onlyRoute(t, next, offer.operation)
		id := route.Route.CapabilityInstance
		if id == former[route.For.Key.FactID] || !slices.ContainsFunc(batch.CapabilityUpserts, func(capability semreg.CapabilityInstance) bool {
			return capability.InstanceID == id && capability.Availability == semreg.AvailabilityAvailable && capability.Revision == "1"
		}) {
			t.Fatalf("requalified route = %+v, upserts = %v", route, batch.CapabilityUpserts)
		}
	}
}

func checkOfferedSettingAcrossGenerations(t *testing.T, ski, minimum string) {
	t.Helper()
	publisher, session := offeringPublisher(t), newHost()
	var sent []string
	accepted := uint(0)
	offer := waterOffer(func(_ context.Context, value string) (bool, *uint) {
		sent = append(sent, value)
		return true, &accepted
	})
	offer.minimum, offer.maximum, offer.step = "35", "60", "0.5"
	remote := waterRemote("device.heat", "synthetic-ski", "45", 4)
	first := onlyRoute(t, offerPublish(t, publisher, session, []testOffer{offer}, remote), offeredWaterTemperature)
	oldExecutor := executorFor(t, session, first)

	remote.Generation++
	remote.SKI, offer.ski, offer.minimum = ski, ski, minimum
	for i := range remote.Entities[0].Readings {
		remote.Entities[0].Readings[i].Generation = remote.Generation
	}
	next := onlyRoute(t, offerPublish(t, publisher, session, []testOffer{offer}, remote), offeredWaterTemperature)
	if len(session.routes) != 1 || next.Route.CapabilityInstance != first.Route.CapabilityInstance {
		t.Fatal("unchanged limits declared another route")
	}
	declared, registered := session.routes[0], session.registered[len(session.registered)-1]
	if !slices.Equal(declared.Limits.Evidence, registered.Limits.Evidence) {
		t.Fatal("registered limit evidence differs from the declared evidence after reconnect")
	}
	if !reflect.DeepEqual(declared, registered) {
		t.Fatalf("registered route differs from the declared route after reconnect: declared %+v, registered %+v", declared, registered)
	}

	value := quantityValue("32415", -2, "unit.kelvin")
	dispatch := dispatchFor(first, value)
	dispatch.Request.Operation = first.Operation
	if completion, err := oldExecutor.Execute(context.Background(), dispatch); err != nil ||
		completion.Outcome != operation.OutcomeFailedNoContact || len(sent) != 0 {
		t.Fatalf("previous generation dispatched a write: %+v, %v, sent %v", completion, err, sent)
	}
	if completion := writeRoute(t, session, next, value); completion.Outcome != operation.OutcomeAcknowledgedUnverified ||
		!slices.Equal(sent, []string{"51e0"}) {
		t.Fatalf("new generation write: %+v, sent %v", completion, sent)
	}
}

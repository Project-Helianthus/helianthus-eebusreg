package eebusfacade_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

func disconnectIdentityPeer(t *testing.T, ctx context.Context, site *host.Site, peer *identityPeer) *identityLink {
	t.Helper()
	previous := peer.currentLink()
	if previous == nil {
		t.Fatal("no synthetic peer link to disconnect")
	}
	peer.hub.SetAutoAccept(false)
	peer.hub.UnregisterRemoteSKI(previous.ski)
	select {
	case <-previous.closed:
	case <-ctx.Done():
		t.Fatalf("synthetic peer did not retire the old link: %v", ctx.Err())
	}
	awaitPublishedIdentity(t, ctx, site, peer, "disconnect", false)
	return previous
}

func reconnectIdentityPeer(t *testing.T, ctx context.Context, site *host.Site, peer *identityPeer, previous *identityLink) (*identityLink, map[string]semreg.ResourceID) {
	t.Helper()
	peer.hub.SetAutoAccept(true)
	peer.hub.RegisterRemoteSKI(previous.ski)
	var lastRetry error
	var requested bool
	var resources map[string]semreg.ResourceID
	var replacement *identityLink
	awaitIdentity(t, ctx, "replacement link and publication after reconnect", func() bool {
		replacement = peer.currentLink()
		if isIdentityReplacement(previous, replacement) {
			var available bool
			resources, available = publishedIdentity(t, ctx, site)
			return available && len(resources) != 0 && peer.currentLink() == replacement
		}
		if !requested {
			err := identityCall(ctx, site, "retry_trusted", map[string]any{"ski": peer.ski})
			if err != nil {
				if lastRetry == nil || lastRetry.Error() != err.Error() {
					t.Logf("trusted reconnect: %v", err)
				}
				lastRetry = err
			} else {
				t.Log("trusted reconnect requested")
				requested = true
			}
		}
		return false
	})
	return replacement, resources
}

func isIdentityReplacement(previous, current *identityLink) bool {
	return current != nil && current != previous && current.ski == previous.ski
}

func TestIdentityReplacementRequiresANewLinkToTheSameHost(t *testing.T) {
	previous := &identityLink{ski: "synthetic-host"}
	for _, test := range []struct {
		name string
		link *identityLink
		want bool
	}{
		{"missing", nil, false},
		{"previous", previous, false},
		{"different host", &identityLink{ski: "other-synthetic-host"}, false},
		{"replacement", &identityLink{ski: previous.ski}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isIdentityReplacement(previous, test.link); got != test.want {
				t.Fatalf("replacement = %v, want %v", got, test.want)
			}
		})
	}
}

func TestSettingReadbackRequiresRepliesToTheAcceptedWrite(t *testing.T) {
	client := model.FeatureAddressType{Device: util.Ptr(model.AddressDeviceType("synthetic-client")), Entity: []model.AddressEntityType{1}, Feature: util.Ptr(model.AddressFeatureType(1))}
	server := model.FeatureAddressType{Device: util.Ptr(model.AddressDeviceType("synthetic-peer")), Entity: []model.AddressEntityType{4}, Feature: util.Ptr(model.AddressFeatureType(2))}
	otherDevice := func(addr model.FeatureAddressType) *model.FeatureAddressType {
		addr.Device = util.Ptr(model.AddressDeviceType("other-device"))
		return &addr
	}
	otherEntity := func(addr model.FeatureAddressType) *model.FeatureAddressType {
		addr.Entity = []model.AddressEntityType{6}
		return &addr
	}
	otherFeature := func(addr model.FeatureAddressType) *model.FeatureAddressType {
		addr.Feature = util.Ptr(model.AddressFeatureType(3))
		return &addr
	}
	const overrun = model.FunctionTypeHvacOverrunListData
	const state = model.FunctionTypeHvacSystemFunctionListData
	overrunData := model.CmdType{HvacOverrunListData: &model.HvacOverrunListDataType{}}
	stateData := model.CmdType{HvacSystemFunctionListData: &model.HvacSystemFunctionListDataType{}}
	frame := func(kind model.CmdClassifierType, from, to *model.FeatureAddressType, counter, reference model.MsgCounterType, cmd model.CmdType) []byte {
		t.Helper()
		data, err := json.Marshal(model.Datagram{Datagram: model.DatagramType{
			Header: model.HeaderType{CmdClassifier: &kind, AddressSource: from, AddressDestination: to,
				MsgCounter: &counter, MsgCounterReference: &reference},
			Payload: model.PayloadType{Cmd: []model.CmdType{cmd}},
		}})
		requireIdentity(t, err)
		return data
	}
	read := func(watch *settingReadback, from, to *model.FeatureAddressType, counter model.MsgCounterType, function model.FunctionType) {
		watch.received(frame(model.CmdClassifierTypeRead, from, to, counter, 0, model.CmdType{Function: &function}))
	}
	result := func(watch *settingReadback, reference model.MsgCounterType, code model.ErrorNumberType) {
		watch.sending(frame(model.CmdClassifierTypeResult, &server, &client, 1, reference,
			model.CmdType{ResultData: &model.ResultDataType{ErrorNumber: &code}}))
	}
	reply := func(watch *settingReadback, kind model.CmdClassifierType, from, to *model.FeatureAddressType, reference model.MsgCounterType, cmd model.CmdType) {
		watch.sent(frame(kind, from, to, 2, reference, cmd))
	}
	for _, test := range []struct {
		name   string
		before func(*settingReadback)
		kind   model.CmdClassifierType
		from   *model.FeatureAddressType
		to     *model.FeatureAddressType
		ref    model.MsgCounterType
		data   model.CmdType
	}{
		{"read before acceptance", func(watch *settingReadback) { read(watch, &client, &server, 3, state) }, model.CmdClassifierTypeReply, &server, &client, 3, stateData},
		{"notification", nil, model.CmdClassifierTypeNotify, &server, &client, 4, stateData},
		{"server device", nil, model.CmdClassifierTypeReply, otherDevice(server), &client, 4, stateData},
		{"server entity", nil, model.CmdClassifierTypeReply, otherEntity(server), &client, 4, stateData},
		{"server feature", nil, model.CmdClassifierTypeReply, otherFeature(server), &client, 4, stateData},
		{"client device", nil, model.CmdClassifierTypeReply, &server, otherDevice(client), 4, stateData},
		{"client entity", nil, model.CmdClassifierTypeReply, &server, otherEntity(client), 4, stateData},
		{"client feature", nil, model.CmdClassifierTypeReply, &server, otherFeature(client), 4, stateData},
		{"another counter", nil, model.CmdClassifierTypeReply, &server, &client, 5, stateData},
		{"another function", nil, model.CmdClassifierTypeReply, &server, &client, 4, overrunData},
	} {
		t.Run(test.name, func(t *testing.T) {
			watch := newSettingReadback(server.String(), overrun, state)
			watch.received(frame(model.CmdClassifierTypeWrite, &client, &server, 1, 0, overrunData))
			result(watch, 2, 0)
			result(watch, 1, model.ErrorNumberTypeCommandRejected)
			if watch.approved {
				t.Fatal("an unrelated or refused result approved the write")
			}
			if test.before != nil {
				test.before(watch)
			}
			result(watch, 1, 0)
			read(watch, &client, &server, 2, overrun)
			read(watch, &client, &server, 4, state)
			reply(watch, model.CmdClassifierTypeReply, &server, &client, 2, overrunData)
			reply(watch, test.kind, test.from, test.to, test.ref, test.data)
			select {
			case <-watch.done:
				t.Fatal("readback completed before the second addressed reply")
			default:
			}
			reply(watch, model.CmdClassifierTypeReply, &server, &client, 4, stateData)
			select {
			case <-watch.done:
			default:
				t.Fatalf("readback incomplete after both addressed replies: approved=%v, reads=%v, outstanding=%v", watch.approved, watch.reads, watch.remaining)
			}
		})
	}
}

// settingReadback observes the addressed read and reply on one SHIP link.
// A reply to a read issued before the accepted write cannot release the wait.
type settingReadback struct {
	mu        sync.Mutex
	server    string
	client    string
	write     *model.MsgCounterType
	approved  bool
	remaining map[model.FunctionType]bool
	reads     map[model.MsgCounterType]model.FunctionType
	done      chan struct{}
}

func newSettingReadback(server string, functions ...model.FunctionType) *settingReadback {
	readback := &settingReadback{
		server: server, remaining: make(map[model.FunctionType]bool, len(functions)),
		reads: make(map[model.MsgCounterType]model.FunctionType), done: make(chan struct{}),
	}
	for _, function := range functions {
		readback.remaining[function] = true
	}
	return readback
}

func settingDatagram(payload []byte) (model.DatagramType, bool) {
	var frame model.Datagram
	err := json.Unmarshal(payload, &frame)
	header := frame.Datagram.Header
	return frame.Datagram, err == nil && header.CmdClassifier != nil && header.AddressSource != nil && header.AddressDestination != nil
}

func (readback *settingReadback) received(payload []byte) {
	frame, ok := settingDatagram(payload)
	header := frame.Header
	if !ok || header.MsgCounter == nil || header.AddressDestination.String() != readback.server {
		return
	}
	readback.mu.Lock()
	defer readback.mu.Unlock()
	switch *header.CmdClassifier {
	case model.CmdClassifierTypeWrite:
		if readback.write == nil {
			readback.write, readback.client = header.MsgCounter, header.AddressSource.String()
		}
	case model.CmdClassifierTypeRead:
		if !readback.approved || header.AddressSource.String() != readback.client {
			return
		}
		for _, cmd := range frame.Payload.Cmd {
			if cmd.Function != nil && readback.remaining[*cmd.Function] {
				readback.reads[*header.MsgCounter] = *cmd.Function
				continue
			}
			data, err := cmd.Data()
			if err == nil && data.Function != nil && readback.remaining[*data.Function] {
				readback.reads[*header.MsgCounter] = *data.Function
			}
		}
	}
}

func (readback *settingReadback) sending(payload []byte) {
	frame, ok := settingDatagram(payload)
	header := frame.Header
	if !ok || *header.CmdClassifier != model.CmdClassifierTypeResult || header.MsgCounterReference == nil ||
		header.AddressSource.String() != readback.server {
		return
	}
	readback.mu.Lock()
	defer readback.mu.Unlock()
	if readback.write == nil || *readback.write != *header.MsgCounterReference || header.AddressDestination.String() != readback.client {
		return
	}
	for _, cmd := range frame.Payload.Cmd {
		if cmd.ResultData != nil && cmd.ResultData.ErrorNumber != nil && *cmd.ResultData.ErrorNumber == 0 {
			readback.approved = true
		}
	}
}

func (readback *settingReadback) sent(payload []byte) {
	frame, ok := settingDatagram(payload)
	header := frame.Header
	if !ok || *header.CmdClassifier != model.CmdClassifierTypeReply || header.MsgCounterReference == nil ||
		header.AddressSource.String() != readback.server {
		return
	}
	readback.mu.Lock()
	defer readback.mu.Unlock()
	function, observed := readback.reads[*header.MsgCounterReference]
	if !observed || !readback.remaining[function] || header.AddressDestination.String() != readback.client {
		return
	}
	for _, cmd := range frame.Payload.Cmd {
		data, err := cmd.Data()
		if err == nil && data.Function != nil && *data.Function == function {
			delete(readback.remaining, function)
			if len(readback.remaining) == 0 {
				close(readback.done)
			}
			return
		}
	}
}

func (h *settingHost) watchReadback(t *testing.T, link *identityLink, feature spineapi.FeatureLocalInterface, functions ...model.FunctionType) func() semdriver.SemanticCut {
	t.Helper()
	if link == nil || h.peer.currentLink() != link {
		t.Fatal("the observation's synthetic link is no longer current")
	}
	writes := h.peer.writes.Load()
	readback := newSettingReadback(feature.Address().String(), functions...)
	link.readback.Store(readback)
	return func() semdriver.SemanticCut {
		t.Helper()
		defer link.readback.Store(nil)
		deadline, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		defer cancel()
		select {
		case <-readback.done:
		case <-link.closed:
			t.Fatal("synthetic link closed before the write readback")
		case <-deadline.Done():
			t.Fatalf("no addressed write readback for %v: %v", functions, deadline.Err())
		}
		awaitIdentity(t, deadline, "synthetic write notifications sent", func() bool {
			return h.peer.completed.Load() == writes+1
		})
		return h.publicationCut(t, link, deadline)
	}
}

// The grid notification follows the write's notifications and read replies on
// the same link. Its value in the semantic cut witnesses their processing by
// the host's ordered SPINE event consumer without counting candidate revisions.
func (h *settingHost) publicationCut(t *testing.T, link *identityLink, deadline context.Context) semdriver.SemanticCut {
	t.Helper()
	if link == nil || h.peer.currentLink() != link {
		t.Fatal("no current synthetic link for the publication cut")
	}
	grid := h.peer.grid
	awaitIdentity(t, deadline, "grid observation subscription on the synthetic link", func() bool {
		remote := h.peer.local.RemoteDeviceForSki(link.ski)
		for _, entry := range h.peer.local.SubscriptionManager().SubscriptionsOnFeature(*grid.Address()) {
			if remote != nil && entry.ClientFeature.Device() == remote && h.peer.currentLink() == link {
				return true
			}
		}
		return false
	})
	h.marker++
	data := grid.DataCopy(model.FunctionTypeDeviceConfigurationKeyValueListData).(*model.DeviceConfigurationKeyValueListDataType)
	data.DeviceConfigurationKeyValueData[0].Value.ScaledNumber = settingScaled(h.marker, -2)
	grid.SetData(model.FunctionTypeDeviceConfigurationKeyValueListData, data)
	var cut semdriver.SemanticCut
	awaitIdentity(t, deadline, "grid notification published after the readback", func() bool {
		cut = h.capture(t)
		return h.peer.currentLink() == link && hasPublishedSetting(cut, "infrastructure.limit.pv_curtailment_factor", strconv.FormatInt(h.marker, 10)+"e-4")
	})
	return cut
}

func (h *settingHost) readySettingCut(t *testing.T, link *identityLink) semdriver.SemanticCut {
	t.Helper()
	deadline, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	return h.publicationCut(t, link, deadline)
}

func requirePublishedSetting(t *testing.T, cut semdriver.SemanticCut, factID, want string) {
	t.Helper()
	if !hasPublishedSetting(cut, factID, want) {
		t.Fatalf("readback cut did not publish %s = %s", factID, want)
	}
}

func requirePresentSetting(t *testing.T, cut semdriver.SemanticCut, factID, want string) {
	t.Helper()
	for _, snapshot := range cut.Snapshots {
		for _, capability := range snapshot.Capabilities {
			if capability.Availability != semreg.AvailabilityAvailable {
				continue
			}
			for _, field := range capability.Constraints {
				if string(field.ID) != factID || field.Value.Quantity == nil {
					continue
				}
				number := field.Value.Quantity.Number
				if number.Coefficient+"e"+strconv.Itoa(int(number.Exponent10)) == want {
					return
				}
			}
		}
	}
	t.Fatalf("readback cut did not publish %s present value = %s", factID, want)
}

func (h *settingHost) requireNotSent(t *testing.T, request semdriver.OperationRequest, reason string) {
	t.Helper()
	writes := h.peer.writes.Load()
	result := h.dispatch(t, request)
	if result.Delivery != operation.DeliveryNotSent || !strings.HasSuffix(result.Reason, reason) || h.peer.writes.Load() != writes {
		t.Fatalf("%s = %+v, want %s before any peer write", request.Operation.ID, result, reason)
	}
}

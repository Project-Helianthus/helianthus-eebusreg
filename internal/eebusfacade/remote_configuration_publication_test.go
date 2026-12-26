package eebusfacade

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	rows "github.com/Project-Helianthus/helianthus-eebusreg/driver/rows/inbound"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/manifestresult"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

func TestManagedConfigurationKeepsNativeScaledNumberAndSession(t *testing.T) {
	var publications int
	rig := newUseCaseRig(t, "configuration-publication", strings.Repeat("a", 40), 3, announceBoth(scenarioRange(1), nil),
		func(*remoteUseCases, string) { publications++ })
	feature := rig.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	name := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	valueType := spinemodel.DeviceConfigurationKeyValueTypeTypeScaledNumber
	unit := spinemodel.UnitOfMeasurementTypepct
	description := rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
		&spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
			DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
				{KeyId: &key, KeyName: &name, ValueType: &valueType, Unit: &unit},
			},
		}, spinemodel.CmdClassifierTypeReply)
	coefficient, exponent := spinemodel.NumberType(123456789012345678), spinemodel.ScaleType(-16)
	sample := rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
		&spinemodel.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{
				{KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{
					ScaledNumber: &spinemodel.ScaledNumberType{Number: &coefficient, Scale: &exponent},
				}},
			},
		}, spinemodel.CmdClassifierTypeReply)
	rig.publishDirect(t, description)
	rig.publishDirect(t, sample)
	got := rig.useCases.qualifiedReadings(rig.observation(true)).Configuration
	if len(got) != 1 {
		t.Fatalf("qualified observations = %d, want 1", len(got))
	}
	value := got[0]
	if value.Coefficient != int64(coefficient) || value.Scale != int8(exponent) ||
		value.Feature != uint64(*feature.Address().Feature) || value.Key != uint64(key) ||
		value.Generation != 1 || value.Carrier != RemoteMonitoringSourceReply ||
		!value.ObservedAt.Equal(rig.clock.Now()) {
		t.Fatalf("native value = %+v, want the exact scaled reply, source address and session", value)
	}

	for _, entity := range rig.useCases.remotes[rig.ski].entities {
		entity.entityType = "CEM"
	}
	relayed := rig.useCases.qualifiedReadings(rig.observation(true)).Configuration
	if len(relayed) != 1 || relayed[0].EntityType != "CEM" || relayed[0].Actor != "GridConnectionPoint" {
		t.Fatalf("qualified CEM surrogate = %+v", relayed)
	}
	for _, entity := range rig.useCases.remotes[rig.ski].entities {
		entity.entityType = "Inverter"
	}
	if got := rig.useCases.qualifiedReadings(rig.observation(true)).Configuration; len(got) != 0 {
		t.Fatalf("incompatible role carrier supplied %d authoritative observations", len(got))
	}
	for _, entity := range rig.useCases.remotes[rig.ski].entities {
		entity.entityType = "GridConnectionPointOfPremises"
	}
	unpaired := rig.observation(true)
	unpaired.Paired = false
	if got := rig.useCases.qualifiedReadings(unpaired).Configuration; len(got) != 0 {
		t.Fatalf("unpaired peer supplied %d authoritative observations", len(got))
	}
	rig.sessions.set(2, true)
	rig.publishDirect(t, sample)
	if got := rig.useCases.qualifiedReadings(rig.observation(true)).Configuration; len(got) != 0 {
		t.Fatalf("new connection reused a stale configuration description or scenario: %d observations", len(got))
	}
	announcement := new(spinemodel.NodeManagementUseCaseDataType)
	announceBoth(scenarioRange(1), nil)(announcement, *feature.Address())
	rig.publishDirect(t, rig.useCaseEvent(announcement, spinemodel.CmdClassifierTypeReply))
	rig.publishDirect(t, description)
	if got := rig.useCases.qualifiedReadings(rig.observation(true)).Configuration; len(got) != 1 {
		t.Fatalf("new connection did not requalify: %+v", got)
	}
	before := publications
	rig.publishDirect(t, spineapi.EventPayload{
		EventType: spineapi.EventTypeEntityChange, ChangeType: spineapi.ElementChangeRemove,
		Ski: rig.ski, Device: rig.peer, Entity: rig.entity,
	})
	if publications != before+1 || len(rig.useCases.qualifiedReadings(rig.observation(true)).Configuration) != 0 {
		t.Fatal("removing the native entity did not publish its observed absence")
	}
}

func TestManagedConfigurationHasNoNativeTrustFallback(t *testing.T) {
	ski := strings.Repeat("a", 40)
	handler := &runtimeServiceHandler{
		observations: map[string]runtimeGraphObservation{
			ski: {RemoteSKI: ski, SessionState: "connected", SessionIndex: 1, Paired: true},
		},
		remoteSource: func(notice RemoteSourceNotice) { t.Fatalf("unqualified source notice: %+v", notice) },
	}
	useCases := &remoteUseCases{}
	handler.publishQualifiedReadings(useCases, ski)
	if observations := handler.remoteMonitoringObservations(); len(observations) != 1 || observations[0].Paired {
		t.Fatal("monitoring inherited unprojected trust without the trust owner")
	}

	handler.projectionRemotes = []string{strings.Repeat("b", 40)}
	handler.projectionCapture = func() trustAdminProjection {
		return trustAdminProjection{
			contract: trustAdminProjectionContract, revision: 1,
			remotes: []trustAdminRemoteProjection{{configuredIndex: 0, state: "paired", paired: true}},
		}
	}
	handler.publishQualifiedReadings(useCases, ski)
	if observations := handler.remoteMonitoringObservations(); len(observations) != 1 || observations[0].Paired {
		t.Fatal("monitoring inherited native trust from a different peer")
	}
}

func TestManagedChargingCommandsOrdinarySession(t *testing.T) {
	runManagedChargingCommands(t, false)
}

func TestManagedChargingSelectedSlotInverse(t *testing.T) {
	runManagedChargingCommands(t, true)
}

const chargingStepTimeout = 20 * time.Second

func runManagedChargingCommands(t *testing.T, selectedInverse bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
	defer cancel()
	var readback chargingSeriesReadback
	clock := chargingSessionClock{time.Now()}
	remote, commands, entity, pump, sessions := chargingCommandPeer(t, ctx, clock.Now, &readback, selectedInverse)
	const limits = spinemodel.FunctionTypeLoadControlLimitListData
	const series = spinemodel.FunctionTypeTimeSeriesListData
	instance := &gridFeedInInstance{initial: remote, commands: commands}
	instanceKey := "instance.charging"
	if selectedInverse {
		instanceKey = "alpha"
	}
	site := startManagedChargingSite(t, ctx, clock, instanceKey, instance)
	cancel()
	quantity := func(id, coef, unit string, exp int32) semreg.TypedField {
		return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: coef, Exponent10: exp}, Unit: semreg.DefinitionID(unit),
		}}}
	}
	var lastRequest semdriver.OperationRequest
	invoke := func(op, selector string, args []semreg.TypedField, delivery operation.DeliveryState) []spinemodel.CmdType {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
		defer cancel()
		cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, route := range cut.SettingRoutes {
			if string(route.Operation.ID) != op || !strings.HasSuffix(route.Owner.PathKey, selector) {
				continue
			}
			for _, snapshot := range cut.Snapshots {
				for _, capability := range snapshot.Capabilities {
					if capability.InstanceID != route.Route.CapabilityInstance {
						continue
					}
					request := semdriver.OperationRequest{AssetID: snapshot.AssetID, BindingID: capability.BindingID, CapabilityInstanceID: capability.InstanceID,
						Operation: route.Operation, Arguments: args, ExpectedSemanticRevision: snapshot.Revisions.Semantic, ExpectedCapabilityRevision: snapshot.Revisions.Capabilities,
						ExpectedCapabilityInstanceRevision: capability.Revision, ExpectedDriverGeneration: capability.DriverGeneration, ExpectedSourceEpochID: capability.SourceEpochID,
						Preconditions: []operation.Precondition{}, Timeout: time.Second,
					}
					if selectedInverse && route.Route.BindingID != request.BindingID {
						t.Fatalf("route binding %s differs from request binding %s", route.Route.BindingID, request.BindingID)
					}
					lastRequest = request
					result, err := instance.session.ScopedOperations().Invoke(ctx, request)
					writes := pump()
					wantWrites := 0
					if delivery == operation.DeliverySent {
						wantWrites = 1
					}
					if err != nil || ctx.Err() != nil || result.Delivery != delivery || len(writes) != wantWrites ||
						(readback.discard && result.KernelOutcome == operation.OutcomeApplied) {
						t.Fatalf("%s %s delivery = %+v, %v, want %s, native writes = %d, step context = %v", op, selector, result, err, delivery, len(writes), ctx.Err())
					}
					return writes
				}
			}
		}
		t.Fatalf("route or capability missing for %s %s", op, selector)
		return nil
	}
	if selectedInverse {
		const operationID = inboundCurve
		remove := []semreg.TypedField{
			{ID: "evse.coordination.curve.slots_present", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: util.Ptr(false)}},
			quantity("evse.coordination.key.series", "1", "unit.one", 0),
			quantity("evse.coordination.key.series_slot", "2", "unit.one", 0),
		}
		server := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeTimeSeries, spinemodel.RoleTypeServer)
		before := server.DataCopy(series).(*spinemodel.TimeSeriesListDataType)
		configureSyntheticChargingConnector(t, site, instance.session, false)
		invoke(operationID, "/1/2", remove, operation.DeliveryNotSent)
		configureSyntheticChargingConnector(t, site, instance.session, true)
		writes := invoke(operationID, "/1/2", remove, operation.DeliverySent)
		checkManagedChargingInverse(t, instanceKey, lastRequest, before, writes, readback)
		return
	}
	active := func(on bool) semreg.TypedField {
		return semreg.TypedField{ID: "evse.limit.allocated_current_phase_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &on}}
	}
	phaseData := func() *spinemodel.LoadControlLimitListDataType {
		return entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer).DataCopy(limits).(*spinemodel.LoadControlLimitListDataType)
	}
	changed := invoke(inboundAllocation, "/7/a", []semreg.TypedField{quantity("evse.limit.allocated_current_phase", "13", "unit.ampere", 0), active(true)}, operation.DeliverySent)
	written, found := rows.ReadPhaseLimit(*phaseData(), 7)
	if changed[0].LoadControlLimitListData == nil || !found || written.Value.GetValue() != 13 {
		t.Fatalf("new phase current was not written: %+v, readback %+v", changed, written)
	}
	for _, on := range []bool{true, false} {
		args := []semreg.TypedField{active(on)}
		if on {
			args = append([]semreg.TypedField{quantity("evse.limit.allocated_current_phase", "12", "unit.ampere", 0)}, args...)
		}
		writes := invoke(inboundAllocation, "/7/a", args, operation.DeliverySent)
		if writes[0].LoadControlLimitListData == nil || len(writes[0].LoadControlLimitListData.LoadControlLimitData) != 1 ||
			remoteDeref(writes[0].LoadControlLimitListData.LoadControlLimitData[0].LimitId) != 7 {
			t.Fatalf("wrong LoadControl write: %+v", writes)
		}
		phase, ok := rows.ReadPhaseLimit(*phaseData(), 7)
		other, siblingFound := rows.ReadPhaseLimit(*phaseData(), 8)
		if !ok || phase.IsLimitActive == nil || *phase.IsLimitActive != on || !siblingFound || remoteDeref(other.IsLimitActive) || other.Value.GetValue() != 13 {
			t.Fatalf("phase readback = %+v, sibling = %+v", phase, other)
		}
	}
	recommendation := []semreg.TypedField{
		quantity("evse.limit.recommended_current_phase", "1", "unit.ampere", 1),
		{ID: "evse.limit.recommended_current_phase_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: util.Ptr(true)}},
	}
	recommended := invoke(inboundRecommendation, "/9/a", recommendation, operation.DeliverySent)
	if recommended[0].LoadControlLimitListData == nil ||
		len(recommended[0].LoadControlLimitListData.LoadControlLimitData) != 1 ||
		remoteDeref(recommended[0].LoadControlLimitListData.LoadControlLimitData[0].LimitId) != 9 {
		t.Fatalf("wrong recommendation write: %+v", recommended)
	}
	args := []semreg.TypedField{quantity("energy.series.slot_duration", "6", "unit.second", 2), quantity("energy.series.slot_power_nominal", "31", "unit.watt", 2)}
	invoke(inboundSeries, "/7/3", args, operation.DeliveryNotSent)
	args[1].ID = "energy.series.slot_power_maximum"
	wrongSeries := "8"
	wrong := append([]semreg.TypedField{{ID: "energy.series.identifier", Value: semreg.Value{Kind: semreg.ValueText, Text: &wrongSeries}}}, args...)
	invoke(inboundSeries, "/7/3", wrong, operation.DeliveryNotSent)
	writes := invoke(inboundSeries, "/7/3", args, operation.DeliverySent)
	if writes[0].TimeSeriesListData == nil || len(writes[0].TimeSeriesListData.TimeSeriesData) != 1 ||
		remoteDeref(writes[0].TimeSeriesListData.TimeSeriesData[0].TimeSeriesId) != 7 {
		t.Fatalf("wrong TimeSeries write: %+v", writes)
	}
	observed := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeTimeSeries, spinemodel.RoleTypeServer).DataCopy(series).(*spinemodel.TimeSeriesListDataType)
	target, ok := rows.ReadSeriesSlot(*observed, 7, 3)
	sameSeries, kept := rows.ReadSeriesSlot(*observed, 7, 4)
	otherSeries, otherKept := rows.ReadSeriesSlot(*observed, 8, 3)
	if !ok || target.MaxValue.GetValue() != 3100 || remoteDeref(target.Duration) != "PT600S" ||
		!kept || sameSeries.MaxValue.GetValue() != 2200 || !otherKept || otherSeries.MaxValue.GetValue() != 1800 {
		t.Fatalf("selected and sibling readback = %+v", observed)
	}
	sessions.set(2, true)
	invoke(inboundSeries, "/7/3", args, operation.DeliveryNotSent)
	sessions.set(1, true)
	const withdraw = "evse.operation.change_vehicle_power_curve"
	remove := []semreg.TypedField{
		{ID: "evse.coordination.curve.slots_present", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: util.Ptr(false)}},
		quantity("evse.coordination.key.series", "7", "unit.one", 0),
		quantity("evse.coordination.key.series_slot", "3", "unit.one", 0),
	}
	invoke(withdraw, "/7/3", remove, operation.DeliveryNotSent)
	configureSyntheticChargingConnector(t, site, instance.session, false)
	remove[1] = quantity("evse.coordination.key.series", "8", "unit.one", 0)
	invoke(withdraw, "/7/3", remove, operation.DeliveryNotSent)
	remove[1] = quantity("evse.coordination.key.series", "7", "unit.one", 0)
	remove[2] = quantity("evse.coordination.key.series_slot", "4", "unit.one", 0)
	invoke(withdraw, "/7/3", remove, operation.DeliveryNotSent)
	remove[2] = quantity("evse.coordination.key.series_slot", "3", "unit.one", 0)
	inverse := invoke(withdraw, "/7/3", remove, operation.DeliverySent)[0]
	if len(inverse.Filter) != 1 {
		t.Fatalf("slot withdrawal filter = %+v", inverse.Filter)
	}
	filter := inverse.Filter[0]
	selector := filter.TimeSeriesListDataSelectors
	if inverse.TimeSeriesListData == nil || len(inverse.TimeSeriesListData.TimeSeriesData) != 0 ||
		filter.CmdControl == nil || filter.CmdControl.Delete == nil || selector == nil ||
		selector.TimeSeriesId == nil || *selector.TimeSeriesId != 7 ||
		selector.TimeSeriesSlotId == nil || *selector.TimeSeriesSlotId != 3 ||
		filter.TimeSeriesDataElements == nil || filter.TimeSeriesDataElements.TimeSeriesSlot == nil {
		t.Fatalf("wrong TimeSeries slot withdrawal: %+v", inverse)
	}
	want := *observed
	want.TimeSeriesData = append([]spinemodel.TimeSeriesDataType(nil), observed.TimeSeriesData...)
	want.TimeSeriesData[0].TimeSeriesSlot = []spinemodel.TimeSeriesSlotType{sameSeries}
	got := entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeTimeSeries, spinemodel.RoleTypeServer).DataCopy(series)
	if !reflect.DeepEqual(got, &want) || !reflect.DeepEqual(readback.reply, &want) {
		t.Fatalf("withdrawal readback = %+v, wire reply = %+v, want %+v", got, readback.reply, &want)
	}
	readback.discard = true
	remove[2] = quantity("evse.coordination.key.series_slot", "4", "unit.one", 0)
	invoke(withdraw, "/7/4", remove, operation.DeliverySent)
	if readback.reply != nil || readback.discarded != 1 {
		t.Fatalf("missing-readback case got reply %+v and discarded %d", readback.reply, readback.discarded)
	}
	invoke(withdraw, "/7/4", remove, operation.DeliveryNotSent)

}

func startManagedChargingSite(t *testing.T, ctx context.Context, clock chargingSessionClock, instanceKey string, instance *gridFeedInInstance) *host.Site {
	t.Helper()
	site, err := host.Open(ctx, host.Config{InstallationKey: "installation.charging", BridgeID: "bridge.charging", StateDir: t.TempDir(), Clock: clock,
		Instances: []host.InstanceConfig{{Kind: gridFeedInDriverKind, Instance: semdriver.InstanceKey(instanceKey), Enabled: true}}}, gridFeedInFactory{instance})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Closing the host can withdraw its publications after the scenario ends.
		closeCtx, cancelClose := context.WithTimeout(context.Background(), chargingStepTimeout)
		defer cancelClose()
		if err := site.Close(closeCtx); err != nil {
			t.Errorf("close charging site: %v", err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return site
}

func checkManagedChargingInverse(t *testing.T, instance string, request semdriver.OperationRequest, before *spinemodel.TimeSeriesListDataType, writes []spinemodel.CmdType, wire chargingSeriesReadback) {
	t.Helper()
	if len(writes) != 1 || wire.write == nil || wire.read == nil || wire.response == nil || wire.reply == nil ||
		len(before.TimeSeriesData) != 1 || len(wire.reply.TimeSeriesData) != 1 {
		t.Fatalf("incomplete selected-slot exchange: writes=%v wire=%+v before=%+v", writes, wire, before)
	}
	cmd := writes[0]
	if len(cmd.Filter) != 1 || cmd.TimeSeriesListData == nil || len(cmd.TimeSeriesListData.TimeSeriesData) != 0 {
		t.Fatalf("unexpected inverse command: %+v", cmd)
	}
	filter := cmd.Filter[0]
	selector := filter.TimeSeriesListDataSelectors
	if selector == nil || filter.CmdControl == nil || filter.TimeSeriesDataElements == nil {
		t.Fatalf("inverse omitted slot selection: %+v", filter)
	}
	prior, after := before.TimeSeriesData[0], wire.reply.TimeSeriesData[0]
	want := prior
	want.TimeSeriesSlot = want.TimeSeriesSlot[:1]
	_, present := rows.ReadSeriesSlot(*wire.reply, 1, 2)
	slotMarked := filter.TimeSeriesDataElements.TimeSeriesSlot != nil
	complete := reflect.DeepEqual(after, want)
	fresh := wire.read.MsgCounter != nil && wire.write.MsgCounter != nil &&
		*wire.read.MsgCounter > *wire.write.MsgCounter && wire.response.MsgCounterReference != nil &&
		*wire.response.MsgCounterReference == *wire.read.MsgCounter
	destination := func(address *spinemodel.FeatureAddressType) map[string]any {
		entity, _ := remoteEntityKey(address.Entity)
		return map[string]any{"driver_instance": instance, "remote_device": remoteDeref(address.Device),
			"entity": entity, "feature": remoteDeref(address.Feature)}
	}
	target := destination(wire.write.AddressDestination)
	if !fresh || !complete || present || !slotMarked || filter.CmdControl.Delete == nil || filter.CmdControl.Partial != nil ||
		remoteDeref(selector.TimeSeriesId) != 1 || remoteDeref(selector.TimeSeriesSlotId) != 2 ||
		request.BindingID == "" || request.ExpectedDriverGeneration != "1" ||
		remoteDeref(cmd.Function) != spinemodel.FunctionTypeTimeSeriesListData ||
		wire.readFunction != spinemodel.FunctionTypeTimeSeriesListData ||
		!reflect.DeepEqual(target, map[string]any{"driver_instance": "alpha", "remote_device": spinemodel.AddressDeviceType("d:_n:cevc-peer"), "entity": []uint64{1}, "feature": spinemodel.AddressFeatureType(7)}) ||
		!reflect.DeepEqual(target, destination(wire.read.AddressDestination)) || !reflect.DeepEqual(target, destination(wire.response.AddressSource)) {
		t.Fatalf("wrong selected-slot inverse: command=%+v wire=%+v request=%+v", cmd, wire, request)
	}
	caseID := os.Getenv("MANIFEST_CASE")
	if caseID != "cevc-selected-slot-inverse" {
		return
	}
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	slots := func(data spinemodel.TimeSeriesDataType) []map[string]any {
		out := make([]map[string]any, 0, len(data.TimeSeriesSlot))
		for _, slot := range data.TimeSeriesSlot {
			fields := map[string]any{"id": remoteDeref(slot.TimeSeriesSlotId), "duration": remoteDeref(slot.Duration)}
			if slot.MaxValue != nil {
				fields["max_watts"] = slot.MaxValue.GetValue()
			}
			if slot.Value != nil {
				fields["value_watts"] = slot.Value.GetValue()
			}
			out = append(out, fields)
		}
		return out
	}
	arguments := make(map[string]any)
	for _, field := range request.Arguments {
		if field.Value.Boolean != nil {
			arguments[string(field.ID)] = *field.Value.Boolean
		} else {
			arguments[string(field.ID)] = json.Number(field.Value.Quantity.Number.Coefficient)
		}
	}
	// The released operand names the one qualified synthetic route binding.
	const binding = "binding-1"
	generation := string(request.ExpectedDriverGeneration)
	raw := encode(map[string]any{"operation": request.Operation.ID, "arguments": arguments})
	state := encode(map[string]any{
		"address": target, "binding": binding, "bound": true, "current_observed": true,
		"generation": generation, "qualified": true, "writeable": true,
		"series": []map[string]any{{"id": remoteDeref(prior.TimeSeriesId), "slots": slots(prior),
			"start": remoteDeref(prior.TimePeriod.StartTime), "end": remoteDeref(prior.TimePeriod.EndTime)}},
	})
	fields := map[string]any{
		"inverse.write_count": strconv.Itoa(len(writes)), "inverse.classifier": remoteDeref(wire.write.CmdClassifier),
		"inverse.destination": target, "inverse.function": remoteDeref(cmd.Function),
		"inverse.delete":              strconv.FormatBool(filter.CmdControl.Delete != nil),
		"inverse.partial_update":      strconv.FormatBool(filter.CmdControl.Partial != nil),
		"inverse.selectors":           map[string]any{"timeSeriesId": remoteDeref(selector.TimeSeriesId), "timeSeriesSlotId": remoteDeref(selector.TimeSeriesSlotId)},
		"inverse.slot_element_marked": strconv.FormatBool(slotMarked),
		"readback.classifier":         remoteDeref(wire.read.CmdClassifier), "readback.function": wire.readFunction,
		"readback.destination": destination(wire.read.AddressDestination), "readback.reply_source": destination(wire.response.AddressSource),
		"readback.fresh_after_inverse": strconv.FormatBool(fresh), "readback.complete_selected_series": strconv.FormatBool(complete),
		"readback.binding": binding, "readback.generation": generation,
		"readback.series": strconv.FormatUint(uint64(remoteDeref(after.TimeSeriesId)), 10),
		"readback.start":  remoteDeref(after.TimePeriod.StartTime), "readback.end": remoteDeref(after.TimePeriod.EndTime),
		"readback.slots": slots(after), "readback.selected_slot_present": strconv.FormatBool(present),
	}
	var expected map[string]string
	if err := json.Unmarshal([]byte(os.Getenv("MANIFEST_PINNED_FIELDS")), &expected); err != nil {
		t.Fatal(err)
	}
	receipt := manifestresult.New(caseID)
	for field, observed := range fields {
		var expectedValue any = expected[field]
		switch observed.(type) {
		case map[string]any, []map[string]any:
			expectedValue = json.RawMessage(expected[field])
		}
		receipt.Logf(t, "MANIFEST_FIELD %s", encode(map[string]any{"field": field, "expected": expectedValue, "observed": observed}))
	}
	t.Logf("MANIFEST_INPUT raw=%s state=%s", raw, state)
	t.Logf("MANIFEST_RESULT case=%s row=%s assertion=%s", caseID, os.Getenv("MANIFEST_ROW"), os.Getenv("MANIFEST_ASSERTION"))
	receipt.Record(t)
}

type chargingSessionClock struct{ time.Time }

func (c chargingSessionClock) Now() time.Time                       { return c.Time }
func (chargingSessionClock) Sample() (uint64, error)                { return 1, nil }
func (chargingSessionClock) Anchor(uint64) ([]byte, error)          { return []byte{1}, nil }
func (chargingSessionClock) Elapsed([]byte, uint64) (uint64, error) { return 0, nil }

func configureSyntheticChargingConnector(t *testing.T, site *host.Site, session semdriver.Session, separateVehicle bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), chargingStepTimeout)
	defer cancel()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[semreg.DefinitionID]semreg.Resource{}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			nodes[resource.Kind] = resource
		}
	}
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := session.Prepare(func(batch *semreg.PublicationBatch) {
		evse, connector := nodes["resource.evse"], nodes["resource.connector"]
		basis := evse.Anchor.Evidence
		batch.RelationUpserts = []semreg.RelationInstance{{
			Definition: semreg.PackElement(semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}, ID: "evse.relation.evse_connector", Version: "1.0.0"}),
			From:       evse.ResourceID, To: connector.ResourceID, State: semreg.LinkQualified,
			BasisClass: semreg.RelationConfiguration, Basis: basis, Revision: "1",
			Origin: semreg.OriginRef{OriginID: "origin.synthetic-topology", Kind: semreg.OriginOperator, Evidence: basis},
		}}
		if separateVehicle {
			relation := batch.RelationUpserts[0]
			relation.Definition.ID = "evse.relation.connector_vehicle"
			relation.From, relation.To = connector.ResourceID, nodes["resource.vehicle"].ResourceID
			batch.RelationUpserts = []semreg.RelationInstance{relation}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Stage(batch); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

type chargingSeriesReadback struct {
	phaseMaximum          int
	useCases              *remoteUseCases
	discard               bool
	discarded             int
	reply                 *spinemodel.TimeSeriesListDataType
	write, read, response *spinemodel.HeaderType
	readFunction          spinemodel.FunctionType
}

func seedChargingCommandFeatures(ev spineapi.EntityLocalInterface, selectedInverse bool) {
	const (
		limits             = spinemodel.FunctionTypeLoadControlLimitListData
		limitDescriptions  = spinemodel.FunctionTypeLoadControlLimitDescriptionListData
		series             = spinemodel.FunctionTypeTimeSeriesListData
		seriesDescriptions = spinemodel.FunctionTypeTimeSeriesDescriptionListData
	)
	seed := func(kind spinemodel.FeatureTypeType, fn spinemodel.FunctionType, current any, desc spinemodel.FunctionType, catalog any) {
		id := ev.NextFeatureId()
		if selectedInverse && kind == spinemodel.FeatureTypeTypeTimeSeries {
			id = 7
		}
		feature := spine.NewFeatureLocal(id, ev, kind, spinemodel.RoleTypeServer)
		feature.AddFunctionType(fn, true, fn != inboundParameters)
		feature.SetData(fn, current)
		if catalog != nil {
			feature.AddFunctionType(desc, true, false)
			feature.SetData(desc, catalog)
		}
		ev.AddFeature(feature)
	}
	var descriptions spinemodel.LoadControlLimitDescriptionListDataType
	var initial spinemodel.LoadControlLimitListDataType
	var parameters spinemodel.ElectricalConnectionParameterDescriptionListDataType
	for index, phase := range []spinemodel.ElectricalConnectionPhaseNameType{"a", "b"} {
		id := spinemodel.LoadControlLimitIdType(index + 7)
		measurement := spinemodel.MeasurementIdType(index + 10)
		descriptions.LoadControlLimitDescriptionData = append(descriptions.LoadControlLimitDescriptionData, spinemodel.LoadControlLimitDescriptionDataType{
			LimitId: &id, MeasurementId: &measurement, LimitCategory: util.Ptr(spinemodel.LoadControlCategoryType("obligation")),
			LimitType: util.Ptr(spinemodel.LoadControlLimitTypeTypeMaxValueLimit), ScopeType: util.Ptr(spinemodel.ScopeTypeType("overloadProtection")), Unit: util.Ptr(spinemodel.UnitOfMeasurementTypeA),
		})
		initial.LoadControlLimitData = append(initial.LoadControlLimitData, spinemodel.LoadControlLimitDataType{
			LimitId: &id, IsLimitActive: util.Ptr(false), IsLimitChangeable: util.Ptr(true), Value: spinemodel.NewScaledNumberType(float64(index + 12)),
		})
		parameters.ElectricalConnectionParameterDescriptionData = append(parameters.ElectricalConnectionParameterDescriptionData, spinemodel.ElectricalConnectionParameterDescriptionDataType{
			ParameterId: util.Ptr(spinemodel.ElectricalConnectionParameterIdType(index)), MeasurementId: &measurement, AcMeasuredPhases: &phase,
		})
	}
	recommendationID := spinemodel.LoadControlLimitIdType(9)
	recommendation := descriptions.LoadControlLimitDescriptionData[0]
	recommendation.LimitId = &recommendationID
	recommendation.LimitCategory = util.Ptr(spinemodel.LoadControlCategoryType("recommendation"))
	recommendation.ScopeType = util.Ptr(spinemodel.ScopeTypeType("selfConsumption"))
	descriptions.LoadControlLimitDescriptionData = append(descriptions.LoadControlLimitDescriptionData, recommendation)
	initial.LoadControlLimitData = append(initial.LoadControlLimitData, spinemodel.LoadControlLimitDataType{
		LimitId: &recommendationID, IsLimitActive: util.Ptr(false), IsLimitChangeable: util.Ptr(true), Value: spinemodel.NewScaledNumberType(10),
	})
	seed(spinemodel.FeatureTypeTypeLoadControl, limits, &initial, limitDescriptions, &descriptions)
	seed(spinemodel.FeatureTypeTypeElectricalConnection, inboundParameters, &parameters, "", nil)
	slot := func(id spinemodel.TimeSeriesSlotIdType, value float64) spinemodel.TimeSeriesSlotType {
		return spinemodel.TimeSeriesSlotType{TimeSeriesSlotId: &id, Duration: util.Ptr(spinemodel.DurationType("PT300S")), MaxValue: spinemodel.NewScaledNumberType(value)}
	}
	selected, sibling := slot(3, 1800), slot(4, 2200)
	period := &spinemodel.TimePeriodType{StartTime: util.Ptr(spinemodel.AbsoluteOrRelativeTimeType("PT0S"))}
	nativeSeries := &spinemodel.TimeSeriesListDataType{TimeSeriesData: []spinemodel.TimeSeriesDataType{
		{TimeSeriesId: util.Ptr(spinemodel.TimeSeriesIdType(7)), TimePeriod: period, TimeSeriesSlot: []spinemodel.TimeSeriesSlotType{selected, sibling}},
		{TimeSeriesId: util.Ptr(spinemodel.TimeSeriesIdType(8)), TimePeriod: period, TimeSeriesSlot: []spinemodel.TimeSeriesSlotType{selected}},
	}}
	seriesID := spinemodel.TimeSeriesIdType(7)
	if selectedInverse {
		seriesID = 1
		period.EndTime = util.Ptr(spinemodel.AbsoluteOrRelativeTimeType("PT1H"))
		selected, sibling = slot(2, 500), slot(1, 1000)
		selected.Duration, sibling.Duration = util.Ptr(spinemodel.DurationType("PT15M")), util.Ptr(spinemodel.DurationType("PT15M"))
		sibling.Value = spinemodel.NewScaledNumberType(40)
		nativeSeries.TimeSeriesData = []spinemodel.TimeSeriesDataType{
			{TimeSeriesId: &seriesID, TimePeriod: period, TimeSeriesSlot: []spinemodel.TimeSeriesSlotType{sibling, selected}},
		}
	}
	seed(spinemodel.FeatureTypeTypeTimeSeries, series, nativeSeries, seriesDescriptions, &spinemodel.TimeSeriesDescriptionListDataType{
		TimeSeriesDescriptionData: []spinemodel.TimeSeriesDescriptionDataType{{TimeSeriesId: &seriesID,
			TimeSeriesType: util.Ptr(spinemodel.TimeSeriesTypeTypeConstraints), TimeSeriesWriteable: util.Ptr(true), Unit: util.Ptr(spinemodel.UnitOfMeasurementTypeW)}},
	})
}

func chargingCommandPeer(t *testing.T, ctx context.Context, now func() time.Time, readback *chargingSeriesReadback, selectedInverse bool) (inbound.Remote, []QualifiedInboundCommand, spineapi.EntityRemoteInterface, func() []spinemodel.CmdType, *useCaseSessions) {
	t.Helper()
	const ski = "synthetic-ev"
	const series = spinemodel.FunctionTypeTimeSeriesListData
	address := []spinemodel.AddressEntityType{1, 2}
	connectorAddress := []spinemodel.AddressEntityType{1}
	peerAddress := "d:_n:synthetic-ev"
	if selectedInverse {
		address = []spinemodel.AddressEntityType{1}
		connectorAddress = []spinemodel.AddressEntityType{2}
		peerAddress = "d:_n:cevc-peer"
	}
	local := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", spinemodel.DeviceTypeTypeEnergyManagementSystem, "")
	peer := spine.NewDeviceLocal("", "", "", "", peerAddress, spinemodel.DeviceTypeTypeChargingStation, "")
	cem := spine.NewEntityLocal(local, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1}, 0)
	ev := spine.NewEntityLocal(peer, spinemodel.EntityTypeTypeEV, address, 0)
	local.AddEntity(cem)
	seedChargingCommandFeatures(ev, selectedInverse)
	if readback.phaseMaximum != 0 {
		circuit := ev.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeElectricalConnection, spinemodel.RoleTypeServer)
		circuit.AddFunctionType(inboundPermitted, true, false)
		circuit.SetData(inboundPermitted, chargingPermittedCurrent(readback.phaseMaximum))
	}
	peer.AddEntity(ev)
	peer.AddEntity(spine.NewEntityLocal(peer, spinemodel.EntityTypeTypeEVSE, connectorAddress, 0))
	toPeer, toLocal := &powerLimitSink{}, &powerLimitSink{}
	localReceiver := local.SetupRemoteDevice(ski, toPeer)
	peerReceiver := peer.SetupRemoteDevice("synthetic-cem", toLocal)
	t.Cleanup(func() { local.RemoveRemoteDevice(ski); peer.RemoveRemoteDevice("synthetic-cem") })
	drain := func(sink *powerLimitSink) [][]byte {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		messages := sink.messages
		sink.messages = nil
		return messages
	}
	var useCases *remoteUseCases
	pump := func() (writes []spinemodel.CmdType) {
		seriesReads := make(map[spinemodel.MsgCounterType]string)
		readback.reply = nil
		readback.write, readback.read, readback.response = nil, nil, nil
		for {
			outbound, inbound := drain(toPeer), drain(toLocal)
			if len(outbound)+len(inbound) == 0 {
				return writes
			}
			for _, message := range outbound {
				var frame spinemodel.Datagram
				if err := json.Unmarshal(message, &frame); err != nil {
					t.Fatal(err)
				}
				switch remoteDeref(frame.Datagram.Header.CmdClassifier) {
				case spinemodel.CmdClassifierTypeWrite:
					writes = append(writes, frame.Datagram.Payload.Cmd...)
					readback.write = &frame.Datagram.Header
				case spinemodel.CmdClassifierTypeRead:
					for _, cmd := range frame.Datagram.Payload.Cmd {
						if remoteDeref(cmd.Function) == series || cmd.TimeSeriesListData != nil {
							header := frame.Datagram.Header
							seriesReads[remoteDeref(header.MsgCounter)] = header.AddressDestination.String()
							readback.read = &header
							readback.readFunction = remoteDeref(cmd.Function)
							if cmd.TimeSeriesListData != nil {
								readback.readFunction = series
							}
						}
					}
				}
				peerReceiver.HandleShipPayloadMessage(message)
			}
			for _, message := range inbound {
				var frame spinemodel.Datagram
				if err := json.Unmarshal(message, &frame); err != nil {
					t.Fatal(err)
				}
				if useCases != nil && remoteDeref(frame.Datagram.Header.CmdClassifier) == spinemodel.CmdClassifierTypeReply {
					for _, cmd := range frame.Datagram.Payload.Cmd {
						if cmd.TimeSeriesListData == nil {
							continue
						}
						header := frame.Datagram.Header
						if header.MsgCounterReference == nil || seriesReads[*header.MsgCounterReference] != header.AddressSource.String() {
							t.Fatalf("TimeSeries reply does not match the addressed read: %+v", header)
						}
						if readback.discard {
							readback.discarded++
							message = nil
							break
						}
						readback.reply = cmd.TimeSeriesListData
						readback.response = &header
						device := local.RemoteDeviceForSki(ski)
						entity := device.Entity(address)
						feature := device.FeatureByAddress(frame.Datagram.Header.AddressSource)
						useCases.HandleEvent(spineapi.EventPayload{Ski: ski, Device: device, Entity: entity, Feature: feature,
							Function: series, EventType: spineapi.EventTypeDataChange,
							CmdClassifier: frame.Datagram.Header.CmdClassifier, Data: cmd.TimeSeriesListData})
					}
				}
				if message != nil {
					localReceiver.HandleShipPayloadMessage(message)
				}
			}
		}
	}
	pump()
	device := local.RemoteDeviceForSki(ski)
	entity := device.Entity(address)
	if entity == nil {
		t.Fatal("EV missing from native discovery")
	}
	sessions := &useCaseSessions{index: 1, up: true}
	useCases = &remoteUseCases{local: local, cem: cem, now: now, session: sessions.get, remotes: make(map[string]*remoteRetainedRemote)}
	useCases.HandleEvent(spineapi.EventPayload{Ski: ski, Device: device, EventType: spineapi.EventTypeDataChange,
		CmdClassifier: util.Ptr(spinemodel.CmdClassifierTypeReply), Data: &spinemodel.NodeManagementUseCaseDataType{
			UseCaseInformation: []spinemodel.UseCaseInformationDataType{{
				Address: &spinemodel.FeatureAddressType{Device: device.Address(), Entity: address}, Actor: util.Ptr(spinemodel.UseCaseActorTypeEV), UseCaseSupport: []spinemodel.UseCaseSupportType{
					{UseCaseName: util.Ptr(spinemodel.UseCaseNameTypeOverloadProtectionByEVChargingCurrentCurtailment), ScenarioSupport: []spinemodel.UseCaseScenarioSupportType{1}},
					{UseCaseName: util.Ptr(spinemodel.UseCaseNameTypeOptimizationOfSelfConsumptionDuringEVCharging), ScenarioSupport: []spinemodel.UseCaseScenarioSupportType{1}},
					{UseCaseName: util.Ptr(spinemodel.UseCaseNameTypeCoordinatedEVCharging), ScenarioSupport: []spinemodel.UseCaseScenarioSupportType{2}},
				}}},
		}})
	useCases.requestInboundCommands(ski, 1)
	pump()
	for _, feature := range entity.Features() {
		for function := range feature.Operations() {
			if data := feature.DataCopy(function); data != nil {
				useCases.HandleEvent(spineapi.EventPayload{Ski: ski, Device: device, Entity: entity, Feature: feature, Function: function,
					EventType: spineapi.EventTypeDataChange, CmdClassifier: util.Ptr(spinemodel.CmdClassifierTypeReply), Data: data})
			}
		}
	}
	var notice RemoteSourceNotice
	for {
		notice = useCases.qualifiedReadings(runtimeGraphObservation{RemoteSKI: ski, Paired: true, SessionState: "connected", SessionIndex: 1})
		wantCommands := 7
		if selectedInverse {
			wantCommands = 5
			for _, command := range notice.Commands {
				if command.Operation == inboundCurve {
					wantCommands = 7
					break
				}
			}
		}
		if len(notice.Commands) == wantCommands {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("qualified commands = %+v", notice.Commands)
		case <-time.After(time.Millisecond):
		}
	}
	connectorEntity, _ := remoteEntityKey(connectorAddress)
	vehicleEntity, _ := remoteEntityKey(address)
	remote := inbound.Remote{Device: string(*device.Address()), SKI: ski, Ready: true, Generation: 1, Entities: []inbound.Entity{
		{Type: "EVSE", Address: connectorEntity}, {Type: "EV", Address: vehicleEntity},
	}}
	readback.useCases = useCases
	return remote, notice.Commands, entity, pump, sessions
}

func TestManagedBatterySOCQualifiesPairedMeasurement(t *testing.T) {
	var notices []RemoteSourceNotice
	ski := strings.Repeat("a", 40)
	paired := true
	handler := &runtimeServiceHandler{
		projectionRemotes: []string{ski},
		projectionCapture: func() trustAdminProjection {
			state := "unpaired"
			if paired {
				state = "paired"
			}
			return trustAdminProjection{contract: trustAdminProjectionContract, revision: 1,
				remotes: []trustAdminRemoteProjection{{configuredIndex: 0, state: state, paired: paired}},
			}
		},
		remoteSource: func(notice RemoteSourceNotice) { notices = append(notices, notice) },
	}
	rig := newUseCaseRig(t, "mob-soc", ski, 9, nil, handler.publishQualifiedReadings)
	handler.observations = map[string]runtimeGraphObservation{ski: rig.observation(true)}
	entity := spine.NewEntityRemote(rig.peer, spinemodel.EntityTypeTypeBattery, []spinemodel.AddressEntityType{3})
	rig.peer.AddEntity(entity)
	feature := spine.NewFeatureRemote(7, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	entity.AddFeature(feature)
	send := func(fn spinemodel.FunctionType, data any) {
		event := addressedUseCaseEvent(rig.ski, rig.peer, entity, fn, data, spinemodel.CmdClassifierTypeNotify)
		event.Feature = feature
		rig.publishDirect(t, event)
	}
	announce := func(actor spinemodel.UseCaseActorType, scenario spinemodel.UseCaseScenarioSupportType) {
		data := new(spinemodel.NodeManagementUseCaseDataType)
		data.AddUseCaseSupport(*feature.Address(), actor, spinemodel.UseCaseNameTypeMonitoringOfBattery, "1.0.0", "", true, []spinemodel.UseCaseScenarioSupportType{scenario})
		rig.publishDirect(t, rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
	}
	describe := func(unit spinemodel.UnitOfMeasurementType) {
		send(spinemodel.FunctionTypeMeasurementDescriptionListData, &spinemodel.MeasurementDescriptionListDataType{
			MeasurementDescriptionData: []spinemodel.MeasurementDescriptionDataType{
				useCaseDescription(47, spinemodel.MeasurementTypeTypePercentage, spinemodel.ScopeTypeTypeStateOfCharge, unit),
			},
		})
	}
	sample := func(id uint, coefficient int64, scale int, state spinemodel.MeasurementValueStateType) {
		row := useCaseValue(id, coefficient, scale)
		row.ValueState = &state
		value := spinemodel.MeasurementValueTypeTypeValue
		row.ValueType = &value
		send(spinemodel.FunctionTypeMeasurementListData, &spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{row}})
	}
	absent := func(reason string) {
		t.Helper()
		if got := rig.useCases.qualifiedReadings(handler.remoteMonitoringObservations()[0]).BatterySOC; len(got) != 0 {
			t.Fatalf("%s supplied pack SOC: %+v", reason, got)
		}
	}
	assertNative := func(want float64, observedAt time.Time, stale bool) RemoteMonitoringObservation {
		t.Helper()
		var native []RemoteMonitoringObservation
		for _, monitored := range rig.snapshot().Entities {
			if monitored.UseCase == string(spinemodel.UseCaseNameTypeMonitoringOfBattery) {
				native = append(native, monitored.Observations...)
			}
		}
		if len(native) != 1 || native[0].Name != "stateOfCharge" || native[0].Scenario != 2 ||
			native[0].Kind != RemoteMonitoringKindNumber || native[0].Unit != "pct" || !(math.Abs(native[0].Number-want) <= 1e-12) ||
			native[0].Source != RemoteMonitoringSourceNotify || !native[0].Updated.Equal(observedAt) || native[0].Stale != stale {
			t.Fatalf("native MOB-021 observations = %+v, want %g pct at %s from NOTIFY (stale: %t)", native, want, observedAt, stale)
		}
		return native[0]
	}
	assertQualified := func(got []QualifiedBatterySOC, coefficient int64, observedAt time.Time) {
		t.Helper()
		if len(got) != 1 || got[0].Device != rig.address || !slices.Equal(got[0].Entity, []uint64{3}) ||
			got[0].Feature != 7 || got[0].Measurement != 47 || got[0].Coefficient != coefficient || got[0].Scale != -2 ||
			got[0].Generation != 1 || got[0].Carrier != RemoteMonitoringSourceNotify || !got[0].ObservedAt.Equal(observedAt) {
			t.Fatalf("qualified native MOB-021 witness = %+v, want %de-2 pct at %s", got, coefficient, observedAt)
		}
	}
	normal := spinemodel.MeasurementValueStateTypeNormal
	describe(spinemodel.UnitOfMeasurementTypepct)
	sample(47, 6739, -2, normal)
	absent("unannounced measurement")
	announce(spinemodel.UseCaseActorTypeBatterySystem, 2)
	absent("wrong actor")
	announce(spinemodel.UseCaseActorTypeBattery, 1)
	absent("wrong scenario")
	sample(48, 6739, -2, normal)
	announce(spinemodel.UseCaseActorTypeBattery, 2)
	absent("wrong ID")
	original := feature
	feature = spine.NewFeatureRemote(8, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	entity.AddFeature(feature)
	sample(47, 6739, -2, normal)
	absent("value from a different Measurement feature")
	feature = original
	describe("")
	sample(47, 6739, -2, normal)
	absent("missing unit")
	describe(spinemodel.UnitOfMeasurementTypepct)
	sample(47, 6739, -2, spinemodel.MeasurementValueStateTypeError)
	absent("invalid native value state")
	rig.clock.set(rig.clock.Now().Add(time.Second))
	for _, percentage := range []struct {
		coefficient int64
		scale       int
		number      float64
		qualified   bool
	}{
		{10001, -2, 100.01, false},
		{-1, -2, -0.01, false},
		{100000000000000001, -15, 100, false},
		{0, -2, 0, true},
		{10000, -2, 100, true},
	} {
		observedAt := rig.clock.Now()
		sample(47, percentage.coefficient, percentage.scale, normal)
		rig.clock.set(observedAt.Add(time.Second))
		if percentage.qualified {
			got := rig.useCases.qualifiedReadings(handler.remoteMonitoringObservations()[0]).BatterySOC
			assertQualified(got, percentage.coefficient, observedAt)
		} else {
			absent("out-of-range percentage")
		}
		assertNative(percentage.number, observedAt, false)
		if !percentage.qualified {
			rig.sessions.set(1, false)
			assertNative(percentage.number, observedAt, true)
			rig.sessions.set(1, true)
		}
	}

	before := len(notices)
	selected := useCaseValue(47, 6739, -2)
	valueType := spinemodel.MeasurementValueTypeTypeValue
	selected.ValueType = &valueType
	event := addressedUseCaseEvent(rig.ski, rig.peer, entity, spinemodel.FunctionTypeMeasurementListData,
		&spinemodel.MeasurementListDataType{MeasurementData: []spinemodel.MeasurementDataType{selected}}, spinemodel.CmdClassifierTypeNotify)
	event.Feature = feature
	event.FilterPartial = spinemodel.NewFilterTypePartial()
	event.FilterPartial.MeasurementListDataSelectors = &spinemodel.MeasurementListDataSelectorsType{MeasurementId: selected.MeasurementId}
	rig.publishDirect(t, event)
	if len(notices) != before+1 {
		t.Fatal("Battery Measurement event did not reach managed publication")
	}
	assertQualified(notices[before].BatterySOC, 6739, rig.clock.Now())
	native := assertNative(67.39, rig.clock.Now(), false)
	t.Logf("MANIFEST_FIELD field=native.stateOfCharge.value expected=67.39 observed=%.2f", native.Number)
	t.Logf("MANIFEST_FIELD field=native.stateOfCharge.unit expected=pct observed=%s", native.Unit)
	paired = false
	absent("unpaired peer")
	before = len(notices)
	sample(47, 6739, -2, normal)
	if len(notices) != before {
		t.Fatalf("unpaired peer emitted managed notices: %+v", notices[before:])
	}
	paired = true
	rig.sessions.set(2, true)
	handler.observations[ski] = rig.observation(true)
	announce(spinemodel.UseCaseActorTypeBattery, 2)
	sample(47, 6739, -2, normal)
	absent("previous generation description")
}

type MonitoredPeerForTest struct {
	t       *testing.T
	rig     *useCaseRig
	stamp   time.Time
	feature uint
}

type MonitoredSupportForTest struct {
	Entity    []uint
	Actor     spinemodel.UseCaseActorType
	UseCase   spinemodel.UseCaseNameType
	Scenarios int
}

func NewMonitoredPeerForTest(t *testing.T, ski string, deliver func(RemoteSourceNotice)) *MonitoredPeerForTest {
	t.Helper()
	peer := &MonitoredPeerForTest{t: t, stamp: time.Now().Add(-time.Minute), feature: 20}
	peer.rig = newUseCaseRig(t, "monitored", ski, 99, nil, func(useCases *remoteUseCases, _ string) {
		deliver(useCases.qualifiedReadings(peer.rig.observation(true)))
	})
	return peer
}

func (peer *MonitoredPeerForTest) Reconnect(session uint64) {
	peer.rig.sessions.set(session, true)
}

func monitoredAddressForTest(address []uint) []spinemodel.AddressEntityType {
	out := make([]spinemodel.AddressEntityType, len(address))
	for index, part := range address {
		out[index] = spinemodel.AddressEntityType(part)
	}
	return out
}

func (peer *MonitoredPeerForTest) Add(kind spinemodel.EntityTypeType, address ...uint) {
	peer.rig.peer.AddEntity(spine.NewEntityRemote(peer.rig.peer, kind, monitoredAddressForTest(address)))
}

func (peer *MonitoredPeerForTest) tick() {
	peer.stamp = peer.stamp.Add(time.Millisecond)
	peer.rig.clock.set(peer.stamp)
}

func (peer *MonitoredPeerForTest) Announce(supports ...MonitoredSupportForTest) {
	peer.t.Helper()
	peer.tick()
	data := &spinemodel.NodeManagementUseCaseDataType{}
	for _, support := range supports {
		address := spinemodel.FeatureAddressType{
			Device: util.Ptr(spinemodel.AddressDeviceType(peer.rig.address)), Entity: monitoredAddressForTest(support.Entity),
		}
		data.AddUseCaseSupport(address, support.Actor, support.UseCase, "1.0.0", "release", true, scenarioRange(support.Scenarios))
	}
	peer.rig.publishDirect(peer.t, peer.rig.useCaseEvent(data, spinemodel.CmdClassifierTypeReply))
}

// Send delivers each list in full, except a measurement value notification, which is a partial list.
func (peer *MonitoredPeerForTest) Send(address []uint, classifier spinemodel.CmdClassifierType, data any) {
	peer.t.Helper()
	var partial *spinemodel.FilterType
	if _, rows := data.(*spinemodel.MeasurementListDataType); rows && classifier == spinemodel.CmdClassifierTypeNotify {
		partial = spinemodel.NewFilterTypePartial()
	}
	peer.send(address, classifier, data, partial, nil)
}

// Delete notifies a delete of one measurement row.
func (peer *MonitoredPeerForTest) Delete(address []uint, id uint, data any) {
	peer.t.Helper()
	selected := spinemodel.MeasurementIdType(id)
	filter := &spinemodel.FilterType{CmdControl: &spinemodel.CmdControlType{Delete: &spinemodel.ElementTagType{}}}
	switch data.(type) {
	case *spinemodel.MeasurementListDataType:
		filter.MeasurementListDataSelectors = &spinemodel.MeasurementListDataSelectorsType{MeasurementId: &selected}
	case *spinemodel.MeasurementDescriptionListDataType:
		filter.MeasurementDescriptionListDataSelectors = &spinemodel.MeasurementDescriptionListDataSelectorsType{MeasurementId: &selected}
	}
	peer.send(address, spinemodel.CmdClassifierTypeNotify, data, nil, filter)
}

func (peer *MonitoredPeerForTest) send(
	address []uint, classifier spinemodel.CmdClassifierType, data any, partial, deletion *spinemodel.FilterType,
) {
	peer.t.Helper()
	peer.tick()
	var function spinemodel.FunctionType
	var kind spinemodel.FeatureTypeType
	switch data.(type) {
	case *spinemodel.MeasurementDescriptionListDataType:
		function, kind = spinemodel.FunctionTypeMeasurementDescriptionListData, spinemodel.FeatureTypeTypeMeasurement
	case *spinemodel.MeasurementListDataType:
		function, kind = spinemodel.FunctionTypeMeasurementListData, spinemodel.FeatureTypeTypeMeasurement
	case *spinemodel.ElectricalConnectionDescriptionListDataType:
		function, kind = spinemodel.FunctionTypeElectricalConnectionDescriptionListData, spinemodel.FeatureTypeTypeElectricalConnection
	case *spinemodel.ElectricalConnectionParameterDescriptionListDataType:
		function, kind = spinemodel.FunctionTypeElectricalConnectionParameterDescriptionListData, spinemodel.FeatureTypeTypeElectricalConnection
	case *spinemodel.ElectricalConnectionPermittedValueSetListDataType:
		function, kind = spinemodel.FunctionTypeElectricalConnectionPermittedValueSetListData, spinemodel.FeatureTypeTypeElectricalConnection
	case *spinemodel.ElectricalConnectionCharacteristicListDataType:
		function, kind = spinemodel.FunctionTypeElectricalConnectionCharacteristicListData, spinemodel.FeatureTypeTypeElectricalConnection
	case *spinemodel.DeviceConfigurationKeyValueDescriptionListDataType:
		function, kind = spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, spinemodel.FeatureTypeTypeDeviceConfiguration
	case *spinemodel.DeviceConfigurationKeyValueListDataType:
		function, kind = spinemodel.FunctionTypeDeviceConfigurationKeyValueListData, spinemodel.FeatureTypeTypeDeviceConfiguration
	case *spinemodel.DeviceClassificationManufacturerDataType:
		function, kind = spinemodel.FunctionTypeDeviceClassificationManufacturerData, spinemodel.FeatureTypeTypeDeviceClassification
	case *spinemodel.DeviceDiagnosisStateDataType:
		function, kind = spinemodel.FunctionTypeDeviceDiagnosisStateData, spinemodel.FeatureTypeTypeDeviceDiagnosis
	case *spinemodel.IdentificationListDataType:
		function, kind = spinemodel.FunctionTypeIdentificationListData, spinemodel.FeatureTypeTypeIdentification
	default:
		peer.t.Fatalf("unsupported test data %T", data)
	}
	entity := peer.rig.peer.Entity(monitoredAddressForTest(address))
	feature := entity.FeatureOfTypeAndRole(kind, spinemodel.RoleTypeServer)
	if feature == nil {
		peer.feature++
		server := spine.NewFeatureRemote(peer.feature, entity, kind, spinemodel.RoleTypeServer)
		entity.AddFeature(server)
		feature = server
	}
	peer.rig.publishDirect(peer.t, spineapi.EventPayload{
		Ski: peer.rig.ski, EventType: spineapi.EventTypeDataChange, ChangeType: spineapi.ElementChangeUpdate,
		Device: peer.rig.peer, Entity: entity, Feature: feature, Function: function, CmdClassifier: &classifier, Data: data,
		FilterPartial: partial, FilterDelete: deletion,
	})
}

func (peer *MonitoredPeerForTest) Remove(address ...uint) {
	peer.t.Helper()
	peer.tick()
	entity := peer.rig.peer.Entity(monitoredAddressForTest(address))
	peer.rig.peer.RemoveEntityByAddress(monitoredAddressForTest(address))
	peer.rig.publishDirect(peer.t, spineapi.EventPayload{
		Ski: peer.rig.ski, EventType: spineapi.EventTypeEntityChange, ChangeType: spineapi.ElementChangeRemove,
		Device: peer.rig.peer, Entity: entity,
	})
}

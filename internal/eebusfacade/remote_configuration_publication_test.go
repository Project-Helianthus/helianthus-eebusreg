package eebusfacade

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/inbound"
	rows "github.com/Project-Helianthus/helianthus-eebusreg/driver/rows/inbound"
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
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var readback chargingSeriesReadback
	clock := chargingSessionClock{time.Now()}
	remote, commands, entity, pump, sessions := chargingCommandPeer(t, ctx, clock.Now, &readback)
	const limits = spinemodel.FunctionTypeLoadControlLimitListData
	const series = spinemodel.FunctionTypeTimeSeriesListData
	instance := &gridFeedInInstance{initial: remote, commands: commands}
	site, err := host.Open(ctx, host.Config{InstallationKey: "installation.charging", BridgeID: "bridge.charging", StateDir: t.TempDir(), Clock: clock,
		Instances: []host.InstanceConfig{{Kind: gridFeedInDriverKind, Instance: "instance.charging", Enabled: true}}}, gridFeedInFactory{instance})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := site.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	quantity := func(id, coef, unit string, exp int32) semreg.TypedField {
		return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: coef, Exponent10: exp}, Unit: semreg.DefinitionID(unit),
		}}}
	}
	invoke := func(op, selector string, args []semreg.TypedField, delivery operation.DeliveryState) []spinemodel.CmdType {
		t.Helper()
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
					result, err := instance.session.ScopedOperations().Invoke(ctx, request)
					writes := pump()
					wantWrites := 0
					if delivery == operation.DeliverySent {
						wantWrites = 1
					}
					if err != nil || result.Delivery != delivery || len(writes) != wantWrites ||
						(readback.discard && result.KernelOutcome == operation.OutcomeApplied) {
						t.Fatalf("%s delivery = %+v, %v, native writes = %d", op, result, err, len(writes))
					}
					return writes
				}
			}
		}
		t.Fatalf("route or capability missing for %s %s", op, selector)
		return nil
	}
	active := func(on bool) semreg.TypedField {
		return semreg.TypedField{ID: "evse.limit.allocated_current_phase_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &on}}
	}
	phaseData := func() *spinemodel.LoadControlLimitListDataType {
		return entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeLoadControl, spinemodel.RoleTypeServer).DataCopy(limits).(*spinemodel.LoadControlLimitListDataType)
	}
	invoke(inboundAllocation, "/7/a", []semreg.TypedField{quantity("evse.limit.allocated_current_phase", "13", "unit.ampere", 0), active(true)}, operation.DeliveryNotSent)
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
	configureSyntheticChargingConnector(t, ctx, site, instance.session)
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

type chargingSessionClock struct{ time.Time }

func (c chargingSessionClock) Now() time.Time                       { return c.Time }
func (chargingSessionClock) Sample() (uint64, error)                { return 1, nil }
func (chargingSessionClock) Anchor(uint64) ([]byte, error)          { return []byte{1}, nil }
func (chargingSessionClock) Elapsed([]byte, uint64) (uint64, error) { return 0, nil }

func configureSyntheticChargingConnector(t *testing.T, ctx context.Context, site *host.Site, session semdriver.Session) {
	t.Helper()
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
	discard   bool
	discarded int
	reply     *spinemodel.TimeSeriesListDataType
}

func chargingCommandPeer(t *testing.T, ctx context.Context, now func() time.Time, readback *chargingSeriesReadback) (inbound.Remote, []QualifiedInboundCommand, spineapi.EntityRemoteInterface, func() []spinemodel.CmdType, *useCaseSessions) {
	t.Helper()
	const ski = "synthetic-ev"
	const (
		limits             = spinemodel.FunctionTypeLoadControlLimitListData
		limitDescriptions  = spinemodel.FunctionTypeLoadControlLimitDescriptionListData
		series             = spinemodel.FunctionTypeTimeSeriesListData
		seriesDescriptions = spinemodel.FunctionTypeTimeSeriesDescriptionListData
	)
	address := []spinemodel.AddressEntityType{1, 2}
	local := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-cem", spinemodel.DeviceTypeTypeEnergyManagementSystem, "")
	peer := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-ev", spinemodel.DeviceTypeTypeChargingStation, "")
	cem := spine.NewEntityLocal(local, spinemodel.EntityTypeTypeCEM, []spinemodel.AddressEntityType{1}, 0)
	ev := spine.NewEntityLocal(peer, spinemodel.EntityTypeTypeEV, address, 0)
	local.AddEntity(cem)
	seed := func(kind spinemodel.FeatureTypeType, fn spinemodel.FunctionType, current any, desc spinemodel.FunctionType, catalog any) {
		feature := spine.NewFeatureLocal(ev.NextFeatureId(), ev, kind, spinemodel.RoleTypeServer)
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
	seed(spinemodel.FeatureTypeTypeTimeSeries, series, nativeSeries, seriesDescriptions, &spinemodel.TimeSeriesDescriptionListDataType{
		TimeSeriesDescriptionData: []spinemodel.TimeSeriesDescriptionDataType{{TimeSeriesId: util.Ptr(spinemodel.TimeSeriesIdType(7)),
			TimeSeriesType: util.Ptr(spinemodel.TimeSeriesTypeTypeConstraints), TimeSeriesWriteable: util.Ptr(true), Unit: util.Ptr(spinemodel.UnitOfMeasurementTypeW)}},
	})
	peer.AddEntity(ev)
	peer.AddEntity(spine.NewEntityLocal(peer, spinemodel.EntityTypeTypeEVSE, []spinemodel.AddressEntityType{1}, 0))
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
				case spinemodel.CmdClassifierTypeRead:
					for _, cmd := range frame.Datagram.Payload.Cmd {
						if remoteDeref(cmd.Function) == series || cmd.TimeSeriesListData != nil {
							header := frame.Datagram.Header
							seriesReads[remoteDeref(header.MsgCounter)] = header.AddressDestination.String()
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
		if len(notice.Commands) == 7 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("qualified commands = %+v", notice.Commands)
		case <-time.After(time.Millisecond):
		}
	}
	remote := inbound.Remote{Device: string(*device.Address()), SKI: ski, Ready: true, Generation: 1, Entities: []inbound.Entity{
		{Type: "EVSE", Address: []uint64{1}}, {Type: "EV", Address: []uint64{1, 2}},
	}}
	return remote, notice.Commands, entity, pump, sessions
}

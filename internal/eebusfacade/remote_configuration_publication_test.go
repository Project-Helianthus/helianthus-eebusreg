package eebusfacade

import (
	"math"
	"slices"
	"strings"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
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
	sample := func(id uint, coefficient int64, state spinemodel.MeasurementValueStateType) {
		row := useCaseValue(id, coefficient, -2)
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
	normal := spinemodel.MeasurementValueStateTypeNormal
	describe(spinemodel.UnitOfMeasurementTypepct)
	sample(47, 6739, normal)
	absent("unannounced measurement")
	announce(spinemodel.UseCaseActorTypeBatterySystem, 2)
	absent("wrong actor")
	announce(spinemodel.UseCaseActorTypeBattery, 1)
	absent("wrong scenario")
	sample(48, 6739, normal)
	announce(spinemodel.UseCaseActorTypeBattery, 2)
	absent("wrong ID")
	original := feature
	feature = spine.NewFeatureRemote(8, entity, spinemodel.FeatureTypeTypeMeasurement, spinemodel.RoleTypeServer)
	entity.AddFeature(feature)
	sample(47, 6739, normal)
	absent("value from a different Measurement feature")
	feature = original
	describe("")
	sample(47, 6739, normal)
	absent("missing unit")
	describe(spinemodel.UnitOfMeasurementTypepct)
	sample(47, 6739, spinemodel.MeasurementValueStateTypeError)
	absent("invalid native value state")
	sample(47, 10001, normal)
	absent("out-of-range percentage")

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
	got := notices[before].BatterySOC
	if len(got) != 1 || got[0].Device != rig.address || !slices.Equal(got[0].Entity, []uint64{3}) ||
		got[0].Feature != 7 || got[0].Measurement != 47 || got[0].Coefficient != 6739 || got[0].Scale != -2 ||
		got[0].Generation != 1 || got[0].Carrier != RemoteMonitoringSourceNotify || !got[0].ObservedAt.Equal(rig.clock.Now()) {
		t.Fatalf("qualified native MOB-021 witness = %+v", got)
	}
	var native []RemoteMonitoringObservation
	for _, monitored := range rig.snapshot().Entities {
		if monitored.UseCase == string(spinemodel.UseCaseNameTypeMonitoringOfBattery) {
			native = append(native, monitored.Observations...)
		}
	}
	if len(native) != 1 || native[0].Name != "stateOfCharge" || native[0].Scenario != 2 ||
		native[0].Unit != "pct" || math.Abs(native[0].Number-67.39) > 1e-12 || native[0].Stale {
		t.Fatalf("native MOB-021 observations = %+v", native)
	}
	t.Logf("MANIFEST_FIELD field=native.stateOfCharge.value expected=67.39 observed=%.2f", native[0].Number)
	t.Logf("MANIFEST_FIELD field=native.stateOfCharge.unit expected=pct observed=%s", native[0].Unit)
	paired = false
	absent("unpaired peer")
	before = len(notices)
	sample(47, 6739, normal)
	if len(notices) != before {
		t.Fatalf("unpaired peer emitted managed notices: %+v", notices[before:])
	}
	paired = true
	rig.sessions.set(2, true)
	handler.observations[ski] = rig.observation(true)
	announce(spinemodel.UseCaseActorTypeBattery, 2)
	sample(47, 6739, normal)
	absent("previous generation description")
}

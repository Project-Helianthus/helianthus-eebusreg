package eebusfacade

import (
	"strings"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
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

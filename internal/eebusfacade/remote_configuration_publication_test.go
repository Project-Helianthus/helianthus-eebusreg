package eebusfacade

import (
	"strings"
	"testing"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestManagedConfigurationKeepsNativeScaledNumberAndSession(t *testing.T) {
	rig := newUseCaseRig(t, "configuration-publication", strings.Repeat("a", 40), 3, announceBoth(scenarioRange(1), nil))
	feature := rig.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	name := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	valueType := spinemodel.DeviceConfigurationKeyValueTypeTypeScaledNumber
	description := rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
		&spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
			DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
				{KeyId: &key, KeyName: &name, ValueType: &valueType},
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
	got := rig.useCases.qualifiedConfiguration(rig.observation(true))
	if len(got) != 1 {
		t.Fatalf("qualified observations = %d, want 1", len(got))
	}
	value := got[0]
	if value.Coefficient != int64(coefficient) || value.Exponent10 != int8(exponent) ||
		value.Feature != uint64(*feature.Address().Feature) || value.Key != uint64(key) ||
		value.Generation != 1 || value.Carrier != RemoteMonitoringSourceReply ||
		!value.ObservedAt.Equal(rig.clock.Now()) {
		t.Fatalf("native value = %+v, want the exact scaled reply, source address and session", value)
	}

	unpaired := rig.observation(true)
	unpaired.Paired = false
	if got := rig.useCases.qualifiedConfiguration(unpaired); len(got) != 0 {
		t.Fatalf("unpaired peer supplied %d authoritative observations", len(got))
	}
	rig.sessions.set(2, true)
	rig.publishDirect(t, sample)
	if got := rig.useCases.qualifiedConfiguration(rig.observation(true)); len(got) != 0 {
		t.Fatalf("new connection reused a stale configuration description or scenario: %d observations", len(got))
	}
}

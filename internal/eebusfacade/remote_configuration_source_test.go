package eebusfacade

import (
	"strings"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestGridConfigurationValueUsesItsFeatureDescription(t *testing.T) {
	rig := newUseCaseRig(t, "grid-config", strings.Repeat("a", 40), 3, announceBoth(scenarioRange(1), nil))
	pvFeature := rig.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	otherFeature := spine.NewFeatureRemote(6, rig.entity, spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	rig.entity.AddFeature(otherFeature)
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	name := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	description := rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData,
		&spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
			DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
				{KeyId: &key, KeyName: &name},
			},
		}, spinemodel.CmdClassifierTypeReply)
	description.Feature = pvFeature
	rig.publishDirect(t, description)
	publish := func(feature spineapi.FeatureRemoteInterface, number spinemodel.NumberType, classifier spinemodel.CmdClassifierType) {
		event := rig.dataEvent(spinemodel.FunctionTypeDeviceConfigurationKeyValueListData,
			&spinemodel.DeviceConfigurationKeyValueListDataType{
				DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{
					{KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{
						ScaledNumber: &spinemodel.ScaledNumberType{Number: &number},
					}},
				},
			}, classifier)
		event.Feature = feature
		rig.publishDirect(t, event)
	}
	observationKey := useCaseKey{string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint), 1, "powerLimitationFactor", ""}
	publish(otherFeature, 12, spinemodel.CmdClassifierTypeReply)
	if _, ok := useCaseObservationsByKey(t, rig.snapshot())[observationKey]; ok {
		t.Fatal("a reply from an undescribed feature supplied a qualified PV curtailment factor")
	}
	publish(pvFeature, 61, spinemodel.CmdClassifierTypeReply)
	publish(otherFeature, 14, spinemodel.CmdClassifierTypeNotify)
	if got := useCaseObservationsByKey(t, rig.snapshot())[observationKey]; got.Number != 61 || got.Source != RemoteMonitoringSourceReply {
		t.Fatalf("use-case value = %v (%s), want 61 from the feature that described the key", got.Number, got.Source)
	}
	publish(pvFeature, 62, spinemodel.CmdClassifierTypeNotify)
	if got := useCaseObservationsByKey(t, rig.snapshot())[observationKey]; got.Number != 62 || got.Source != RemoteMonitoringSourceNotify {
		t.Fatalf("use-case value = %v (%s), want 62 from the feature that described the key", got.Number, got.Source)
	}
}

func addressedUseCaseEvent(ski string, device spineapi.DeviceRemoteInterface, entity spineapi.EntityRemoteInterface,
	function spinemodel.FunctionType, data any, classifier spinemodel.CmdClassifierType,
) spineapi.EventPayload {
	event := spineapi.EventPayload{
		Ski: ski, EventType: spineapi.EventTypeDataChange, ChangeType: spineapi.ElementChangeUpdate,
		Device: device, Entity: entity, Function: function, CmdClassifier: &classifier, Data: data,
	}
	switch function {
	case spinemodel.FunctionTypeDeviceConfigurationKeyValueDescriptionListData, spinemodel.FunctionTypeDeviceConfigurationKeyValueListData:
		event.Feature = entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	}
	return event
}

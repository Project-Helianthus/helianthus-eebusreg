package eebusfacade

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestManagedGridConfigurationArrivesThroughAddressedSpine(t *testing.T) {
	ski := strings.Repeat("a", 39) + "b"
	notices := make(chan RemoteSourceNotice, 4)
	var paired atomic.Bool
	paired.Store(true)
	handler := &runtimeServiceHandler{
		observations: map[string]runtimeGraphObservation{
			ski: {RemoteSKI: ski, SessionState: "connected", SessionIndex: 1},
		},
		projectionRemotes: []string{ski},
		projectionCapture: func() trustAdminProjection {
			result := trustAdminRemoteProjection{configuredIndex: 0, state: "unpaired"}
			if paired.Load() {
				result.state, result.paired = "paired", true
			}
			return trustAdminProjection{
				contract: trustAdminProjectionContract, revision: 1,
				remotes: []trustAdminRemoteProjection{result},
			}
		},
		remoteSource: func(notice RemoteSourceNotice) { notices <- notice },
	}
	rig := newUseCaseRig(t, "wire", ski, 3, announceBoth(scenarioRange(1), nil), handler.publishQualifiedConfiguration)
	handler.remoteUseCases = rig.useCases
	server := rig.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	local := rig.local.EntityForType(spinemodel.EntityTypeTypeCEM).GetOrAddFeature(
		spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeClient,
	)
	counter := spinemodel.MsgCounterType(1)
	send := func(command spinemodel.CmdType, classifier spinemodel.CmdClassifierType) {
		t.Helper()
		header := spinemodel.HeaderType{
			AddressSource: server.Address(), AddressDestination: local.Address(), MsgCounter: &counter, CmdClassifier: &classifier,
		}
		if classifier == spinemodel.CmdClassifierTypeReply {
			data, err := command.Data()
			if err != nil {
				t.Fatal(err)
			}
			reference, requestErr := local.RequestRemoteData(*data.Function, nil, nil, server)
			if requestErr != nil {
				t.Fatalf("read from the addressed SPINE feature: %v", requestErr)
			}
			header.MsgCounterReference = reference
		}
		payload, err := json.Marshal(spinemodel.Datagram{Datagram: spinemodel.DatagramType{
			Header:  header,
			Payload: spinemodel.PayloadType{Cmd: []spinemodel.CmdType{command}},
		}})
		counter++
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.peer.HandleSpineMesssage(payload); err != nil {
			t.Fatalf("deliver %s to the addressed SPINE feature: %v", classifier, err)
		}
	}
	key := spinemodel.DeviceConfigurationKeyIdType(3)
	name := spinemodel.DeviceConfigurationKeyNameTypePvCurtailmentLimitFactor
	kind := spinemodel.DeviceConfigurationKeyValueTypeTypeScaledNumber
	unit := spinemodel.UnitOfMeasurementTypepct
	send(spinemodel.CmdType{DeviceConfigurationKeyValueDescriptionListData: &spinemodel.DeviceConfigurationKeyValueDescriptionListDataType{
		DeviceConfigurationKeyValueDescriptionData: []spinemodel.DeviceConfigurationKeyValueDescriptionDataType{
			{KeyId: &key, KeyName: &name, ValueType: &kind, Unit: &unit},
		},
	}}, spinemodel.CmdClassifierTypeReply)

	expect := func(classifier spinemodel.CmdClassifierType, coefficient spinemodel.NumberType) {
		t.Helper()
		exponent := spinemodel.ScaleType(-2)
		send(spinemodel.CmdType{DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{
			DeviceConfigurationKeyValueData: []spinemodel.DeviceConfigurationKeyValueDataType{
				{KeyId: &key, Value: &spinemodel.DeviceConfigurationKeyValueValueType{
					ScaledNumber: &spinemodel.ScaledNumberType{Number: &coefficient, Scale: &exponent},
				}},
			},
		}}, classifier)
		deadline := time.After(5 * time.Second)
		for {
			select {
			case notice := <-notices:
				if len(notice.Configuration) == 0 {
					continue
				}
				if notice.SKI != ski || notice.Generation != 1 || len(notice.Configuration) != 1 {
					t.Fatalf("qualified native notification = %+v", notice)
				}
				value := notice.Configuration[0]
				if value.Coefficient != int64(coefficient) || value.Scale != int8(exponent) ||
					value.Feature != uint64(*server.Address().Feature) || value.Carrier != string(classifier) {
					t.Fatalf("qualified native value = %+v", value)
				}
				return
			case <-deadline:
				t.Fatal("addressed native value was not handed to the driver")
			}
		}
	}
	expect(spinemodel.CmdClassifierTypeReply, 6125)
	expect(spinemodel.CmdClassifierTypeNotify, 6238)
	paired.Store(false)
	handler.reconcileQualifiedConfigurationTrust()
	select {
	case notice := <-notices:
		if notice.SKI != ski || notice.Generation != 1 || len(notice.Configuration) != 0 {
			t.Fatalf("trust withdrawal left an available configuration: %+v", notice)
		}
	default:
		t.Fatal("trust withdrawal did not reach the driver")
	}
	paired.Store(true)
	handler.reconcileQualifiedConfigurationTrust()
	select {
	case notice := <-notices:
		if len(notice.Configuration) != 1 || notice.Configuration[0].Coefficient != 6238 {
			t.Fatalf("restored trust did not recover the same native observation: %+v", notice)
		}
	default:
		t.Fatal("restored trust did not reach the driver")
	}
	send(spinemodel.CmdType{
		Filter: []spinemodel.FilterType{{
			CmdControl: &spinemodel.CmdControlType{Delete: &spinemodel.ElementTagType{}},
			DeviceConfigurationKeyValueListDataSelectors: &spinemodel.DeviceConfigurationKeyValueListDataSelectorsType{KeyId: &key},
		}},
		DeviceConfigurationKeyValueListData: &spinemodel.DeviceConfigurationKeyValueListDataType{},
	}, spinemodel.CmdClassifierTypeNotify)
	select {
	case notice := <-notices:
		if len(notice.Configuration) != 0 || notice.Generation != 1 {
			t.Fatalf("deleted native configuration is still present: %+v", notice)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the addressed deletion was not handed to the driver")
	}
	rig.sender.mu.Lock()
	defer rig.sender.mu.Unlock()
	if len(rig.sender.responses) != 2 {
		t.Fatalf("the addressed replies correlated to %v, want the two dispatched reads", rig.sender.responses)
	}
}

func (sender *useCaseSender) ProcessResponseForMsgCounterReference(reference *spinemodel.MsgCounterType) {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if reference == nil || *reference == 0 || uint64(*reference) > uint64(len(sender.calls)) {
		return
	}
	sender.responses = append(sender.responses, *reference)
}

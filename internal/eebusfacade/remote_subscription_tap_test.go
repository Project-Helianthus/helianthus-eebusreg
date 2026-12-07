package eebusfacade

import (
	"strings"
	"testing"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
	spine "github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type remoteSubscriptionTapFeature struct {
	spineapi.FeatureLocalInterface
	lastMessage *spineapi.Message
	result      spinemodel.ErrorType
}

func (feature *remoteSubscriptionTapFeature) HandleMessage(message *spineapi.Message) *spinemodel.ErrorType {
	feature.lastMessage = message
	return &feature.result
}

func TestRemoteSubscriptionReleasesTapDuringConnectionChanges(t *testing.T) {
	local := spine.NewDeviceLocal("", "", "", "", "d:_n:synthetic-node", spinemodel.DeviceTypeTypeEnergyManagementSystem, "")
	bridge := &rawFeatureRuntimeBridge{local: local}
	state := &bridge.remoteSubscriptions
	state.initLocked()
	state.installHeldTap(bridge)
	tap := state.heldTap
	if tap == nil {
		t.Fatal("held reply tap was not installed")
	}
	feature := &remoteSubscriptionTapFeature{FeatureLocalInterface: tap.FeatureLocalInterface}
	tap.FeatureLocalInterface = feature
	ski := strings.Repeat("a", 40)
	counter := spinemodel.MsgCounterType(1)
	state.heldCounter[ski] = uint64(counter)
	message := &spineapi.Message{
		DeviceRemote:  spine.NewDeviceRemote(local, ski, nil),
		RequestHeader: &spinemodel.HeaderType{MsgCounterReference: &counter},
		CmdClassifier: spinemodel.CmdClassifierTypeReply,
		Cmd:           spinemodel.CmdType{NodeManagementSubscriptionData: &spinemodel.NodeManagementSubscriptionDataType{}},
	}
	if tap.HandleMessage(message) != &feature.result || feature.lastMessage != message || !state.heldReady[ski] {
		t.Fatal("active tap did not forward and record the held reply")
	}
	delete(state.heldReady, ski)
	state.heldCounter[ski] = uint64(counter)

	connectionsDone := make(chan struct{})
	go func() {
		defer close(connectionsDone)
		for range 20 {
			local.SetupRemoteDevice(ski, &powerLimitSink{})
			local.RemoveRemoteDeviceConnection(ski)
		}
	}()
	state.removeHeldTap(local)
	<-connectionsDone
	if state.heldTap != nil || local.FeatureByAddress(tap.Address()) != tap {
		t.Fatal("release did not clear the tracked tap while retaining the installed feature")
	}
	feature.lastMessage = nil
	if tap.HandleMessage(message) != &feature.result || feature.lastMessage != message || state.heldReady[ski] {
		t.Fatal("released tap did not forward the reply without recording it")
	}
}

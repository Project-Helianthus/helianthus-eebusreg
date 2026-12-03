package eebusfacade

import (
	"strings"
	"testing"
	"time"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestRemoteUseCasesKeepFirstTrustReceiptsPrivateUntilAdmission(t *testing.T) {
	rig := newUseCaseRig(t, "deferred", strings.Repeat("d", 40), 3, nil)
	rig.sessions.set(0, false)
	rig.useCases.deferredSession = func(ski string) uint64 {
		if ski == rig.ski {
			return 2
		}
		return 0
	}
	announcement := &spinemodel.NodeManagementUseCaseDataType{}
	server := rig.entity.FeatureOfTypeAndRole(spinemodel.FeatureTypeTypeDeviceConfiguration, spinemodel.RoleTypeServer)
	announceBoth(scenarioRange(2), nil)(announcement, *server.Address())
	rig.publishDirect(t, rig.useCaseEvent(announcement, spinemodel.CmdClassifierTypeReply))
	receivedAt := rig.clock.Now()
	feedUseCaseData(t, rig, spinemodel.CmdClassifierTypeNotify)
	if observed := rig.snapshot(); len(observed.Entities) != 0 {
		t.Fatalf("transient observations surfaced before durable admission: %+v", observed.Entities)
	}

	rig.clock.set(receivedAt.Add(time.Minute))
	rig.sessions.set(2, true)
	rig.useCases.admitDeferred(rig.ski, 2)
	grid := string(spinemodel.UseCaseNameTypeMonitoringOfGridConnectionPoint)
	observed := useCaseObservationsByKey(t, rig.snapshot())[useCaseKey{grid, 2, "power", ""}]
	if observed.Number != 1500 || observed.Stale || !observed.Updated.Equal(receivedAt) {
		t.Fatalf("initial receipt after durable admission = %+v, want 1500 W at %v", observed, receivedAt)
	}
}

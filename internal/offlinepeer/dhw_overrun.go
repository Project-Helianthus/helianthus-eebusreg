package offlinepeer

import (
	"context"
	"testing"
	"time"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/util"
)

// OverrunWrite opens a wire client on the entity's exact HVAC overrun server.
func (e Entity) OverrunWrite(t *testing.T, observeDeadline func(time.Time)) func(context.Context, uint, string) int {
	t.Helper()
	server := e.native.FeatureOfTypeAndRole(model.FeatureTypeTypeHvac, model.RoleTypeServer)
	if server == nil {
		t.Fatal("addressed HVAC overrun server not found")
	}
	if err := server.AddWriteApprovalCallback(func(msg *spineapi.Message) {
		observeDeadline(msg.WriteApprovalDeadline)
		server.ApproveOrDenyWrite(msg, model.ErrorType{})
	}); err != nil {
		t.Fatal(err)
	}
	write := hvacWriteClient(t, e.native.Device(), server)
	return func(ctx context.Context, id uint, status string) int {
		return write(ctx, model.CmdType{
			HvacOverrunListData: &model.HvacOverrunListDataType{HvacOverrunData: []model.HvacOverrunDataType{{
				OverrunId: util.Ptr(model.HvacOverrunIdType(id)), OverrunStatus: util.Ptr(model.HvacOverrunStatusType(status)),
			}}},
		})
	}
}

package battery

import (
	"encoding/json"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestBatteryForwardsDecodedWrittenPeriod(t *testing.T) {
	for wire, seconds := range map[string]string{"PT27S": "27", "PT0S": "0"} {
		t.Run(wire, func(t *testing.T) {
			node := preparedBattery(t, "ElectricalStorage")
			ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
			if _, err := ServeControl(node, "b", nil, true, controlRoute(ops, "set_ac_power")); err != nil {
				t.Fatal(err)
			}
			_, entity := resolveEntity(node, "b")
			control := serverFeature(entity, model.FeatureTypeTypeSetpoint)
			rows := localData[model.SetpointDescriptionListDataType](control, model.FunctionTypeSetpointDescriptionListData)
			peer := remotePeer(control, model.EntityTypeTypeCEM)
			peer.bind(t)

			var period model.TimePeriodType
			if err := json.Unmarshal([]byte(`{"endTime":"`+wire+`"}`), &period); err != nil {
				t.Fatal(err)
			}
			// Wait past the half-second rounding boundary before submitting the decoded write.
			time.Sleep(1100 * time.Millisecond)
			result := peer.write(t, model.CmdType{SetpointListData: &model.SetpointListDataType{SetpointData: []model.SetpointDataType{{
				SetpointId: rows.SetpointDescriptionData[0].SetpointId, IsSetpointActive: ptr(true), TimePeriod: &period,
				Value: &model.ScaledNumberType{Number: ptr(model.NumberType(73)), Scale: ptr(model.ScaleType(0))},
			}}}})
			if result.ErrorNumber != model.ErrorNumberTypeNoError {
				t.Fatal(result.String())
			}
			requireRequest(t, ops, "set_ac_power", []semreg.TypedField{
				{ID: "storage.setpoint.ac_power", Value: quantity("73", 0, "unit.watt")},
				{ID: "storage.setpoint.active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(true)}},
				{ID: "storage.setpoint.duration", Value: quantity(seconds, 0, "unit.second")},
			})
		})
	}
}

package heating

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestHeatPumpLimitPeer(t *testing.T) {
	node := preparedNode(t)
	ref := semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.energy_management", Version: "1.0.0"},
		ID: "energy.operation.set_consumption_limit", Version: "1.0.0"}
	snapshot, requests := captureFixture([]writeFixture{
		{address: "a"}, {address: "g"},
	})
	for i := range snapshot.Capabilities {
		snapshot.Capabilities[i].Definition = semreg.DefinitionRef{
			Pack: ref.Pack, Version: ref.Version, ID: "energy.capability.set_consumption_limit",
		}
	}
	want := requests[1]
	want.Operation = ref
	ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
	relay := operations.NewRelay()
	owner := route{Snapshot: snapshot, Resource: "resource:g",
		PeerLimitWrite: func(ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string, deadline time.Time) bool {
			budget := operations.Budget{Absolute: deadline, Timeout: time.Until(deadline)}
			outcome, err := relay.PeerWrite(context.Background(), ops, operations.Capture{Snapshot: snapshot},
				ref, args, "resource:g", budget, actor, scenario)
			return err == nil && outcome.Reply == operations.ReplyACK
		},
	}
	if losses := serveHeating(t, node, "g", nil, owner); len(losses) != 0 {
		t.Fatalf("qualified heat pump losses %v", losses)
	}
	entity := outputEntity(node, "g")
	discovery := remotePeer(entity.Device().NodeManagement(), model.EntityTypeTypeGridGuard)
	checkDiscovery := func(available bool) {
		t.Helper()
		discovery.read(t, model.CmdType{NodeManagementUseCaseData: &model.NodeManagementUseCaseDataType{}})
		announced := 0
		for _, item := range discovery.reply.NodeManagementUseCaseData.UseCaseInformation {
			for _, support := range item.UseCaseSupport {
				if support.UseCaseName == nil || *support.UseCaseName != model.UseCaseNameTypeLimitationOfPowerConsumption {
					continue
				}
				announced++
				if item.Address == nil || !slices.Equal(item.Address.Entity, entity.Address().Entity) ||
					entity.EntityType() != model.EntityTypeTypeHeatPumpAppliance ||
					item.Actor == nil || *item.Actor != model.UseCaseActorTypeControllableSystem ||
					support.UseCaseVersion == nil || *support.UseCaseVersion != "1.0.0" ||
					support.UseCaseAvailable == nil || *support.UseCaseAvailable != available ||
					!slices.Equal(support.ScenarioSupport, []model.UseCaseScenarioSupportType{1, 2, 3, 4}) {
					t.Fatalf("LPC discovery at %v: %+v, want available=%t", item.Address, support, available)
				}
			}
		}
		if announced != 1 {
			t.Fatalf("LPC discovery entries %d", announced)
		}
	}
	checkDiscovery(true)

	peer := remotePeer(serverFeature(entity, model.FeatureTypeTypeLoadControl), model.EntityTypeTypeGridGuard)
	peer.bind(t)
	peer.read(t, model.CmdType{LoadControlLimitListData: &model.LoadControlLimitListDataType{}})
	id := peer.reply.LoadControlLimitListData.LoadControlLimitData[0].LimitId
	write := func(row model.LoadControlLimitDataType, partial bool) model.ErrorType {
		row.LimitId = id
		cmd := model.CmdType{LoadControlLimitListData: &model.LoadControlLimitListDataType{
			LoadControlLimitData: []model.LoadControlLimitDataType{row},
		}}
		if partial {
			cmd.Filter = []model.FilterType{*model.NewFilterTypePartial()}
		} else {
			row.IsLimitChangeable = ptr(true)
			cmd.LoadControlLimitListData.LoadControlLimitData[0] = row
		}
		return peer.write(t, cmd)
	}
	for _, tc := range []struct {
		name      string
		active    bool
		value     *model.ScaledNumberType
		period    *model.TimePeriodType
		partial   bool
		arguments []semreg.TypedField
	}{
		{"active", true, scaled(24735, -1), heatPumpPeriod("PT120S"), false,
			heatPumpArgs(true, "24735", -1, heatPumpQuantity("energy.limit.consumption_duration", "12", 1, "unit.second"))},
		{"inactive retained watts", false, nil, nil, true, heatPumpArgs(false, "24735", -1)},
		{"inactive explicit watts", false, scaled(3219, 0), nil, false, heatPumpArgs(false, "3219", 0)},
		{"inactive explicit zero", false, scaled(0, -2), heatPumpPeriod("PT0S"), false,
			heatPumpArgs(false, "0", 0, heatPumpQuantity("energy.limit.consumption_duration", "0", 0, "unit.second"))},
		{"inactive missing watts", false, nil, nil, false, nil},
		{"inactive missing number", false, &model.ScaledNumberType{Scale: ptr(model.ScaleType(-2))}, nil, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(ops.requests)
			result := write(model.LoadControlLimitDataType{IsLimitActive: ptr(tc.active), Value: tc.value, TimePeriod: tc.period}, tc.partial)
			if tc.arguments == nil {
				if result.ErrorNumber != model.ErrorNumberTypeCommandRejected || len(ops.requests) != before {
					t.Fatalf("owner calls %d then %d, result %s", before, len(ops.requests), result.String())
				}
				return
			}
			if result.ErrorNumber != model.ErrorNumberTypeNoError || len(ops.requests) != before+1 {
				t.Fatalf("owner calls %d then %d, result %s", before, len(ops.requests), result.String())
			}
			got := ops.requests[before]
			got.Timeout = 0
			want.Arguments = tc.arguments
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("owner request %+v, want %+v", got, want)
			}
		})
	}
	owner.Snapshot.Capabilities = owner.Snapshot.Capabilities[:1]
	if losses := serveHeating(t, node, "g", nil, owner); !slices.Equal(losses, []string{"heating consumption-limit operation unknown"}) {
		t.Fatalf("withdrawn capability losses %v", losses)
	}
	checkDiscovery(false)
	before := len(ops.requests)
	if result := write(model.LoadControlLimitDataType{IsLimitActive: ptr(true), Value: scaled(4123, 0)}, false); result.ErrorNumber != model.ErrorNumberTypeCommandRejected || len(ops.requests) != before {
		t.Fatalf("withdrawn capability called owner, result %s", result.String())
	}
	if losses := serveHeating(t, node, "g", nil, owner); !slices.Equal(losses, []string{"heating consumption-limit operation unknown"}) {
		t.Fatalf("still withdrawn capability losses %v", losses)
	}
	checkDiscovery(false)
	owner.Snapshot = snapshot
	if losses := serveHeating(t, node, "g", nil, owner); len(losses) != 0 {
		t.Fatalf("restored capability losses %v", losses)
	}
	checkDiscovery(true)
	if result := write(model.LoadControlLimitDataType{IsLimitActive: ptr(true), Value: scaled(4123, 0)}, false); result.ErrorNumber != model.ErrorNumberTypeNoError || len(ops.requests) != before+1 {
		t.Fatalf("restored capability owner calls %d then %d, result %s", before, len(ops.requests), result.String())
	}
}

func heatPumpPeriod(duration string) *model.TimePeriodType {
	return &model.TimePeriodType{EndTime: model.NewAbsoluteOrRelativeTimeType(duration)}
}

func heatPumpArgs(active bool, power string, exponent int32, optional ...semreg.TypedField) []semreg.TypedField {
	return append([]semreg.TypedField{
		{ID: "energy.limit.consumption_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(active)}},
		heatPumpQuantity("energy.limit.consumption_active_power", power, exponent, "unit.watt"),
	}, optional...)
}

func heatPumpQuantity(id, coefficient string, exponent int32, unit string) semreg.TypedField {
	return semreg.TypedField{ID: semreg.DefinitionID(id), Value: semreg.Value{Kind: semreg.ValueQuantity,
		Quantity: &semreg.Quantity{Unit: semreg.DefinitionID(unit), Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}},
	}}
}

func TestHeatPumpLimitForwardsOnlyTheOriginalOpenDeadline(t *testing.T) {
	const operationID = "energy.operation.set_consumption_limit"
	now := time.Now()
	original := now.Add(time.Second)
	calls := 0
	handler := heatPumpLimitHandler(route{
		PeerLimitWrite: func(ref semreg.DefinitionRef, args []semreg.TypedField, actor, scenario string, deadline time.Time) bool {
			calls++
			if ref.ID != operationID || len(args) != 2 || actor != "EnergyGuard" || scenario != "LPC-sc1" || !deadline.Equal(original) {
				t.Fatalf("wrong native write scope or deadline: %v %v %q %q %v", ref, args, actor, scenario, deadline)
			}
			return true
		},
	})
	event := eebusfacade.PowerLimitEvent{
		Signal: eebusfacade.PowerLimitSignalLimit, ActivePresent: true, Active: true, WattValue: scaled(24735, -1),
	}
	if answer := handler(event); !answer.Answered || answer.Approve || calls != 0 {
		t.Fatalf("missing deadline: %+v, calls %d", answer, calls)
	}
	event.WriteApprovalDeadline = now.Add(-time.Second)
	if answer := handler(event); !answer.Answered || answer.Approve || calls != 0 {
		t.Fatalf("expired deadline: %+v, calls %d", answer, calls)
	}
	event.WriteApprovalDeadline = original
	if answer := handler(event); !answer.Answered || !answer.Approve || calls != 1 {
		t.Fatalf("current deadline: %+v, calls %d", answer, calls)
	}
}

func TestHeatPumpForwardsDecodedWrittenPeriod(t *testing.T) {
	for wire, seconds := range map[string]string{"PT27S": "27", "PT0S": "0"} {
		t.Run(wire, func(t *testing.T) {
			var period model.TimePeriodType
			if err := json.Unmarshal([]byte(`{"endTime":"`+wire+`"}`), &period); err != nil {
				t.Fatal(err)
			}
			time.Sleep(1100 * time.Millisecond)
			want := heatPumpArgs(true, "2451", 0,
				heatPumpQuantity("energy.limit.consumption_duration", seconds, 0, "unit.second"))
			calls := 0
			handler := heatPumpLimitHandler(route{
				PeerLimitWrite: func(_ semreg.DefinitionRef, args []semreg.TypedField, _, _ string, _ time.Time) bool {
					calls++
					if !reflect.DeepEqual(args, want) {
						t.Fatalf("owner arguments = %v, want duration %s s", args, seconds)
					}
					return true
				},
			})
			answer := handler(eebusfacade.PowerLimitEvent{
				Signal: eebusfacade.PowerLimitSignalLimit, ActivePresent: true, Active: true,
				WattValue: scaled(2451, 0), WrittenPeriod: &period, WriteApprovalDeadline: time.Now().Add(time.Second),
			})
			if !answer.Approve || calls != 1 {
				t.Fatalf("answer %+v, owner calls %d", answer, calls)
			}
		})
	}
}

package battery

import (
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func TestControlWithdrawalRemovesServerFeatures(t *testing.T) {
	node := preparedBattery(t, "ElectricalStorage")
	if _, err := ServeControl(node, "b", nil, true, route{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"DeviceConfiguration", "DeviceDiagnosis", "Setpoint"}
	if got := node.ObservedServerFeatures("b"); !slices.Equal(got, want) {
		t.Fatalf("served features %v, want %v", got, want)
	}
	if err := node.WithdrawUseCase("b", "Inverter", "controlOfBattery"); err != nil {
		t.Fatal(err)
	}
	if got := node.ObservedServerFeatures("b"); len(got) != 0 {
		t.Fatalf("withdrawn Control of Battery left server features %v", got)
	}
}

func TestControlAndPowerLimitShareConfigurationApproval(t *testing.T) {
	for _, first := range []string{"battery", "production"} {
		for _, withdrawn := range []string{"battery", "production"} {
			t.Run(first+"_first_withdraw_"+withdrawn, func(t *testing.T) {
				node := preparedBattery(t, "ElectricalStorage")
				ops := &scopedFixture{result: semdriver.OperationResult{Status: "accepted", Delivery: operation.DeliverySent}}
				const mode = "storage.configuration.control_mode"
				const duration = "storage.configuration.failsafe_duration_minimum"
				powerWrites := make(chan eebusfacade.PowerLimitEvent, 4)
				serveBattery := func() {
					t.Helper()
					owner := controlRoute(ops, "set_control_mode", "set_failsafe_duration_minimum")
					facts := []fact{{Element: mode, Value: semanticSymbol(mode, "auto")}, {Element: duration, Value: quantity("7200", 0, second)}}
					if _, err := ServeControl(node, "b", facts, true, owner); err != nil {
						t.Fatal(err)
					}
				}
				serveProduction := func() {
					t.Helper()
					if err := node.ServePowerLimit("b", eebusfacade.PowerLimitKindProduction, func(event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
						if event.Signal == eebusfacade.PowerLimitSignalFailsafeLimit {
							powerWrites <- event
						}
						return eebusfacade.PowerLimitAnswer{Answered: true, Approve: true}
					}); err != nil {
						t.Fatal(err)
					}
				}
				if first == "battery" {
					serveBattery()
					serveProduction()
				} else {
					serveProduction()
					serveBattery()
				}
				_, entity := resolveEntity(node, "b")
				peer := remotePeer(serverFeature(entity, "DeviceConfiguration"), "CEM")
				entity.Device().AddRemoteDeviceForSki(peer.device.Ski(), peer.device)
				t.Cleanup(func() { entity.Device().RemoveRemoteDevice(peer.device.Ski()) })
				peer.bind(t)
				key := func(name model.DeviceConfigurationKeyNameType) model.DeviceConfigurationKeyIdType {
					t.Helper()
					peer.read(t, model.CmdType{DeviceConfigurationKeyValueDescriptionListData: &model.DeviceConfigurationKeyValueDescriptionListDataType{}})
					id, found := configurationID(peer.reply.DeviceConfigurationKeyValueDescriptionListData, name)
					if !found {
						t.Fatalf("missing configuration key %s", name)
					}
					return id
				}
				modeKey := key("batteryActiveControlMode")
				powerKey := key(model.DeviceConfigurationKeyNameTypeFailsafeProductionActivePowerLimit)
				durationKey := key(model.DeviceConfigurationKeyNameTypeFailsafeDurationMinimum)
				writeKey := func(id model.DeviceConfigurationKeyIdType, value *model.DeviceConfigurationKeyValueValueType) model.ErrorType {
					t.Helper()
					filter := model.NewFilterTypePartial()
					filter.DeviceConfigurationKeyValueListDataSelectors = &model.DeviceConfigurationKeyValueListDataSelectorsType{KeyId: &id}
					return peer.write(t, model.CmdType{
						Filter: []model.FilterType{*filter},
						DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{
							DeviceConfigurationKeyValueData: []model.DeviceConfigurationKeyValueDataType{{KeyId: &id, Value: value}},
						},
					})
				}
				writeBattery := func(id model.DeviceConfigurationKeyIdType, value *model.DeviceConfigurationKeyValueValueType, want model.ErrorNumberType, calls int) {
					t.Helper()
					result := writeKey(id, value)
					if result.ErrorNumber != want || len(ops.requests) != calls {
						t.Errorf("battery key %d returned %d with %d owner calls, want %d with %d calls", id, result.ErrorNumber, len(ops.requests), want, calls)
					}
				}
				writeMode := func(mode model.DeviceConfigurationKeyValueStringType, want model.ErrorNumberType, calls int) {
					t.Helper()
					writeBattery(modeKey, &model.DeviceConfigurationKeyValueValueType{String: &mode}, want, calls)
				}
				writePower := func(watts float64, want model.ErrorNumberType) {
					t.Helper()
					result := writeKey(powerKey, &model.DeviceConfigurationKeyValueValueType{ScaledNumber: model.NewScaledNumberType(watts)})
					if result.ErrorNumber != want {
						t.Errorf("production failsafe returned %d, want %d", result.ErrorNumber, want)
						return
					}
					if want == model.ErrorNumberTypeNoError {
						select {
						case event := <-powerWrites:
							if event.Watts != watts {
								t.Errorf("production handler received %v W, want %v W", event.Watts, watts)
							}
						case <-time.After(time.Second):
							t.Error("production handler received no failsafe write")
						}
					}
				}
				writeMode("power", model.ErrorNumberTypeNoError, 1)
				writeMode("auto", model.ErrorNumberTypeCommandRejected, 1)
				writePower(120, model.ErrorNumberTypeNoError)
				writeBattery(durationKey, &model.DeviceConfigurationKeyValueValueType{Duration: model.NewDurationType(time.Hour)}, model.ErrorNumberTypeCommandRejected, 1)
				writeBattery(durationKey, &model.DeviceConfigurationKeyValueValueType{Duration: model.NewDurationType(3 * time.Hour)}, model.ErrorNumberTypeNoError, 2)
				if len(ops.requests) == 2 && (ops.requests[0].Operation.ID != "storage.operation.set_control_mode" ||
					ops.requests[1].Operation.ID != "storage.operation.set_failsafe_duration_minimum") {
					t.Errorf("battery writes reached %s and %s", ops.requests[0].Operation.ID, ops.requests[1].Operation.ID)
				}

				peer.read(t, model.CmdType{DeviceConfigurationKeyValueListData: &model.DeviceConfigurationKeyValueListDataType{}})
				replacement := &model.DeviceConfigurationKeyValueListDataType{
					DeviceConfigurationKeyValueData: slices.Clone(peer.reply.DeviceConfigurationKeyValueListData.DeviceConfigurationKeyValueData),
				}
				for i := range replacement.DeviceConfigurationKeyValueData {
					row := &replacement.DeviceConfigurationKeyValueData[i]
					if *row.KeyId == durationKey {
						row.Value = &model.DeviceConfigurationKeyValueValueType{Duration: model.NewDurationType(time.Hour)}
					}
				}
				result := peer.write(t, model.CmdType{DeviceConfigurationKeyValueListData: replacement})
				if result.ErrorNumber != model.ErrorNumberTypeCommandRejected || len(ops.requests) != 2 {
					t.Errorf("replacement bypassed battery approval, result %d with %d owner calls", result.ErrorNumber, len(ops.requests))
				}

				if withdrawn == "battery" {
					if err := node.WithdrawUseCase("b", "Inverter", "controlOfBattery"); err != nil {
						t.Fatal(err)
					}
					writePower(180, model.ErrorNumberTypeNoError)
					writeMode("pcc", model.ErrorNumberTypeCommandRejected, 2)
					writeBattery(durationKey, &model.DeviceConfigurationKeyValueValueType{Duration: model.NewDurationType(4 * time.Hour)}, model.ErrorNumberTypeNoError, 2)
				} else {
					if err := node.WithdrawUseCase("b", model.UseCaseActorTypeControllableSystem, model.UseCaseNameTypeLimitationOfPowerProduction); err != nil {
						t.Fatal(err)
					}
					writeMode("pcc", model.ErrorNumberTypeNoError, 3)
					writePower(180, model.ErrorNumberTypeCommandRejected)
				}
			})
		}
	}
}

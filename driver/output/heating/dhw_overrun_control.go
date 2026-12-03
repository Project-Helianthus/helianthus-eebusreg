package heating

import (
	"reflect"
	"slices"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const dhwOverrunDescriptionFunction = model.FunctionTypeHvacOverrunDescriptionListData
const dhwOverrunStatusFunction = model.FunctionTypeHvacOverrunListData
const dhwOverrunID = model.HvacOverrunIdType(1)

// DHWControls supplies the current circuit's independent configuration routes.
type DHWControls struct {
	Mode         roomModeWrite
	StartLoading roomModeWrite
	StopLoading  roomModeWrite
}

type dhwOverrunControl struct {
	start roomModeWrite
	stop  roomModeWrite
}

func (feature *roomModeFeature) dispatchDHWOverrun(msg *spineapi.Message) model.ErrorType {
	control := feature.overrunControl.Load()
	if control == nil || !feature.currentConfigurationPeer(msg) {
		return reject("DHW loading owner is unavailable")
	}
	data := msg.Cmd.HvacOverrunListData
	if len(data.HvacOverrunData) != 1 || msg.FilterDelete != nil ||
		!reflect.DeepEqual(msg.FilterPartial, model.NewFilterTypePartial()) {
		return reject("DHW loading write")
	}
	entry := data.HvacOverrunData[0]
	if entry.OverrunId == nil || *entry.OverrunId != dhwOverrunID || entry.OverrunStatus == nil ||
		entry.TimeTableId != nil || entry.IsOverrunStatusChangeable != nil {
		return reject("DHW overrun address or fields")
	}
	var write roomModeWrite
	var operation, scenario string
	switch *entry.OverrunStatus {
	case model.HvacOverrunStatusTypeActive:
		write, operation, scenario = control.start, "thermal.dhw.operation_start_one_time_overrun", "CDSF-sc2"
	case model.HvacOverrunStatusTypeInactive:
		write, operation, scenario = control.stop, "thermal.dhw.operation_stop_one_time_overrun", "CDSF-sc3"
	}
	deadline := msg.WriteApprovalDeadline
	remaining := time.Until(deadline)
	if deadline.IsZero() || remaining <= 0 || write == nil || feature.overrunControl.Load() != control {
		return reject("DHW loading action is unavailable")
	}
	args := []semreg.TypedField{{ID: dhwOverrunElement, Value: semreg.Value{
		Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: dhwOverrunElement, Token: string(*entry.OverrunStatus), Known: true},
	}}}
	outcome, err := write(thermalRef(operation), args, operations.Budget{Absolute: deadline, Timeout: remaining},
		string(model.UseCaseActorTypeConfigurationAppliance), scenario)
	if err != nil || outcome.Reply != operations.ReplyACK {
		return reject("DHW loading was not accepted")
	}
	return model.ErrorType{ErrorNumber: model.ErrorNumberTypeNoError}
}

func dhwConfigurationScenarios(mode bool, overrun model.HvacOverrunStatusType, controls DHWControls) []model.UseCaseScenarioSupportType {
	var scenarios []model.UseCaseScenarioSupportType
	if mode {
		scenarios = append(scenarios, 1)
	}
	if overrun != "" && controls.StartLoading != nil {
		scenarios = append(scenarios, 2)
	}
	if overrun != "" && controls.StopLoading != nil && len(scenarios) != 0 {
		scenarios = append(scenarios, 3)
	}
	return scenarios
}

func (feature *roomModeFeature) installDHWConfiguration(node *eebusfacade.OutputNode, address string,
	actor model.UseCaseActorType, scenarios []model.UseCaseScenarioSupportType, routes roomModeRoutes,
	control *dhwOverrunControl, overrunPublished bool,
) error {
	if feature != nil {
		feature.overrunPublished.Store(overrunPublished)
		feature.overrunControl.Store(control)
		if len(routes) != 0 {
			feature.routes.Store(&routes)
		}
	}
	if err := publishDHWConfiguration(node, address, actor, scenarios); err != nil {
		if feature != nil {
			feature.overrunControl.Store(nil)
			feature.routes.Store(nil)
		}
		return err
	}
	return nil
}

func publishDHWConfiguration(node *eebusfacade.OutputNode, address string, actor model.UseCaseActorType, scenarios []model.UseCaseScenarioSupportType) error {
	const useCase = model.UseCaseNameTypeConfigurationOfDhwSystemFunction
	previous, _ := node.UseCaseScenarios(address, actor, useCase)
	if slices.Equal(previous, scenarios) {
		return nil
	}
	if len(scenarios) == 0 {
		return node.WithdrawUseCase(address, actor, useCase)
	}
	_, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
		Actor: actor, Name: useCase, Version: "1.0.0", SubRevision: model.UseCaseDocumentSubRevisionRelease,
		Available: true, Scenarios: scenarios, Features: []string{"hvac"},
	})
	return err
}

package heating

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	heatPumpLimitActor = model.UseCaseActorTypeControllableSystem
	heatPumpLimitName  = model.UseCaseNameTypeLimitationOfPowerConsumption
)

func energyLimitRef(id semreg.DefinitionID) semreg.DefinitionRef {
	const version = "1.0.0"
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.energy_management", Version: version}, ID: id, Version: version,
	}
}

func serveHeatPumpLimit(node *eebusfacade.OutputNode, address string, entity spineapi.EntityLocalInterface, owner route) ([]string, error) {
	admitted := owner.PeerLimitWrite != nil && advertised(owner, energyLimitRef("energy.capability.set_consumption_limit"))
	published := heatPumpLimitSupport(entity)
	if !admitted {
		losses := []string{"heating consumption-limit operation unknown"}
		if published == nil || (published.UseCaseAvailable != nil && !*published.UseCaseAvailable) {
			return losses, nil
		}
		err := node.ServePowerLimit(address, eebusfacade.PowerLimitKindConsumption, heatPumpLimitHandler(route{}))
		return losses, errors.Join(err, publishHeatPumpLimitAvailability(node, address, false))
	}

	// The existing facade requires an available announcement to replace its handler.
	restore := published != nil && published.UseCaseAvailable != nil && !*published.UseCaseAvailable
	if restore {
		if err := publishHeatPumpLimitAvailability(node, address, true); err != nil {
			return nil, err
		}
	}
	err := node.ServePowerLimit(address, eebusfacade.PowerLimitKindConsumption, heatPumpLimitHandler(owner))
	if restore && err != nil {
		err = errors.Join(err, publishHeatPumpLimitAvailability(node, address, false))
	}
	return nil, err
}

func heatPumpLimitSupport(entity spineapi.EntityLocalInterface) *model.UseCaseSupportType {
	data, err := spine.LocalFeatureDataCopyOfType[*model.NodeManagementUseCaseDataType](entity.Device().NodeManagement(), model.FunctionTypeNodeManagementUseCaseData)
	if err != nil || data == nil {
		return nil
	}
	for _, item := range data.UseCaseInformation {
		if item.Actor == nil || *item.Actor != heatPumpLimitActor || item.Address == nil || !slices.Equal(item.Address.Entity, entity.Address().Entity) {
			continue
		}
		for _, support := range item.UseCaseSupport {
			if support.UseCaseName != nil && *support.UseCaseName == heatPumpLimitName {
				return &support
			}
		}
	}
	return nil
}

func publishHeatPumpLimitAvailability(node *eebusfacade.OutputNode, address string, available bool) error {
	_, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
		Actor: heatPumpLimitActor, Name: heatPumpLimitName, Version: "1.0.0",
		SubRevision: model.UseCaseDocumentSubRevisionRelease, Available: available,
		Scenarios: []model.UseCaseScenarioSupportType{1, 2, 3, 4},
		Features:  []string{"device configuration", "device diagnosis", "electrical connection", "load control"},
	})
	return err
}

func heatPumpLimitHandler(owner route) eebusfacade.PowerLimitHandler {
	return func(event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
		if event.Signal != eebusfacade.PowerLimitSignalLimit {
			return eebusfacade.PowerLimitAnswer{}
		}
		answer := eebusfacade.PowerLimitAnswer{Answered: true}
		if owner.PeerLimitWrite == nil || !time.Now().Before(event.WriteApprovalDeadline) {
			return answer
		}
		args := consumptionLimitArguments(event)
		if args != nil {
			answer.Approve = owner.PeerLimitWrite(energyLimitRef("energy.operation.set_consumption_limit"),
				args, "EnergyGuard", "LPC-sc1", event.WriteApprovalDeadline)
		}
		return answer
	}
}

func consumptionLimitArguments(event eebusfacade.PowerLimitEvent) []semreg.TypedField {
	if !event.ActivePresent || event.WattValue == nil || event.WattValue.Number == nil {
		return nil
	}
	watts := limitDecimal(int64(*event.WattValue.Number), scaleOrZero(event.WattValue))
	if watts.Validate() != nil {
		return nil
	}
	args := []semreg.TypedField{
		{ID: "energy.limit.consumption_active", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: ptr(event.Active)}},
		{ID: "energy.limit.consumption_active_power", Value: semreg.Value{Kind: semreg.ValueQuantity,
			Quantity: &semreg.Quantity{Unit: "unit.watt", Number: watts}}},
	}
	if event.WrittenPeriod != nil {
		duration, _, written := event.WrittenPeriod.WrittenRelativeEnd()
		var err error
		if !written {
			duration, err = event.WrittenPeriod.GetDuration()
		}
		if err != nil {
			return nil
		}
		args = append(args, semreg.TypedField{ID: "energy.limit.consumption_duration", Value: semreg.Value{Kind: semreg.ValueQuantity,
			Quantity: &semreg.Quantity{Unit: "unit.second", Number: limitDecimal(int64(duration), -9)}}})
	}
	return args
}

func limitDecimal(coefficient int64, exponent int32) semreg.Decimal {
	if coefficient == 0 {
		return semreg.Decimal{Coefficient: "0"}
	}
	digits := strconv.FormatInt(coefficient, 10)
	trimmed := strings.TrimRight(digits, "0")
	return semreg.Decimal{Coefficient: trimmed, Exponent10: exponent + int32(len(digits)-len(trimmed))}
}

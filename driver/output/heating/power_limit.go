package heating

import (
	"strconv"
	"strings"

	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
)

func energyLimitRef(id semreg.DefinitionID) semreg.DefinitionRef {
	const version = "1.0.0"
	return semreg.DefinitionRef{
		Pack: semreg.PackRef{ID: "helianthus.pack.energy_management", Version: version}, ID: id, Version: version,
	}
}

func serveHeatPumpLimit(node *eebusfacade.OutputNode, address string, owner route) ([]string, error) {
	available := owner.PeerWrite != nil && advertised(owner, energyLimitRef("energy.capability.set_consumption_limit"))
	var losses []string
	if !available {
		losses = []string{"heating consumption-limit operation unknown"}
		if !node.HasUseCaseSupport(address, model.UseCaseActorTypeControllableSystem, model.UseCaseNameTypeLimitationOfPowerConsumption) {
			return losses, nil
		}
	}
	return losses, node.ServePowerLimit(address, eebusfacade.PowerLimitKindConsumption, func(event eebusfacade.PowerLimitEvent) eebusfacade.PowerLimitAnswer {
		if event.Signal != eebusfacade.PowerLimitSignalLimit {
			return eebusfacade.PowerLimitAnswer{}
		}
		answer := eebusfacade.PowerLimitAnswer{Answered: true}
		if !available {
			return answer
		}
		args := consumptionLimitArguments(event)
		if args != nil {
			answer.Approve, _ = owner.PeerWrite(owner.Snapshot, owner.Resource, energyLimitRef("energy.operation.set_consumption_limit"),
				args, "EnergyGuard", "LPC-sc1")
		}
		return answer
	})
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
		duration, err := event.WrittenPeriod.GetDuration()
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

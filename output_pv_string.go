package eebusruntime

import (
	"slices"
	"strings"

	pvstring "github.com/Project-Helianthus/helianthus-eebusreg/driver/output/string"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

const pvStringActor, pvStringUseCase = "PVString", "monitoringOfPvString"

func (b *OutputBinding) withdrawPVString(node *eebusfacade.OutputNode, resourceID string) error {
	entity, exists := b.byResource[resourceID]
	if !exists || entity.withdrawn {
		return nil
	}
	entity.pvStringFacts = nil
	entity.render = nil
	b.byResource[resourceID] = entity
	if !node.HasUseCaseSupport(entity.address, pvStringActor, pvStringUseCase) {
		return nil
	}
	return node.WithdrawUseCase(entity.address, pvStringActor, pvStringUseCase)
}

var requiredPVStringMeasurements = [...]struct{ element, unit string }{
	{"pv.string.power", "unit.watt"},
	{"pv.string.current", "unit.ampere"},
	{"pv.string.voltage", "unit.volt"},
}

func (b *OutputBinding) applyPVString(result LensResult) error {
	entity := b.byResource[result.ResourceID]
	updates := make([]LensFact, 0, len(result.Facts)+len(result.MissingElements))
	for _, fact := range result.Facts {
		if fact.Phase == "" && fact.Connector == "" {
			updates = append(updates, fact)
		}
	}
	for _, element := range result.MissingElements {
		updates = append(updates, LensFact{Element: element})
	}
	entity.pvStringFacts = retainScopedFacts(entity.pvStringFacts, updates)
	entity.render = func() error { return b.servePVString(result.ResourceID, entity.pvStringFacts) }
	b.byResource[result.ResourceID] = entity
	return entity.render()
}

func (b *OutputBinding) servePVString(resourceID string, facts []LensFact) error {
	node, ok := b.node.(*eebusfacade.OutputNode)
	if !ok {
		return errExistingNode
	}
	address := b.byResource[resourceID].address
	native := publicationLeafFacts(facts)
	var losses []string
	for _, required := range requiredPVStringMeasurements {
		index := slices.IndexFunc(native, func(fact publicationLeafFact) bool { return fact.Element == required.element })
		if index < 0 || !validPVStringQuantity(native[index].Value, required.unit) ||
			slices.ContainsFunc(native[index+1:], func(fact publicationLeafFact) bool { return fact.Element == required.element }) {
			losses = append(losses, required.element)
		}
	}
	delete(b.gaps, resourceID)
	if len(losses) != 0 {
		b.recordGaps(resourceID, losses)
		if node.HasUseCaseSupport(address, pvStringActor, pvStringUseCase) {
			return node.WithdrawUseCase(address, pvStringActor, pvStringUseCase)
		}
		return nil
	}
	for index := range native {
		fact := &native[index]
		if fact.Element != "pv.string.power" && fact.Element != "pv.string.current" && fact.Element != "pv.dc.energy" {
			continue
		}
		if fact.Value.Quantity != nil {
			number := &fact.Value.Quantity.Number
			if strings.HasPrefix(number.Coefficient, "-") {
				fact.Value = semreg.Value{}
			} else if number.Coefficient != "0" {
				number.Coefficient = "-" + number.Coefficient
			}
		}
	}
	losses, err := pvstring.Serve(node, address, "resource.pv_string", native)
	b.recordGaps(resourceID, losses)
	return err
}

func validPVStringQuantity(value semreg.Value, unit string) bool {
	return value.Quantity != nil && value.Quantity.Unit == semreg.DefinitionID(unit) &&
		value.Quantity.Number.Validate() == nil && !strings.HasPrefix(value.Quantity.Number.Coefficient, "-")
}

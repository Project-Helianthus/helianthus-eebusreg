package inbound

import (
	ucapi "github.com/Project-Helianthus/helianthus-eebus-go/usecases/api"
	rows "github.com/Project-Helianthus/helianthus-eebusreg/driver/rows/inbound"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

const chargingStateElement = "evse.status.state"

var stackChargeStates = map[model.DeviceDiagnosisOperatingStateType]ucapi.EVChargeStateType{
	model.DeviceDiagnosisOperatingStateTypeNormalOperation: ucapi.EVChargeStateTypeActive,
	model.DeviceDiagnosisOperatingStateTypeFinished:        ucapi.EVChargeStateTypeFinished,
}

var connectedChargingStates = map[string]string{
	"charging": "plugged_in_charging",
	"complete": "plugged_in_no_demand",
}

func (w *world) projectCharge(remote Remote, entity Entity, reading Reading, updated map[string]struct{}) error {
	generation, priority, ok, err := w.readyReading(remote, reading)
	if err != nil || !ok {
		return err
	}
	node, ok := w.connectorOf(remote.Device, entityText(entity.Address))
	if !ok {
		w.note(remote.Device, "subject:"+reading.Field)
		return nil
	}
	text := string(stackChargeStates[model.DeviceDiagnosisOperatingStateType(reading.Text)])
	projected := rows.Project(rows.Observation{
		UseCase: model.UseCaseNameTypeEVCommissioningAndConfiguration, Scenario: 7,
		Name: reading.Field, Text: &text, Paired: true,
	})
	if len(projected.Facts) == 0 {
		w.note(remote.Device, "projection_loss:evse.status.charging:"+reading.Text)
		return nil
	}
	for _, fact := range projected.Facts {
		w.storeObservation(remote, reading, node, string(fact.Element), node.slot, "", generation, priority,
			observationValue{symbol: fact.Value.Symbol}, updated)
	}
	return nil
}

func (w *world) deriveChargingState(remote Remote, updated map[string]struct{}) error {
	for _, connector := range w.kindNodes(remote.Device, "resource.connector") {
		if err := w.projectChargingState(remote, connector, updated); err != nil {
			return err
		}
	}
	w.withdrawChargingState(remote, updated)
	return nil
}

func (w *world) projectChargingState(remote Remote, connector placedNode, updated map[string]struct{}) error {
	connection, ok := w.observedSymbol(connector.slot, "evse.status.connection", updated)
	if !ok {
		return nil
	}
	source, token := connection, "not_plugged_in"
	if connection.symbol.Token == "connected" {
		charging, ok := w.observedSymbol(connector.slot, "evse.status.charging", updated)
		if !ok {
			return w.noteChargingStateLoss(remote, connector)
		}
		token, ok = connectedChargingStates[charging.symbol.Token]
		if !ok || charging.generation != connection.generation {
			return nil
		}
		source = charging
		source.observed = min(charging.observed, connection.observed)
		if connection.priority < charging.priority {
			source.rank, source.priority = connection.rank, connection.priority
		}
	}
	source.fact = chargingStateElement
	source.path = sourcePath(source.rank, remote.Device, connector.slot, chargingStateElement, "")
	source.symbol = &semreg.Symbol{Namespace: chargingStateElement, Token: token, Known: true}
	source.revision = 1
	if previous, exists := w.facts[source.path]; exists {
		source.revision = previous.revision
		if !sameObservation(previous, source) {
			source.revision++
		}
	}
	w.facts[source.path] = source
	updated[source.path] = struct{}{}
	return nil
}

func (w *world) observedSymbol(slot, element string, updated map[string]struct{}) (placedFact, bool) {
	var best placedFact
	found := false
	for path := range updated {
		fact := w.facts[path]
		if fact.slot != slot || fact.fact != element || fact.symbol == nil {
			continue
		}
		if !found || fact.priority > best.priority {
			best, found = fact, true
		}
	}
	return best, found
}

func (w *world) noteChargingStateLoss(remote Remote, connector placedNode) error {
	for _, entity := range remote.Entities {
		if own, ok := w.connectorOf(remote.Device, entityText(entity.Address)); !ok || own.slot != connector.slot {
			continue
		}
		for _, reading := range entity.Readings {
			if reading.Field != "chargeState" {
				continue
			}
			_, _, ok, err := w.readyReading(remote, reading)
			if err != nil {
				return err
			}
			if ok {
				w.note(remote.Device, "projection_loss:"+chargingStateElement+":"+reading.Text)
			}
		}
	}
	return nil
}

func (w *world) withdrawChargingState(remote Remote, updated map[string]struct{}) {
	if _, stopped := w.stopped[remote.SKI][remote.Generation]; stopped {
		return
	}
	for path, fact := range w.facts {
		if fact.ski != remote.SKI || fact.fact != chargingStateElement || fact.withdrawn {
			continue
		}
		if _, current := updated[path]; !current {
			w.facts[path] = withdrawFact(fact)
		}
	}
}

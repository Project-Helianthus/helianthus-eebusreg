package ev

import (
	"reflect"
	"slices"

	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

const (
	phaseScopeCEM         = "CEM"
	phaseScopeEnergyGuard = "EnergyGuard"
)

// BindingScope assigns an immutable role for this native binding. OPEV uses a
// CEM entity for both actors and distinguishes a dedicated guard in UseCase
// discovery. A CEM without a dedicated declaration retains its combined role.
func (f *phaseLimitFeature) BindingScope(client spineapi.FeatureRemoteInterface) (string, bool) {
	entity := client.Entity()
	if entity.EntityType() != model.EntityTypeTypeCEM {
		return "", false
	}
	var dedicated, combined bool
	for _, info := range client.Device().UseCases() {
		if info.Address == nil || info.Actor == nil || !slices.Equal(info.Address.Entity, entity.Address().Entity) ||
			(info.Address.Device != nil && !reflect.DeepEqual(info.Address.Device, client.Device().Address())) ||
			!slices.ContainsFunc(info.UseCaseSupport, phaseCurtailmentSupport) {
			continue
		}
		switch *info.Actor {
		case model.UseCaseActorTypeEnergyGuard:
			dedicated = true
		case model.UseCaseActorTypeCEM:
			combined = true
		}
	}
	if dedicated {
		return phaseScopeEnergyGuard, !combined
	}
	return phaseScopeCEM, true
}

func phaseCurtailmentSupport(support model.UseCaseSupportType) bool {
	return support.UseCaseName != nil && *support.UseCaseName == opev &&
		support.UseCaseVersion != nil && *support.UseCaseVersion == "1.0.1" &&
		support.UseCaseAvailable != nil && *support.UseCaseAvailable && slices.Contains(support.ScenarioSupport, 1)
}

func (f *phaseLimitFeature) phaseWriter(client spineapi.FeatureRemoteInterface, row phaseLimitRow) (string, bool) {
	var actor string
	var guardBound bool
	for _, binding := range f.entity.Device().BindingManager().BindingsOnFeature(*f.Address()) {
		guardBound = guardBound || binding.Scope == phaseScopeEnergyGuard
		owner := binding.ClientFeature
		if owner.Device().Ski() == client.Device().Ski() && reflect.DeepEqual(owner.Address(), client.Address()) {
			actor = binding.Scope
		}
	}
	switch row.useCase {
	case opev:
		return actor, actor == phaseScopeEnergyGuard || (actor == phaseScopeCEM && !guardBound)
	case oscev:
		return actor, actor == phaseScopeCEM
	default:
		return "", false
	}
}

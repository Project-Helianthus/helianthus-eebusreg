package ev

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type fact = struct {
	Element       string
	Phase         string
	Value         semreg.Value
	Assertion     semreg.AssertionKind
	Key           *semreg.FactKey
	PhaseResource string
}

type setting = struct {
	Capture operations.Capture
	Write   func(context.Context, semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)
}

type routes = struct {
	Owner       string
	Phases      map[string]string
	Settings    map[string]setting
	Partial     bool
	Peers       []diagnosisPeerSelector
	Observe     func(peerDiagnosisObservation)
	PeerCurrent func(string, any, string, ...string) bool
}

type factKey struct {
	element string
	phase   string
}

type scenarioKey struct {
	useCase model.UseCaseNameType
	number  model.UseCaseScenarioSupportType
}

const (
	measurementFeature          = "measurement"
	electricalConnectionFeature = "electrical connection"
)

const slotHeld semreg.AssertionKind = "held"

// Serialize EV updates across the handoff from fact publication to the
// facade methods, which acquire the node lock themselves.
var serveMu sync.Mutex

// Serve publishes admitted facts on an existing EV directly nested under the
// existing EVSE named by parent on the output node. Omitted facts retain their
// published values. Explicitly unknown facts clear previously published values
// at their supplied scope. Losses report facts or scenarios the leaf could not
// serve and can accompany successful publication.
//
// See the [eeBUS output publication contract] for protocol semantics.
//
// [eeBUS output publication contract]: https://github.com/Project-Helianthus/helianthus-docs-eebus/blob/main/api/_candidate/eebus-output-publication-v1.md
func Serve(surface any, address, parent string, facts []fact, settings ...routes) ([]string, error) {
	node, ok := surface.(*eebusfacade.OutputNode)
	if !ok || node == nil {
		return nil, errors.New("existing output node is unavailable")
	}
	serveMu.Lock()
	defer serveMu.Unlock()

	ready := map[scenarioKey]bool{{evcc, 1}: true, {evcc, 8}: true}
	var owner routes
	if len(settings) != 0 {
		owner = settings[0]
	}
	losses, err := publishVehicleFacts(node, address, parent, facts, owner, ready)
	if err != nil {
		return losses, err
	}
	var peerSKIs []string
	for _, peer := range owner.Peers {
		peerSKIs = append(peerSKIs, peer.RemoteSKI)
	}
	node.WatchVehiclePeerTopology(address, peerSKIs, func(vehicle spineapi.EntityLocalInterface, reads *eebusfacade.VehiclePeerReads) {
		refreshPeerDiagnosis(vehicle, owner.Peers, reads)
	}, vehicleDiagnosisObserver(owner.Peers, owner.Observe))
	discoveryLosses, err := publishUseCases(node, address, ready)
	losses = append(losses, discoveryLosses...)
	slices.Sort(losses)
	return slices.Compact(losses), err
}

func publishVehicleFacts(node *eebusfacade.OutputNode, address, parent string, facts []fact, owner routes, ready map[scenarioKey]bool) ([]string, error) {
	// OutputNode exposes no entity lookup or readback of published feature data.
	// Keep the field access here until the facade can supply that surface.
	value := reflect.ValueOf(node).Elem()
	mutex, letters := value.FieldByName("mu"), value.FieldByName("byLetter")
	if !mutex.IsValid() || mutex.Type() != reflect.TypeFor[sync.Mutex]() ||
		!letters.IsValid() || letters.Type() != reflect.TypeFor[map[string]spineapi.EntityLocalInterface]() {
		return nil, errors.New("output node entity lookup is unavailable")
	}
	lock := (*sync.Mutex)(mutex.Addr().UnsafePointer())
	lock.Lock()
	defer lock.Unlock()

	entities := *(*map[string]spineapi.EntityLocalInterface)(letters.Addr().UnsafePointer())
	vehicle, evse := entities[address], entities[parent]
	if vehicle == nil || evse == nil || vehicle.EntityType() != model.EntityTypeTypeEV || evse.EntityType() != model.EntityTypeTypeEVSE {
		return nil, errors.New("existing EV entity and EVSE parent are required")
	}
	path, parentPath := vehicle.Address().Entity, evse.Address().Entity
	if len(path) != len(parentPath)+1 || !slices.Equal(path[:len(parentPath)], parentPath) {
		return nil, errors.New("existing EV is outside the named EVSE")
	}

	held := map[factKey]semreg.Value{}
	for _, input := range facts {
		if input.Assertion == slotHeld {
			held[factKey{input.Element, input.Phase}] = input.Value
		}
	}
	facts = slices.DeleteFunc(slices.Clone(facts), func(input fact) bool { return input.Assertion == slotHeld })

	selected := make(map[factKey]fact, len(facts))
	for _, input := range facts {
		if input.PhaseResource != "" {
			if owner.Phases[input.Phase] != input.PhaseResource {
				continue
			}
		} else if input.Key != nil {
			continue
		}
		key := factKey{input.Element, input.Phase}
		if _, duplicate := selected[key]; duplicate {
			selected[key] = fact{}
			continue
		}
		selected[key] = input
	}
	losses, err := publishMeasurements(vehicle, selected, held, ready)
	if err != nil {
		return losses, err
	}
	commissioningLosses, err := publishCommissioning(vehicle, selected, ready)
	losses = append(losses, commissioningLosses...)
	if err != nil {
		return losses, err
	}
	if err := publishPhaseLimits(vehicle, selected, owner, ready); err != nil {
		return losses, err
	}
	if err := publishSeries(vehicle, facts, owner, ready); err != nil {
		return losses, err
	}
	if err := publishTariff(vehicle, facts, owner, ready); err != nil {
		return losses, err
	}
	servePeerDiagnosis(vehicle, facts, ready, owner.Peers, owner.PeerCurrent)
	return losses, nil
}

func publishUseCases(node *eebusfacade.OutputNode, address string, ready map[scenarioKey]bool) ([]string, error) {
	var losses []string
	var withdraw []model.UseCaseNameType
	for _, useCase := range useCases {
		var available []model.UseCaseScenarioSupportType
		mandatoryReady := true
		for _, scenario := range useCase.scenarios {
			if ready[scenarioKey{useCase.name, scenario.number}] {
				available = append(available, scenario.number)
				continue
			}
			mandatoryReady = mandatoryReady && scenario.obligation != mandatory
			losses = append(losses, fmt.Sprintf("%s scenario %d: %s", useCase.name, scenario.number, scenario.loss))
		}
		readyToAnnounce := mandatoryReady && (!useCase.atLeastOne || len(available) != 0)
		if readyToAnnounce {
			if prior, exists := node.UseCaseScenarios(address, model.UseCaseActorTypeEV, useCase.name); exists && slices.Equal(prior, available) {
				continue
			}
			if _, err := node.RegisterUseCase(address, eebusfacade.OutputUseCase{
				Actor: model.UseCaseActorTypeEV, Name: useCase.name, Version: useCase.version,
				SubRevision: useCase.revision, Available: true, Scenarios: available,
				Features: useCaseFeatures(useCase.name, ready),
			}); err != nil {
				return losses, err
			}
		} else if (useCase.name == evcem || useCase.name == opev || useCase.name == oscev || useCase.name == cevc) &&
			node.HasUseCaseSupport(address, model.UseCaseActorTypeEV, useCase.name) {
			withdraw = append(withdraw, useCase.name)
		}
	}
	for _, useCase := range withdraw {
		if err := node.WithdrawUseCase(address, model.UseCaseActorTypeEV, useCase); err != nil {
			return losses, err
		}
	}
	return losses, nil
}

func useCaseFeatures(name model.UseCaseNameType, ready map[scenarioKey]bool) []string {
	switch name {
	case evcc:
		features := []string{"device configuration"}
		if ready[scenarioKey{evcc, 4}] {
			features = append(features, "identification")
		}
		if ready[scenarioKey{evcc, 6}] {
			features = append(features, electricalConnectionFeature)
		}
		if ready[scenarioKey{evcc, 5}] {
			features = append(features, "device classification")
		}
		if ready[scenarioKey{evcc, 7}] {
			features = append(features, "device diagnosis")
		}
		return features
	case evcem, opev, oscev:
		return []string{measurementFeature, electricalConnectionFeature}
	case evsoc:
		if ready[scenarioKey{evsoc, 2}] {
			return []string{measurementFeature, electricalConnectionFeature}
		}
		return []string{measurementFeature}
	}
	return nil
}

func serverFeature(entity spineapi.EntityLocalInterface, kind model.FeatureTypeType, functions ...model.FunctionType) spineapi.FeatureLocalInterface {
	feature := entity.FeatureOfTypeAndRole(kind, model.RoleTypeServer)
	if feature == nil {
		feature = spine.NewFeatureLocal(entity.NextFeatureId(), entity, kind, model.RoleTypeServer)
		entity.AddFeature(feature)
	}
	for _, function := range functions {
		feature.AddFunctionType(function, true, false)
	}
	return feature
}

func writeData(feature spineapi.FeatureLocalInterface, function model.FunctionType, data any) error {
	if reflect.DeepEqual(feature.DataCopy(function), data) {
		return nil
	}
	if err := feature.UpdateData(function, data, nil, nil); err != nil {
		return fmt.Errorf("%s: %s", function, err.String())
	}
	return nil
}

func writePartial[T any](feature spineapi.FeatureLocalInterface, function model.FunctionType, data *T) error {
	filter := model.NewFilterTypePartial()
	if current := localData[*T](feature, function); current != nil {
		candidate := spine.NewFunctionData[T](function)
		_, _ = candidate.UpdateData(false, true, current, nil, nil)
		_, err := candidate.UpdateData(false, true, data, filter, nil)
		if err == nil && reflect.DeepEqual(current, candidate.DataCopy()) {
			return nil
		}
	}
	if err := feature.UpdateData(function, data, filter, nil); err != nil {
		return errors.New(err.String())
	}
	return nil
}

func ptr[T any](value T) *T { return &value }

func localData[T any](feature spineapi.FeatureLocalInterface, function model.FunctionType) T {
	var data T
	if feature != nil {
		data, _ = spine.LocalFeatureDataCopyOfType[T](feature, function)
	}
	return data
}

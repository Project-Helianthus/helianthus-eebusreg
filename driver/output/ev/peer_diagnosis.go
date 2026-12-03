package ev

import (
	"slices"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	model "github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

type diagnosisPeerSelector = struct {
	Role         string
	RemoteSKI    string
	RemoteEntity []uint
}

type diagnosisRow struct {
	useCase   model.UseCaseNameType
	actor     model.UseCaseActorType
	role      string
	heartbeat model.UseCaseScenarioSupportType
	state     model.UseCaseScenarioSupportType
	timeout   time.Duration
}

var peerDiagnoses = []diagnosisRow{
	{opev, model.UseCaseActorTypeEnergyGuard, "energy_guard", 2, 3, 4 * time.Second},
	{oscev, model.UseCaseActorTypeCEM, "cem", 2, 3, 4 * time.Second},
	{cevc, model.UseCaseActorTypeEnergyGuard, "energy_guard", 5, 7, 60 * time.Second},
	{cevc, model.UseCaseActorTypeEnergyBroker, "energy_broker", 6, 8, 60 * time.Second},
}

func servePeerDiagnosis(entity spineapi.EntityLocalInterface, facts []fact, ready map[scenarioKey]bool, peers []diagnosisPeerSelector) {
	if len(peers) == 0 {
		return
	}
	local := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	if local == nil {
		local = spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
		entity.AddFeature(local)
	}
	for _, row := range peerDiagnoses {
		remote := connectPeerDiagnosis(local, entity.Device(), row, peers)
		if remote == nil {
			continue
		}
		support := diagnosisScenarios(remote.Device(), row, remote.Address().Entity)
		roleFacts := diagnosisFacts(facts, row.role)
		stamp := roleFacts["timestamp"].Time
		timeout := durationSeconds(roleFacts["timeout"])
		_, hasCounter := indexValue(roleFacts["counter"])
		if slices.Contains(support, row.heartbeat) && stamp != nil && stamp.ClockID == "clock.utc" && stamp.Validate() == nil && timeout != nil && hasCounter {
			if duration, err := timeout.GetTimeDuration(); err == nil && duration > 0 && duration <= row.timeout {
				ready[scenarioKey{row.useCase, row.heartbeat}] = true
			}
		}
		state := roleFacts["operating_state"].Symbol
		code := roleFacts["last_error_code"]
		if slices.Contains(support, row.state) && state != nil && state.Known && state.Namespace == coordination+"peer.operating_state" &&
			(state.Token == "normal_operation" || state.Token == "failure") &&
			(row.useCase != cevc || code.Kind == semreg.ValueText && code.Text != nil) {
			ready[scenarioKey{row.useCase, row.state}] = true
		}
	}
}

func refreshPeerDiagnosis(vehicle spineapi.EntityLocalInterface, peers []diagnosisPeerSelector) {
	local := vehicle.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	if local == nil {
		return
	}
	for _, row := range peerDiagnoses {
		connectPeerDiagnosis(local, vehicle.Device(), row, peers)
	}
}

func connectPeerDiagnosis(local spineapi.FeatureLocalInterface, device spineapi.DeviceLocalInterface, row diagnosisRow, peers []diagnosisPeerSelector) spineapi.FeatureRemoteInterface {
	remote := diagnosisPeer(device, row, peers)
	if remote == nil {
		return nil
	}
	client, ok := local.(spineapi.ConnectedSubscriptionClient)
	if !ok {
		return nil
	}
	created, err := client.EnsureRemoteSubscription(remote)
	if err != nil {
		return nil
	}
	if created {
		for _, function := range []model.FunctionType{model.FunctionTypeDeviceDiagnosisHeartbeatData, model.FunctionTypeDeviceDiagnosisStateData} {
			if ops := remote.Operations()[function]; ops != nil && ops.Read() {
				_, _ = local.RequestRemoteData(function, nil, nil, remote)
			}
		}
	}
	return remote
}

func diagnosisFacts(facts []fact, role string) map[string]semreg.Value {
	const roleDimension = "evse.dimension.coordination_peer_role"
	values := map[string]semreg.Value{}
	for _, input := range facts {
		field, ok := strings.CutPrefix(input.Element, coordination+"peer.")
		if !ok || input.Key == nil || len(input.Key.Dimensions) != 2 {
			continue
		}
		matched := slices.ContainsFunc(input.Key.Dimensions, func(dimension semreg.Dimension) bool {
			value := dimension.Value
			return dimension.ID == roleDimension && value.Kind == semreg.ValueSymbol && value.Symbol != nil &&
				value.Symbol.Known && value.Symbol.Namespace == roleDimension && value.Symbol.Token == role
		})
		if !matched {
			continue
		}
		if _, duplicate := values[field]; duplicate || input.Assertion != semreg.AssertionObserved {
			values[field] = semreg.Value{}
		} else {
			values[field] = input.Value
		}
	}
	return values
}

func diagnosisPeer(device spineapi.DeviceLocalInterface, row diagnosisRow, peers []diagnosisPeerSelector) spineapi.FeatureRemoteInterface {
	for _, peer := range peers {
		if peer.Role == row.role {
			return admittedDiagnosisFeature(device.RemoteDeviceForSki(peer.RemoteSKI), row, peer.RemoteEntity)
		}
	}
	return nil
}

func admittedDiagnosisFeature(remote spineapi.DeviceRemoteInterface, row diagnosisRow, path []uint) spineapi.FeatureRemoteInterface {
	if remote == nil {
		return nil
	}
	entityPath := make([]model.AddressEntityType, len(path))
	for index, component := range path {
		entityPath[index] = model.AddressEntityType(component)
	}
	entity := remote.Entity(entityPath)
	if entity == nil || len(diagnosisScenarios(remote, row, entityPath)) == 0 {
		return nil
	}
	var selected spineapi.FeatureRemoteInterface
	for _, feature := range entity.Features() {
		if feature.Type() != model.FeatureTypeTypeDeviceDiagnosis || feature.Role() != model.RoleTypeServer {
			continue
		}
		if selected != nil {
			return nil
		}
		selected = feature
	}
	return selected
}

func diagnosisScenarios(remote spineapi.DeviceRemoteInterface, row diagnosisRow, path []model.AddressEntityType) []model.UseCaseScenarioSupportType {
	var scenarios []model.UseCaseScenarioSupportType
	for _, info := range remote.UseCases() {
		if info.Address == nil || !slices.Equal(info.Address.Entity, path) || info.Actor == nil ||
			(*info.Actor != row.actor && *info.Actor != model.UseCaseActorTypeCEM) {
			continue
		}
		for _, support := range info.UseCaseSupport {
			if support.UseCaseName == nil || *support.UseCaseName != row.useCase ||
				support.UseCaseVersion == nil || *support.UseCaseVersion != "1.0.1" ||
				support.UseCaseAvailable == nil || !*support.UseCaseAvailable {
				continue
			}
			for _, scenario := range support.ScenarioSupport {
				if scenario == row.heartbeat || scenario == row.state {
					scenarios = append(scenarios, scenario)
				}
			}
		}
	}
	return scenarios
}

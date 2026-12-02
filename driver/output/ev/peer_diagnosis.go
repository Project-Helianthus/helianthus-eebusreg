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

func servePeerDiagnosis(entity spineapi.EntityLocalInterface, facts []fact, ready map[scenarioKey]bool) {
	if !ready[scenarioKey{opev, 1}] && !ready[scenarioKey{oscev, 1}] && !ready[scenarioKey{cevc, 2}] && !ready[scenarioKey{cevc, 3}] {
		return
	}
	local := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	if local == nil {
		local = spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
		entity.AddFeature(local)
	}
	for _, row := range peerDiagnoses {
		switch row.useCase {
		case opev, oscev:
			if !ready[scenarioKey{row.useCase, 1}] {
				continue
			}
		case cevc:
			if !ready[scenarioKey{cevc, 2}] && !ready[scenarioKey{cevc, 3}] {
				continue
			}
		}
		remote := diagnosisPeer(entity.Device(), row)
		if remote == nil {
			continue
		}
		if !local.HasSubscriptionToRemote(remote.Address()) {
			if _, err := local.SubscribeToRemote(remote.Address()); err != nil {
				continue
			}
			for _, function := range []model.FunctionType{model.FunctionTypeDeviceDiagnosisHeartbeatData, model.FunctionTypeDeviceDiagnosisStateData} {
				if ops := remote.Operations()[function]; ops != nil && ops.Read() {
					_, _ = local.RequestRemoteData(function, nil, nil, remote)
				}
			}
		}
		roleFacts := diagnosisFacts(facts, row.role)
		stamp := roleFacts["timestamp"].Time
		timeout := durationSeconds(roleFacts["timeout"])
		_, hasCounter := indexValue(roleFacts["counter"])
		if stamp != nil && stamp.ClockID == "clock.utc" && stamp.Validate() == nil && timeout != nil && hasCounter {
			if duration, err := timeout.GetTimeDuration(); err == nil && duration > 0 && duration <= row.timeout {
				ready[scenarioKey{row.useCase, row.heartbeat}] = true
			}
		}
		state := roleFacts["operating_state"].Symbol
		code := roleFacts["last_error_code"]
		if state != nil && state.Known && state.Namespace == coordination+"peer.operating_state" &&
			(state.Token == "normal_operation" || state.Token == "failure") &&
			(row.useCase != cevc || code.Kind == semreg.ValueText && code.Text != nil) {
			ready[scenarioKey{row.useCase, row.state}] = true
		}
	}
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

func diagnosisPeer(device spineapi.DeviceLocalInterface, row diagnosisRow) spineapi.FeatureRemoteInterface {
	var selected spineapi.FeatureRemoteInterface
	for _, remote := range device.RemoteDevices() {
		for _, info := range remote.UseCases() {
			if info.Address == nil || info.Actor == nil || (*info.Actor != row.actor && *info.Actor != model.UseCaseActorTypeCEM) {
				continue
			}
			if !slices.ContainsFunc(info.UseCaseSupport, func(support model.UseCaseSupportType) bool {
				return support.UseCaseName != nil && *support.UseCaseName == row.useCase && support.UseCaseVersion != nil &&
					*support.UseCaseVersion == "1.0.1" && support.UseCaseAvailable != nil && *support.UseCaseAvailable &&
					(slices.Contains(support.ScenarioSupport, row.heartbeat) || slices.Contains(support.ScenarioSupport, row.state))
			}) {
				continue
			}
			entity := remote.Entity(info.Address.Entity)
			if entity == nil {
				continue
			}
			for _, feature := range entity.Features() {
				if feature.Type() != model.FeatureTypeTypeDeviceDiagnosis || feature.Role() != model.RoleTypeServer {
					continue
				}
				if selected != nil && selected != feature {
					return nil
				}
				selected = feature
			}
		}
	}
	return selected
}

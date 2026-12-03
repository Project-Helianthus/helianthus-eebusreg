package ev

import (
	"encoding/json"
	"fmt"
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

type peerDiagnosisObservation = struct {
	Role       string
	Connection any
	Route      string
	Payload    []byte
	Values     []peerDiagnosisValue
	Absent     []string
	Partial    bool
	Ended      bool
}

type diagnosisClient struct {
	*spine.FeatureLocal
	initialized map[spineapi.FeatureRemoteInterface]map[model.FunctionType]bool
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

func servePeerDiagnosis(entity spineapi.EntityLocalInterface, facts []fact, ready map[scenarioKey]bool, peers []diagnosisPeerSelector, current ...func(string, any, string, ...string) bool) {
	if len(peers) == 0 {
		return
	}
	local := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)
	if local == nil {
		local = &diagnosisClient{FeatureLocal: spine.NewFeatureLocal(entity.NextFeatureId(), entity, model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient)}
		entity.AddFeature(local)
	}
	for _, row := range peerDiagnoses {
		remote := diagnosisPeer(entity.Device(), row, peers)
		if remote == nil {
			continue
		}
		support := diagnosisScenarios(remote.Device(), row, remote.Address().Entity)
		hasCurrent := func(fields ...string) bool {
			return len(current) == 0 || current[0] == nil || current[0](row.role, remote.Device(), diagnosisRoute(remote), fields...)
		}
		roleFacts := diagnosisFacts(facts, row.role)
		stamp := roleFacts["timestamp"].Time
		timeout := durationSeconds(roleFacts["timeout"])
		_, hasCounter := indexValue(roleFacts["counter"])
		if slices.Contains(support, row.heartbeat) && stamp != nil && stamp.ClockID == "clock.utc" && stamp.Validate() == nil && timeout != nil && hasCounter && hasCurrent("timestamp", "counter", "timeout") {
			if duration, err := timeout.GetTimeDuration(); err == nil && duration > 0 && duration <= row.timeout {
				ready[scenarioKey{row.useCase, row.heartbeat}] = true
			}
		}
		state := roleFacts["operating_state"].Symbol
		code := roleFacts["last_error_code"]
		if slices.Contains(support, row.state) && state != nil && state.Known && state.Namespace == coordination+"peer.operating_state" &&
			(state.Token == "normal_operation" || state.Token == "failure") && hasCurrent("operating_state") &&
			(row.useCase != cevc || code.Kind == semreg.ValueText && code.Text != nil && hasCurrent("last_error_code")) {
			ready[scenarioKey{row.useCase, row.state}] = true
		}
	}
}

func refreshPeerDiagnosis(vehicle spineapi.EntityLocalInterface, peers []diagnosisPeerSelector) {
	client, ok := vehicle.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient).(*diagnosisClient)
	if !ok {
		return
	}
	current := make(map[spineapi.FeatureRemoteInterface]map[model.FunctionType]bool)
	for _, row := range peerDiagnoses {
		remote := diagnosisPeer(vehicle.Device(), row, peers)
		if remote != nil && current[remote] == nil {
			current[remote] = client.initialize(remote, peers)
		}
	}
	client.initialized = current
}

func (client *diagnosisClient) initialize(remote spineapi.FeatureRemoteInterface, peers []diagnosisPeerSelector) map[model.FunctionType]bool {
	initialized := make(map[model.FunctionType]bool)
	created, err := client.EnsureRemoteSubscription(remote)
	if err != nil {
		return initialized
	}
	previous := client.initialized[remote]
	if created {
		previous = nil
	}
	heartbeat, state := false, false
	for _, row := range peerDiagnoses {
		if diagnosisPeer(client.Device(), row, peers) != remote {
			continue
		}
		support := diagnosisScenarios(remote.Device(), row, remote.Address().Entity)
		heartbeat = heartbeat || slices.Contains(support, row.heartbeat)
		state = state || slices.Contains(support, row.state)
	}
	for _, read := range []struct {
		function model.FunctionType
		admitted bool
	}{
		{model.FunctionTypeDeviceDiagnosisHeartbeatData, heartbeat},
		{model.FunctionTypeDeviceDiagnosisStateData, state},
	} {
		if ops := remote.Operations()[read.function]; !read.admitted || ops == nil || !ops.Read() {
			continue
		}
		if previous[read.function] {
			initialized[read.function] = true
			continue
		}
		_, readErr := client.RequestRemoteData(read.function, nil, nil, remote)
		initialized[read.function] = readErr == nil
	}
	return initialized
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

func vehicleDiagnosisObserver(peers []diagnosisPeerSelector, observe func(peerDiagnosisObservation)) func(spineapi.EntityLocalInterface, spineapi.EventPayload) {
	if observe == nil {
		return nil
	}
	return func(vehicle spineapi.EntityLocalInterface, event spineapi.EventPayload) {
		if event.EventType == spineapi.EventTypeDeviceChange && event.ChangeType == spineapi.ElementChangeRemove {
			for _, peer := range peers {
				if peer.RemoteSKI == event.Ski {
					observe(peerDiagnosisObservation{Role: peer.Role, Connection: event.Device, Ended: true})
				}
			}
			return
		}
		client, ok := vehicle.FeatureOfTypeAndRole(model.FeatureTypeTypeDeviceDiagnosis, model.RoleTypeClient).(*diagnosisClient)
		if !ok || (event.LocalFeature != client && event.LocalFeature != client.FeatureLocal) || event.Feature.Device() != event.Device ||
			event.Feature.Address() == nil || event.Feature.Address().Feature == nil {
			return
		}
		admitted := make(map[string]time.Duration)
		for _, row := range peerDiagnoses {
			if diagnosisPeer(vehicle.Device(), row, peers) != event.Feature {
				continue
			}
			support := diagnosisScenarios(event.Device, row, event.Feature.Address().Entity)
			if diagnosisFunctionAdmitted(event, row, support) {
				admitted[row.role] = max(admitted[row.role], row.timeout)
			}
		}
		payload, err := json.Marshal(event.Data)
		if err != nil {
			return
		}
		for role, timeout := range admitted {
			values, absent := vehiclePeerValues(event.Data, timeout, event.FilterPartial != nil)
			observe(peerDiagnosisObservation{
				Role: role, Connection: event.Device, Payload: payload, Values: values, Absent: absent,
				Route:   diagnosisRoute(event.Feature),
				Partial: event.FilterPartial != nil,
			})
		}
	}
}

func diagnosisRoute(feature spineapi.FeatureRemoteInterface) string {
	address := feature.Address()
	return fmt.Sprintf("%s/%v/%d", feature.Device().Ski(), address.Entity, *address.Feature)
}

func diagnosisFunctionAdmitted(event spineapi.EventPayload, row diagnosisRow, support []model.UseCaseScenarioSupportType) bool {
	switch value := event.Data.(type) {
	case *model.DeviceDiagnosisHeartbeatDataType:
		return value != nil && event.Function == model.FunctionTypeDeviceDiagnosisHeartbeatData && slices.Contains(support, row.heartbeat)
	case *model.DeviceDiagnosisStateDataType:
		return value != nil && event.Function == model.FunctionTypeDeviceDiagnosisStateData && slices.Contains(support, row.state)
	default:
		return false
	}
}

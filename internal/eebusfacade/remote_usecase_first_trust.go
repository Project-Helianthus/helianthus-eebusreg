package eebusfacade

import (
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

type deferredRemoteObservations struct {
	ski        string
	generation uint64
	remote     *remoteRetainedRemote
	entities   []spineapi.EntityRemoteInterface
}

func (useCases *remoteUseCases) recordDeferred(ski string, payload spineapi.EventPayload, source string) {
	if useCases.deferredSession == nil {
		return
	}
	generation := useCases.deferredSession(ski)
	if generation == 0 {
		return
	}
	deferred := &useCases.deferred
	if deferred.ski != ski || deferred.generation != generation {
		*deferred = deferredRemoteObservations{
			ski: ski, generation: generation,
			remote: &remoteRetainedRemote{entities: make(map[string]*remoteRetainedEntity)},
		}
	}
	deferred.remote.readDeviceIdentity(payload.Device)
	value := remoteRetainedValue{at: useCases.now(), source: source, session: generation}
	deferred.entities = append(deferred.entities, useCases.recordPayload(deferred.remote, payload, value)...)
}

func (useCases *remoteUseCases) admitDeferredLocked(ski string, generation uint64) []spineapi.EntityRemoteInterface {
	deferred := useCases.deferred
	if deferred.ski != ski || deferred.generation != generation {
		return nil
	}
	useCases.deferred = deferredRemoteObservations{}
	useCases.remotes[ski] = deferred.remote
	return deferred.entities
}

func (useCases *remoteUseCases) admitDeferred(ski string, generation uint64) {
	useCases.mu.Lock()
	current, connected := useCases.session(ski)
	var entities []spineapi.EntityRemoteInterface
	if !useCases.stopped && connected && current == generation {
		entities = useCases.admitDeferredLocked(ski, generation)
	}
	useCases.mu.Unlock()
	for _, entity := range entities {
		useCases.requestCharacteristics(entity)
	}
}

func (useCases *remoteUseCases) discardDeferred(ski string) {
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	if useCases.deferred.ski == ski {
		useCases.deferred = deferredRemoteObservations{}
	}
}

func (useCases *remoteUseCases) record(
	ski string, payload spineapi.EventPayload, source string,
) ([]spineapi.EntityRemoteInterface, bool) {
	useCases.mu.Lock()
	defer useCases.mu.Unlock()
	if useCases.stopped {
		return nil, false
	}
	index, connected := useCases.session(ski)
	if !connected {
		useCases.recordDeferred(ski, payload, source)
		return nil, false
	}
	if index == 0 {
		return nil, false
	}
	entities := useCases.admitDeferredLocked(ski, index)
	remote := useCases.remoteLocked(ski, payload.Device)
	value := remoteRetainedValue{at: useCases.now(), source: source, session: index}
	return append(entities, useCases.recordPayload(remote, payload, value)...), true
}

func (useCases *remoteUseCases) recordPayload(
	remote *remoteRetainedRemote, payload spineapi.EventPayload, value remoteRetainedValue,
) []spineapi.EntityRemoteInterface {
	if nodeData, ok := payload.Data.(*spinemodel.NodeManagementUseCaseDataType); ok {
		return useCases.recordAnnouncements(remote, payload.Device, nodeData, value)
	}
	if isNilRawRuntimeValue(payload.Entity) || payload.Entity.Address() == nil {
		return nil
	}
	entity := remote.entityLocked(payload.Entity.Address().Entity, string(payload.Entity.EntityType()))
	value.measurementFeature = entity.recordAggregateEvidence(payload, value.session)
	entity.record(payload, value)
	return nil
}

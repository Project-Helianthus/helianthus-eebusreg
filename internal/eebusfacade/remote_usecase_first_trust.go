package eebusfacade

import spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"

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

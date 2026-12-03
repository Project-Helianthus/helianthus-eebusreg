package eebusfacade

import (
	"strings"
	"sync"

	eebusapi "github.com/Project-Helianthus/helianthus-eebus-go/api"
)

type firstTrustLivenessHandoff struct {
	mu      sync.Mutex
	pending *deferredSHIPConnection
}

type deferredSHIPConnection struct {
	ski        string
	shipID     string
	service    eebusapi.ServiceInterface
	connection *firstTrustConnection
	generation uint64
}

func (reader *runtimeServiceReader) deferCandidateConnection(service eebusapi.ServiceInterface, ski string) bool {
	ski = strings.ToLower(strings.TrimSpace(ski))
	if reader.observation == nil || !validRuntimeSKI(ski) || reader.observation.remoteLivenessAllowed(ski) {
		return false
	}
	facade := reader.trustFacade()
	if facade == nil {
		return true
	}
	facade.mu.Lock()
	connection := facade.connections[ski]
	facade.mu.Unlock()
	if connection == nil {
		return true
	}
	reader.handoff.mu.Lock()
	defer reader.handoff.mu.Unlock()
	if pending := reader.handoff.pending; pending != nil && pending.connection == connection && pending.ski == ski {
		return true
	}
	generation, err := reader.observation.reserveDeferredMonitoringSession(ski)
	if err != nil {
		reader.observation.report(err)
		return true
	}
	reader.handoff.pending = &deferredSHIPConnection{ski: ski, service: service, connection: connection, generation: generation}
	return true
}

func (reader *runtimeServiceReader) rememberDeferredSHIPID(ski, shipID string) {
	ski = strings.ToLower(strings.TrimSpace(ski))
	reader.handoff.mu.Lock()
	defer reader.handoff.mu.Unlock()
	pending := reader.handoff.pending
	if pending == nil || pending.ski != ski || shipID == "" {
		return
	}
	if pending.shipID != "" && pending.shipID != shipID {
		reader.observation.clearDeferredMonitoringSession(ski)
		reader.handoff.pending = nil
		return
	}
	pending.shipID = shipID
}

func (reader *runtimeServiceReader) clearDeferredSHIPConnection(ski string) {
	ski = strings.ToLower(strings.TrimSpace(ski))
	reader.handoff.mu.Lock()
	defer reader.handoff.mu.Unlock()
	if pending := reader.handoff.pending; pending != nil && pending.ski == ski {
		reader.observation.clearDeferredMonitoringSession(ski)
		reader.handoff.pending = nil
	}
}

func (reader *runtimeServiceReader) publishDeferredSHIPConnection() {
	reader.handoff.mu.Lock()
	defer reader.handoff.mu.Unlock()
	pending := reader.handoff.pending
	facade := reader.trustFacade()
	if pending == nil || pending.shipID == "" || facade == nil ||
		!reader.observation.remoteLivenessAllowed(pending.ski) || !reader.observation.hasDurableTrust(pending.ski) ||
		!facade.matchesDurablyCommittedConnection(pending) {
		return
	}
	reader.handoff.pending = nil
	reader.observation.admitRemoteConnection(pending.service, pending.ski, pending.generation)
	reader.observation.ServiceShipIDUpdate(pending.ski, pending.shipID)
	reader.observation.admitDeferredMonitoring(pending.ski, pending.generation)
}

func (handler *runtimeServiceHandler) reserveDeferredMonitoringSession(ski string) (uint64, error) {
	generation, err := handler.allocateRawFeatureConnectionGeneration(ski)
	if err != nil {
		return 0, err
	}
	handler.mu.Lock()
	handler.deferredMonitoringSKI = ski
	handler.deferredMonitoringGeneration = generation
	handler.mu.Unlock()
	return generation, nil
}

func (handler *runtimeServiceHandler) clearDeferredMonitoringSession(ski string) {
	handler.mu.Lock()
	if handler.deferredMonitoringSKI == ski {
		handler.deferredMonitoringSKI = ""
		handler.deferredMonitoringGeneration = 0
	}
	useCases := handler.remoteUseCases
	handler.mu.Unlock()
	if useCases != nil {
		useCases.discardDeferred(ski)
	}
}

func (handler *runtimeServiceHandler) admitDeferredMonitoring(ski string, generation uint64) {
	handler.mu.Lock()
	useCases := handler.remoteUseCases
	handler.mu.Unlock()
	if useCases != nil {
		useCases.admitDeferred(ski, generation)
	}
	handler.clearDeferredMonitoringSession(ski)
}

func (handler *runtimeServiceHandler) deferredMonitoringSession(ski string) uint64 {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	if handler.deferredMonitoringSKI == ski {
		return handler.deferredMonitoringGeneration
	}
	return 0
}

func (handler *runtimeServiceHandler) hasDurableTrust(ski string) bool {
	handler.mu.Lock()
	capture := handler.projectionCapture
	remotes := append([]string(nil), handler.projectionRemotes...)
	handler.mu.Unlock()
	if capture == nil {
		return false
	}
	graph := []runtimeGraphObservation{{RemoteSKI: ski}}
	applyTrustAdminProjection(graph, remotes, capture())
	return graph[0].Paired
}

func (facade *firstTrustFacade) matchesDurablyCommittedConnection(pending *deferredSHIPConnection) bool {
	facade.mu.Lock()
	connection := facade.connections[pending.ski]
	connected := connection != nil && connection == pending.connection && connection.active && connection.connected &&
		connection.tlsBound && connection.registered && !connection.cancelled && !connection.blocked
	facade.mu.Unlock()
	coordinator, ok := facade.coordinator.(*firstTrustCoordinator)
	if !connected || !ok {
		return false
	}
	remote, _, valid := decodeFirstTrustSKI(pending.ski)
	if !valid {
		return false
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	return coordinator.trustedRemotes[string(remote)] == pending.shipID
}

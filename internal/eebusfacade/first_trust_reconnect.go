package eebusfacade

func (connection *firstTrustConnection) preservesTrust() bool {
	return connection.attemptClass == "reconnect_authorized" || (connection.registered && !connection.transient)
}

func (coordinator *firstTrustCoordinator) finishSupersededOutgoingAttempt(metadata firstTrustOutgoingAttemptMetadata) string {
	coordinator.cancelOutgoingAttemptRuntime(metadata.attemptID)
	coordinator.mu.Lock()
	delete(coordinator.retryInflight, metadata.scope)
	coordinator.updateOutgoingAttemptRetryArmLocked(metadata.scope)
	coordinator.mu.Unlock()
	return "attempt_aborted"
}

func (facade *firstTrustFacade) rejectRetryGeneration(ski string, connection *firstTrustConnection) {
	facade.mu.Lock()
	current := facade.connections[ski] == connection
	preserveTrust := connection.preservesTrust()
	facade.mu.Unlock()
	if !current {
		return
	}
	facade.rejectConnection(ski, preserveTrust)
	facade.mu.Lock()
	if facade.connections[ski] == connection {
		delete(facade.connections, ski)
	}
	facade.mu.Unlock()
}

func (facade *firstTrustFacade) rejectConnection(ski string, preserveTrust bool) {
	if preserveTrust {
		facade.disconnectCancelledBySKI(ski)
		return
	}
	facade.cancelBySKI(ski)
}

func (facade *firstTrustFacade) cancelUnconfirmed(ski string, preserveTrust bool) {
	if !preserveTrust {
		facade.cancelBySKI(ski)
	}
}

func (facade *firstTrustFacade) cancelBlockedPairing(ski string) {
	facade.mu.Lock()
	connection := facade.connections[ski]
	cancel := connection != nil && (connection.cancelled || connection.blocked) && !connection.preservesTrust()
	facade.mu.Unlock()
	if cancel {
		facade.cancelBySKI(ski)
	}
}

func (facade *firstTrustFacade) cancelBlockedOrAbsentPairing(ski string) {
	facade.mu.Lock()
	connection := facade.connections[ski]
	cancel := connection == nil || !connection.preservesTrust()
	facade.mu.Unlock()
	if cancel {
		facade.cancelBySKI(ski)
	}
}

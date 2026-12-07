package eebusfacade

import "time"

func pairingRecoveryReasonLocked(coordinator *firstTrustCoordinator) string {
	if coordinator.phase != firstTrustDisabled || coordinator.reopening || coordinator.recoveryOperation != nil {
		return ""
	}
	switch coordinator.recoveryReasonCode {
	case "":
		return ""
	case "PAIRING_REGISTRATION_FAILED":
		return "listener_unavailable"
	case "RETRYABLE_FAILURE", "ADMIN_HOLD", "HANDSHAKE_ATTEMPT_LIMIT":
		return "terminal_quarantine"
	case "DURABILITY_UNKNOWN", "CORRUPT_STORE", "HOST_KEY_UNAVAILABLE", "HOST_BINDING_MISMATCH",
		"CLONE_DETECTED", "MANIFEST_GENERATION_ROLLBACK", "CONTROL_EPOCH_ROLLBACK":
		return "persistence_failure"
	default:
		return "unknown_state"
	}
}

func (bridge *operatorAdminV1Bridge) confirmationRecoveryFailure() string {
	coordinator := bridge.coordinator
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	if _, _, ready := coordinator.retryReadyRecoveryAssociationLocked(); ready {
		return ""
	}
	return pairingRecoveryReasonLocked(coordinator)
}

func (bridge *operatorAdminV1Bridge) disabledPairingSnapshot(now time.Time, reason string) (operatorAdminV1BridgeRawSnapshot, string) {
	if reason == "" {
		return operatorAdminV1BridgeRawSnapshot{}, "admin_boundary_unavailable"
	}
	return operatorAdminV1BridgeRawSnapshot{
		capturedAt: now, localSKI: bridge.localSKI, localSHIPID: bridge.localSHIPID,
		status: "DISABLED", window: "closed", register: "unknown", listener: "unknown",
		discovery: "unknown", degraded: reason,
	}, ""
}

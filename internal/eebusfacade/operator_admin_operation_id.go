package eebusfacade

import (
	"encoding/binary"
	"math"
)

func (bridge *operatorAdminV1Bridge) newOperationID(highWater uint64) ([32]byte, bool) {
	if len(bridge.operationIDs) >= operatorAdminV1BridgeMaximumReferences || highWater >= math.MaxInt64 {
		return [32]byte{}, false
	}
	for attempt := 0; attempt < operatorAdminV1BridgeReferenceAttempts; attempt++ {
		operationID, ok := firstTrustReadOrdinal(bridge.random)
		binary.BigEndian.PutUint64(operationID[len(operationID)-8:], highWater+1)
		if _, collision := bridge.operationIDs[operationID]; ok && !collision {
			bridge.operationIDs[operationID] = struct{}{}
			return operationID, true
		}
	}
	return [32]byte{}, false
}

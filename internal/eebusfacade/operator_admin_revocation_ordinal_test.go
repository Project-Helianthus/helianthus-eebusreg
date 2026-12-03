package eebusfacade

import (
	"bytes"
	"math"
	"testing"
)

func TestRevocationOperationOrdinalFitsProtectedStore(t *testing.T) {
	bridge := &operatorAdminV1Bridge{
		random:       bytes.NewReader(bytes.Repeat([]byte{0xff}, 96)),
		operationIDs: make(map[[32]byte]struct{}),
	}
	id, ok := bridge.newOperationID(47)
	if !ok || firstTrustOperationOrdinal(id) != 48 {
		t.Fatalf("new operation ok=%v ordinal=%d, want the next persistable ordinal 48", ok, firstTrustOperationOrdinal(id))
	}
	if !bytes.Equal(id[:24], bytes.Repeat([]byte{0xff}, 24)) {
		t.Fatal("operation lost its random identity prefix")
	}
	atLimit, ok := bridge.newOperationID(math.MaxInt64 - 1)
	if !ok || firstTrustOperationOrdinal(atLimit) != math.MaxInt64 {
		t.Fatalf("last operation ok=%v ordinal=%d, want protected store maximum", ok, firstTrustOperationOrdinal(atLimit))
	}
	if _, ok := bridge.newOperationID(math.MaxInt64); ok {
		t.Fatal("operation exceeded the durable ordinal domain")
	}
}

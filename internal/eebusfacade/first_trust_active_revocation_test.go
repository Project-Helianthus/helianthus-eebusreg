package eebusfacade

import (
	"context"
	"testing"
)

func TestRevocationLetsSettledOutgoingConnectionAcknowledgeClosure(t *testing.T) {
	fixture, coordinator, remote, _ := newMSP04CR2AttemptFixture(t)
	ctx := context.Background()
	handle, outcome := coordinator.prepareOutgoingAttempt(ctx, msp04cr2Request(remote, "peer.invalid", 4712, "/ship/"))
	if outcome != "attempt_reserved" {
		t.Fatalf("prepare = %q", outcome)
	}
	if _, outcome := coordinator.authorizeOutgoingAttempt(ctx, handle); outcome != "attempt_permitted" {
		t.Fatalf("authorize = %q", outcome)
	}
	if outcome := coordinator.completeOutgoingAttempt(ctx, handle.metadata, true); outcome != "attempt_succeeded" {
		t.Fatalf("handshake completion = %q", outcome)
	}
	coordinator.effects = &settledRevocationEffects{
		msp04cEffectsSpy: fixture.effects,
		acknowledge: func() bool {
			unlock := coordinator.lockOutgoingAttemptLane(remote)
			defer unlock()
			_, current := coordinator.consumeSuccessfulOutgoingAttemptLocked(handle.metadata, remote)
			return current
		},
	}
	request := exactMSP04CR2RevocationRequest(coordinator, msp04cOrdinal(990))
	if outcome := coordinator.revoke(ctx, request); outcome != "revoked" {
		t.Fatalf("revocation with outgoing close acknowledgment = %q", outcome)
	}
	fixture.events.assertOrdered(t, "anchor_finalize", "disconnect", "unregister")
	if coordinator.trusted(remote) {
		t.Fatal("revocation left the peer trusted")
	}
}

type settledRevocationEffects struct {
	*msp04cEffectsSpy
	acknowledge func() bool
}

func (effects *settledRevocationEffects) disconnectRemote([]byte) (<-chan struct{}, bool) {
	effects.events.add("disconnect")
	acknowledged := make(chan struct{})
	go func() {
		if effects.acknowledge() {
			close(acknowledged)
		}
	}()
	return acknowledged, true
}

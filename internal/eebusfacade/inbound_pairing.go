package eebusfacade

import "context"

// InboundPairing carries the lineage and admission result for one synchronous Apply call.
type InboundPairing struct {
	SKI        string
	Generation uint64
	Lineage    [32]byte
	Admitted   bool
}

// Context scopes the lineage and qualified commands to the same observation.
func (p *InboundPairing) Context(ctx context.Context, commands []QualifiedInboundCommand, settings ...QualifiedSetting) context.Context {
	return inboundPairingContext{
		inboundCommandContext: inboundCommandContext{Context: ctx, ski: p.SKI, generation: p.Generation, commands: commands, settings: settings},
		pairing:               p,
	}
}

type inboundPairingContext struct {
	inboundCommandContext
	pairing *InboundPairing
}

func (c inboundPairingContext) InboundPairing() (string, uint64, [32]byte, *bool) {
	return c.ski, c.generation, c.pairing.Lineage, &c.pairing.Admitted
}

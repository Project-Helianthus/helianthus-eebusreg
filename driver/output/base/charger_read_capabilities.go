package base

import (
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// isChargerRead reports whether the catalog declares a charger capability without
// an operation. Such a capability only reads, so the output offers no control for it.
func isChargerRead(definition semreg.DefinitionRef) bool {
	if definition.Pack.ID != "helianthus.pack.evse" {
		return false
	}
	catalog, err := graph.Embedded()
	if err != nil {
		return false
	}
	entry, ok := catalog.Entry(semreg.PackElement(definition))
	return ok && entry.Capability != nil && entry.Capability.Operation == nil
}

package charger

import "github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"

// PublicationHas reports whether the process-wide publication map still holds node.
func PublicationHas(node *eebusfacade.OutputNode) bool {
	if node == nil {
		return false
	}
	publicationMu.Lock()
	defer publicationMu.Unlock()
	_, ok := publications[node]
	return ok
}

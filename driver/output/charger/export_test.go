package charger

import "github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"

// PublicationHas reports whether the publication map still holds node.
// The argument stays untyped so this helper does not name an internal type.
func PublicationHas(node any) bool {
	typed, _ := node.(*eebusfacade.OutputNode)
	if typed == nil {
		return false
	}
	publicationMu.Lock()
	defer publicationMu.Unlock()
	_, ok := publications[typed]
	return ok
}

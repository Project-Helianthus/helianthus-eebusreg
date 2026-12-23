package eebusruntime

import (
	"fmt"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// RemoteLink names the entity of a paired device that is the same thing as a
// resource of another driver. Phase names one electrical phase of the entity and
// is empty for a link to the entity itself.
type RemoteLink struct {
	Resource     semreg.ResourceID
	RemoteSKI    string
	RemoteEntity []uint
	Phase        string
}

func normalizeRemoteLinks(source []RemoteLink) ([]RemoteLink, error) {
	out := slices.Clone(source)
	seen := make(map[semreg.ResourceID]struct{}, len(out))
	for index, link := range out {
		ski, err := normalizeRemoteSKI(link.RemoteSKI)
		if link.Resource.Validate() != nil || err != nil || len(link.RemoteEntity) == 0 {
			return nil, fmt.Errorf("remote link %d has an invalid resource or native peer address", index)
		}
		switch link.Phase {
		case "", "a", "b", "c", "ab", "bc", "ac", "abc", "neutral", "ground", "none":
		default:
			return nil, fmt.Errorf("remote link %d has an invalid phase", index)
		}
		if _, exists := seen[link.Resource]; exists {
			return nil, fmt.Errorf("remote link %d names a resource that is already linked", index)
		}
		seen[link.Resource] = struct{}{}
		out[index].RemoteSKI = ski
		out[index].RemoteEntity = slices.Clone(link.RemoteEntity)
	}
	return out, nil
}

func cloneRemoteLinks(source []RemoteLink) []RemoteLink {
	out := slices.Clone(source)
	for index := range out {
		out[index].RemoteEntity = slices.Clone(out[index].RemoteEntity)
	}
	return out
}

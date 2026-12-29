package base

import (
	"context"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// readThermalFacts reads the facts that classify or measure a terminal unit or a
// heat generator. Composition admits the resource without them.
func readThermalFacts(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, resources []graph.LensResource, hierarchy, composition graph.CutRef) (map[semreg.ResourceID][]graph.LensFact, []graph.CutRef, error) {
	cuts := []graph.CutRef{ref, hierarchy, composition}
	current := currentResources(resources, omissionSet(omissionsOf(cuts...)))
	facts := make(map[semreg.ResourceID][]graph.LensFact)
	for _, resource := range current {
		observation, ok := thermalObservations[string(resource.Resource.Kind)]
		if !ok {
			continue
		}
		id := resource.Resource.ResourceID
		request := lensRequest(observation.lens, 0, graph.EntryPoint{Kind: graph.EntryResource, Resource: id})
		page, err := readLens(ctx, input, ref, request)
		if err != nil {
			return nil, cuts, err
		}
		cuts = append(cuts, page.Cut)
		if !sameCut(ref, page.Cut) {
			return nil, cuts, errCutMismatch
		}
		facts[id] = page.Facts
	}
	return facts, cuts, nil
}

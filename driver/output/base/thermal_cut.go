package base

import (
	"context"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func readThermalClassification(ctx context.Context, input semdriver.SemanticInput, ref graph.CutRef, resources []graph.LensResource, hierarchy, composition graph.CutRef) (map[semreg.ResourceID][]graph.LensFact, []AssetGap, error) {
	cuts := []graph.CutRef{ref, hierarchy, composition}
	current := currentResources(resources, omissionSet(omissionsOf(cuts...)))
	classifications := make(map[semreg.ResourceID][]graph.LensFact)
	for _, resource := range current {
		if resource.Resource.Kind != "resource.terminal_unit" {
			continue
		}
		// Composition admits the resource. Its AC type belongs to the thermal control plane.
		id := resource.Resource.ResourceID
		request := lensRequest(lensThermal, 0, graph.EntryPoint{Kind: graph.EntryResource, Resource: id})
		thermal, err := readLens(ctx, input, ref, request)
		if err != nil {
			return nil, omissionsOf(cuts...), err
		}
		cuts = append(cuts, thermal.Cut)
		if !sameCut(ref, thermal.Cut) {
			return nil, omissionsOf(cuts...), errCutMismatch
		}
		classifications[id] = thermal.Facts
	}
	return classifications, omissionsOf(cuts...), nil
}

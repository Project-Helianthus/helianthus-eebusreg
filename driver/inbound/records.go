package inbound

import (
	"fmt"
	"strconv"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func resourceRecord(scope Scope, node placedNode, parent semreg.ResourceID) (semreg.Resource, error) {
	proof, err := proofFor(node.slot, node.kind)
	if err != nil {
		return semreg.Resource{}, err
	}
	source, epoch, binding := deviceBinding(scope, node.device)
	slot := node.slot
	class := node.anchor
	if class == "" {
		class = semreg.AnchorFunction
	}
	anchor := semreg.ResourceAnchor{
		Class: class, Basis: semreg.AnchorNativeSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{proof},
	}
	if node.parentSlot != "" {
		if parent == "" {
			return semreg.Resource{}, fmt.Errorf("inbound: %s names a missing parent", node.slot)
		}
		anchor.Parent = &parent
	}
	state, revision := semreg.ResourceCurrent, semreg.Uint64("1")
	if node.retired {
		state, revision = semreg.ResourceRetired, "2"
	}
	return semreg.Resource{
		ResourceID: scope.nodeID(node),
		Kind:       semreg.DefinitionID(node.kind),
		Anchor:     anchor,
		State:      state,
		Origin:     nativeOrigin(semreg.OriginID(opaqueID("origin.", node.slot)), source, epoch, binding, proof),
		Revision:   revision,
	}, nil
}

func relationRecord(scope Scope, link builtLink, from, to semreg.ResourceID) (semreg.RelationInstance, error) {
	proof, err := proofFor(link.from+"\n"+link.to, link.relation)
	if err != nil {
		return semreg.RelationInstance{}, err
	}
	source, epoch, binding := deviceBinding(scope, deviceFromSlot(link.from))
	return semreg.RelationInstance{
		Definition: semreg.PackElement(thermalRef(link.relation)), From: from, To: to, State: semreg.LinkQualified,
		BasisClass: linkBasis(link), Basis: []semreg.EvidenceRef{proof},
		Origin:   nativeOrigin(semreg.OriginID(opaqueID("origin.", link.relation, link.from, link.to)), source, epoch, binding, proof),
		Revision: "1",
	}, nil
}

func linkBasis(link builtLink) semreg.RelationBasis {
	if class, ok := relationClass(link); ok {
		return class
	}
	if link.basis == "" {
		return semreg.RelationNativeObservation
	}
	return semreg.RelationBasis(link.basis)
}

func relationClass(link builtLink) (semreg.RelationBasis, bool) {
	catalog, err := graph.Embedded()
	if err != nil {
		return "", false
	}
	definition, ok := catalog.RelationDefinition(semreg.PackElement(thermalRef(link.relation)))
	if !ok || definition.Membership.Disposition != semreg.GraphMember {
		return "", false
	}
	admitted := map[semreg.RelationBasis]struct{}{}
	for _, class := range definition.BasisClasses {
		admitted[class] = struct{}{}
	}
	if link.basis != "" {
		class := semreg.RelationBasis(link.basis)
		if _, ok := admitted[class]; ok && nativeRelationClass(class) {
			return class, true
		}
		return "", false
	}
	if _, ok := admitted[semreg.RelationNativeObservation]; ok {
		return semreg.RelationNativeObservation, true
	}
	if _, ok := admitted[semreg.RelationGateRule]; ok {
		return semreg.RelationGateRule, true
	}
	return "", false
}

func nativeRelationClass(class semreg.RelationBasis) bool {
	return class == semreg.RelationNativeObservation || class == semreg.RelationGateRule
}

func deviceFromSlot(slot string) string {
	const prefix = "device/"
	if len(slot) <= len(prefix) || slot[:len(prefix)] != prefix {
		return ""
	}
	rest := slot[len(prefix):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' {
			return rest[:i]
		}
	}
	return rest
}

func nativeOrigin(id semreg.OriginID, source semreg.SourceID, epoch semreg.SourceEpochID, binding semreg.NativeBindingID, proof semreg.EvidenceRef) semreg.OriginRef {
	return semreg.OriginRef{
		OriginID: id, Kind: semreg.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch, BindingID: &binding,
		Evidence: []semreg.EvidenceRef{proof},
	}
}

func sampleOf(scope Scope, fact placedFact, source driver.Source, subject semreg.ResourceID) (driver.Sample, error) {
	proof, err := proofFor(fact.native, fact.unit)
	if err != nil {
		return driver.Sample{}, err
	}
	_, epoch, _ := deviceBinding(scope, fact.device)
	binding := subjectBinding(scope, fact.device, fact.slot)
	if fact.feature != "" && fact.operation != "" {
		binding = featureBinding(scope, fact.device, fact.operation, fact.feature, fact.slot)
	}
	generation := semreg.Uint64(strconv.FormatUint(fact.generation, 10))
	point := timePoint(fact.observed)
	var phenomenon, sourceAt *semreg.TimePoint
	if fact.observed != 0 {
		seen := timePoint(fact.observed)
		phenomenon = &seen
		sourced := timePoint(fact.observed)
		sourceAt = &sourced
	}
	policy := fact.policy
	if policy == "" {
		policy = "policy.heating"
	}
	reasons := []semreg.DefinitionID{"declared_by_specification"}
	if fact.directionUnstated {
		reasons = append(reasons, semreg.ReasonDirectionUnstated)
	}
	candidate := semreg.FactCandidate{
		CandidateID: factCandidateID(scope, fact.path),
		Key:         factKey(fact.fact, subject),
		Value:       factValue(fact),
		Quality: semreg.Quality{
			Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted,
			Validity: semreg.ValidityGood, Availability: fact.availability, Freshness: fact.freshness,
			Reasons: reasons,
		},
		Times: semreg.Times{
			PhenomenonAt: phenomenon, SourceAt: sourceAt, ReceivedAt: point, ReceiptMonotonic: monotonic(fact.observed),
			EvaluatedAt: point, EvaluateMonotonic: monotonic(fact.observed),
		},
		FreshnessPolicy: semreg.FreshnessPolicy{
			PolicyID: semreg.PolicyID(policy), Version: "1.0.0", FreshForNS: "1000000000", RetainForNS: "2000000000", MaxWallUncertaintyNS: "0",
		},
		BindingID: &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
		Origin:   nativeOrigin(semreg.OriginID(opaqueID("origin.", fact.path)), sourceIDOf(scope, fact.device), epoch, binding, proof),
		Evidence: []semreg.EvidenceRef{proof},
		Revision: semreg.Uint64(strconv.FormatUint(fact.revision, 10)),
	}
	return driver.Sample{From: source, Candidate: candidate, Receipt: driver.ReceiptStamp{At: monotonic(fact.observed)}}, nil
}

func sourceIDOf(scope Scope, device string) semreg.SourceID {
	source, _, _ := deviceBinding(scope, device)
	return source
}

func factCandidateID(scope Scope, path string) semreg.CandidateID {
	return semreg.CandidateID(opaqueID("candidate.", scope.Installation, scope.Instance, path))
}

func admittedSample(fact placedFact) bool {
	if fact.withdrawn || (fact.symbol != nil && !fact.symbol.Known) {
		return false
	}
	return catalogFact(fact.fact)
}

func factValue(fact placedFact) *semreg.Value {
	if fact.quantity != nil {
		quantity := *fact.quantity
		return &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &quantity}
	}
	if fact.symbol != nil {
		symbol := *fact.symbol
		return &semreg.Value{Kind: semreg.ValueSymbol, Symbol: &symbol}
	}
	if fact.boolean != nil {
		value := *fact.boolean
		return &semreg.Value{Kind: semreg.ValueBoolean, Boolean: &value}
	}
	if fact.text != nil {
		value := *fact.text
		return &semreg.Value{Kind: semreg.ValueText, Text: &value}
	}
	return nil
}

func timePoint(unix int64) semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: semreg.Int64(strconv.FormatInt(unix, 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
}

func monotonic(unix int64) semreg.MonotonicPoint {
	if unix < 0 {
		unix = 0
	}
	return semreg.MonotonicPoint{ClockEpochID: "epoch.observation", Nanoseconds: semreg.Uint64(strconv.FormatInt(unix, 10))}
}

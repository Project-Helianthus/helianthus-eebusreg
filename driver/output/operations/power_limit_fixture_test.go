package operations

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

type catalogPack struct {
	index semreg.DefinitionIndex
}

func (p catalogPack) Pack() semreg.PackRef { return p.index.Pack }
func (p catalogPack) Definitions() semreg.DefinitionIndex {
	return p.index
}
func (catalogPack) ValidateFact(semreg.FactKey, *semreg.Value) error { return nil }
func (catalogPack) ValidateService(semreg.ServiceInstance) error     { return nil }
func (catalogPack) ValidateCapability(semreg.CapabilityInstance) error {
	return nil
}
func (catalogPack) ValidateField(semreg.DefinitionRef, semreg.TypedField) error { return nil }
func (catalogPack) MatchConstraints(semreg.CapabilityInstance, []semreg.TypedField) error {
	return nil
}
func (catalogPack) EvaluatePredicate(semreg.FactCandidate, semreg.PredicateOp, semreg.Value) (bool, error) {
	return false, nil
}

func validatorFor(t *testing.T, catalog *graph.Catalog, packID string) semreg.PackValidator {
	t.Helper()
	pack := semreg.PackRef{ID: semreg.DefinitionID(packID), Version: packVersion}
	index := semreg.DefinitionIndex{
		Pack: pack, Fields: []semreg.DefinitionRef{}, Services: []semreg.DefinitionRef{},
		Capabilities: []semreg.DefinitionRef{}, Operations: []semreg.DefinitionRef{},
		EffectRules: []semreg.DefinitionRef{}, Events: []semreg.DefinitionRef{},
	}
	for _, element := range catalog.Elements() {
		if element.Ref.Owner.Kind != graph.OwnerPack || element.Ref.Owner.Pack != pack {
			continue
		}
		ref, ok := element.Ref.DefinitionRef()
		if !ok {
			continue
		}
		switch element.ElementKind {
		case graph.KindFact:
			index.Fields = append(index.Fields, ref)
		case graph.KindService:
			index.Services = append(index.Services, ref)
		case graph.KindCapability:
			index.Capabilities = append(index.Capabilities, ref)
		case graph.KindOperation:
			index.Operations = append(index.Operations, ref)
		case graph.KindEffectRule:
			index.EffectRules = append(index.EffectRules, ref)
		case graph.KindEvent:
			index.Events = append(index.Events, ref)
		}
	}
	sortRefs := func(refs []semreg.DefinitionRef) {
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].ID == refs[j].ID {
				return refs[i].Version < refs[j].Version
			}
			return refs[i].ID < refs[j].ID
		})
	}
	sortRefs(index.Fields)
	sortRefs(index.Services)
	sortRefs(index.Capabilities)
	sortRefs(index.Operations)
	sortRefs(index.EffectRules)
	sortRefs(index.Events)
	return catalogPack{index: index}
}

func testCatalog(t *testing.T) *graph.Catalog {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func testKernel(t *testing.T, asset string, packs ...string) *semreg.PublicationKernel {
	t.Helper()
	catalog := testCatalog(t)
	validators := make([]semreg.PackValidator, 0, len(packs))
	for _, pack := range packs {
		validators = append(validators, validatorFor(t, catalog, pack))
	}
	kernel, err := semreg.NewGraphPublicationKernel(semreg.AssetID(asset), catalog, validators...)
	if err != nil {
		t.Fatal(err)
	}
	return kernel
}

func evidence(label string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte("power-limit-fixture:" + label))
	return semreg.EvidenceRef{
		Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
}

func applyBatch(t *testing.T, kernel *semreg.PublicationKernel, batch semreg.PublicationBatch) semreg.Snapshot {
	t.Helper()
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	snapshot, _, err := kernel.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func emptyBatch(asset, source, epoch, generation, sequence, expected string) semreg.PublicationBatch {
	return semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1, BatchID: semreg.BatchID("batch:" + source + ":" + sequence),
		AssetID: semreg.AssetID(asset), SourceID: semreg.SourceID(source), SourceEpochID: semreg.SourceEpochID(epoch),
		DriverGeneration: semreg.Uint64(generation), Sequence: semreg.Uint64(sequence),
		ExpectedSemanticRevision: semreg.Uint64(expected),
		ObservedAt:               semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"},
		SourceUpserts:            []semreg.SourceDescriptor{}, SourceRetirements: []semreg.SourceEpochID{},
		BindingUpserts: []semreg.NativeBinding{}, IdentityLinkUpserts: []semreg.IdentityLink{},
		FactUpserts: []semreg.FactCandidate{}, FactWithdrawals: []semreg.CandidateID{},
		ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{},
		GenerationFences: []semreg.GenerationFence{},
	}
}

func sourceDescriptor(source, epoch string) semreg.SourceDescriptor {
	return semreg.SourceDescriptor{
		SourceID: semreg.SourceID(source), SourceEpochID: semreg.SourceEpochID(epoch),
		ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
		RegistryEvidence: evidence("registry-" + source),
		StartedAt:        semreg.TimePoint{UnixNanoseconds: "1600000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"},
		State:            semreg.SourceCurrent, Revision: "1",
	}
}

func operatorOrigin(slot string) semreg.OriginRef {
	return semreg.OriginRef{OriginID: semreg.OriginID("origin:operator:" + slot), Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{evidence("origin-" + slot)}}
}

func equipmentResource(id, kind, slot string) semreg.Resource {
	return semreg.Resource{
		ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind),
		Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{evidence("anchor-" + slot)}},
		State:  semreg.ResourceCurrent, Origin: operatorOrigin(slot), Revision: "1",
	}
}

func componentResource(id, kind, slot, parent string) semreg.Resource {
	parentID := semreg.ResourceID(parent)
	return semreg.Resource{
		ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind),
		Anchor: semreg.ResourceAnchor{Class: semreg.AnchorComponent, Basis: semreg.AnchorOperatorSlot, Parent: &parentID, Slot: &slot, Evidence: []semreg.EvidenceRef{evidence("anchor-" + slot)}},
		State:  semreg.ResourceCurrent, Origin: operatorOrigin(slot), Revision: "1",
	}
}

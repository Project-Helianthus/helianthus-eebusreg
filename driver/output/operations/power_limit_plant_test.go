package operations

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"sync"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"testing"
)

const (
	plantAsset       = "asset:site:01"
	plantStation     = "resource:station:01"
	plantEVSE        = "resource:evse:01"
	plantConnector   = "resource:connector:01"
	plantInverter    = "resource:inverter:01"
	plantBinding     = "binding:driver:01"
	plantConfigSrc   = "source:configuration:01"
	plantConfigEpoch = "source-epoch:configuration:01"
	plantDriverSrc   = "source:driver:01"
	plantDriverEpoch = "source-epoch:driver:01"
	plantService     = "service:connector:01"
	plantCapability  = "cap:connector:01"
	plantPVService   = "service:inverter:01"
	plantPVCap       = "cap:inverter:01"
	plantFresh       = "30000000000"
	plantRetain      = "100000000000"
	plantStaleFresh  = "1000000000"
	plantLateTicks   = "5000000000"
)

type phaseInput struct {
	slot                string
	voltage             string
	voltageFresh        string
	voltageValidity     semreg.Validity
	voltageAvailability semreg.Availability
	current             string
	currentFresh        string
	currentValidity     semreg.Validity
	currentAvailability semreg.Availability
	vehicleMinimum      string
}

type evseSpec struct {
	asset              string
	evse               string
	binding            string
	epoch              string
	generation         string
	capabilityID       string
	capabilityRevision string
	connectors         []string
	noConnector        bool
	phases             []phaseInput
	configured         string
	configuredFresh    string
	minimum            string
	semanticBumps      int
	laterUnqualified   bool
}

type pvSpec struct {
	asset              string
	inverter           string
	binding            string
	epoch              string
	generation         string
	capabilityID       string
	capabilityRevision string
	constraintWatts    int64
}

type recordingOps struct {
	mu     sync.Mutex
	calls  []recordedCall
	status string
	err    error
}

type recordedCall struct {
	ctx     context.Context
	request semdriver.OperationRequest
}

func (o *recordingOps) Invoke(ctx context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, recordedCall{ctx: ctx, request: request})
	if o.err != nil {
		return semdriver.OperationResult{}, o.err
	}
	status := o.status
	if status == "" {
		status = string(RouteResultAccepted)
	}
	return semdriver.OperationResult{Status: semdriver.OperationStatus(status)}, nil
}

func (o *recordingOps) InvokeCallBound(context.Context, semdriver.OperationRequest) (semdriver.OperationResult, error) {
	return semdriver.OperationResult{}, errors.New("call bound")
}

func (o *recordingOps) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.calls)
}

func (o *recordingOps) last() semdriver.OperationRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls[len(o.calls)-1].request
}

func (o *recordingOps) contextAt(index int) context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls[index].ctx
}

func wallPoint() semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"}
}

func measureCapture(snapshot semreg.Snapshot, ticks string) Capture {
	return Capture{Snapshot: snapshot, Context: semreg.EvaluationContext{
		EvaluatedAt:       wallPoint(),
		EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: semreg.Uint64(ticks)},
	}}
}

func (s evseSpec) fill() evseSpec {
	if s.asset == "" {
		s.asset = plantAsset
	}
	if s.evse == "" {
		s.evse = plantEVSE
	}
	if s.binding == "" {
		s.binding = plantBinding
	}
	if s.epoch == "" {
		s.epoch = plantDriverEpoch
	}
	if s.generation == "" {
		s.generation = "1"
	}
	if s.capabilityID == "" {
		s.capabilityID = plantCapability
	}
	if s.capabilityRevision == "" {
		s.capabilityRevision = "1"
	}
	if !s.noConnector && len(s.connectors) == 0 {
		s.connectors = []string{plantConnector}
	}
	return s
}

func (s pvSpec) fill() pvSpec {
	if s.asset == "" {
		s.asset = "asset:site:pv"
	}
	if s.inverter == "" {
		s.inverter = plantInverter
	}
	if s.binding == "" {
		s.binding = "binding:inverter:01"
	}
	if s.epoch == "" {
		s.epoch = "source-epoch:inverter:01"
	}
	if s.generation == "" {
		s.generation = "1"
	}
	if s.capabilityID == "" {
		s.capabilityID = plantPVCap
	}
	if s.capabilityRevision == "" {
		s.capabilityRevision = "1"
	}
	return s
}

func publishEVSE(t *testing.T, spec evseSpec) semreg.Snapshot {
	t.Helper()
	spec = spec.fill()
	kernel := testKernel(t, spec.asset, packEVSE)
	config := emptyBatch(spec.asset, plantConfigSrc, plantConfigEpoch, "1", "1", "0")
	config.SourceUpserts = []semreg.SourceDescriptor{sourceDescriptor(plantConfigSrc, plantConfigEpoch)}
	config.ResourceUpserts = evseResources(spec)
	if relations := evseRelations(spec); len(relations) > 0 {
		config.RelationUpserts = relations
	}
	snapshot := applyBatch(t, kernel, config)
	driver := emptyBatch(spec.asset, plantDriverSrc, spec.epoch, spec.generation, "1", string(snapshot.Revisions.Semantic))
	driver.SourceUpserts = []semreg.SourceDescriptor{sourceDescriptor(plantDriverSrc, spec.epoch)}
	driver.BindingUpserts = []semreg.NativeBinding{plantBindingRecord(spec.asset, spec.binding, plantDriverSrc, spec.epoch, spec.generation)}
	evseID := semreg.ResourceID(spec.evse)
	driver.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: semreg.AssetID(spec.asset), BindingID: semreg.NativeBindingID(spec.binding), State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{evidence("link-" + spec.binding)}, Revision: "1", Resource: &evseID,
	}}
	driver.FactUpserts = evseFacts(spec)
	if driver.FactUpserts == nil {
		driver.FactUpserts = []semreg.FactCandidate{}
	}
	if len(spec.connectors) > 0 {
		driver.ServiceUpserts = []semreg.ServiceInstance{evseService(spec)}
		driver.CapabilityUpserts = []semreg.CapabilityInstance{evseCapability(spec)}
	}
	snapshot = applyBatch(t, kernel, driver)
	for i := 0; i < spec.semanticBumps; i++ {
		batch := emptyBatch(spec.asset, plantDriverSrc, spec.epoch, spec.generation, strconv.Itoa(2+i), string(snapshot.Revisions.Semantic))
		snapshot = applyBatch(t, kernel, batch)
	}
	if spec.laterUnqualified {
		batch := emptyBatch(spec.asset, plantDriverSrc, spec.epoch, spec.generation, strconv.Itoa(2+spec.semanticBumps), string(snapshot.Revisions.Semantic))
		extra := evseCapability(spec)
		extra.InstanceID = "cap:connector:extra"
		extra.Qualification = semreg.QualificationCandidate
		extra.Revision = "1"
		batch.CapabilityUpserts = []semreg.CapabilityInstance{extra}
		snapshot = applyBatch(t, kernel, batch)
	}
	return snapshot
}

func publishPV(t *testing.T, spec pvSpec) semreg.Snapshot {
	t.Helper()
	spec = spec.fill()
	kernel := testKernel(t, spec.asset, packPV)
	config := emptyBatch(spec.asset, plantConfigSrc, plantConfigEpoch, "1", "1", "0")
	config.SourceUpserts = []semreg.SourceDescriptor{sourceDescriptor(plantConfigSrc, plantConfigEpoch)}
	config.ResourceUpserts = []semreg.Resource{equipmentResource(spec.inverter, "resource.inverter", "inverter-"+spec.inverter)}
	snapshot := applyBatch(t, kernel, config)
	driver := emptyBatch(spec.asset, "source:inverter:01", spec.epoch, spec.generation, "1", string(snapshot.Revisions.Semantic))
	driver.SourceUpserts = []semreg.SourceDescriptor{sourceDescriptor("source:inverter:01", spec.epoch)}
	driver.BindingUpserts = []semreg.NativeBinding{plantBindingRecord(spec.asset, spec.binding, "source:inverter:01", spec.epoch, spec.generation)}
	inverterID := semreg.ResourceID(spec.inverter)
	driver.IdentityLinkUpserts = []semreg.IdentityLink{{
		AssetID: semreg.AssetID(spec.asset), BindingID: semreg.NativeBindingID(spec.binding), State: semreg.LinkQualified,
		Basis: []semreg.EvidenceRef{evidence("link-" + spec.binding)}, Revision: "1", Resource: &inverterID,
	}}
	resource := semreg.ResourceID(spec.inverter)
	driver.ServiceUpserts = []semreg.ServiceInstance{{
		InstanceID: plantPVService, AssetID: semreg.AssetID(spec.asset), Definition: definitionRef(packPV, "pv.service.inverter"),
		BindingID: semreg.NativeBindingID(spec.binding), SourceEpochID: semreg.SourceEpochID(spec.epoch), DriverGeneration: semreg.Uint64(spec.generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &resource,
	}}
	constraints := []semreg.TypedField{}
	if spec.constraintWatts > 0 {
		constraints = []semreg.TypedField{quantityArgument(argumentProductionLimit, spec.constraintWatts, unitWatt)}
	}
	driver.CapabilityUpserts = []semreg.CapabilityInstance{{
		InstanceID: semreg.CapabilityInstanceID(spec.capabilityID), AssetID: semreg.AssetID(spec.asset), ServiceInstance: plantPVService,
		Definition: definitionRef(packPV, capabilityProductionLimit), BindingID: semreg.NativeBindingID(spec.binding),
		SourceEpochID: semreg.SourceEpochID(spec.epoch), DriverGeneration: semreg.Uint64(spec.generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints: constraints, ActivationEvidence: []semreg.EvidenceRef{evidence("activation-" + spec.capabilityID)},
		Revision: semreg.Uint64(spec.capabilityRevision),
	}}
	return applyBatch(t, kernel, driver)
}

func evseResources(spec evseSpec) []semreg.Resource {
	resources := []semreg.Resource{equipmentResource(plantStation, "resource.charging_station", "station-"+spec.asset), componentResource(spec.evse, "resource.evse", "evse-"+spec.evse, plantStation)}
	for _, connector := range spec.connectors {
		resources = append(resources, componentResource(connector, "resource.connector", "connector-"+connector, spec.evse))
	}
	for _, phase := range spec.phases {
		resources = append(resources, componentResource("resource:phase:"+phase.slot, "resource.phase", "phase-"+phase.slot, spec.evse))
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].ResourceID < resources[j].ResourceID })
	return resources
}

func evseRelations(spec evseSpec) []semreg.RelationInstance {
	relations := make([]semreg.RelationInstance, 0, len(spec.connectors))
	for _, connector := range spec.connectors {
		relations = append(relations, semreg.RelationInstance{
			Definition: definitionRef(packEVSE, relationEVSEConnector), From: semreg.ResourceID(spec.evse), To: semreg.ResourceID(connector),
			State: semreg.LinkQualified, BasisClass: semreg.RelationConfiguration, Basis: []semreg.EvidenceRef{evidence("relation-" + connector)},
			Origin: operatorOrigin("relation-" + connector), Revision: "1",
		})
	}
	sort.Slice(relations, func(i, j int) bool {
		if relations[i].From == relations[j].From {
			return relations[i].To < relations[j].To
		}
		return relations[i].From < relations[j].From
	})
	return relations
}

func evseFacts(spec evseSpec) []semreg.FactCandidate {
	var facts []semreg.FactCandidate
	for _, phase := range spec.phases {
		text := "resource:phase:" + phase.slot
		if phase.voltage != "" {
			facts = append(facts, quantityFact("candidate:voltage:"+phase.slot, factVoltage, dimensionPhase, text, phase.voltage, unitVolt, phase.voltageFresh, phase.voltageValidity, phase.voltageAvailability, spec))
		}
		if phase.current != "" {
			facts = append(facts, quantityFact("candidate:current:"+phase.slot, factCurrent, dimensionPhase, text, phase.current, unitAmpere, phase.currentFresh, phase.currentValidity, phase.currentAvailability, spec))
		}
		if phase.vehicleMinimum != "" {
			facts = append(facts, quantityFact("candidate:vehicle:"+phase.slot, factVehicleMinimumCurrent, dimensionPhase, text, phase.vehicleMinimum, unitAmpere, "", "", "", spec))
		}
	}
	if spec.configured != "" {
		facts = append(facts, quantityFact("candidate:configured", factConfiguredCurrent, dimensionEVSE, spec.evse, spec.configured, unitAmpere, spec.configuredFresh, "", "", spec))
	}
	if spec.minimum != "" && len(spec.connectors) > 0 {
		facts = append(facts, quantityFact("candidate:minimum", factMinimumChargeCurrent, dimensionConnector, spec.connectors[0], spec.minimum, unitAmpere, "", "", "", spec))
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].CandidateID < facts[j].CandidateID })
	return facts
}

func quantityFact(id, fact, dimension, text, coefficient, unit, fresh string, validity semreg.Validity, availability semreg.Availability, spec evseSpec) semreg.FactCandidate {
	if fresh == "" {
		fresh = plantFresh
	}
	if validity == "" {
		validity = semreg.ValidityGood
	}
	if availability == "" {
		availability = semreg.AvailabilityAvailable
	}
	binding := semreg.NativeBindingID(spec.binding)
	epoch := semreg.SourceEpochID(spec.epoch)
	generation := semreg.Uint64(spec.generation)
	source := semreg.SourceID(plantDriverSrc)
	return semreg.FactCandidate{
		CandidateID: semreg.CandidateID(id),
		Key: semreg.FactKey{PackID: packEVSE, PackVersion: packVersion, FactID: semreg.DefinitionID(fact), Dimensions: []semreg.Dimension{{
			ID: semreg.DefinitionID(dimension), Value: semreg.Value{Kind: semreg.ValueText, Text: &text},
		}}},
		Value:   &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: canonicalDecimal(coefficient), Unit: semreg.DefinitionID(unit)}},
		Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted, Validity: validity, Availability: availability, Freshness: semreg.FreshnessFresh, Reasons: []semreg.DefinitionID{}},
		Times: semreg.Times{
			ReceivedAt: wallPoint(), ReceiptMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"},
			EvaluatedAt: wallPoint(), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:measure", Nanoseconds: "1000"},
		},
		FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: semreg.Uint64(fresh), RetainForNS: plantRetain, MaxWallUncertaintyNS: "0"},
		BindingID:       &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
		Origin:   semreg.OriginRef{OriginID: semreg.OriginID("origin:" + id), Kind: semreg.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []semreg.EvidenceRef{evidence("origin-" + id)}},
		Evidence: []semreg.EvidenceRef{evidence("fact-" + id)},
		Revision: "1",
	}
}

func evseService(spec evseSpec) semreg.ServiceInstance {
	resource := semreg.ResourceID(spec.connectors[0])
	return semreg.ServiceInstance{
		InstanceID: plantService, AssetID: semreg.AssetID(spec.asset), Definition: definitionRef(packEVSE, "evse.service.connector"),
		BindingID: semreg.NativeBindingID(spec.binding), SourceEpochID: semreg.SourceEpochID(spec.epoch), DriverGeneration: semreg.Uint64(spec.generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &resource,
	}
}

func evseCapability(spec evseSpec) semreg.CapabilityInstance {
	return semreg.CapabilityInstance{
		InstanceID: semreg.CapabilityInstanceID(spec.capabilityID), AssetID: semreg.AssetID(spec.asset), ServiceInstance: plantService,
		Definition: definitionRef(packEVSE, capabilityAllocatedCurrent), BindingID: semreg.NativeBindingID(spec.binding),
		SourceEpochID: semreg.SourceEpochID(spec.epoch), DriverGeneration: semreg.Uint64(spec.generation),
		Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
		Constraints: []semreg.TypedField{}, ActivationEvidence: []semreg.EvidenceRef{evidence("activation-" + spec.capabilityID)},
		Revision: semreg.Uint64(spec.capabilityRevision),
	}
}

func plantBindingRecord(asset, binding, source, epoch, generation string) semreg.NativeBinding {
	return semreg.NativeBinding{
		BindingID: semreg.NativeBindingID(binding), AssetID: semreg.AssetID(asset), SourceID: semreg.SourceID(source), SourceEpochID: semreg.SourceEpochID(epoch),
		DriverGeneration: semreg.Uint64(generation), NativeResource: evidence("native-" + binding), State: semreg.BindingCurrent, Revision: "1",
	}
}

func canonicalDecimal(coefficient string) semreg.Decimal {
	if coefficient == "" || coefficient == "0" {
		return semreg.Decimal{Coefficient: "0", Exponent10: 0}
	}
	exponent := int32(0)
	for len(coefficient) > 1 && coefficient[len(coefficient)-1] == '0' {
		coefficient = coefficient[:len(coefficient)-1]
		exponent++
	}
	return semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}
}

func threePhases(voltages ...string) []phaseInput {
	slots := []string{"a", "b", "c"}
	phases := make([]phaseInput, len(voltages))
	for i, voltage := range voltages {
		phases[i] = phaseInput{slot: slots[i], voltage: voltage, current: "10"}
	}
	return phases
}

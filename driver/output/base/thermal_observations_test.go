package base

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	eebusruntime "github.com/Project-Helianthus/helianthus-eebusreg"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	spineapi "github.com/Project-Helianthus/helianthus-spine-go/api"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

const (
	terminalAir   = "thermal.measurement.terminal_unit_air_temperature"
	generatorFlow = "thermal.measurement.heat_generator_flow_temperature"
	terminalType  = "thermal.configuration.ac_type"
)

// thermalSubject is one synthetic asset with one resource and no other equipment.
type thermalSubject struct {
	id, kind, dimension string
}

var (
	terminalSubject  = thermalSubject{"resource:unit:01", "resource.terminal_unit", "thermal.dimension.terminal_unit"}
	generatorSubject = thermalSubject{"resource:generator:01", "resource.heat_generator", "thermal.dimension.heat_generator"}
)

func (s thermalSubject) asset() string { return "asset:" + s.id }

type thermalReading struct {
	element      string
	value        semreg.Value
	availability semreg.Availability
}

func reading(element, coefficient string, exponent int32, unit string) thermalReading {
	return thermalReading{element, quantityValue(coefficient, exponent, unit), semreg.AvailabilityAvailable}
}

func token(element, name string) thermalReading {
	value := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: semreg.DefinitionID(element), Token: element + "." + name, Known: true}}
	return thermalReading{element, value, semreg.AvailabilityAvailable}
}

var thermalPackRef = semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}

// thermalPack declares the thermal pack of the embedded catalog and admits a fact
// value of the declared kind, unit and vocabulary. The snapshots carry nothing but facts,
// so every other hook of the embedded nil validator is out of use.
type thermalPack struct {
	semreg.PackValidator
	index  semreg.DefinitionIndex
	fields map[semreg.DefinitionID]graph.CatalogFieldMetadata
}

func newThermalPack(catalog *graph.Catalog) thermalPack {
	pack := thermalPack{index: semreg.DefinitionIndex{
		Pack: thermalPackRef, Fields: []semreg.DefinitionRef{}, Services: []semreg.DefinitionRef{}, Capabilities: []semreg.DefinitionRef{},
		Operations: []semreg.DefinitionRef{}, EffectRules: []semreg.DefinitionRef{}, Events: []semreg.DefinitionRef{},
	}, fields: map[semreg.DefinitionID]graph.CatalogFieldMetadata{}}
	lists := map[graph.ElementKind]*[]semreg.DefinitionRef{
		graph.KindFact: &pack.index.Fields, graph.KindService: &pack.index.Services, graph.KindCapability: &pack.index.Capabilities,
		graph.KindOperation: &pack.index.Operations, graph.KindEffectRule: &pack.index.EffectRules, graph.KindEvent: &pack.index.Events,
	}
	for _, element := range catalog.Elements() {
		list, listed := lists[element.ElementKind]
		if ref, ok := element.Ref.DefinitionRef(); ok && listed && ref.Pack == thermalPackRef {
			*list = append(*list, ref)
		}
	}
	for _, list := range lists {
		slices.SortFunc(*list, func(a, b semreg.DefinitionRef) int { return strings.Compare(string(a.ID), string(b.ID)) })
	}
	for _, field := range catalog.FieldMetadata() {
		if field.Definition.Pack == thermalPackRef {
			pack.fields[field.Definition.ID] = field
		}
	}
	return pack
}

func (p thermalPack) Pack() semreg.PackRef                { return p.index.Pack }
func (p thermalPack) Definitions() semreg.DefinitionIndex { return p.index }
func (p thermalPack) ValidateFact(key semreg.FactKey, value *semreg.Value) error {
	field, ok := p.fields[key.FactID]
	if !ok || value == nil || value.Kind != field.ValueKind {
		return fmt.Errorf("%s: value %+v is not of the declared kind %q", key.FactID, value, field.ValueKind)
	}
	if value.Quantity != nil && (field.Unit.Ref == nil || value.Quantity.Unit != field.Unit.Ref.ID) {
		return fmt.Errorf("%s: unit %s is not the declared %+v", key.FactID, value.Quantity.Unit, field.Unit.Ref)
	}
	if symbol := value.Symbol; symbol != nil {
		// The pack admits a token with and without its namespace.
		local := strings.TrimPrefix(symbol.Token, string(symbol.Namespace)+".")
		if !slices.Contains(field.Symbols.Values, graph.CatalogFieldSymbol{Namespace: symbol.Namespace, Token: local}) {
			return fmt.Errorf("%s: symbol %s is not declared", key.FactID, symbol.Token)
		}
	}
	return nil
}

// thermalFeed answers lens reads from the SemReg graph over published snapshots.
type thermalFeed struct {
	*feedScript
	catalog *graph.Catalog
	store   *graph.CutStore

	membersMu sync.Mutex
	members   map[semreg.Digest][]semreg.Snapshot
}

func newThermalFeed(t *testing.T) *thermalFeed {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return &thermalFeed{feedScript: newFeedScript(graph.CutRef{}), catalog: catalog,
		store: graph.NewCutStore(nil), members: map[semreg.Digest][]semreg.Snapshot{}}
}

func (feed *thermalFeed) RetrieveLens(_ context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	feed.membersMu.Lock()
	defer feed.membersMu.Unlock()
	request.CutID, request.Members, request.NotIncluded = &ref.CutID, feed.members[ref.CutID], ref.NotIncluded
	return graph.RetrieveLens(feed.store, feed.catalog, request, semreg.EvaluationContext{
		EvaluatedAt: thermalWall, EvaluateMonotonic: thermalClock,
	})
}

func (feed *thermalFeed) publish(t *testing.T, completeness graph.Completeness, gaps []graph.NotIncludedAsset, subject thermalSubject, readings ...thermalReading) semdriver.SemanticCut {
	t.Helper()
	return feed.publishSnapshots(t, completeness, gaps, thermalSnapshot(t, feed.catalog, subject, readings))
}

func (feed *thermalFeed) publishSnapshots(t *testing.T, completeness graph.Completeness, gaps []graph.NotIncludedAsset, snapshots ...semreg.Snapshot) semdriver.SemanticCut {
	t.Helper()
	cut, err := graph.AssembleCut(snapshots, feed.catalog, completeness)
	if err != nil {
		t.Fatal(err)
	}
	feed.membersMu.Lock()
	defer feed.membersMu.Unlock()
	feed.members[cut.ID()] = snapshots
	if err := feed.store.Retain(cut, feed.members[cut.ID()], feed.catalog); err != nil {
		t.Fatal(err)
	}
	return semdriver.SemanticCut{Ref: graph.CutRef{CutID: cut.ID(), Completeness: completeness, NotIncluded: gaps}}
}

var (
	thermalWall  = semreg.TimePoint{UnixNanoseconds: "1700000000000000000", ClockID: "clock.utc", UncertaintyNS: "0"}
	thermalClock = semreg.MonotonicPoint{ClockEpochID: "clock-epoch:thermal", Nanoseconds: "1000"}
)

func thermalEvidence(label string) semreg.EvidenceRef {
	sum := sha256.Sum256([]byte(label))
	return semreg.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone}
}

func thermalSnapshot(t *testing.T, catalog *graph.Catalog, subject thermalSubject, readings []thermalReading) semreg.Snapshot {
	t.Helper()
	asset, resource := semreg.AssetID(subject.asset()), semreg.ResourceID(subject.id)
	source, epoch, binding := semreg.SourceID("source:thermal"), semreg.SourceEpochID("source-epoch:thermal"), semreg.NativeBindingID("binding:thermal")
	generation, slot := semreg.Uint64("1"), "slot"
	batch := semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1, BatchID: "batch:thermal:1", AssetID: asset, SourceID: source, SourceEpochID: epoch,
		DriverGeneration: generation, Sequence: "1", ExpectedSemanticRevision: "0", ObservedAt: thermalWall,
		SourceUpserts: []semreg.SourceDescriptor{{
			SourceID: source, SourceEpochID: epoch, ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: thermalEvidence("registry"), StartedAt: thermalWall, State: semreg.SourceCurrent, Revision: "1",
		}},
		SourceRetirements: []semreg.SourceEpochID{},
		BindingUpserts: []semreg.NativeBinding{{
			BindingID: binding, AssetID: asset, SourceID: source, SourceEpochID: epoch, DriverGeneration: generation,
			NativeResource: thermalEvidence("native"), State: semreg.BindingCurrent, Revision: "1",
		}},
		IdentityLinkUpserts: []semreg.IdentityLink{{
			AssetID: asset, BindingID: binding, State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{thermalEvidence("link")}, Revision: "1", Resource: &resource,
		}},
		ResourceUpserts: []semreg.Resource{{
			ResourceID: resource, Kind: semreg.DefinitionID(subject.kind), State: semreg.ResourceCurrent, Revision: "1",
			Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: []semreg.EvidenceRef{thermalEvidence("anchor")}},
			Origin: semreg.OriginRef{OriginID: "origin:operator:slot", Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{thermalEvidence("origin")}},
		}},
		FactUpserts: []semreg.FactCandidate{}, FactWithdrawals: []semreg.CandidateID{},
		ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{},
		GenerationFences: []semreg.GenerationFence{},
	}
	for _, item := range readings {
		quality := promotedQuality()
		quality.Reasons = []semreg.DefinitionID{}
		quality.Availability = item.availability
		value := item.value
		batch.FactUpserts = append(batch.FactUpserts, semreg.FactCandidate{
			CandidateID: semreg.CandidateID("candidate:" + item.element),
			Key: semreg.FactKey{PackID: thermalPackRef.ID, PackVersion: thermalPackRef.Version, FactID: semreg.DefinitionID(item.element),
				Dimensions: []semreg.Dimension{{ID: semreg.DefinitionID(subject.dimension), Value: textValue(subject.id)}}},
			Value: &value, Quality: quality, Revision: "1",
			Times:           semreg.Times{ReceivedAt: thermalWall, ReceiptMonotonic: thermalClock, EvaluatedAt: thermalWall, EvaluateMonotonic: thermalClock},
			FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000000000", RetainForNS: "100000000000", MaxWallUncertaintyNS: "0"},
			BindingID:       &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
			Origin: semreg.OriginRef{OriginID: semreg.OriginID("origin:" + item.element), Kind: semreg.OriginNativeObservation,
				SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []semreg.EvidenceRef{thermalEvidence("origin-" + item.element)}},
			Evidence: []semreg.EvidenceRef{thermalEvidence("fact-" + item.element)},
		})
	}
	slices.SortFunc(batch.FactUpserts, func(a, b semreg.FactCandidate) int {
		if a.CandidateID < b.CandidateID {
			return -1
		}
		return 1
	})
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	kernel, err := semreg.NewGraphPublicationKernel(asset, catalog, newThermalPack(catalog))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := kernel.Apply(batch, thermalClock)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

type thermalStage struct {
	binding *eebusruntime.OutputBinding
	device  spineapi.DeviceLocalInterface
	feed    *thermalFeed
	output  *Output
	session *outputSession
}

func newThermalStage(t *testing.T) *thermalStage {
	t.Helper()
	node, device := openFeedNodeAndDevice(t, 4783, feedTokenB)
	binding := newFeedBinding(t, t.TempDir(), node)
	return &thermalStage{binding: binding, device: device, feed: newThermalFeed(t), output: New(binding, true, nil), session: newOutputSession(nil)}
}

func (stage *thermalStage) apply(t *testing.T, completeness graph.Completeness, gaps []graph.NotIncludedAsset, subject thermalSubject, readings ...thermalReading) {
	t.Helper()
	cut := stage.feed.publish(t, completeness, gaps, subject, readings...)
	if err := stage.output.applyCut(context.Background(), stage.feed, cut, stage.session, false); err != nil {
		t.Fatal(err)
	}
	if note := stage.output.Reason().Note; note != "" {
		t.Fatalf("lens read: %s", note)
	}
}

func (stage *thermalStage) kind(subject thermalSubject) string {
	if !stage.binding.EntityPresent(subject.id) {
		return ""
	}
	types := stage.binding.EntityTypes()
	return types[len(types)-1]
}

func sensorRow(t *testing.T, device spineapi.DeviceLocalInterface, address string) (model.MeasurementDescriptionDataType, model.MeasurementDataType) {
	t.Helper()
	entity := publicationEntity(t, device, address)
	server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
	if entity.EntityType() != model.EntityTypeTypeTemperatureSensor || len(entity.Address().Entity) != 1 || server == nil {
		t.Fatalf("entity %s at %v has measurement server %v", entity.EntityType(), entity.Address().Entity, server)
	}
	descriptions, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementDescriptionListDataType](server, model.FunctionTypeMeasurementDescriptionListData)
	values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
	if descriptions == nil || len(descriptions.MeasurementDescriptionData) != 1 || values == nil || len(values.MeasurementData) != 1 {
		t.Fatalf("incomplete measurement: %v, %v", descriptions, values)
	}
	return descriptions.MeasurementDescriptionData[0], values.MeasurementData[0]
}

func celsius(value float64) *float64 { return &value }

// servedValue is the value of the only temperature sensor of the device.
func servedValue(device spineapi.DeviceLocalInterface) *float64 {
	for _, entity := range device.Entities() {
		if entity.EntityType() != model.EntityTypeTypeTemperatureSensor {
			continue
		}
		server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer)
		if server == nil {
			return nil
		}
		values, _ := spine.LocalFeatureDataCopyOfType[*model.MeasurementListDataType](server, model.FunctionTypeMeasurementListData)
		if values == nil || len(values.MeasurementData) != 1 || values.MeasurementData[0].Value == nil {
			return nil
		}
		return celsius(values.MeasurementData[0].Value.GetValue())
	}
	return nil
}

func TestThermalObservationIsServedOnItsOwnSubject(t *testing.T) {
	for _, tc := range []struct {
		name      string
		subject   thermalSubject
		element   string
		scope     model.ScopeTypeType
		neighbour []thermalReading
	}{
		{"terminal unit", terminalSubject, terminalAir, "", []thermalReading{
			token(terminalType, "cooling_inverter"), token("thermal.mode.terminal_unit", "cool"),
			reading("thermal.measurement.terminal_unit_humidity", "45", -2, "unit.ratio"),
		}},
		{"heat generator without a regulator", generatorSubject, generatorFlow, model.ScopeTypeTypeFlowTemperature, []thermalReading{
			token("thermal.status.heat_generator_operation", "active"),
			reading("thermal.measurement.heat_generator_return_temperature", "31015", -2, "unit.kelvin"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := newThermalStage(t)
			cut := func(extra ...thermalReading) semdriver.SemanticCut {
				return stage.feed.publish(t, graph.CutComplete, nil, tc.subject, append(slices.Clone(tc.neighbour), extra...)...)
			}
			stage.feed.push(cut(reading(tc.element, "29515", -2, "unit.kelvin")))
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- stage.output.StartOutput(ctx, stage.feed, nil) }()
			defer func() { cancel(); <-done }()

			serves := func(want *float64) func() bool {
				return func() bool { return reflect.DeepEqual(servedValue(stage.device), want) }
			}
			waitUntil(t, serves(celsius(22)))
			address := stage.binding.EntityAddress(tc.subject.id)
			description, value := sensorRow(t, stage.device, address)
			if *description.Unit != model.UnitOfMeasurementTypedegC || *description.MeasurementType != model.MeasurementTypeTypeTemperature {
				t.Fatalf("description %+v", description)
			}
			if tc.scope == "" && description.ScopeType != nil || tc.scope != "" && (description.ScopeType == nil || *description.ScopeType != tc.scope) {
				t.Fatalf("scope %v, want %q", description.ScopeType, tc.scope)
			}
			if value.Value == nil || value.Value.GetValue() != 22 || value.ValueSource == nil || *value.ValueSource != model.MeasurementValueSourceTypeMeasuredValue {
				t.Fatalf("value %+v", value)
			}
			if types := stage.binding.EntityTypes(); !slices.Equal(types, []string{"CEM", "TemperatureSensor"}) {
				t.Fatalf("the single subject produced entities %v", types)
			}
			waitUntil(t, func() bool {
				line, _ := lineByID(stage.output.Reason(), tc.subject.id)
				return line.Announced
			})
			entity := publicationEntity(t, stage.device, address)
			wire := subscribePublication(t, stage.device, entity.FeatureOfTypeAndRole(model.FeatureTypeTypeMeasurement, model.RoleTypeServer))

			invalid := reading(tc.element, "29515", -2, "unit.kelvin")
			invalid.availability = semreg.AvailabilityUnavailable
			stage.feed.push(cut(invalid))
			waitUntil(t, serves(nil))
			waitUntil(t, func() bool {
				line, _ := lineByID(stage.output.Reason(), tc.subject.id)
				return line.Announced && slices.Contains(line.Losses, tc.element)
			})
			if _, value = sensorRow(t, stage.device, address); value.Value != nil || *value.ValueState != model.MeasurementValueStateTypeError {
				t.Fatalf("unavailable reading kept %+v", value)
			}
			wire.requireFunctions(t, model.FunctionTypeMeasurementListData)
			notified := wire.commands[0].MeasurementListData
			if notified == nil || !reflect.DeepEqual(notified.MeasurementData, []model.MeasurementDataType{value}) {
				t.Fatalf("peer received %+v, reading is %+v", notified, value)
			}
			stage.feed.push(cut(reading(tc.element, "29815", -2, "unit.kelvin")))
			waitUntil(t, serves(celsius(25)))

			// The neighbouring facts of the subject alone name no temperature.
			stage.feed.push(cut())
			waitUntil(t, func() bool { return withdrawn(stage.output.Reason(), tc.subject.id) })
			if stage.binding.EntityPresent(tc.subject.id) || !slices.Equal(stage.binding.EntityTypes(), []string{"CEM"}) {
				t.Fatalf("withdrawn reading left %v", stage.binding.EntityTypes())
			}
			stage.feed.push(cut(reading(tc.element, "29515", -2, "unit.kelvin")))
			waitUntil(t, serves(celsius(22)))
			if again := stage.binding.EntityAddress(tc.subject.id); again != address {
				t.Fatalf("returned at %q, want %q", again, address)
			}
			sensorRow(t, stage.device, address)
		})
	}
}

func TestIncompleteCutKeepsThermalObservation(t *testing.T) {
	for _, tc := range []struct {
		subject thermalSubject
		element string
	}{{terminalSubject, terminalAir}, {generatorSubject, generatorFlow}} {
		for name, state := range map[string]struct {
			completeness graph.Completeness
			gaps         []graph.NotIncludedAsset
		}{
			"partial":        {graph.CutPartial, nil},
			"omitted source": {graph.CutComplete, oneGap("asset:other", graph.NotIncludedSourceUnavailable)},
		} {
			t.Run(tc.subject.kind+" "+name, func(t *testing.T) {
				stage := newThermalStage(t)
				stage.apply(t, state.completeness, state.gaps, tc.subject)
				if stage.binding.EntityAddress(tc.subject.id) != "" {
					t.Fatal("a cut without a reading announced a sensor")
				}
				if tc.subject == terminalSubject {
					stage.apply(t, state.completeness, state.gaps, tc.subject, token(terminalType, "cooling_inverter"))
					if stage.binding.EntityAddress(tc.subject.id) != "" {
						t.Fatal("a classification without a reading announced a sensor")
					}
				}
				stage.apply(t, graph.CutComplete, nil, tc.subject, reading(tc.element, "29515", -2, "unit.kelvin"))
				stage.apply(t, state.completeness, state.gaps, tc.subject)
				if _, value := sensorRow(t, stage.device, stage.binding.EntityAddress(tc.subject.id)); value.Value == nil || value.Value.GetValue() != 22 {
					t.Fatalf("incomplete cut replaced the last reading with %+v", value)
				}
				stage.apply(t, graph.CutComplete, nil, tc.subject)
				if stage.binding.EntityPresent(tc.subject.id) {
					t.Fatal("complete cut without the reading kept the sensor")
				}
			})
		}
	}
}

func TestTerminalUnitFollowsItsHeatPumpClassification(t *testing.T) {
	air := reading(terminalAir, "29515", -2, "unit.kelvin")
	heatPump := token(terminalType, "heat_pump_inverter")
	gap := oneGap("asset:other", graph.NotIncludedSourceUnavailable)
	stage := newThermalStage(t)
	expect := func(step, want string) {
		t.Helper()
		if got := stage.kind(terminalSubject); got != want {
			t.Fatalf("%s: entity %q, want %q: %+v", step, got, want, stage.output.Reason())
		}
		if addresses := stage.binding.EntityAddresses(); !slices.Equal(addresses, []string{"cem", "a"}) {
			t.Fatalf("%s: addresses %v", step, addresses)
		}
	}
	stage.apply(t, graph.CutComplete, nil, terminalSubject, air)
	expect("unclassified", "TemperatureSensor")
	stage.apply(t, graph.CutComplete, nil, terminalSubject, air, heatPump)
	expect("classified", "HeatPumpAppliance")
	for _, completeness := range []graph.Completeness{graph.CutComplete, graph.CutPartial} {
		stage.apply(t, completeness, gap, terminalSubject, air)
		expect("classification in an omitted source", "HeatPumpAppliance")
		stage.apply(t, completeness, gap, terminalSubject)
		expect("classification and reading in an omitted source", "HeatPumpAppliance")
	}
	for _, spelling := range []string{terminalType + ".unknown", "unknown"} {
		unknown := token(terminalType, "unknown")
		unknown.value.Symbol.Token = spelling
		for _, readings := range [][]thermalReading{{air, unknown}, {unknown}} {
			stage.apply(t, graph.CutPartial, nil, terminalSubject, readings...)
			expect("partial cut with symbol "+spelling, "HeatPumpAppliance")
			stage.apply(t, graph.CutComplete, gap, terminalSubject, readings...)
			expect("omitted source with symbol "+spelling, "HeatPumpAppliance")
		}
	}
	stage.apply(t, graph.CutPartial, gap, terminalSubject, air, token(terminalType, "cooling_inverter"))
	expect("reclassified", "TemperatureSensor")
	sensorRow(t, stage.device, "a")
	coolingUnit := token(terminalType, "cooling_inverter")
	for _, incomplete := range []struct {
		completeness graph.Completeness
		gaps         []graph.NotIncludedAsset
	}{{graph.CutPartial, nil}, {graph.CutComplete, gap}} {
		stage.apply(t, incomplete.completeness, incomplete.gaps, terminalSubject, coolingUnit)
		expect("classification of a sensor repeated without a reading", "TemperatureSensor")
		if value := servedValue(stage.device); !reflect.DeepEqual(value, celsius(22)) {
			t.Fatalf("classification without a reading left the value %v", value)
		}
		stage.apply(t, graph.CutComplete, nil, terminalSubject, air, heatPump)
		expect("classified again", "HeatPumpAppliance")
		stage.apply(t, incomplete.completeness, incomplete.gaps, terminalSubject, coolingUnit)
		expect("reclassified without a reading", "")
		stage.apply(t, incomplete.completeness, incomplete.gaps, terminalSubject, coolingUnit)
		expect("reclassified without a reading again", "")
		stage.apply(t, incomplete.completeness, incomplete.gaps, terminalSubject, air)
		expect("reading after the reclassification", "TemperatureSensor")
	}
	stage.apply(t, graph.CutComplete, nil, terminalSubject)
	expect("no reading", "")
	stage.apply(t, graph.CutComplete, nil, terminalSubject, heatPump)
	expect("classified after withdrawal", "HeatPumpAppliance")
	stage.apply(t, graph.CutComplete, nil, terminalSubject, air)
	expect("classification withdrawn", "TemperatureSensor")
	for _, name := range []string{"heat_pump_fixed", "heat_pump_inverter"} {
		local := token(terminalType, name)
		local.value.Symbol.Token = name
		stage.apply(t, graph.CutComplete, nil, terminalSubject, air, local)
		expect("local token "+name, "HeatPumpAppliance")
		stage.apply(t, graph.CutComplete, nil, terminalSubject, air)
		expect("withdrawn "+name, "TemperatureSensor")
	}
}

func TestEndingTerminalReadingKeepsHeatPumpWithUnreadClassification(t *testing.T) {
	air := reading(terminalAir, "29515", -2, "unit.kelvin")
	heatPump := token(terminalType, "heat_pump_inverter")
	coolingUnit := token(terminalType, "cooling_inverter")
	for _, tc := range []struct {
		name         string
		completeness graph.Completeness
		gaps         []graph.NotIncludedAsset
	}{
		{"partial cut", graph.CutPartial, nil},
		{"complete cut with omission", graph.CutComplete, oneGap("asset:other", graph.NotIncludedSourceUnavailable)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := newThermalStage(t)
			t.Cleanup(stage.output.dropState)
			apply := func(completeness graph.Completeness, gaps []graph.NotIncludedAsset, facts ...thermalReading) {
				t.Helper()
				cut := stage.feed.publish(t, completeness, gaps, terminalSubject, facts...)
				cut.Snapshots = stage.feed.members[cut.Ref.CutID]
				if err := stage.output.applyCut(context.Background(), stage.feed, cut, stage.session, false); err != nil {
					t.Fatal(err)
				}
				if reason := stage.output.Reason(); reason.Note != "" {
					t.Fatalf("apply cut: %+v", reason)
				}
			}
			apply(graph.CutComplete, nil, air, heatPump)
			if kind := stage.kind(terminalSubject); kind != "HeatPumpAppliance" {
				t.Fatalf("classified entity: %q", kind)
			}
			address := stage.binding.EntityAddress(terminalSubject.id)
			entity := publicationEntity(t, stage.device, address)
			apply(tc.completeness, tc.gaps, air)
			if kind := stage.kind(terminalSubject); kind != "HeatPumpAppliance" {
				t.Fatalf("unread classification left entity %q", kind)
			}
			apply(tc.completeness, tc.gaps)
			if kind := stage.kind(terminalSubject); kind != "HeatPumpAppliance" || publicationEntity(t, stage.device, address) != entity {
				t.Fatalf("ending the reading replaced the heat pump with %q: %+v", kind, stage.output.Reason())
			}

			apply(tc.completeness, tc.gaps, air, coolingUnit)
			if kind := stage.kind(terminalSubject); kind != "TemperatureSensor" {
				t.Fatalf("explicit reclassification left entity %q", kind)
			}
			if _, value := sensorRow(t, stage.device, address); value.Value == nil || value.Value.GetValue() != 22 {
				t.Fatalf("reclassified sensor served %+v", value)
			}
			apply(graph.CutComplete, nil)
			if kind := stage.kind(terminalSubject); kind != "" || !withdrawn(stage.output.Reason(), terminalSubject.id) {
				t.Fatalf("complete withdrawal left entity %q: %+v", kind, stage.output.Reason())
			}
		})
	}
}

func TestThermalObservationMatchesElementAndSubject(t *testing.T) {
	quantity := func(element, dimension, id string) graph.LensFact {
		fact := powerFact(id, "", "0", "1.0.0")
		fact.Definition.ID = semreg.DefinitionID(element)
		fact.Key.FactID = fact.Definition.ID
		fact.Key.Dimensions = []semreg.Dimension{{ID: semreg.DefinitionID(dimension), Value: textValue(id)}}
		fact.Candidates[0].Value = quantityPointer("29515", -2, "unit.kelvin")
		return fact
	}
	for _, tc := range []struct {
		name, kind, element, dimension, id, want string
	}{
		{"terminal unit", terminalSubject.kind, terminalAir, terminalSubject.dimension, "unit", "terminal unit temperature"},
		{"heat generator", generatorSubject.kind, generatorFlow, generatorSubject.dimension, "unit", "heat generator temperature"},
		{"other element of the unit", terminalSubject.kind, "thermal.measurement.coil_temperature", terminalSubject.dimension, "unit", ""},
		{"other element of the generator", generatorSubject.kind, "thermal.measurement.heat_generator_return_temperature", generatorSubject.dimension, "unit", ""},
		{"other dimension", terminalSubject.kind, terminalAir, "thermal.dimension.zone", "unit", ""},
		{"other subject", terminalSubject.kind, terminalAir, terminalSubject.dimension, "neighbour", ""},
		{"generator reading on a unit", terminalSubject.kind, generatorFlow, generatorSubject.dimension, "unit", ""},
		{"unit reading on a generator", generatorSubject.kind, terminalAir, terminalSubject.dimension, "unit", ""},
		{"thermal store", "resource.thermal_store", generatorFlow, generatorSubject.dimension, "unit", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := []graph.LensFact{quantity(tc.element, tc.dimension, tc.id)}
			family, facts := familyFacts(tc.kind, "unit", nil, read, true)
			if family != tc.want || (len(facts) == 1) != (tc.want != "") {
				t.Fatalf("family %q with %d facts, want %q", family, len(facts), tc.want)
			}
		})
	}
	zone, _ := familyFacts("resource.zone", "unit", nil, []graph.LensFact{quantity(generatorFlow, generatorSubject.dimension, "unit")}, true)
	if zone != "heating zone" {
		t.Fatalf("zone family %q", zone)
	}
}

func TestProhibitedReplacementKeepsTerminalUnitEntity(t *testing.T) {
	unit := eebusruntime.LensResult{Family: "terminal unit temperature", ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{{Element: terminalAir, Unit: "unit.kelvin",
			Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: "29515", Exponent: -2},
			Quality: eebusruntime.LensQuality{Assertion: "observed"}}}}
	heatPump := eebusruntime.LensResult{Family: familyHeatPump, ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true}
	for _, tc := range []struct {
		name               string
		first, replacement eebusruntime.LensResult
		kind               string
	}{
		{"heat pump for a sensor", unit, heatPump, "TemperatureSensor"},
		{"sensor for a heat pump", heatPump, unit, "HeatPumpAppliance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := newThermalStage(t)
			stage.binding.Apply(tc.first)
			address := stage.binding.EntityAddress("north")
			entity := publicationEntity(t, stage.device, address)
			prohibited := tc.replacement
			prohibited.Actor = "Unit"
			prohibited.UseCaseText = "The actor Unit forbids device type EnergyManagementSystem"
			if loss := stage.binding.Apply(prohibited); !slices.Equal(loss, []string{"device_type_prohibition", "EnergyManagementSystem"}) {
				t.Fatalf("loss %v", loss)
			}
			if types := stage.binding.EntityTypes(); !slices.Equal(types, []string{"CEM", tc.kind}) || !stage.binding.EntityPresent("north") {
				t.Fatalf("prohibited replacement left entities %v", types)
			}
			if publicationEntity(t, stage.device, address) != entity {
				t.Fatal("prohibited replacement changed the entity")
			}
			if value := servedValue(stage.device); tc.kind == "TemperatureSensor" && !reflect.DeepEqual(value, celsius(22)) {
				t.Fatalf("prohibited replacement left the reading %v", value)
			}
			stage.binding.Apply(tc.replacement)
			if types := stage.binding.EntityTypes(); len(types) != 2 || types[1] == tc.kind || stage.binding.EntityAddress("north") != address {
				t.Fatalf("permitted replacement left entities %v", types)
			}
		})
	}
}

// interruptedRuntime fails the next node lookups.
type interruptedRuntime struct {
	feedRuntime
	failures int
}

func (runtime *interruptedRuntime) OutputNode() (*openedNode, error) {
	if runtime.failures > 0 {
		runtime.failures--
		return nil, errors.New("synthetic lookup failure")
	}
	return runtime.feedRuntime.OutputNode()
}

func TestFailedNodeLookupKeepsTerminalUnitEntity(t *testing.T) {
	unit := eebusruntime.LensResult{Family: "terminal unit temperature", ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true,
		Facts: []eebusruntime.LensFact{{Element: terminalAir, Unit: "unit.kelvin",
			Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: "29515", Exponent: -2},
			Quality: eebusruntime.LensQuality{Assertion: "observed"}}}}
	heatPump := eebusruntime.LensResult{Family: familyHeatPump, ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true}
	unclassified := unit
	unclassified.MissingElements = []string{terminalType}
	for _, tc := range []struct {
		name                     string
		first, replacement, next eebusruntime.LensResult
		kind, want               string
	}{
		{"heat pump for a sensor, repeated", unit, heatPump, heatPump, "TemperatureSensor", "HeatPumpAppliance"},
		{"heat pump for a sensor, taken back", unit, heatPump, unit, "TemperatureSensor", "TemperatureSensor"},
		{"sensor for a heat pump, repeated", heatPump, unit, unit, "HeatPumpAppliance", "TemperatureSensor"},
		{"sensor for a heat pump, taken back", heatPump, unit, heatPump, "HeatPumpAppliance", "HeatPumpAppliance"},
		{"sensor for a heat pump, then unclassified", heatPump, unit, unclassified, "HeatPumpAppliance", "HeatPumpAppliance"},
		{"heat pump for a sensor, then unclassified", unit, heatPump, unclassified, "TemperatureSensor", "TemperatureSensor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4783, feedTokenB)
			runtime := &interruptedRuntime{feedRuntime: feedRuntime{node: node}}
			binding, err := eebusruntime.NewOutputBinding(runtime, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			binding.Apply(tc.first)
			address := binding.EntityAddress("north")
			entity := publicationEntity(t, device, address)
			expect := func(step, kind string, kept bool) {
				t.Helper()
				if types := binding.EntityTypes(); !slices.Equal(types, []string{"CEM", kind}) || binding.EntityAddress("north") != address {
					t.Fatalf("%s: entities %v at %q", step, types, binding.EntityAddress("north"))
				}
				if (publicationEntity(t, device, address) == entity) != kept {
					t.Fatalf("%s: the original entity stays = %t, want %t", step, !kept, kept)
				}
				if value := servedValue(device); kind == "TemperatureSensor" && !reflect.DeepEqual(value, celsius(22)) {
					t.Fatalf("%s: reading %v", step, value)
				}
			}

			runtime.failures = 1
			if loss := binding.Apply(tc.replacement); !slices.Equal(loss, []string{"existing_node"}) || runtime.failures != 0 {
				t.Fatalf("loss %v with %d lookup failures left", loss, runtime.failures)
			}
			expect("failed lookup", tc.kind, true)
			for _, code := range binding.Apply(tc.next) {
				if code == "existing_node" || code == "merged_resources" {
					t.Fatalf("the next result was refused: %s", code)
				}
			}
			expect("next result", tc.want, tc.want == tc.kind)
		})
	}
}

func TestTerminalUnitResultKeepsEntityOfAnotherResource(t *testing.T) {
	observed := func(family, element string) eebusruntime.LensResult {
		result := eebusruntime.LensResult{Family: family, ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true}
		if element != "" {
			result.Facts = []eebusruntime.LensFact{{Element: element, Unit: "unit.kelvin",
				Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: "29515", Exponent: -2},
				Quality: eebusruntime.LensQuality{Assertion: "observed"}}}
		}
		return result
	}
	heatPump := observed(familyHeatPump, "")
	unit := observed("terminal unit temperature", terminalAir)
	outdoor := observed("outdoor temperature", "thermal.measurement.outdoor_air_temperature")
	generator := observed("heat generator temperature", generatorFlow)
	unclassified := unit
	unclassified.MissingElements = []string{terminalType}
	for _, tc := range []struct {
		name            string
		first, conflict eebusruntime.LensResult
		kind            string
	}{
		{"heat pump on an inverter", observed("inverter", ""), heatPump, "Inverter"},
		{"unit reading on an inverter", observed("inverter", ""), unit, "Inverter"},
		{"unclassified unit reading on an inverter", observed("inverter", ""), unclassified, "Inverter"},
		{"heat pump on an outdoor sensor", observed("outdoor temperature", "thermal.measurement.outdoor_air_temperature"), heatPump, "TemperatureSensor"},
		{"heat pump on a heat generator sensor", observed("heat generator temperature", generatorFlow), heatPump, "TemperatureSensor"},
		{"unit reading on an outdoor sensor", outdoor, unit, "TemperatureSensor"},
		{"unclassified unit reading on an outdoor sensor", outdoor, unclassified, "TemperatureSensor"},
		{"unit reading on a heat generator sensor", generator, unit, "TemperatureSensor"},
		{"outdoor reading on a unit sensor", unit, outdoor, "TemperatureSensor"},
		{"heat generator reading on an outdoor sensor", outdoor, generator, "TemperatureSensor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := newThermalStage(t)
			stage.binding.Apply(tc.first)
			address := stage.binding.EntityAddress("north")
			entity := publicationEntity(t, stage.device, address)
			if tc.kind == "TemperatureSensor" {
				description, value := sensorRow(t, stage.device, address)
				defer func() {
					keptDescription, keptValue := sensorRow(t, stage.device, address)
					if !reflect.DeepEqual(keptDescription, description) || !reflect.DeepEqual(keptValue, value) {
						t.Errorf("merge changed the measurement to %+v, %+v", keptDescription, keptValue)
					}
				}()
			}
			if len(tc.conflict.Facts) != 0 {
				tc.conflict.Facts = slices.Clone(tc.conflict.Facts)
				tc.conflict.Facts[0].Value.Coefficient = "30015"
			}
			if loss := stage.binding.Apply(tc.conflict); !slices.Equal(loss, []string{"merged_resources"}) {
				t.Fatalf("loss %v", loss)
			}
			if types := stage.binding.EntityTypes(); !slices.Equal(types, []string{"CEM", tc.kind}) {
				t.Fatalf("merge changed entities %v", types)
			}
			if publicationEntity(t, stage.device, stage.binding.EntityAddress("north")) != entity {
				t.Fatal("merge replaced the entity")
			}
		})
	}
}

func TestWithdrawnSensorKeepsItsAddressForItsSubject(t *testing.T) {
	observed := func(family, element string) eebusruntime.LensResult {
		return eebusruntime.LensResult{Family: family, ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true,
			Facts: []eebusruntime.LensFact{{Element: element, Unit: "unit.kelvin",
				Value:   eebusruntime.LensValue{Kind: "quantity", Coefficient: "29515", Exponent: -2},
				Quality: eebusruntime.LensQuality{Assertion: "observed"}}}}
	}
	outdoor := observed("outdoor temperature", "thermal.measurement.outdoor_air_temperature")
	generator := observed("heat generator temperature", generatorFlow)
	unit := observed("terminal unit temperature", terminalAir)
	unclassified := unit
	unclassified.MissingElements = []string{terminalType}
	heatPump := eebusruntime.LensResult{Family: familyHeatPump, ResourceID: "north", LensAdmitted: true, RuntimeEnabled: true}
	for _, tc := range []struct {
		name            string
		first, conflict eebusruntime.LensResult
	}{
		{"heat pump on an outdoor sensor", outdoor, heatPump},
		{"unit reading on an outdoor sensor", outdoor, unit},
		{"unclassified unit reading on an outdoor sensor", outdoor, unclassified},
		{"heat pump on a heat generator sensor", generator, heatPump},
		{"unit reading on a heat generator sensor", generator, unit},
		{"outdoor reading on a heat generator sensor", generator, outdoor},
		{"outdoor reading on a unit sensor", unit, outdoor},
		{"heat generator reading on a heat pump", heatPump, generator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := newThermalStage(t)
			stage.binding.Apply(tc.first)
			address, types := stage.binding.EntityAddress("north"), stage.binding.EntityTypes()
			if err := stage.binding.Withdraw("north"); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if loss := stage.binding.Apply(tc.conflict); !slices.Equal(loss, []string{"merged_resources"}) {
					t.Fatalf("loss %v", loss)
				}
				if left := stage.binding.EntityTypes(); !slices.Equal(left, []string{"CEM"}) || stage.binding.EntityPresent("north") {
					t.Fatalf("the refused result left entities %v", left)
				}
			}
			stage.binding.Apply(tc.first)
			if again := stage.binding.EntityTypes(); !slices.Equal(again, types) || stage.binding.EntityAddress("north") != address {
				t.Fatalf("the subject returned as %v at %q, want %v at %q", again, stage.binding.EntityAddress("north"), types, address)
			}
			if value := servedValue(stage.device); types[1] == "TemperatureSensor" && !reflect.DeepEqual(value, celsius(22)) {
				t.Fatalf("the subject returned with reading %v", value)
			}
		})
	}
}

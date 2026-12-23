package eebusruntime

import (
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	"github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const outputSelectionTrustedSKI = "1111111111111111111111111111111111111111"

func outputSelectionInverter(id string) LensResult {
	return LensResult{Family: "inverter", ResourceID: id, LensAdmitted: true}
}

func outputSelectionCharger(id string) LensResult {
	return LensResult{Family: "charger", ResourceID: id, LensAdmitted: true}
}

func outputSelectionString(id, parent string) LensResult {
	return LensResult{Family: "pv string", ResourceID: id, ParentResourceID: parent, ContainsCited: true, LensAdmitted: true}
}

func outputSelectionProduction(id string) LensResult {
	result := outputSelectionInverter(id)
	result.UseCase = "Limitation of Power Production"
	result.Elements = []string{"failsafe production active power limit", "failsafe duration minimum"}
	result.Operations = []LensOperation{{Name: operationProductionLimit, Unit: "W", OwnCapability: true}}
	return result
}

func outputSelectionTrusted() []TrustedPartnerV1 {
	return []TrustedPartnerV1{{SKI: outputSelectionTrustedSKI, TrustState: "trusted"}}
}

func outputSelectionIDs(selection outputSelection) []string {
	var ids []string
	for _, result := range selection.Results {
		ids = append(ids, result.ResourceID)
	}
	return ids
}

func TestOutputSelectionEnabledSelectsInverterAndChargerAndDropsHeating(t *testing.T) {
	results := []LensResult{
		outputSelectionInverter("inverter-1"),
		outputSelectionCharger("charger-1"),
		{Family: "heating", ResourceID: "heating-1", LensAdmitted: true},
		{Family: "battery", ResourceID: "battery-1", LensAdmitted: true},
	}
	selection := selectOutputs(true, results, nil, nil)
	if got, want := outputSelectionIDs(selection), []string{"inverter-1", "charger-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selected = %v, want %v", got, want)
	}
	for _, result := range selection.Results {
		if !result.RuntimeEnabled {
			t.Fatalf("selected %s does not carry the enabled runtime", result.ResourceID)
		}
	}
}

func TestOutputSelectionDisabledSelectsNothing(t *testing.T) {
	results := []LensResult{
		outputSelectionProduction("inverter-1"),
		outputSelectionCharger("charger-1"),
		outputSelectionString("string-1", "inverter-1"),
	}
	selection := selectOutputs(false, results, nil, nil)
	if len(selection.Results) != 0 || len(selection.EnergyGuard) != 0 {
		t.Fatalf("disabled selection = %#v, want nothing", selection)
	}
}

func TestOutputSelectionNeedsLensAdmission(t *testing.T) {
	refused := []LensResult{
		{Family: "inverter", ResourceID: "inverter-1"},
		{Family: "charger", ResourceID: "charger-1", LensAdmitted: true, Basis: "estimated"},
		{Family: "charger", ResourceID: "charger 2", LensAdmitted: true},
		{Family: "charger", LensAdmitted: true},
	}
	if selection := selectOutputs(true, refused, nil, nil); len(selection.Results) != 0 {
		t.Fatalf("selected = %v, want none", outputSelectionIDs(selection))
	}
}

func TestOutputSelectionStringFollowsSelectedInverter(t *testing.T) {
	inputDimension := outputSelectionString("string-3", "inverter-1")
	inputDimension.InputDimension = true
	uncited := outputSelectionString("string-4", "inverter-1")
	uncited.ContainsCited = false
	results := []LensResult{
		outputSelectionString("string-1", "inverter-1"),
		outputSelectionString("string-2", "heating-1"),
		inputDimension,
		uncited,
		{Family: "heating", ResourceID: "heating-1", LensAdmitted: true},
		outputSelectionInverter("inverter-1"),
	}
	selection := selectOutputs(true, results, nil, nil)
	if got, want := outputSelectionIDs(selection), []string{"inverter-1", "string-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selected = %v, want %v", got, want)
	}
}

func TestOutputSelectionRepeatedOperationIsConflict(t *testing.T) {
	results := []LensResult{outputSelectionProduction("inverter-1"), outputSelectionProduction("inverter-1")}
	selection := selectOutputs(true, results, nil, nil)
	if len(selection.Results) != 2 {
		t.Fatalf("selected = %v, want both writes", outputSelectionIDs(selection))
	}
	for _, result := range selection.Results {
		if loss := announcementLoss(result); !reflect.DeepEqual(loss, []string{"conflict"}) {
			t.Fatalf("loss = %v, want conflict", loss)
		}
	}
	if len(selection.EnergyGuard) != 0 {
		t.Fatalf("energy guard = %v, want none for a conflict", selection.EnergyGuard)
	}
	distinct := []LensResult{outputSelectionProduction("inverter-1"), outputSelectionProduction("inverter-2")}
	for _, result := range selectOutputs(true, distinct, nil, nil).Results {
		if result.Overlapping {
			t.Fatalf("%s overlaps, want distinct resources to stay apart", result.ResourceID)
		}
	}
}

func TestOutputSelectionConflictNeedsAdmittedWrite(t *testing.T) {
	wrongUnit := outputSelectionProduction("inverter-1")
	wrongUnit.Operations = []LensOperation{{Name: operationProductionLimit, Unit: "A", OwnCapability: true}}
	selection := selectOutputs(true, []LensResult{outputSelectionProduction("inverter-1"), wrongUnit}, nil, nil)
	for _, result := range selection.Results {
		if result.Overlapping {
			t.Fatalf("%s overlaps with a write the admission rejects", result.ResourceID)
		}
	}
	if got, want := selection.EnergyGuard, []string{useCaseProduction}; !reflect.DeepEqual(got, want) {
		t.Fatalf("energy guard = %v, want %v", got, want)
	}
	rejected := outputSelectionCharger("charger-1")
	rejected.Operations = []LensOperation{
		{Name: operationActivePower, Unit: "W", OwnCapability: true},
		{Name: operationAllocatedCurrent, Unit: "W", OwnCapability: true},
	}
	for _, result := range selectOutputs(true, []LensResult{rejected, rejected}, nil, nil).Results {
		if result.Overlapping {
			t.Fatalf("%s overlaps on charger writes the admission rejects", result.ResourceID)
		}
	}
	admitted := outputSelectionCharger("charger-1")
	admitted.Operations = []LensOperation{{Name: operationAllocatedCurrent, Unit: "A", OwnCapability: true}}
	for _, result := range selectOutputs(true, []LensResult{admitted, admitted}, nil, nil).Results {
		if !result.Overlapping {
			t.Fatalf("%s does not overlap on a repeated admitted charger write", result.ResourceID)
		}
	}
}

func TestOutputSelectionLocalEnergyGuardOnlyWithoutTrustedRemote(t *testing.T) {
	production := []LensResult{outputSelectionProduction("inverter-1")}
	want := []string{"Limitation of Power Production"}
	if got := selectOutputs(true, production, nil, nil).EnergyGuard; !reflect.DeepEqual(got, want) {
		t.Fatalf("energy guard without remote = %v, want %v", got, want)
	}
	remote := remoteAnnouncement{SKI: outputSelectionTrustedSKI, Actor: "Energy Guard", UseCase: "Limitation of Power Production"}
	if got := selectOutputs(true, production, outputSelectionTrusted(), []remoteAnnouncement{remote}).EnergyGuard; len(got) != 0 {
		t.Fatalf("energy guard with trusted remote = %v, want none", got)
	}
	otherSKI := remote
	otherSKI.SKI = "2222222222222222222222222222222222222222"
	otherActor := remote
	otherActor.Actor = "Controllable System"
	otherUseCase := remote
	otherUseCase.UseCase = "Limitation of Power Consumption"
	for name, announcement := range map[string]remoteAnnouncement{"ski": otherSKI, "actor": otherActor, "use case": otherUseCase} {
		got := selectOutputs(true, production, outputSelectionTrusted(), []remoteAnnouncement{announcement}).EnergyGuard
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("energy guard with remote differing in %s = %v, want %v", name, got, want)
		}
	}
	revoked := outputSelectionTrusted()
	revoked[0].TrustState = "revoked"
	if got := selectOutputs(true, production, revoked, []remoteAnnouncement{remote}).EnergyGuard; !reflect.DeepEqual(got, want) {
		t.Fatalf("energy guard with untrusted remote = %v, want %v", got, want)
	}
}

func TestOutputSelectionEnergyGuardNeedsMandatoryScenarios(t *testing.T) {
	noLimit := outputSelectionProduction("inverter-1")
	noLimit.Operations = nil
	converted := outputSelectionProduction("inverter-2")
	converted.Operations[0].Converted = true
	noFailsafe := outputSelectionProduction("inverter-3")
	noFailsafe.Elements = []string{"failsafe production active power limit"}
	missing := outputSelectionProduction("inverter-4")
	missing.MissingElements = []string{"failsafe duration minimum"}
	charger := outputSelectionCharger("charger-1")
	charger.UseCase = useCaseConsumption
	charger.Operations = []LensOperation{{Name: operationActivePower, Unit: "W", OwnCapability: true}}
	ampere := outputSelectionCharger("charger-ampere")
	ampere.UseCase = useCaseConsumption
	ampere.Operations = []LensOperation{{Name: operationAllocatedCurrent, Unit: "A", OwnCapability: true}}
	for _, result := range []LensResult{noLimit, converted, noFailsafe, missing, charger, ampere} {
		selection := selectOutputs(true, []LensResult{result}, nil, nil)
		if len(selection.Results) != 1 {
			t.Fatalf("%s not selected", result.ResourceID)
		}
		if len(selection.EnergyGuard) != 0 {
			t.Fatalf("%s energy guard = %v, want none", result.ResourceID, selection.EnergyGuard)
		}
	}
}

func TestOutputSelectionLeavesInputUntouched(t *testing.T) {
	results := []LensResult{outputSelectionProduction("inverter-1"), outputSelectionProduction("inverter-1")}
	selectOutputs(true, results, nil, nil)
	for _, result := range results {
		if result.RuntimeEnabled || result.Overlapping {
			t.Fatalf("input changed: %#v", result)
		}
	}
}

// The selection uses LensResult and the binding helpers, which live in the
// implementation files of the package. The public contract is type-checked
// without the files that import the facade, so the selection must be one of
// them or that check cannot resolve LensResult.
func TestOutputSelectionIsImplementationFile(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "output_selection.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err == nil &&
			path == "github.com/Project-Helianthus/helianthus-eebusreg/internal/eebusfacade" {
			return
		}
	}
	t.Fatal("output_selection.go does not import the facade, so the public contract type-check sees it without LensResult")
}

// A cleared reading keeps its measurement slot when the vehicle is rebuilt under
// a moved EVSE, and a reading that never had a value gets none.
func TestOutputSelectionRebuiltVehicleKeepsClearedMeasurementSlots(t *testing.T) {
	service, err := eebusfacade.NewPreparedOutputService(eebusfacade.RuntimeConfig{
		Interface: "fixture-slots", ListenPort: 4711,
		ListenAddress: netip.MustParseAddrPort("192.0.2.1:4711"),
	}, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Shutdown)
	node, err := eebusfacade.OpenOutputNode(eebusfacade.NewOutputServiceBackend(service))
	if err != nil {
		t.Fatal(err)
	}
	useOutputBindingNode(t, func() (shipNode, error) { return node, nil })
	binding, err := NewOutputBinding(nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meter := LensResult{Family: "meter", ResourceID: "sub", LensAdmitted: true, RuntimeEnabled: true}
	bay := LensResult{Family: "charger", ResourceID: "bay", LensAdmitted: true, RuntimeEnabled: true}
	car := LensResult{Family: "ev", ResourceID: "car", ParentResourceID: "bay", ContainsCited: true, LensAdmitted: true, RuntimeEnabled: true}
	binding.Apply(meter)
	binding.Apply(bay)

	reading := func(element, phase, unit, coefficient string, exponent int32) LensFact {
		return LensFact{Element: element, Phase: phase, Unit: unit,
			Value:   LensValue{Kind: "quantity", Coefficient: coefficient, Exponent: exponent},
			Quality: LensQuality{Assertion: "observed"}}
	}
	held := []LensFact{
		reading("evse.vehicle.state_of_charge", "", "unit.ratio", "5", -1),
		reading("evse.vehicle.travel_range", "", "unit.metre", "27", 4),
		reading("evse.ac.current", "a", "unit.ampere", "7", 0),
		reading("evse.ac.current", "b", "unit.ampere", "8", 0),
		reading("evse.ac.active_power", "b", "unit.watt", "16", 2),
		reading("evse.energy.session", "", "unit.joule", "72", 5),
	}
	cleared := []LensFact{
		{Element: "evse.vehicle.state_of_health"}, {Element: "evse.ac.current", Phase: "c"},
		{Element: "evse.ac.active_power", Phase: "a"},
	}
	for _, fact := range held {
		cleared = append(cleared, LensFact{Element: fact.Element, Phase: fact.Phase})
	}
	car.Facts = append(slices.Clone(held), reading("evse.ac.connected_phases", "", "unit.one", "3", 0))
	binding.Apply(car)
	car.Facts = cleared
	binding.Apply(car)

	type slot struct {
		ID    int             `json:"measurementId"`
		Value json.RawMessage `json:"value"`
	}
	want := []int{1, 9, 14, 15, 19, 21}
	check := func(stage string) (path string) {
		t.Helper()
		var rows struct {
			Values       []slot `json:"measurementData"`
			Descriptions []slot `json:"measurementDescriptionData"`
		}
		for _, entity := range service.LocalDevice().Entities() {
			if entity.EntityType() != "EV" {
				continue
			}
			wire, _ := json.Marshal(entity.Address().Entity)
			path = string(wire)
			feature := entity.FeatureOfTypeAndRole("Measurement", "server")
			if feature == nil {
				t.Fatalf("%s: measurement server is missing", stage)
			}
			for _, data := range []any{feature.DataCopy("measurementListData"), feature.DataCopy("measurementDescriptionListData")} {
				wire, err := json.Marshal(data)
				if err == nil {
					err = json.Unmarshal(wire, &rows)
				}
				if err != nil {
					t.Fatalf("%s: measurement data: %v", stage, err)
				}
			}
		}
		var ids, described []int
		for _, value := range rows.Values {
			ids = append(ids, value.ID)
			if value.Value != nil {
				t.Errorf("%s: slot %d carries a cleared value %s", stage, value.ID, value.Value)
			}
		}
		for _, description := range rows.Descriptions {
			described = append(described, description.ID)
		}
		slices.Sort(ids)
		slices.Sort(described)
		if !slices.Equal(ids, want) || !slices.Equal(described, want) {
			t.Fatalf("%s: slots %v, descriptions %v, want %v", stage, ids, described, want)
		}
		if !node.HasUseCaseSupport(binding.byResource["car"].address, "EV", "evStateOfCharge") {
			t.Fatalf("%s: state of charge is not announced", stage)
		}
		return path
	}
	before := check("cleared")
	for _, parent := range []string{"sub", "", "sub"} {
		bay.ParentResourceID, bay.ContainsCited = parent, parent != ""
		binding.Apply(bay)
		after := check("rebuilt under " + strconv.Quote(parent))
		if after == before {
			t.Fatalf("parent %q did not move the vehicle from %s", parent, before)
		}
		before = after
	}
}

func TestOutputSelectionHeldVehicleSlots(t *testing.T) {
	observed := func(element, phase string) vehicleLeafFact {
		return vehicleLeafFact{Element: element, Phase: phase, Assertion: semreg.AssertionObserved,
			Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{}}}
	}
	bound := func(phase, resource string) vehicleLeafFact {
		fact := observed("bound", phase)
		fact.PhaseResource = resource
		return fact
	}
	inferred := observed("inferred", "")
	inferred.Assertion = semreg.AssertionInferred
	unknown := observed("unknown", "")
	unknown.Assertion = ""
	empty := observed("empty", "")
	empty.Value = semreg.Value{}
	native := observed("native", "")
	native.Key = &semreg.FactKey{}
	facts := holdVehicleSlots([]vehicleLeafFact{
		observed("element", ""), observed("other", ""), observed("phase", "a"), observed("phase", "b"),
		bound("a", "left"), bound("b", "stale"), inferred, unknown, empty, native,
		observed("twice", ""), observed("twice", ""),
	}, map[string]string{"a": "left", "b": "right"})
	slots := func(facts []vehicleLeafFact) []string {
		var names []string
		for _, fact := range facts {
			if fact.Assertion == vehicleSlotHeld {
				names = append(names, fact.Element+"/"+fact.Phase)
			}
		}
		slices.Sort(names)
		return names
	}
	want := []string{"bound/a", "element/", "inferred/", "other/", "phase/a", "phase/b"}
	if got := slots(facts); !slices.Equal(got, want) {
		t.Fatalf("held slots %v, want %v", got, want)
	}
	if got := slots(holdVehicleSlots(facts, map[string]string{"a": "left"})); !slices.Equal(got, want) {
		t.Fatalf("held slots recorded again %v, want %v", got, want)
	}

	cleared := []vehicleLeafFact{{Element: "element"}, {Element: "phase", Phase: "a"}}
	for _, partial := range []bool{false, true} {
		for _, sameConnector := range []bool{false, true} {
			previous := holdVehicleSlots([]vehicleLeafFact{observed("element", ""), observed("phase", "a"),
				observed("evse.ac.current", "a")}, nil)
			retained := retainVehicleFacts(previous, slices.Clone(cleared), partial, sameConnector)
			kept := []string{"element/", "evse.ac.current/a", "phase/a"}
			if got := slots(retained); !slices.Equal(got, kept) {
				t.Fatalf("partial %v, same connector %v: held slots %v, want %v", partial, sameConnector, got, kept)
			}
		}
	}
}

func TestLensFactValueKeepsOnlyAnEmptySetEmpty(t *testing.T) {
	const element = "pv.status.failure_states"
	symbol := semreg.Symbol{Namespace: element, Token: "failure_4", Known: true}
	for _, tc := range []struct {
		name          string
		symbols       []string
		want          []semreg.Symbol
		element, kind string
	}{
		{"no set", nil, nil, element, string(semreg.ValueSymbols)},
		{"empty set", []string{}, []semreg.Symbol{}, element, string(semreg.ValueSymbols)},
		{"token", []string{"failure_4"}, []semreg.Symbol{symbol}, element, string(semreg.ValueSymbols)},
		{"qualified token", []string{element + ".failure_4"}, []semreg.Symbol{symbol}, element, string(semreg.ValueSymbols)},
		{"empty token only", []string{""}, nil, element, string(semreg.ValueSymbols)},
		{"empty set of another kind", []string{}, nil, element, string(semreg.ValueText)},
		{"token of another element", []string{"failure_4"}, []semreg.Symbol{{Namespace: "pv.status.functional_states", Token: "failure_4", Known: true}},
			"pv.status.functional_states", string(semreg.ValueSymbols)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lensFactValue(LensFact{Element: tc.element, Value: LensValue{Kind: tc.kind, Symbols: tc.symbols}}).Symbols
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("symbols %#v, want %#v", got, tc.want)
			}
		})
	}
}

// replacedOwnerFeed names another setting owner for the same operations.
type replacedOwnerFeed struct{ deadlineOwnerFeed }

func (f replacedOwnerFeed) PowerLimitOwnerFor(resource string, use operations.UseCase) (context.Context, string, powerLimitOwnerWrite) {
	ctx, key, write := f.deadlineOwnerFeed.PowerLimitOwnerFor(resource, use)
	return ctx, key + ":replaced", write
}

func TestOutputBindingPowerLimitManagerLimitOutlivesTheSettingOwner(t *testing.T) {
	replacements := map[string]func(*testing.T, *DevicePowerLimitFixture, limitDirection){
		"owner changed": func(_ *testing.T, fixture *DevicePowerLimitFixture, _ limitDirection) {
			fixture.Binding.RetainSession(replacedOwnerFeed{deadlineOwnerFeed{fixture.feed}}, nil)
		},
		"capability unavailable": func(_ *testing.T, fixture *DevicePowerLimitFixture, direction limitDirection) {
			capture := fixture.feed.captures[direction.resource]
			delete(fixture.feed.captures, direction.resource)
			result := LensResult{Family: "charger", ResourceID: direction.resource, LensAdmitted: true, RuntimeEnabled: true}
			if direction.resource == deviceInverterResource {
				result.Family = "inverter"
			}
			fixture.Binding.Apply(result)
			fixture.feed.captures[direction.resource] = capture
		},
		"entity withdrawn": func(t *testing.T, fixture *DevicePowerLimitFixture, direction limitDirection) {
			if err := fixture.Binding.Withdraw(direction.resource); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, replace := range replacements {
		for _, direction := range limitDirections {
			// The node does not serve a withdrawn production limit again on
			// the same entity, so that case has no handler to observe.
			if name == "capability unavailable" && direction.resource == deviceInverterResource {
				continue
			}
			t.Run(name+"/"+direction.name, func(t *testing.T) {
				fixture := NewDevicePowerLimitFixture(t, t.TempDir())
				before := direction.apply(t, fixture, direction.nominalFact, "9000")
				direction.writeLimit(t, fixture, before, true)
				replace(t, fixture, direction)
				limit := direction.apply(t, fixture, direction.nominalFact, "9000")
				if limit.powerLimitMachine == before.powerLimitMachine {
					t.Fatal("the machine was not replaced")
				}
				direction.assertFailsafeSent(t, fixture, limit, 9000)
				reconcileTimerTest(limit, time.Now().Add(121*time.Second))
				expiryReceive(t, fixture.port.callBound)
			})
		}
	}
	// The manager's limit is still owned where nothing is written on open.
	t.Run("release without a write on open", func(t *testing.T) {
		fixture := NewDevicePowerLimitFixture(t, t.TempDir())
		fixture.ApplyCharger(t, true, configuredSixteen)
		direction := limitDirections[1]
		before := fixture.limit(t, direction.resource)
		direction.writeLimit(t, fixture, before, true)
		fixture.Binding.RetainSession(replacedOwnerFeed{deadlineOwnerFeed{fixture.feed}}, nil)
		fixture.ApplyCharger(t, true, configuredSixteen)
		limit := fixture.limit(t, direction.resource)
		fixture.assertNothingSent(t, direction.resource)
		reconcileTimerTest(limit, time.Now().Add(121*time.Second))
		expiryReceive(t, fixture.port.callBound)
	})
}

// The setting owner is replaced, or the entity withdrawn, while the first
// manager limit is still being written.
func TestOutputBindingPowerLimitManagerLimitInFlightReachesTheReplacement(t *testing.T) {
	replacements := map[string]func(*testing.T, *DevicePowerLimitFixture, limitDirection){
		"owner changed": func(_ *testing.T, fixture *DevicePowerLimitFixture, _ limitDirection) {
			fixture.Binding.RetainSession(replacedOwnerFeed{deadlineOwnerFeed{fixture.feed}}, nil)
		},
		"entity withdrawn": func(t *testing.T, fixture *DevicePowerLimitFixture, direction limitDirection) {
			if err := fixture.Binding.Withdraw(direction.resource); err != nil {
				t.Error(err)
			}
		},
	}
	for name, replace := range replacements {
		for _, direction := range limitDirections {
			t.Run(name+"/"+direction.name, func(t *testing.T) {
				fixture := NewDevicePowerLimitFixture(t, t.TempDir())
				before := direction.apply(t, fixture, direction.nominalFact, "9000")
				fixture.port.status = operations.RouteResultProtocolAck
				// The handler holds its machine until the outcome is received.
				fixture.port.outcomes = make(chan operations.Outcome)
				event := eebusfacade.PowerLimitEvent{Address: before.address, Kind: before.kind, Signal: eebusfacade.PowerLimitSignalHeartbeat}
				before.handle(event)
				event.Signal, event.Active, event.ActivePresent = eebusfacade.PowerLimitSignalLimit, true, true
				event.WriteApprovalDeadline = time.Now().Add(10 * time.Second)
				event.Watts = 6000
				if before.kind == eebusfacade.PowerLimitKindProduction {
					event.Watts = -event.Watts
				}
				answered := make(chan eebusfacade.PowerLimitAnswer, 1)
				go func() { answered <- before.handle(event) }()
				expiryReceive(t, fixture.port.calls)

				replaced := make(chan struct{})
				var limit *boundPowerLimit
				go func() {
					defer close(replaced)
					replace(t, fixture, direction)
					limit = direction.apply(t, fixture, direction.nominalFact, "9000")
				}()
				// Let the replacement get as far as it can before the limit ends.
				select {
				case <-replaced:
				case <-time.After(500 * time.Millisecond):
				}
				expiryReceive(t, fixture.port.outcomes)
				if answer := <-answered; !answer.Approve {
					t.Fatalf("manager limit refused: %+v", answer)
				}
				<-replaced
				if limit == nil || limit.powerLimitMachine == before.powerLimitMachine {
					t.Fatal("the machine was not replaced")
				}
				direction.assertFailsafeSent(t, fixture, limit, 9000)
				reconcileTimerTest(limit, time.Now().Add(121*time.Second))
				expiryReceive(t, fixture.port.callBound)
			})
		}
	}
}

// ownsObligation reads what a later cut reads before it writes the obligation in
// force again: whether the device holds a limit of the output for it.
func ownsObligation(limit *boundPowerLimit) bool {
	limit.mu.Lock()
	defer limit.mu.Unlock()
	return limit.owned
}

// A limit of the output that stays on the device while a nominal maximum is not
// written is released as before, and is not owned for that maximum.
func TestOutputBindingPowerLimitUnsentNominalIsNotOwned(t *testing.T) {
	for _, direction := range limitDirections {
		for _, refused := range []bool{false, true} {
			name := direction.name + "/changed source"
			if refused {
				name = direction.name + "/lost heartbeat"
			}
			t.Run(name, func(t *testing.T) {
				fixture := NewDevicePowerLimitFixture(t, t.TempDir())
				fixture.Binding.RetainSession(deadlineOwnerFeed{fixture.feed}, []OutputPowerLimitFallback{{
					Resource: semreg.ResourceID(direction.resource), Direction: PowerLimitDirection(direction.name),
					Power: semreg.Quantity{Number: routerDecimal("7000"), Unit: "unit.watt"},
				}})
				limit := direction.apply(t, fixture, "", "")
				direction.assertFailsafeSent(t, fixture, limit, 7000)
				if !ownsObligation(limit) {
					t.Fatal("the written failsafe limit is not owned")
				}
				if refused {
					// The obligation is not in force while the manager is heard,
					// so the maximum first stands when the heartbeat is lost.
					direction.refuseLimit(t, fixture, limit)
					limit = direction.apply(t, fixture, direction.nominalFact, "9000")
					loseHeartbeat(t, limit)
				} else {
					limit = direction.apply(t, fixture, direction.nominalFact, "9000")
				}
				fixture.assertNothingSent(t, direction.resource)
				if ownsObligation(limit) {
					t.Fatal("the unsent nominal maximum is owned")
				}
				reconcileTimerTest(limit, time.Now().Add(3*time.Hour))
				expiryReceive(t, fixture.port.callBound)
			})
		}
	}
	// The manager's limit taken over by a replaced setting owner is not owned for
	// the configured power, which is not written on open.
	t.Run("replaced setting owner", func(t *testing.T) {
		fixture := NewDevicePowerLimitFixture(t, t.TempDir())
		fixture.ApplyCharger(t, true, configuredSixteen)
		direction := limitDirections[1]
		before := fixture.limit(t, direction.resource)
		direction.writeLimit(t, fixture, before, true)
		fixture.Binding.RetainSession(replacedOwnerFeed{deadlineOwnerFeed{fixture.feed}}, nil)
		fixture.ApplyCharger(t, true, configuredSixteen)
		limit := fixture.limit(t, direction.resource)
		fixture.assertNothingSent(t, direction.resource)
		if ownsObligation(limit) {
			t.Fatal("the unsent configured power is owned")
		}
		reconcileTimerTest(limit, time.Now().Add(3*time.Hour))
		expiryReceive(t, fixture.port.callBound)
	})
}

// The source becomes a nominal maximum while the failsafe write of the earlier
// source is still with the setting owner.
func TestPowerLimitOwnerNominalReplacesASourceInFlight(t *testing.T) {
	for name, nominal := range map[string]int64{"another value": 9000, "the same value": 815} {
		for _, inFlight := range []bool{false, true} {
			stage := name + "/after the write"
			if inFlight {
				stage = name + "/during the write"
			}
			t.Run(stage, func(t *testing.T) {
				start := time.Unix(1000, 0)
				declared := int64(815)
				var follow func(operations.Source) bool
				service, err := operations.Open(t.TempDir(), "resource:fixture", operations.UseCaseProduction, operations.Source{
					Declared: &declared, Follow: func(f func(operations.Source) bool) { follow = f },
				}, start)
				if err != nil {
					t.Fatal(err)
				}
				var limit *boundPowerLimit
				replace := func() {
					limit.mu.Lock()
					limit.follow = follow
					limit.mu.Unlock()
					limit.refresh(operations.Source{Nominal: &nominal}, limit.kind, true)
				}
				var sent []operations.LimitWrite
				limit = timerTestBinding(t, service, func(ctx context.Context, write operations.LimitWrite) (operations.Outcome, error) {
					sent = append(sent, write)
					if inFlight && write.Active {
						replace()
						if ctx.Err() == nil {
							t.Error("the write of the earlier source was not interrupted")
						}
					}
					return operations.Outcome{Reply: operations.ReplyACK}, nil
				})
				limit.queueFailsafe(service.Obligation(), limit.kind)
				reconcileTimerTest(limit, start)
				if !inFlight {
					replace()
				}
				if ownsObligation(limit) || limit.pending != nil || len(sent) != 1 {
					t.Fatalf("owned %t, pending %+v, sent %+v", ownsObligation(limit), limit.pending, sent)
				}
				reconcileTimerTest(limit, start.Add(120*time.Second))
				if len(sent) != 2 || sent[1].Active {
					t.Fatalf("the earlier limit was not released: %+v", sent)
				}
			})
		}
	}
}

// scriptedPort answers each owner call from its script and ACKs every later one.
// It does not return on cancellation, so a call stays with the owner until its
// result is given.
type scriptedPort struct {
	semdriver.ScopedOperations
	mu      sync.Mutex
	script  []chan semdriver.OperationResult
	calls   []semdriver.OperationRequest
	entered chan struct{}
}

func (p *scriptedPort) InvokeCallBound(_ context.Context, request semdriver.OperationRequest) (semdriver.OperationResult, error) {
	p.mu.Lock()
	index := len(p.calls)
	p.calls = append(p.calls, request)
	p.mu.Unlock()
	p.entered <- struct{}{}
	if index < len(p.script) {
		return <-p.script[index], nil
	}
	return ownerResult(operations.RouteResultProtocolAck, operation.DeliverySent), nil
}

func (p *scriptedPort) sent() []semdriver.OperationRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

func ownerResult(status operations.RouteResult, delivery operation.DeliveryState) semdriver.OperationResult {
	return semdriver.OperationResult{Status: semdriver.OperationStatus(status), Delivery: delivery}
}

// scriptedOwnerFeed sends the output's own writes to a scripted port. Its relay
// is not the one of the manager's writes, which therefore do not wait for them.
type scriptedOwnerFeed struct {
	deadlineOwnerFeed
	owner *scriptedPort
	calls *operations.Relay
}

func (f scriptedOwnerFeed) PowerLimitOwnerFor(resource string, use operations.UseCase) (context.Context, string, powerLimitOwnerWrite) {
	capture := f.captures[resource]
	key, ok := capture.PowerLimitOwnerKey(resource, use)
	if !ok {
		return nil, "", nil
	}
	return f.ctx, key, func(ctx context.Context, write operations.LimitWrite) (operations.Outcome, error) {
		return f.calls.CallBoundLimit(ctx, f.owner, capture, resource, use, write)
	}
}

// newScriptedFixture has an operator's fallback of 7000 W and one scripted
// result channel for each of the first scripted owner calls.
func newScriptedFixture(t *testing.T, direction limitDirection, scripted int) (*DevicePowerLimitFixture, *scriptedPort) {
	t.Helper()
	fixture := NewDevicePowerLimitFixture(t, t.TempDir())
	owner := &scriptedPort{entered: make(chan struct{}, 16)}
	for range scripted {
		owner.script = append(owner.script, make(chan semdriver.OperationResult, 1))
	}
	fixture.Binding.RetainSession(scriptedOwnerFeed{deadlineOwnerFeed{fixture.feed}, owner, operations.NewRelay()},
		[]OutputPowerLimitFallback{{
			Resource: semreg.ResourceID(direction.resource), Direction: PowerLimitDirection(direction.name),
			Power: semreg.Quantity{Number: routerDecimal("7000"), Unit: "unit.watt"},
		}})
	return fixture, owner
}

// settle sends what is ready and waits until the owner holds no call.
func settle(t *testing.T, limit *boundPowerLimit) {
	t.Helper()
	for until := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		reconcileTimerTest(limit, time.Now())
		limit.mu.Lock()
		settled := limit.inFlight == nil && !limit.readyLocked()
		limit.mu.Unlock()
		if settled {
			return
		}
		if time.Now().After(until) {
			t.Fatal("the owner call did not settle")
		}
	}
}

func activeWrites(requests []semdriver.OperationRequest) []semdriver.OperationRequest {
	return slices.DeleteFunc(slices.Clone(requests), isRelease)
}

// A nominal maximum that replaces the operator's value ends every write of that
// value, whatever has happened to it, until a manager has written a limit.
func TestOutputBindingPowerLimitNominalEndsTheEarlierWrite(t *testing.T) {
	stages := []struct {
		name     string
		inFlight bool
		result   semdriver.OperationResult
		mayHold  bool
	}{
		{"not sent", false, ownerResult(operations.RouteResultRefused, operation.DeliveryNotSent), false},
		{"in flight, then not sent", true, ownerResult(operations.RouteResultRefused, operation.DeliveryNotSent), false},
		{"in flight, then sent with unknown result", true, ownerResult(operations.RouteResultUnknown, operation.DeliverySent), true},
		{"in flight, then ACK", true, ownerResult(operations.RouteResultProtocolAck, operation.DeliverySent), true},
		{"ACK", false, ownerResult(operations.RouteResultProtocolAck, operation.DeliverySent), true},
	}
	for _, direction := range limitDirections {
		for _, stage := range stages {
			for _, manager := range []string{"none", "refused", "written and deactivated"} {
				t.Run(direction.name+"/"+stage.name+"/manager "+manager, func(t *testing.T) {
					fixture, owner := newScriptedFixture(t, direction, 1)
					if !stage.inFlight {
						owner.script[0] <- stage.result
					}
					limit := direction.apply(t, fixture, "", "")
					expiryReceive(t, owner.entered)
					if !stage.inFlight {
						settle(t, limit)
					}
					switch manager {
					case "refused":
						direction.refuseLimit(t, fixture, limit)
					case "written and deactivated":
						direction.writeLimit(t, fixture, limit, true)
						direction.writeLimit(t, fixture, limit, false)
					}
					before := len(owner.sent())
					limit = direction.apply(t, fixture, direction.nominalFact, "9000")
					if stage.inFlight {
						owner.script[0] <- stage.result
					}
					settle(t, limit)
					limit = direction.apply(t, fixture, direction.nominalFact, "9000")
					settle(t, limit)
					managed := manager == "written and deactivated"
					if active := activeWrites(owner.sent()[before:]); len(active) != 0 {
						t.Fatalf("written on the change: %+v", active)
					}
					if ownsObligation(limit) {
						t.Fatal("the unsent nominal maximum is owned")
					}

					// The heartbeat is lost, and later the release is due.
					reconcileTimerTest(limit, time.Now().Add(121*time.Second))
					settle(t, limit)
					active := activeWrites(owner.sent()[before:])
					if !managed {
						if len(active) != 0 {
							t.Fatalf("written without a manager: %+v", active)
						}
						if ownsObligation(limit) {
							t.Fatal("the unsent nominal maximum is owned")
						}
					} else {
						if len(active) != 1 {
							t.Fatalf("active writes %+v, want the nominal maximum once", active)
						}
						sent := active[0].Arguments[0].Value.Quantity.Number
						if direction.resource == deviceInverterResource && sent != routerDecimal("9000") && sent != (semreg.Decimal{Coefficient: "9", Exponent10: 3}) {
							t.Fatalf("sent %+v, want 9000 W", sent)
						}
						if sent == owner.sent()[0].Arguments[0].Value.Quantity.Number {
							t.Fatalf("sent the earlier value again: %+v", sent)
						}
					}
					reconcileTimerTest(limit, time.Now().Add(3*time.Hour))
					settle(t, limit)
					releases := len(owner.sent()) - len(activeWrites(owner.sent()))
					if (stage.mayHold || managed) && releases == 0 {
						t.Fatal("what the device may hold was not released")
					}
				})
			}
		}
	}
}

// A release that did not reach the device is still sent after the source has
// become a nominal maximum.
func TestOutputBindingPowerLimitNominalKeepsAnUndeliveredRelease(t *testing.T) {
	for _, direction := range limitDirections {
		t.Run(direction.name, func(t *testing.T) {
			fixture, owner := newScriptedFixture(t, direction, 2)
			owner.script[0] <- ownerResult(operations.RouteResultProtocolAck, operation.DeliverySent)
			owner.script[1] <- ownerResult(operations.RouteResultRefused, operation.DeliveryNotSent)
			limit := direction.apply(t, fixture, "", "")
			expiryReceive(t, owner.entered)
			settle(t, limit)
			reconcileTimerTest(limit, time.Now().Add(121*time.Second))
			settle(t, limit)
			before := owner.sent()
			if len(before) != 2 || !isRelease(before[1]) {
				t.Fatalf("no release was tried: %+v", before)
			}
			limit = direction.apply(t, fixture, direction.nominalFact, "9000")
			settle(t, limit)
			after := owner.sent()[len(before):]
			if len(after) != 1 || !isRelease(after[0]) {
				t.Fatalf("sent %+v after the change, want the release", after)
			}
		})
	}
}

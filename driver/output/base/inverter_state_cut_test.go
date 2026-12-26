package base

import (
	"context"
	"reflect"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
	"github.com/Project-Helianthus/helianthus-spine-go/spine"
)

func TestInverterStateSetsReachTheAppliedOutput(t *testing.T) {
	for _, tc := range []struct {
		element, foreign string
		category         model.StateInformationCategoryType
		token            string
		entries          int
	}{
		{"pv.status.failure_states", "pv.status.functional_states", "failure", "failure_4", 18},
		{"pv.status.functional_states", "pv.status.failure_states", "functionality", "functional_10", 13},
	} {
		t.Run(tc.element, func(t *testing.T) {
			node, device := openFeedNodeAndDevice(t, 4711, feedTokenA)
			binding := newFeedBinding(t, t.TempDir(), node)
			output := New(binding, true, nil)
			session := newOutputSession(nil)
			apply := func(name, namespace string, tokens []string, known, active int) {
				t.Helper()
				symbols := []semreg.Symbol{}
				for _, token := range tokens {
					symbols = append(symbols, semreg.Symbol{Namespace: semreg.DefinitionID(namespace), Token: token, Known: true})
				}
				fact := powerFact("inverter", "", "1", "1.0.0")
				fact.Definition.ID = semreg.DefinitionID(tc.element)
				fact.Key.FactID = fact.Definition.ID
				fact.Key.Dimensions = []semreg.Dimension{{ID: "pv.dimension.inverter", Value: textValue("inverter")}}
				fact.Candidates[0].Value = &semreg.Value{Kind: semreg.ValueSymbols, Symbols: symbols}
				ref := cutRef(name, graph.CutComplete)
				page := graph.LensResult{Cut: ref,
					Resources: []graph.LensResource{lensResource("inverter", "resource.inverter", "asset-inverter")},
					Facts:     []graph.LensFact{fact}}
				script := newFeedScript(ref)
				script.setLens(ref, lensHierarchy, page)
				script.setLens(ref, lensComposition, page)
				if err := output.applyCut(context.Background(), script, semdriver.SemanticCut{Ref: ref}, session, false); err != nil {
					t.Fatal(err)
				}
				entity := publicationEntity(t, device, binding.EntityAddress("inverter"))
				server := entity.FeatureOfTypeAndRole(model.FeatureTypeTypeStateInformation, model.RoleTypeServer)
				data, err := spine.LocalFeatureDataCopyOfType[*model.StateInformationListDataType](server, model.FunctionTypeStateInformationListData)
				if err != nil {
					t.Fatal(err)
				}
				var entries, gotKnown, gotActive int
				for _, row := range data.StateInformationData {
					if row.Category == nil || *row.Category != tc.category {
						continue
					}
					entries++
					if row.IsActive != nil {
						gotKnown++
						if *row.IsActive {
							gotActive++
						}
					}
				}
				if entries != tc.entries || gotKnown != known || gotActive != active {
					t.Fatalf("%s: %d entries, %d with isActive, %d active; want %d, %d, %d",
						name, entries, gotKnown, gotActive, tc.entries, known, active)
				}
			}
			apply("one state", tc.element, []string{tc.token}, tc.entries, 1)
			apply("empty set", tc.element, nil, tc.entries, 0)
			apply("another namespace", tc.foreign, []string{tc.token}, 0, 0)
			apply("state again", tc.element, []string{tc.token}, tc.entries, 1)
			apply("empty again", tc.element, nil, tc.entries, 0)
		})
	}
}

func TestLensValueKeepsOnlyAnEmptySourceSetEmpty(t *testing.T) {
	const element = "pv.status.failure_states"
	own := semreg.Symbol{Namespace: element, Token: "failure_4", Known: true}
	foreign := semreg.Symbol{Namespace: "pv.status.functional_states", Token: "failure_4", Known: true}
	unrecognized := semreg.Symbol{Namespace: element, Token: "failure_4"}
	for _, tc := range []struct {
		name    string
		symbols []semreg.Symbol
		want    []string
	}{
		{"no set", nil, nil},
		{"empty set", []semreg.Symbol{}, []string{}},
		{"own namespace", []semreg.Symbol{own}, []string{"failure_4"}},
		{"another namespace", []semreg.Symbol{foreign}, nil},
		{"unknown symbol", []semreg.Symbol{unrecognized}, nil},
		{"another namespace beside an own symbol", []semreg.Symbol{foreign, own}, []string{"failure_4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lensValue(element, semreg.Value{Kind: semreg.ValueSymbols, Symbols: tc.symbols}).Symbols
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("symbols %#v, want %#v", got, tc.want)
			}
		})
	}
}

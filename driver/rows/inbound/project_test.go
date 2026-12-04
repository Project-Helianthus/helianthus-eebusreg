package inbound

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

func pointer[T any](value T) *T { return &value }

func expectQuantity(t *testing.T, in Observation, resource, element, unit semreg.DefinitionID, coefficient string, exponent int32) {
	t.Helper()
	in.Paired = true
	result := Project(in)
	want := semreg.Quantity{Unit: unit, Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}}
	if len(result.Facts) != 1 || result.Facts[0].Element != element || result.Facts[0].Resource != resource ||
		result.Facts[0].Value.Quantity == nil || *result.Facts[0].Value.Quantity != want {
		t.Fatalf("%s scenario %d %s: got %+v, want %s %s %+v", in.UseCase, in.Scenario, in.Name, result, resource, element, want)
	}
	if err := result.Facts[0].Value.Validate(); err != nil {
		t.Fatal(err)
	}
}

func expectSymbol(t *testing.T, result ReadResult, element semreg.DefinitionID, token string) {
	t.Helper()
	for _, fact := range result.Facts {
		if fact.Element == element && fact.Value.Symbol != nil && fact.Value.Symbol.Namespace == element &&
			fact.Value.Symbol.Known && fact.Value.Symbol.Token == token {
			return
		}
	}
	t.Fatalf("missing %s.%s in %+v", element, token, result)
}

func numeric(useCase model.UseCaseNameType, scenario uint, name, unit, coefficient string) Observation {
	return Observation{UseCase: useCase, Scenario: scenario, Name: name, Unit: unit, Number: &semreg.Decimal{Coefficient: coefficient}, Paired: true}
}

func TestProjectCarriesSourcePathAndPriority(t *testing.T) {
	in := Observation{
		UseCase:  model.UseCaseNameTypeEVSECommissioningAndConfiguration,
		Scenario: 2, Name: "operatingState", Text: pointer("normalOperation"), Paired: true,
		Source: "ski/synthetic-peer/entity/1/feature/2", Priority: 20,
	}
	for _, priority := range []int32{20, 10} {
		in.Priority = priority
		in.Stale = priority == 20
		got := Project(in)
		if len(got.Facts) != 2 {
			t.Fatalf("operating state facts = %d, want 2", len(got.Facts))
		}
		for _, fact := range got.Facts {
			if fact.SourcePath != in.Source || fact.Priority != priority {
				t.Fatalf("source = %q at priority %d for %s", fact.SourcePath, fact.Priority, fact.Element)
			}
			if in.Stale && fact.Freshness != semreg.FreshnessStale {
				t.Fatalf("stale source produced %s fact", fact.Freshness)
			}
		}
		in.Source = "ski/synthetic-peer/entity/1/feature/3"
	}
}

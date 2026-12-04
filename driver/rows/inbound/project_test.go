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

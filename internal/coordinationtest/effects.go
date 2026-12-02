// Package coordinationtest checks offline native vehicle requests against the
// owning semantic pack.
package coordinationtest

import (
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

// ValidateVehicleEffects derives the checked effects for the fixture vehicle.
func ValidateVehicleEffects(operation semreg.DefinitionRef, arguments []semreg.TypedField) error {
	_, _, err := evse.CoordinationEffects(operation, "vehicle", arguments)
	return err
}

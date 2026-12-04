package eebusfacade

import (
	"github.com/Project-Helianthus/helianthus-eebusreg/driver/output/operations"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

// RoomSetpoint carries one qualified setpoint record through the retained output cut.
type RoomSetpoint struct {
	Selector semreg.Value
	Value    semreg.Value
	Minimum  semreg.Value
	Maximum  semreg.Value
	Step     semreg.Value
	Modes    []string
	Owner    semdriver.SourceRef
	Route    operation.Route
}

// RoomSetpointCohort contains the qualified records for one HVAC function.
type RoomSetpointCohort struct {
	Function  string
	Records   []RoomSetpoint
	Supported []string
	Attempted bool
}

// RoomScalarSetpoint carries the qualified scalar observation and its scoped write route.
type RoomScalarSetpoint struct {
	Value semreg.Value
	Owner semdriver.SourceRef
	Route operation.Route
}

// RoomSetpointCut carries the room's independently qualified functions and current write route.
type RoomSetpointCut struct {
	Cohorts         []RoomSetpointCohort
	Scalar          *RoomScalarSetpoint
	ScalarAttempted bool
	Write           func(semreg.DefinitionRef, []semreg.TypedField, operations.Budget, string, string) (operations.Outcome, error)
}

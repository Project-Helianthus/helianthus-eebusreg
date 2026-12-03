package eebusfacade

import semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

// RoomHeatingSetpoint carries one qualified setpoint record through the retained output cut.
type RoomHeatingSetpoint struct {
	Selector semreg.Value
	Value    semreg.Value
	Minimum  semreg.Value
	Maximum  semreg.Value
	Step     semreg.Value
	Modes    []string
}

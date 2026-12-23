package inbound

import (
	"math/big"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
	"github.com/Project-Helianthus/helianthus-spine-go/model"
)

// Observation holds the native sample and its pairing and freshness context.
type Observation struct {
	UseCase         model.UseCaseNameType
	Scenario        uint
	Entity          model.EntityTypeType
	Name            string
	Phase           model.ElectricalConnectionPhaseNameType
	Unit            string
	Number          *semreg.Decimal
	Text            *string
	Boolean         *bool
	Direction       model.EnergyDirectionType
	Paired          bool
	ConnectionState string
	Unavailable     bool
	Stale           bool
	Source          string // Native path containing remote SKI, entity and feature addresses.
	Priority        int32  // Rank assigned to the source by the publisher.
}

// ReadResult preserves the native sample alongside its mapped facts and lifecycle signal.
type ReadResult struct {
	Native          Observation
	Facts           []Fact
	EndSession      bool
	ChargingReduced bool // The EV reported charging paused.
}

// Fact carries a mapped value on the row's resource kind, including its source freshness.
type Fact struct {
	Element    semreg.DefinitionID
	Resource   semreg.DefinitionID
	Value      semreg.Value
	Freshness  semreg.Freshness
	Phases     []model.ElectricalConnectionPhaseNameType
	SourcePath string
	Priority   int32
}

type readRow struct {
	scenario   uint
	name       string
	entity     model.EntityTypeType
	nativeUnit string
	resource   semreg.DefinitionID
	read       roweval.ReadRow
	direction  bool
	sign       int8
}

var inboundReads = map[model.UseCaseNameType][]readRow{
	model.UseCaseNameTypeMonitoringOfGridConnectionPoint:           mgcpRows,
	model.UseCaseNameTypeMonitoringOfPowerConsumption:              mpcRows,
	model.UseCaseNameTypeEVSECommissioningAndConfiguration:         evseccRows,
	model.UseCaseNameTypeEVCommissioningAndConfiguration:           evccRows,
	model.UseCaseNameTypeMeasurementOfElectricityDuringEVCharging:  evcemRows,
	model.UseCaseNameTypeEVStateOfCharge:                           evsocRows,
	model.UseCaseNameTypeVisualizationOfAggregatedBatteryData:      vabdRows,
	model.UseCaseNameTypeVisualizationOfAggregatedPhotovoltaicData: vapdRows,
	model.UseCaseNameTypeMonitoringOfBattery:                       mobSOCRows,
}

func quantityRow(scenario uint, name, native string, resource, element, unit semreg.DefinitionID) readRow {
	row := readRow{scenario: scenario, name: name, nativeUnit: native, resource: resource}
	row.read.Fact.ID = element
	row.read.Unit = unit
	switch native {
	case "Wh":
		row.read.ToRegistry.Numeric = &roweval.Affine{Num: 3600, Den: 1}
	case "%":
		row.read.ToRegistry.Numeric = &roweval.Affine{Num: 1, Den: 100}
	}
	return row
}

func directional(row readRow, production bool) readRow {
	row.direction = true
	if production {
		row.read.ToRegistry.Numeric.Num = -3600
	}
	return row
}

func consumedPower(row readRow) readRow {
	row.sign = 1
	return row
}

func generatedPower(row readRow) readRow {
	row.sign = -1
	return row
}

func symbolRow(scenario uint, name string, resource, element semreg.DefinitionID, symbols map[string]string) readRow {
	return readRow{scenario: scenario, name: name, resource: resource, read: roweval.ReadRow{
		Fact: semreg.DefinitionRef{ID: element}, ToRegistry: roweval.Convert{Symbols: symbols},
	}}
}

// Project maps a paired native sample, or returns only the connection state before pairing.
func Project(in Observation) ReadResult {
	if !in.Paired {
		return ReadResult{Native: Observation{ConnectionState: in.ConnectionState}}
	}
	out := ReadResult{Native: in}
	if in.Unavailable || (in.UseCase == model.UseCaseNameTypeMonitoringOfPowerConsumption && in.Entity == "") {
		return out
	}
	rows := inboundReads[in.UseCase]
	knownMPCEntity := in.UseCase == model.UseCaseNameTypeMonitoringOfPowerConsumption &&
		(in.Entity == model.EntityTypeTypeInverter || in.Entity == model.EntityTypeTypeEVSE)
	for _, row := range rows {
		if row.scenario != in.Scenario || row.name != in.Name || row.nativeUnit != in.Unit {
			continue
		}
		if (knownMPCEntity || row.entity != "") && row.entity != in.Entity {
			continue
		}
		if fact, ok := row.project(in); ok {
			out.Facts = append(out.Facts, fact)
		}
		if row.read.Fact.ID == "evse.status.charging" && in.Phase == "" && equalPointer(in.Text, "paused") {
			out.ChargingReduced = true
		}
	}
	out.EndSession = in.UseCase == model.UseCaseNameTypeEVCommissioningAndConfiguration &&
		!in.Stale && in.Unit == "" && in.Scenario == 7 && in.Name == "chargeState" &&
		equalPointer(in.Text, "unplugged")
	return out
}

func (row readRow) project(in Observation) (Fact, bool) {
	fact := Fact{
		Element: row.read.Fact.ID, Resource: row.resource, Phases: phaseMembers(in.Phase),
		Freshness: semreg.FreshnessFresh, SourcePath: in.Source, Priority: in.Priority,
	}
	if in.Stale {
		fact.Freshness = semreg.FreshnessStale
	}
	switch row.resource {
	case "resource.phase":
		if len(fact.Phases) != 1 {
			return Fact{}, false
		}
	case "resource.line_pair":
		if len(fact.Phases) != 2 {
			return Fact{}, false
		}
	default:
		if in.Phase != "" {
			return Fact{}, false
		}
	}
	if row.direction && in.Direction != model.EnergyDirectionTypeConsume {
		return Fact{}, false
	}
	if row.read.Unit != "" {
		value, ok := row.quantity(in.Number)
		if ok && row.reversed(in.Direction) {
			value.Number = negated(value.Number)
		}
		fact.Value = semreg.Value{Kind: semreg.ValueQuantity, Quantity: value}
		return fact, ok
	}
	if symbols := row.read.ToRegistry.Symbols; symbols != nil {
		return projectSymbol(fact, symbols, in)
	}
	switch fact.Element {
	case "evse.session.asymmetric_charging":
		fact.Value = semreg.Value{Kind: semreg.ValueBoolean, Boolean: in.Boolean}
		return fact, in.Boolean != nil
	case "evse.vehicle.identifier":
		fact.Value = semreg.Value{Kind: semreg.ValueText, Text: in.Text}
		return fact, in.Text != nil && *in.Text != ""
	}
	return Fact{}, false
}

func projectSymbol(fact Fact, symbols map[string]string, in Observation) (Fact, bool) {
	var token string
	switch {
	case in.Text != nil:
		token = symbols[*in.Text]
	case in.Boolean != nil:
		token = symbols["false"]
		if *in.Boolean {
			token = symbols["true"]
		}
	}
	if token == "" {
		return Fact{}, false
	}
	fact.Value = semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: fact.Element, Token: token, Known: true}}
	return fact, true
}

func (row readRow) quantity(number *semreg.Decimal) (*semreg.Quantity, bool) {
	if number == nil || number.Validate() != nil {
		return nil, false
	}
	value := *number
	conversion := row.read.ToRegistry.Numeric
	if conversion != nil {
		coefficient, ok := new(big.Int).SetString(number.Coefficient, 10)
		if !ok {
			return nil, false
		}
		if row.nativeUnit == "%" {
			value.Exponent10 -= 2
		}
		coefficient.Mul(coefficient, big.NewInt(conversion.Num))
		if row.nativeUnit == "Wh" && coefficient.Sign() < 0 {
			return nil, false
		}
		value.Coefficient = coefficient.String()
		if coefficient.Sign() == 0 {
			value.Exponent10 = 0
		} else {
			trimmed := strings.TrimRight(value.Coefficient, "0")
			value.Exponent10 += int32(len(value.Coefficient) - len(trimmed))
			value.Coefficient = trimmed
		}
	}
	return &semreg.Quantity{Number: value, Unit: row.read.Unit}, value.Validate() == nil
}

func (row readRow) reversed(direction model.EnergyDirectionType) bool {
	if direction == model.EnergyDirectionTypeProduce {
		return row.sign > 0
	}
	return row.sign < 0
}

func negated(number semreg.Decimal) semreg.Decimal {
	if magnitude, negative := strings.CutPrefix(number.Coefficient, "-"); negative {
		number.Coefficient = magnitude
	} else if number.Coefficient != "0" {
		number.Coefficient = "-" + number.Coefficient
	}
	return number
}

func phaseMembers(phase model.ElectricalConnectionPhaseNameType) []model.ElectricalConnectionPhaseNameType {
	switch phase {
	case "a", "b", "c":
		return []model.ElectricalConnectionPhaseNameType{phase}
	case "ab":
		return []model.ElectricalConnectionPhaseNameType{"a", "b"}
	case "bc":
		return []model.ElectricalConnectionPhaseNameType{"b", "c"}
	case "ac":
		return []model.ElectricalConnectionPhaseNameType{"c", "a"}
	default:
		return nil
	}
}

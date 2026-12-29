package charger

import (
	"strconv"
	"strings"

	spinemodel "github.com/Project-Helianthus/helianthus-spine-go/model"
)

const (
	elementReportedTotal = "evse.ac.total_active_power"
	elementPhasePower    = "evse.ac.active_power"
	elementCurrent       = "evse.ac.current"
	elementVoltage       = "evse.ac.voltage"
	elementFrequency     = "evse.ac.frequency"
	elementLifetime      = "evse.energy.lifetime"
	elementExported      = "evse.energy.lifetime_exported"
	elementFault         = "evse.status.fault"

	elementStationCharged    = "evse.energy.station_lifetime_charged"
	elementStationDischarged = "evse.energy.station_lifetime_discharged"

	unitWatt   = "unit.watt"
	unitAmpere = "unit.ampere"
	unitVolt   = "unit.volt"
	unitHertz  = "unit.hertz"
	unitJoule  = "unit.joule"

	kindQuantity = "quantity"
	kindSymbol   = "symbol"

	symbolPresent  = "present"
	symbolClear    = "clear"
	symbolNotReady = "not_ready"
	symbolCharging = "charging"
	symbolIdle     = "idle"

	electricalConnectionID = 1
)

type wireRow struct {
	key        string
	scope      spinemodel.ScopeTypeType
	measure    spinemodel.MeasurementTypeType
	unit       spinemodel.UnitOfMeasurementType
	phase      spinemodel.ElectricalConnectionPhaseNameType
	reference  spinemodel.ElectricalConnectionPhaseNameType
	acType     spinemodel.ElectricalConnectionAcMeasurementTypeType
	variant    spinemodel.ElectricalConnectionMeasurandVariantType
	hasPhase   bool
	hasRef     bool
	hasType    bool
	hasVariant bool
	connector  string
	number     int64
	scale      int8
	calculated bool
}

func (row wireRow) description() spinemodel.MeasurementDescriptionDataType {
	return spinemodel.MeasurementDescriptionDataType{
		MeasurementType: spinePtr(row.measure),
		CommodityType:   spinePtr(spinemodel.CommodityTypeTypeElectricity),
		Unit:            spinePtr(row.unit),
		ScopeType:       spinePtr(row.scope),
	}
}

func (row wireRow) parameter(measurementID spinemodel.MeasurementIdType) spinemodel.ElectricalConnectionParameterDescriptionDataType {
	identifier := spinemodel.ElectricalConnectionIdType(electricalConnectionID)
	parameter := spinemodel.ElectricalConnectionParameterDescriptionDataType{
		ElectricalConnectionId: &identifier,
		MeasurementId:          &measurementID,
		VoltageType:            spinePtr(spinemodel.ElectricalConnectionVoltageTypeTypeAc),
	}
	if row.hasType {
		parameter.AcMeasurementType = spinePtr(row.acType)
	}
	if row.hasVariant {
		parameter.AcMeasurementVariant = spinePtr(row.variant)
	}
	if row.hasPhase {
		parameter.AcMeasuredPhases = spinePtr(row.phase)
	}
	if row.hasRef {
		parameter.AcMeasuredInReferenceTo = spinePtr(row.reference)
	}
	return parameter
}

func (row wireRow) measurementValue(identifier spinemodel.MeasurementIdType) spinemodel.MeasurementDataType {
	value := spinemodel.MeasurementDataType{
		MeasurementId: &identifier,
		ValueType:     spinePtr(spinemodel.MeasurementValueTypeTypeValue),
		Value:         spineScaled(row.number, row.scale),
	}
	if row.calculated {
		value.ValueSource = spinePtr(spinemodel.MeasurementValueSourceTypeCalculatedValue)
	}
	return value
}

func (row wireRow) clearSource() *spinemodel.MeasurementDataElementsType {
	if row.calculated {
		return nil
	}
	return &spinemodel.MeasurementDataElementsType{ValueSource: &spinemodel.ElementTagType{}}
}

func chargerRows(result Result) []wireRow {
	measured := distinctMeasurements(measurementRows(result))
	varied := variedMeasurementKeys(measured)
	var rows []wireRow
	if row, ok := totalReading(result); ok {
		rows = append(rows, row)
	}
	seen := map[string]struct{}{}
	for _, row := range rows {
		seen[row.key] = struct{}{}
	}
	ordinal := map[string]int{}
	for _, row := range measured {
		row.key = measurementKey(row, varied, ordinal)
		if _, dup := seen[row.key]; dup {
			continue
		}
		seen[row.key] = struct{}{}
		rows = append(rows, row)
	}
	return rows
}

// distinctMeasurements keeps one copy of each equal sample inside an identity.
// A repeated value beside a different value does not become its own row.
func distinctMeasurements(rows []wireRow) []wireRow {
	type sample struct {
		number int64
		scale  int8
	}
	seen := map[string]map[sample]struct{}{}
	kept := make([]wireRow, 0, len(rows))
	for _, row := range rows {
		key := identityKey(row)
		samples := seen[key]
		if samples == nil {
			samples = map[sample]struct{}{}
			seen[key] = samples
		}
		item := sample{number: row.number, scale: row.scale}
		if _, dup := samples[item]; dup {
			continue
		}
		samples[item] = struct{}{}
		kept = append(kept, row)
	}
	return kept
}

// measurementKey is scope, phase and connector. Number and scale stay out of
// that identity. The first reading of an identity keeps the bare key, including
// when a later cut adds a different value, so subscribers are not told to
// delete a measurement the cut still contains. Each further distinct reading
// takes the next ordinal. The connector is escaped so that ordinal cannot
// spell another connector. A tagged reading is a different identity and does
// not change the key of an untagged reading.
func measurementKey(row wireRow, varied map[string]struct{}, ordinal map[string]int) string {
	key := identityKey(row)
	if _, clash := varied[key]; !clash {
		return key
	}
	index := ordinal[key]
	ordinal[key] = index + 1
	if index == 0 {
		return key
	}
	return key + "/" + strconv.Itoa(index-1)
}

func identityKey(row wireRow) string {
	if row.connector == "" {
		return row.key
	}
	return row.key + "/connector/" + escapeConnector(row.connector)
}

// escapeConnector keeps '/' out of the connector so a value suffix cannot
// match a connector whose name is another connector plus that value.
func escapeConnector(value string) string {
	if !strings.ContainsAny(value, "%/") {
		return value
	}
	var encoded strings.Builder
	encoded.Grow(len(value))
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '%':
			encoded.WriteString("%25")
		case '/':
			encoded.WriteString("%2F")
		default:
			encoded.WriteByte(value[index])
		}
	}
	return encoded.String()
}

func measurementRows(result Result) []wireRow {
	rows := make([]wireRow, 0, len(result.Facts))
	for _, fact := range result.Facts {
		row, ok := measurementRow(fact, result.MissingElements)
		if !ok {
			continue
		}
		row.connector = fact.Connector
		rows = append(rows, row)
	}
	return signedCurrents(rows)
}

func signedCurrents(rows []wireRow) []wireRow {
	type subject struct {
		connector string
		phase     spinemodel.ElectricalConnectionPhaseNameType
	}
	discharging := map[subject]bool{}
	for _, row := range rows {
		if row.measure != spinemodel.MeasurementTypeTypePower {
			continue
		}
		key := subject{row.connector, row.phase}
		prior, seen := discharging[key]
		discharging[key] = row.number < 0 && (!seen || prior)
	}
	for index, row := range rows {
		if row.measure == spinemodel.MeasurementTypeTypeCurrent && row.number > 0 && discharging[subject{row.connector, row.phase}] {
			rows[index].number = -row.number
		}
	}
	return rows
}

func variedMeasurementKeys(rows []wireRow) map[string]struct{} {
	type sample struct {
		number int64
		scale  int8
	}
	first := map[string]sample{}
	varied := map[string]struct{}{}
	for _, row := range rows {
		key := identityKey(row)
		previous, seen := first[key]
		if !seen {
			first[key] = sample{number: row.number, scale: row.scale}
			continue
		}
		if previous.number != row.number || previous.scale != row.scale {
			varied[key] = struct{}{}
		}
	}
	return varied
}

func totalReading(result Result) (wireRow, bool) {
	if row, ok := reportedTotal(result); ok {
		return row, true
	}
	return derivedTotal(result)
}

func reportedTotal(result Result) (wireRow, bool) {
	for _, fact := range result.Facts {
		if fact.Element != elementReportedTotal || listed(result.MissingElements, fact.Element) {
			continue
		}
		number, scale, ok := quantityScaled(fact, unitWatt)
		if !ok {
			continue
		}
		return powerTotal(number, scale, false), true
	}
	return wireRow{}, false
}

func derivedTotal(result Result) (wireRow, bool) {
	sum := result.MemberSum
	if sum == nil || sum.Withheld || sum.Unit != unitWatt {
		return wireRow{}, false
	}
	number, scale, ok := copyScaled(sum.Coefficient, sum.Exponent)
	if !ok {
		return wireRow{}, false
	}
	return powerTotal(number, scale, true), true
}

func powerTotal(number int64, scale int8, calculated bool) wireRow {
	row := wireRow{
		key:        string(spinemodel.ScopeTypeTypeACPowerTotal),
		scope:      spinemodel.ScopeTypeTypeACPowerTotal,
		measure:    spinemodel.MeasurementTypeTypePower,
		unit:       spinemodel.UnitOfMeasurementTypeW,
		acType:     spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal,
		hasType:    true,
		number:     number,
		scale:      scale,
		calculated: calculated,
	}
	return row
}

func measurementRow(fact quantityFact, missing []string) (wireRow, bool) {
	if listed(missing, fact.Element) || fact.Element == elementReportedTotal {
		return wireRow{}, false
	}
	switch fact.Element {
	case elementPhasePower:
		return phasePower(fact)
	case elementCurrent:
		return phaseCurrent(fact)
	case elementVoltage:
		return phaseVoltage(fact)
	case elementFrequency:
		return frequencyRow(fact)
	case elementLifetime, elementStationCharged:
		return energyRow(fact, spinemodel.ScopeTypeTypeACEnergyConsumed, false)
	case elementExported, elementStationDischarged:
		return energyRow(fact, spinemodel.ScopeTypeTypeACEnergyProduced, true)
	default:
		return wireRow{}, false
	}
}

func phasePower(fact quantityFact) (wireRow, bool) {
	phase, ok := phaseName(fact.Phase)
	if !ok {
		return wireRow{}, false
	}
	number, scale, ok := quantityScaled(fact, unitWatt)
	if !ok {
		return wireRow{}, false
	}
	return phased(spinemodel.ScopeTypeTypeACPower, spinemodel.MeasurementTypeTypePower, spinemodel.UnitOfMeasurementTypeW, phase, true, spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal, true, number, scale), true
}

func phaseCurrent(fact quantityFact) (wireRow, bool) {
	phase, ok := phaseName(fact.Phase)
	if !ok {
		return wireRow{}, false
	}
	number, scale, ok := quantityScaled(fact, unitAmpere)
	if !ok {
		return wireRow{}, false
	}
	return phased(spinemodel.ScopeTypeTypeACCurrent, spinemodel.MeasurementTypeTypeCurrent, spinemodel.UnitOfMeasurementTypeA, phase, false, spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal, true, number, scale), true
}

func phaseVoltage(fact quantityFact) (wireRow, bool) {
	phase, ok := phaseName(fact.Phase)
	if !ok {
		return wireRow{}, false
	}
	number, scale, ok := quantityScaled(fact, unitVolt)
	if !ok {
		return wireRow{}, false
	}
	return phased(spinemodel.ScopeTypeTypeACVoltage, spinemodel.MeasurementTypeTypeVoltage, spinemodel.UnitOfMeasurementTypeV, phase, true, spinemodel.ElectricalConnectionAcMeasurementTypeTypeApparent, true, number, scale), true
}

func frequencyRow(fact quantityFact) (wireRow, bool) {
	number, scale, ok := quantityScaled(fact, unitHertz)
	if !ok {
		return wireRow{}, false
	}
	return wireRow{
		key:     string(spinemodel.ScopeTypeTypeACFrequency),
		scope:   spinemodel.ScopeTypeTypeACFrequency,
		measure: spinemodel.MeasurementTypeTypeFrequency,
		unit:    spinemodel.UnitOfMeasurementTypeHz,
		number:  number,
		scale:   scale,
	}, true
}

func stationEnergyLosses(result Result) []string {
	var loss []string
	for _, fact := range result.Facts {
		name := fact.Element
		switch name {
		case elementStationCharged:
			fact.Element = elementLifetime
		case elementStationDischarged:
			fact.Element = elementExported
		default:
			continue
		}
		if listed(result.MissingElements, name) || listed(loss, name) {
			continue
		}
		if _, lost := inexactEnergy(fact, nil); lost {
			loss = append(loss, name)
		}
	}
	return loss
}

func energyRow(fact quantityFact, scope spinemodel.ScopeTypeType, produced bool) (wireRow, bool) {
	if fact.Kind != kindQuantity || fact.Unit != unitJoule {
		return wireRow{}, false
	}
	number, scale, ok := jouleToWattHour(fact.Coefficient, fact.Exponent, produced)
	if !ok {
		return wireRow{}, false
	}
	row := wireRow{
		key:     string(scope),
		scope:   scope,
		measure: spinemodel.MeasurementTypeTypeEnergy,
		unit:    spinemodel.UnitOfMeasurementTypeWh,
		acType:  spinemodel.ElectricalConnectionAcMeasurementTypeTypeReal,
		hasType: true,
		number:  number,
		scale:   scale,
	}
	return row, true
}

func phased(scope spinemodel.ScopeTypeType, measure spinemodel.MeasurementTypeType, unit spinemodel.UnitOfMeasurementType, phase spinemodel.ElectricalConnectionPhaseNameType, neutral bool, acType spinemodel.ElectricalConnectionAcMeasurementTypeType, rms bool, number int64, scale int8) wireRow {
	row := wireRow{
		key:        string(scope) + "/" + string(phase),
		scope:      scope,
		measure:    measure,
		unit:       unit,
		phase:      phase,
		hasPhase:   true,
		acType:     acType,
		hasType:    true,
		hasVariant: rms,
		number:     number,
		scale:      scale,
	}
	if rms {
		row.variant = spinemodel.ElectricalConnectionMeasurandVariantTypeRms
	}
	if neutral {
		row.reference = spinemodel.ElectricalConnectionPhaseNameTypeNeutral
		row.hasRef = true
		row.key += "/neutral"
	}
	return row
}

type quantityFact = struct {
	Element     string
	Phase       string
	Connector   string
	Kind        string
	Coefficient string
	Exponent    int32
	Boolean     bool
	Text        string
	Symbol      string
	Unit        string
}

func quantityScaled(fact quantityFact, unit string) (int64, int8, bool) {
	if fact.Kind != kindQuantity || fact.Unit != unit {
		return 0, 0, false
	}
	return copyScaled(fact.Coefficient, fact.Exponent)
}

func phaseName(phase string) (spinemodel.ElectricalConnectionPhaseNameType, bool) {
	switch phaseLetter(phase) {
	case "a":
		return spinemodel.ElectricalConnectionPhaseNameTypeA, true
	case "b":
		return spinemodel.ElectricalConnectionPhaseNameTypeB, true
	case "c":
		return spinemodel.ElectricalConnectionPhaseNameTypeC, true
	default:
		return "", false
	}
}

// phaseLetter reads a phase letter, a slot segment /phase/<letter>, or a
// phase- token. An opaque resource id has none of those and stays unknown.
// The lens conversion supplies the letter from the phase resource slot.
func phaseLetter(phase string) string {
	switch phase {
	case "a", "b", "c":
		return phase
	}
	if index := strings.LastIndex(phase, "/phase/"); index >= 0 {
		return phase[index+len("/phase/"):]
	}
	const marker = "phase-"
	if index := strings.LastIndex(phase, marker); index >= 0 {
		return phase[index+len(marker):]
	}
	return ""
}

func fillsOperatingState(result Result) bool {
	if listed(admittedElements(result), elementState) {
		return true
	}
	_, ok := faultSymbol(result)
	return ok
}

func fillsTotal(result Result) bool {
	if _, reported := reportedTotal(result); reported {
		return true
	}
	_, derived := derivedTotal(result)
	return derived
}

func hasMeasurement(result Result) bool {
	if _, ok := reportedTotal(result); ok {
		return true
	}
	for _, fact := range result.Facts {
		if _, ok := measurementRow(fact, result.MissingElements); ok {
			return true
		}
	}
	return false
}

func totalLoss(result Result) []string {
	loss := []string{elementTotalPower}
	sum := result.MemberSum
	if sum == nil || !sum.Withheld {
		return loss
	}
	if sum.Reason != "" {
		loss = append(loss, sum.Reason)
	}
	loss = append(loss, "not included "+strconv.Itoa(sum.NotIncludedCount))
	for _, gap := range sum.Gaps {
		loss = append(loss, gap.Asset+" "+gap.Reason)
	}
	return loss
}

func faultSymbol(result Result) (string, bool) {
	for _, fact := range result.Facts {
		if fact.Element != elementFault || listed(result.MissingElements, fact.Element) {
			continue
		}
		if fact.Kind == kindSymbol && fact.Symbol != "" {
			return fact.Symbol, true
		}
	}
	return "", false
}

func commissioningState(result Result) (spinemodel.DeviceDiagnosisOperatingStateType, bool) {
	symbol, ok := faultSymbol(result)
	if !ok {
		return "", false
	}
	switch symbol {
	case symbolPresent, elementFault + "." + symbolPresent:
		return spinemodel.DeviceDiagnosisOperatingStateTypeFailure, true
	case symbolClear, elementFault + "." + symbolClear:
		return spinemodel.DeviceDiagnosisOperatingStateTypeNormalOperation, true
	default:
		return "", false
	}
}

func genericOperatingState(fault, readiness, charging string) (spinemodel.DeviceDiagnosisOperatingStateType, bool) {
	switch {
	case fault == symbolPresent:
		return spinemodel.DeviceDiagnosisOperatingStateTypeFailure, true
	case readiness == symbolNotReady:
		return spinemodel.DeviceDiagnosisOperatingStateTypeTemporarilyNotReady, true
	case charging == symbolCharging:
		return spinemodel.DeviceDiagnosisOperatingStateTypeNormalOperation, true
	case charging == symbolIdle:
		return spinemodel.DeviceDiagnosisOperatingStateTypeStandby, true
	default:
		return "", false
	}
}

func spinePtr[T any](value T) *T { return &value }

func spineScaled(number int64, scale int8) *spinemodel.ScaledNumberType {
	value := spinemodel.NumberType(number)
	step := spinemodel.ScaleType(scale)
	return &spinemodel.ScaledNumberType{Number: &value, Scale: &step}
}

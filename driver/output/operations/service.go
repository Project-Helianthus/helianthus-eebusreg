package operations

import (
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

var (
	errAbsent        = errors.New("power limit service is absent")
	errNotStarted    = errors.New("power limit service is not started")
	errTime          = errors.New("power limit time moved backwards")
	errDirectory     = errors.New("power limit directory is not a directory")
	errResource      = errors.New("power limit resource is empty")
	errResourceKey   = errors.New("power limit resource contains whitespace")
	errUseCase       = errors.New("power limit use case is not consumption or production")
	errConfiguration = errors.New("power limit configuration cannot be read")
)

// serviceLock is the lock of an exported value. That value cannot carry a
// sync type, so the lock is stored as this interface.
type serviceLock interface {
	Lock()
	Unlock()
}

// Service is one consumption or production limit state machine.
// A service returned by Open is used through its pointer.
type Service struct {
	mu serviceLock

	started   bool
	loss      string
	family    string
	resource  string
	directory string
	use       UseCase

	state           State
	entered         time.Time
	now             time.Time
	lastHeartbeat   time.Time
	heartbeatSeen   bool
	limit           LimitData
	limitAcceptedAt time.Time

	failsafeWatts         int64
	failsafeDuration      time.Duration
	powerOrigin           Origin
	durationOrigin        Origin
	failsafeEntered       time.Time
	failsafeHeartbeat     time.Time
	failsafeHeartbeatSeen bool
	failsafeSawLimit      bool

	edgeClause  string
	edgeRelease bool
	edgeKept    bool
}

// Open opens the limit service for one resource and use case at the instant at.
// Where no duration is held, the duration minimum starts at the low end of the
// two-hour to twenty-four-hour range. Energy-guard values stored for this
// resource and use case replace those sources. A stored value does not create
// a missing source.
func Open(directory, resource string, use UseCase, source Source, at time.Time) (*Service, error) {
	if err := validateService(directory, resource, use); err != nil {
		return nil, err
	}
	service := &Service{
		mu:        new(sync.Mutex),
		family:    source.Family,
		resource:  resource,
		directory: directory,
		use:       use,
		now:       at,
		entered:   at,
	}
	watts, origin, ok := resolvePower(source)
	if !ok {
		// Stored configuration cannot supply the missing power source, so a
		// malformed record for another resource must not hide this loss.
		service.loss = missingPreconfiguration(source.Family, resource, use)
		return service, nil
	}
	persistGate.Lock()
	records, err := loadConfiguration(directory)
	persistGate.Unlock()
	if err != nil {
		return nil, err
	}
	duration, durationOrigin := resolveDuration(source)
	if rec, found := records[configurationKey(resource, use)]; found {
		if rec.hasPower {
			watts = rec.power
			origin = OriginEnergyGuard
		}
		if rec.hasDuration {
			duration = rec.duration
			durationOrigin = OriginEnergyGuard
		}
	}
	service.started = true
	service.state = StateInit
	service.failsafeWatts = watts
	service.failsafeDuration = duration
	service.powerOrigin = origin
	service.durationOrigin = durationOrigin
	if source.Follow != nil {
		source.Follow(service.follow)
	}
	return service, nil
}

func (s *Service) follow(source Source) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The node commits an energy-guard value with the write it approves, after
	// this service has stored it. Publishing that value from here would change
	// the list the node compares, and it would reject a write already stored.
	defer func() {
		var watts *int64
		var duration *time.Duration
		if s.powerOrigin != OriginEnergyGuard {
			watts = &s.failsafeWatts
		}
		if s.durationOrigin != OriginEnergyGuard {
			duration = &s.failsafeDuration
		}
		publishFailsafe(source.Surface, source.Address, s.use, watts, duration)
	}()
	if s.state == StateLimited {
		return false
	}
	changed := false
	watts, origin, ok := resolvePower(source)
	if ok && s.powerOrigin != OriginEnergyGuard && originStep(origin) <= originStep(s.powerOrigin) {
		changed = watts != s.failsafeWatts
		s.failsafeWatts, s.powerOrigin = watts, origin
	}
	duration, durationOrigin := resolveDuration(source)
	if durationOrigin == OriginDevice && s.durationOrigin != OriginEnergyGuard {
		changed = changed || duration != s.failsafeDuration
		s.failsafeDuration, s.durationOrigin = duration, durationOrigin
	}
	return changed
}

func originStep(origin Origin) int {
	switch origin {
	case OriginDevice:
		return 1
	case OriginNominal:
		return 2
	case originConfigured:
		return 3
	default:
		return 4
	}
}

func validateService(directory, resource string, use UseCase) error {
	if resource == "" {
		return errResource
	}
	if containsWhitespace(resource) {
		return errResourceKey
	}
	if !knownUse(use) {
		return errUseCase
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return errDirectory
	}
	return nil
}

func resolvePower(source Source) (int64, Origin, bool) {
	if source.DeviceFailsafe != nil && *source.DeviceFailsafe >= 0 {
		return *source.DeviceFailsafe, OriginDevice, true
	}
	if source.Nominal != nil && *source.Nominal >= 0 {
		return *source.Nominal, OriginNominal, true
	}
	if source.Configured != nil && *source.Configured >= 0 {
		return *source.Configured, originConfigured, true
	}
	if source.Declared != nil && *source.Declared >= 0 {
		return *source.Declared, OriginDeclared, true
	}
	return 0, "", false
}

func resolveDuration(source Source) (time.Duration, Origin) {
	if source.DeviceDuration != nil && durationInRange(*source.DeviceDuration) {
		return *source.DeviceDuration, OriginDevice
	}
	return failsafeDurationMinimum, OriginRangeMinimum
}

func containsWhitespace(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func missingPreconfiguration(family, resource string, use UseCase) string {
	if strings.TrimSpace(family) == "" {
		family = "an unknown device family"
	}
	values := "failsafe limit or nominal maximum"
	if use == UseCaseConsumption {
		values = "failsafe limit, nominal maximum or configured current with connector phases"
	}
	return "power limit preconfiguration missing for " + family + " " + resource +
		": no " + string(use) + " " + values +
		"; set -eebus-power-limit-fallbacks " + string(use) + ":<watts>:" + resource
}

// Started reports whether the limit service has a power source.
func (s *Service) Started() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// Loss is the recorded preconfiguration loss. It is empty when the service started.
func (s *Service) Loss() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loss
}

// State is the current controllable-system state. It is empty when the service did not start.
func (s *Service) State() State {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return ""
	}
	return s.state
}

// Failsafe returns the failsafe power limit and duration minimum.
func (s *Service) Failsafe() Failsafe {
	if s == nil {
		return Failsafe{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return Failsafe{
		Watts:          s.failsafeWatts,
		Duration:       s.failsafeDuration,
		PowerOrigin:    s.powerOrigin,
		DurationOrigin: s.durationOrigin,
	}
}

// WriteFailsafePair accepts both failsafe values in one configuration write.
func (s *Service) WriteFailsafePair(at time.Time, watts int64, duration time.Duration, approvalOpen ...func() bool) (Decision, error) {
	if s == nil {
		return Decision{}, errAbsent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := s.snapshot()
	if err := s.begin(at); err != nil {
		return Decision{}, err
	}
	if !s.withinEvaluation(at) {
		decision := s.take(ReplyNACK, ReportRejected, false, false)
		decision.Reason = reasonNotEvaluated
		return decision, nil
	}
	if watts < 0 || !durationInRange(duration) {
		decision := s.take(ReplyNACK, ReportRejected, false, true)
		decision.Clause = s.clause("003/2")
		decision.Reason = reasonDuration
		if watts < 0 {
			decision.Reason = reasonWireSign
		}
		decision.KeptPrevious = true
		return decision, nil
	}
	if err := s.persistRecord(approvalOpen, func(record *storedRecord) {
		*record = storedRecord{hasPower: true, power: watts, hasDuration: true, duration: duration}
	}); err != nil {
		s.undoUnreportedWrite(saved)
		return Decision{}, err
	}

	s.failsafeWatts, s.failsafeDuration = watts, duration
	s.powerOrigin, s.durationOrigin = OriginEnergyGuard, OriginEnergyGuard
	if s.failsafeDeadline(at) {
		s.enterAutonomous("922")
	}
	decision := s.take(ReplyACK, ReportAccepted, false, true)
	if decision.Clause == "" {
		decision.Clause = s.clause("002/2")
	}
	return decision, nil
}

// Limit returns the accepted limit data. A rejected write does not replace it.
func (s *Service) Limit() LimitData {
	if s == nil {
		return LimitData{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

// Obligation returns the power obligation of the current state.
func (s *Service) Obligation() Obligation {
	if s == nil {
		return Obligation{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.obligation()
}

func (s *Service) obligation() Obligation {
	switch s.state {
	case StateInit, StateFailsafe:
		wire := s.failsafeWatts
		if s.use == UseCaseProduction {
			wire = -wire
		}
		return Obligation{
			State:       s.state,
			InForce:     true,
			Kind:        ObligationKindFailsafe,
			Watts:       s.failsafeWatts,
			WireWatts:   wire,
			PowerOrigin: s.powerOrigin,
		}
	case StateLimited:
		return Obligation{
			State:     s.state,
			InForce:   true,
			Kind:      ObligationKindLimit,
			Watts:     s.limit.WireWatts,
			WireWatts: s.limit.WireWatts,
		}
	default:
		if s.state == "" {
			return Obligation{}
		}
		return Obligation{State: s.state, Kind: ObligationKindNone}
	}
}

func (s *Service) clause(id string) string {
	if s.use == UseCaseProduction {
		return "LPP-" + id
	}
	return "LPC-" + id
}

// PowerLimitSource selects failsafe power inputs and reports whether the capture
// admits the setting route. Admission requires exactly one qualified, available
// capability on a qualified, available service for the inverter or the EVSE's
// unique connector. For production, the source can include a usable nominal
// maximum from the capture. The source includes a supplied fallback only if it
// is a valid, nonnegative quantity in whole watts.
func (c Capture) PowerLimitSource(resource string, use UseCase, declared *semreg.Quantity) (Source, bool) {
	target, definition, family := resource, definitionRef(packPV, capabilityProductionLimit), "inverter"
	switch use {
	case UseCaseConsumption:
		connector, _, stop := oneConnector(c.Snapshot, resource)
		if stop {
			return Source{}, false
		}
		target, definition, family = connector, definitionRef(packEVSE, capabilityAllocatedCurrent), "EVSE"
	case UseCaseProduction:
	default:
		return Source{}, false
	}
	_, admitted := admittedCapability(c.Snapshot, definition, target)
	source := Source{Family: family}
	if admitted {
		c.deviceValues(&source, resource, target, use)
	}
	if declared != nil && declared.Number.Validate() == nil {
		number, ok := quantityRat(semreg.Value{Kind: semreg.ValueQuantity, Quantity: declared}, unitWatt)
		if watts, whole := ratInt(number); ok && whole && watts >= 0 {
			source.Declared = &watts
		}
	}
	return source, admitted
}

func (c Capture) deviceValues(source *Source, resource, target string, use UseCase) {
	view, err := evaluateCapture(c)
	if err != nil {
		return
	}
	energy := func(fact, unit string) *int64 {
		return c.wholeValue(view, packEnergy, fact, dimensionSubject, resource, unit)
	}
	direction := string(use)
	source.DeviceFailsafe = energy("energy.limit."+direction+"_failsafe_power", unitWatt)
	if seconds := energy("energy.limit."+direction+"_failsafe_duration_minimum", unitSecond); seconds != nil &&
		*seconds <= int64(failsafeDurationMaximum/time.Second) {
		duration := time.Duration(*seconds) * time.Second
		source.DeviceDuration = &duration
	}
	if use == UseCaseProduction {
		source.Nominal = c.wholeValue(view, packPV, "pv.nameplate.production_nominal_maximum", dimensionInverter, resource, unitWatt)
	}
	if source.Nominal == nil {
		source.Nominal = energy("energy.nameplate."+direction+"_nominal_maximum", unitWatt)
	}
	if use == UseCaseConsumption {
		source.Configured = configuredPower(c.Snapshot, view, resource, target)
	}
}

func (c Capture) wholeValue(view map[semreg.CandidateID]semreg.EvaluatedFact, pack, fact, dimension, resource, unit string) *int64 {
	var found *int64
	for _, envelope := range c.Snapshot.Facts {
		key := envelope.Key
		if string(key.PackID) != pack || key.PackVersion != packVersion || string(key.FactID) != fact {
			continue
		}
		if target, ok := dimensionText(key, dimension); !ok || target != resource {
			continue
		}
		number, ok := oneQuantity(envelope, view, fact, unit)
		whole, exact := ratInt(number)
		if !ok || !exact || whole < 0 {
			continue
		}
		if found != nil {
			return nil
		}
		found = &whole
	}
	return found
}

func configuredPower(snapshot semreg.Snapshot, view map[semreg.CandidateID]semreg.EvaluatedFact, evse, connector string) *int64 {
	current := configuredCurrent(snapshot, view, evse)
	phases := len(connectorPhases(snapshot, connector))
	if current == nil || current.Sign() < 0 || phases == 0 {
		return nil
	}
	power := new(big.Rat).Mul(current, big.NewRat(nominalPhaseVoltage*int64(phases), 1))
	watts := floorRat(power)
	return &watts
}

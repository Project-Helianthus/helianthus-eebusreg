package operations

import (
	"errors"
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
// The service starts only when the device failsafe, the nominal maximum, or the
// declared fallback provides a power limit. A negative device value is not used.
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
		service.loss = missingPreconfiguration(source.Family)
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
	return service, nil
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

func missingPreconfiguration(family string) string {
	if strings.TrimSpace(family) == "" {
		return "power limit preconfiguration missing for an unknown device family"
	}
	return "power limit preconfiguration missing for " + family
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
	if admitted && use == UseCaseProduction {
		source.Nominal = c.productionNominal(resource)
	}
	if declared != nil && declared.Number.Validate() == nil {
		number, ok := quantityRat(semreg.Value{Kind: semreg.ValueQuantity, Quantity: declared}, unitWatt)
		if watts, whole := ratInt(number); ok && whole && watts >= 0 {
			source.Declared = &watts
		}
	}
	return source, admitted
}

func (c Capture) productionNominal(resource string) *int64 {
	const fact = "pv.nameplate.production_nominal_maximum"
	view, err := evaluateCapture(c)
	if err != nil {
		return nil
	}
	var nominal *int64
	for _, envelope := range c.Snapshot.Facts {
		key := envelope.Key
		if key.PackID != packPV || key.PackVersion != packVersion || key.FactID != fact {
			continue
		}
		if target, ok := dimensionText(key, "pv.dimension.inverter"); !ok || target != resource {
			continue
		}
		number, ok := oneQuantity(envelope, view, fact, unitWatt)
		watts, whole := ratInt(number)
		if !ok || !whole || watts < 0 {
			continue
		}
		if nominal != nil {
			return nil
		}
		nominal = &watts
	}
	return nominal
}

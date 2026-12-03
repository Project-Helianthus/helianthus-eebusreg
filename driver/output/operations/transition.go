package operations

import "time"

// Observe advances the state machine to at and reports a timer transition.
func (s *Service) Observe(at time.Time) (Decision, error) {
	if s == nil {
		return Decision{}, errAbsent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(at); err != nil {
		return Decision{}, err
	}
	return s.take("", "", false, false), nil
}

// Heartbeat records a heartbeat at at after any timer that is already due.
func (s *Service) Heartbeat(at time.Time) (Decision, error) {
	if s == nil {
		return Decision{}, errAbsent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(at); err != nil {
		return Decision{}, err
	}
	s.lastHeartbeat = at
	s.heartbeatSeen = true
	// The quiet exit is anchored to the first heartbeat received in failsafe.
	// A later heartbeat must not restart that 120s timer. The zero time is a
	// real instant when the caller opened on time.Time{}, not a missing heartbeat.
	if s.state == StateFailsafe && !s.failsafeHeartbeatSeen {
		s.failsafeHeartbeat = at
		s.failsafeHeartbeatSeen = true
		s.failsafeSawLimit = false
	}
	return s.take("", "", false, false), nil
}

// WriteLimit evaluates one limit write at at.
// A write outside the evaluation window is not evaluated and does not call Route.
// A wire value outside the use-case sign does not call Route.
func (s *Service) WriteLimit(at time.Time, write LimitWrite) (Decision, error) {
	if s == nil {
		return Decision{}, errAbsent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(at); err != nil {
		return Decision{}, err
	}
	if !s.withinEvaluation(at) {
		decision := s.take(ReplyNACK, ReportRejected, false, false)
		decision.Reason = reasonNotEvaluated
		return decision, nil
	}
	if !s.wellFormed(write) {
		s.rejectLimit(write)
		decision := s.take(ReplyNACK, ReportRejected, false, true)
		decision.Reason = reasonWireSign
		if write.Duration < 0 {
			decision.Reason = reasonDuration
		}
		return decision, nil
	}
	result := RouteResultUnknown
	if write.Route != nil {
		result = write.Route()
	}
	reply, report, admitted, applied := classify(result)
	if admitted {
		s.acceptLimit(at, write)
	} else {
		s.rejectLimit(write)
	}
	decision := s.take(reply, report, applied, true)
	decision.Reason = reasonRoute
	return decision, nil
}

// WriteFailsafePower accepts a nonnegative failsafe power limit inside the evaluation window.
func (s *Service) WriteFailsafePower(at time.Time, watts int64, approvalOpen ...func() bool) (Decision, error) {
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
	if watts < 0 {
		decision := s.take(ReplyNACK, ReportRejected, false, true)
		decision.Clause = s.clause("003/2")
		decision.Reason = reasonWireSign
		decision.KeptPrevious = true
		return decision, nil
	}
	decision, err := s.storeFailsafePower(watts, approvalOpen)
	if err != nil {
		s.undoUnreportedWrite(saved)
		return Decision{}, err
	}
	return decision, nil
}

// WriteFailsafeDuration accepts a failsafe duration minimum inside the two-hour to twenty-four-hour range.
func (s *Service) WriteFailsafeDuration(at time.Time, duration time.Duration, approvalOpen ...func() bool) (Decision, error) {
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
	if !durationInRange(duration) {
		decision := s.take(ReplyNACK, ReportRejected, false, true)
		decision.Clause = s.clause("003/2")
		decision.Reason = reasonDuration
		decision.KeptPrevious = true
		return decision, nil
	}
	decision, err := s.storeFailsafeDuration(at, duration, approvalOpen)
	if err != nil {
		s.undoUnreportedWrite(saved)
		return Decision{}, err
	}
	return decision, nil
}

func (s *Service) begin(at time.Time) error {
	if !s.started {
		return errNotStarted
	}
	if at.Before(s.now) {
		return errTime
	}
	s.edgeClause = ""
	s.edgeRelease = false
	s.edgeKept = false
	s.advance(at)
	s.now = at
	return nil
}

func (s *Service) take(reply Reply, report Report, applied, evaluated bool) Decision {
	decision := Decision{
		Reply:        reply,
		Report:       report,
		Applied:      applied,
		Evaluated:    evaluated,
		Clause:       s.edgeClause,
		KeptPrevious: s.edgeKept,
		Release:      s.edgeRelease,
		State:        s.state,
		Obligation:   s.obligation(),
	}
	s.edgeClause = ""
	s.edgeRelease = false
	s.edgeKept = false
	return decision
}

func classify(result RouteResult) (Reply, Report, bool, bool) {
	switch result {
	case RouteResultAccepted, RouteResultProtocolAck:
		return ReplyACK, ReportAccepted, true, false
	case RouteResultReadbackConfirmed:
		return ReplyACK, ReportApplied, true, true
	case RouteResultFailed, RouteResultRefused:
		return ReplyNACK, ReportRejected, false, false
	default:
		return ReplyNACK, ReportUnknown, false, false
	}
}

func (s *Service) withinEvaluation(at time.Time) bool {
	switch s.state {
	case StateInit, StateFailsafe, StateUnlimitedAutonomous:
		if !s.heartbeatSeen || at.Before(s.lastHeartbeat) {
			return false
		}
		return !at.After(s.lastHeartbeat.Add(evaluationWindow))
	default:
		return true
	}
}

func (s *Service) wellFormed(write LimitWrite) bool {
	if write.Duration < 0 {
		return false
	}
	if s.use == UseCaseProduction {
		return write.WireWatts <= 0
	}
	return write.WireWatts >= 0
}

func (s *Service) storeFailsafePower(watts int64, approval []func() bool) (Decision, error) {
	s.failsafeWatts = watts
	s.powerOrigin = OriginEnergyGuard
	if err := s.persistPower(approval); err != nil {
		return Decision{}, err
	}
	decision := s.take(ReplyACK, ReportAccepted, false, true)
	decision.Clause = s.clause("002/2")
	return decision, nil
}

func (s *Service) storeFailsafeDuration(at time.Time, duration time.Duration, approval []func() bool) (Decision, error) {
	s.failsafeDuration = duration
	s.durationOrigin = OriginEnergyGuard
	if s.failsafeDeadline(at) {
		s.enterAutonomous("922")
	}
	if err := s.persistDuration(approval); err != nil {
		return Decision{}, err
	}
	decision := s.take(ReplyACK, ReportAccepted, false, true)
	if decision.Clause == "" {
		decision.Clause = s.clause("002/2")
	}
	return decision, nil
}

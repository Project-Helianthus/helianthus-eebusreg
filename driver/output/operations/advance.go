package operations

import "time"

func (s *Service) advance(at time.Time) {
	if s.state == StateInit && !at.Before(s.entered.Add(initWindow)) {
		s.enterAutonomous("906")
	}
	if s.heartbeatLapsed(at) {
		switch s.state {
		case StateUnlimitedControlled:
			s.enterFailsafe(s.heartbeatAbsenceAt(at), "911")
		case StateLimited:
			s.enterFailsafe(s.heartbeatAbsenceAt(at), "912")
		}
	}
	if s.limitDeadline(at) {
		s.limit.Active = false
		s.state = StateUnlimitedControlled
		s.edgeClause = s.clause("908")
		s.edgeRelease = true
		s.edgeKept = false
	}
	if s.failsafeDeadline(at) {
		s.enterAutonomous("922")
	}
	if s.failsafeQuiet(at) {
		s.enterAutonomous("921")
	}
}

func (s *Service) heartbeatLapsed(at time.Time) bool {
	if !s.heartbeatSeen {
		return true
	}
	return !at.Before(s.lastHeartbeat.Add(heartbeatAbsence))
}

func (s *Service) limitDeadline(at time.Time) bool {
	// The acceptance instant may be the zero time. An active limit with a
	// positive duration is the deadline; that instant is not a sentinel.
	if s.state != StateLimited || !s.limit.Active || s.limit.Duration <= 0 {
		return false
	}
	return !at.Before(s.limitAcceptedAt.Add(s.limit.Duration))
}

func (s *Service) failsafeDeadline(at time.Time) bool {
	// Entry may be the zero time. Presence in failsafe is the deadline;
	// that instant is not a sentinel.
	if s.state != StateFailsafe {
		return false
	}
	return !at.Before(s.failsafeEntered.Add(s.failsafeDuration))
}

func (s *Service) failsafeQuiet(at time.Time) bool {
	if s.state != StateFailsafe || !s.failsafeHeartbeatSeen || s.failsafeSawLimit {
		return false
	}
	return !at.Before(s.failsafeHeartbeat.Add(heartbeatAbsence))
}

func (s *Service) enterFailsafe(at time.Time, id string) {
	s.state = StateFailsafe
	s.failsafeEntered = at
	s.failsafeHeartbeat = time.Time{}
	s.failsafeHeartbeatSeen = false
	s.failsafeSawLimit = false
	s.edgeClause = s.clause(id)
	s.edgeRelease = false
	s.edgeKept = false
}

// heartbeatAbsenceAt is when a missing heartbeat takes effect.
// A later observation must not restart the failsafe duration from that observation.
func (s *Service) heartbeatAbsenceAt(at time.Time) time.Time {
	if !s.heartbeatSeen {
		return at
	}
	started := s.lastHeartbeat.Add(heartbeatAbsence)
	if started.After(at) {
		return at
	}
	return started
}

func (s *Service) enterAutonomous(id string) {
	s.state = StateUnlimitedAutonomous
	s.edgeClause = s.clause(id)
	s.edgeRelease = true
	s.edgeKept = false
}

func (s *Service) noteLimitWrite() {
	if s.state == StateFailsafe {
		s.failsafeSawLimit = true
	}
}

func (s *Service) acceptLimit(at time.Time, write LimitWrite) {
	s.noteLimitWrite()
	if !write.Active {
		id := s.deactivatedID()
		s.limit = LimitData{Accepted: true, Active: false, WireWatts: write.WireWatts, Duration: write.Duration}
		s.edgeClause = s.clause(id)
		// Keep a release this call already recorded. Expiry moves the state to
		// unlimited/controlled before the deactivation is applied, and that
		// pending release must still be reported with the acknowledgement.
		s.edgeRelease = s.edgeRelease || id == "905" || id == "909" || id == "920"
		s.edgeKept = false
		s.state = StateUnlimitedControlled
		return
	}
	s.edgeClause = s.clause(s.activatedID())
	s.edgeRelease = false
	s.edgeKept = false
	s.limit = LimitData{Accepted: true, Active: true, WireWatts: write.WireWatts, Duration: write.Duration}
	s.limitAcceptedAt = at
	s.state = StateLimited
}

func (s *Service) rejectLimit(write LimitWrite) {
	s.noteLimitWrite()
	// advance may already have released, including the init timeout and an
	// expired limit. The refused write still applies, and that release stays
	// on this decision so the caller does not miss it.
	released := s.edgeRelease
	s.edgeKept = true
	s.edgeRelease = false
	switch s.state {
	case StateInit:
		s.edgeClause = s.clause("003/1")
		if write.Active {
			s.edgeClause = s.clause("902")
			s.state = StateUnlimitedControlled
		}
	case StateUnlimitedControlled:
		s.edgeClause = s.clause("907/1")
	case StateLimited:
		s.edgeClause = s.clause("907/2")
	default:
		s.rejectOutsideControl(write)
	}
	if released {
		s.edgeRelease = true
	}
}

func (s *Service) rejectOutsideControl(write LimitWrite) {
	if write.Active {
		s.edgeClause = s.clause("918")
		s.state = StateUnlimitedControlled
		return
	}
	s.edgeClause = s.clause("920")
	s.edgeRelease = true
	s.state = StateUnlimitedControlled
}

func (s *Service) deactivatedID() string {
	switch s.state {
	case StateInit:
		return "905"
	case StateLimited:
		return "909"
	case StateFailsafe, StateUnlimitedAutonomous:
		return "920"
	default:
		return "002/1"
	}
}

func (s *Service) activatedID() string {
	switch s.state {
	case StateInit:
		return "904"
	case StateUnlimitedControlled:
		return "910"
	case StateFailsafe, StateUnlimitedAutonomous:
		return "919"
	default:
		return "002/1"
	}
}

type serviceSnapshot struct {
	state                 State
	limit                 LimitData
	limitAcceptedAt       time.Time
	failsafeWatts         int64
	failsafeDuration      time.Duration
	powerOrigin           Origin
	durationOrigin        Origin
	failsafeEntered       time.Time
	failsafeHeartbeat     time.Time
	failsafeHeartbeatSeen bool
	failsafeSawLimit      bool
	heartbeatSeen         bool
	edgeClause            string
	edgeRelease           bool
	edgeKept              bool
}

func (s *Service) snapshot() serviceSnapshot {
	return serviceSnapshot{
		state:                 s.state,
		limit:                 s.limit,
		limitAcceptedAt:       s.limitAcceptedAt,
		failsafeWatts:         s.failsafeWatts,
		failsafeDuration:      s.failsafeDuration,
		powerOrigin:           s.powerOrigin,
		durationOrigin:        s.durationOrigin,
		failsafeEntered:       s.failsafeEntered,
		failsafeHeartbeat:     s.failsafeHeartbeat,
		failsafeHeartbeatSeen: s.failsafeHeartbeatSeen,
		failsafeSawLimit:      s.failsafeSawLimit,
		heartbeatSeen:         s.heartbeatSeen,
		edgeClause:            s.edgeClause,
		edgeRelease:           s.edgeRelease,
		edgeKept:              s.edgeKept,
	}
}

// undoUnreportedWrite drops a failsafe write that was not stored. The call
// returns no decision, so every timer transition it reached is put back and
// the next observation can report it.
func (s *Service) undoUnreportedWrite(saved serviceSnapshot) {
	s.restore(saved)
}

func (s *Service) restore(saved serviceSnapshot) {
	s.state = saved.state
	s.limit = saved.limit
	s.limitAcceptedAt = saved.limitAcceptedAt
	s.failsafeWatts = saved.failsafeWatts
	s.failsafeDuration = saved.failsafeDuration
	s.powerOrigin = saved.powerOrigin
	s.durationOrigin = saved.durationOrigin
	s.failsafeEntered = saved.failsafeEntered
	s.failsafeHeartbeat = saved.failsafeHeartbeat
	s.failsafeHeartbeatSeen = saved.failsafeHeartbeatSeen
	s.failsafeSawLimit = saved.failsafeSawLimit
	s.heartbeatSeen = saved.heartbeatSeen
	s.edgeClause = saved.edgeClause
	s.edgeRelease = saved.edgeRelease
	s.edgeKept = saved.edgeKept
}

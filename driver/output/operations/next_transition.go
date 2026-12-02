package operations

import "time"

// NextTransition returns the earliest protocol timer due in the current state.
// A false result means that only an input can advance the state. The caller
// owns the clock and passes the time back to Observe when the timer fires.
func (s *Service) NextTransition() (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.state {
	case StateInit:
		return s.entered.Add(initWindow), true
	case StateLimited, StateUnlimitedControlled:
		at := s.now
		if s.heartbeatSeen {
			at = s.lastHeartbeat.Add(heartbeatAbsence)
		}
		if s.state == StateLimited && s.limit.Active && s.limit.Duration > 0 {
			at = earlier(at, s.limitAcceptedAt.Add(s.limit.Duration))
		}
		return at, true
	case StateFailsafe:
		at := s.failsafeEntered.Add(s.failsafeDuration)
		if s.failsafeHeartbeatSeen && !s.failsafeSawLimit {
			at = earlier(at, s.failsafeHeartbeat.Add(heartbeatAbsence))
		}
		return at, true
	default:
		return time.Time{}, false
	}
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

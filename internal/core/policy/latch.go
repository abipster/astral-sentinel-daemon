package policy

import "time"

// recordTrip records a trip (an escalation from below throttle to throttle
// or higher) at now. Trips older than the latch window are dropped first.
// When the count reaches settings.latch.trips, the engine latches.
func (e *Engine) recordTrip(now time.Time) []Event {
	window := e.settings.Latch.Window
	kept := e.st.trips[:0]
	for _, t := range e.st.trips {
		if now.Sub(t) <= window {
			kept = append(kept, t)
		}
	}
	e.st.trips = append(kept, now)

	if e.st.latched || len(e.st.trips) < e.settings.Latch.Trips {
		return nil
	}
	e.st.latched = true
	return []Event{Latched{At: now, Trips: len(e.st.trips), Window: window}}
}

// recoveryFloor is the lowest level recovery can step down to: throttle
// while latched, ok otherwise.
func (e *Engine) recoveryFloor() int {
	if e.st.latched {
		return rankThrottle
	}
	return 0
}

// ClearLatch clears the latch and the trip list. It emits LatchCleared when
// the engine was latched, and nothing otherwise. Recovery below throttle
// resumes on the next calm Step.
func (e *Engine) ClearLatch(now time.Time) []Event {
	e.st.trips = nil
	if !e.st.latched {
		return nil
	}
	e.st.latched = false
	return []Event{LatchCleared{At: now}}
}

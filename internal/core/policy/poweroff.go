package policy

import (
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

// startCountdown records a new countdown for the power-off rule r and
// returns its PoweroffStart. The engine does not count down: the executor
// owns the timer, the expiry and the final sensor check.
func (e *Engine) startCountdown(now time.Time, r config.Rule, ref RuleRef) Event {
	po := e.settings.Poweroff
	c := Countdown{Start: now, Duration: po.Countdown, HardTrip: r.HardTrip, Armed: po.Armed, Rule: ref}
	if r.HardTrip {
		c.Duration = po.HardTripCountdown
	}
	e.st.countdown = &c
	return PoweroffStart{At: now, Countdown: c.Duration, HardTrip: c.HardTrip, Armed: c.Armed, Rule: ref}
}

// shortensCountdown reports whether the fired rule r is a hard trip that
// ends sooner than the running countdown. The engine then replaces the
// countdown and emits a second PoweroffStart, with no abort and no level
// change; the executor shortens its timer to match. A countdown that ends
// sooner is kept: a hard trip never lengthens it.
func (e *Engine) shortensCountdown(now time.Time, r config.Rule) bool {
	c := e.st.countdown
	if c == nil || !r.HardTrip || r.Level.Rank() != rankPoweroff {
		return false
	}
	return now.Add(e.settings.Poweroff.HardTripCountdown).Before(c.Start.Add(c.Duration))
}

// checkCountdown keeps a running countdown while at least one power-off rule
// holds on known readings (at_level and the dwell are ignored, as in the
// executor's final check). Otherwise it aborts: signal_lost when no
// power-off rule has all its metrics known (Rule 2), recovered when they are
// known but none is above its threshold.
func (e *Engine) checkCountdown(now time.Time, k Readings) []Event {
	if e.st.countdown == nil {
		return nil
	}
	holds, anyKnown := e.poweroffHolds(k)
	switch {
	case holds:
		return nil
	case anyKnown:
		return e.abort(now, ReasonRecovered)
	default:
		return e.abort(now, ReasonSignalLost)
	}
}

// Cancel is the user cancelling a power-off countdown. It aborts the
// countdown with reason cancelled, returns to pause and holds off any new
// countdown until now + settings.poweroff.cancel_holdoff. With no countdown
// running it does nothing.
func (e *Engine) Cancel(now time.Time) []Event {
	if e.st.countdown == nil {
		return nil
	}
	e.st.holdoffUntil = now.Add(e.settings.Poweroff.CancelHoldoff)
	return e.abort(now, ReasonCancelled)
}

// CountdownEnded is the executor ending a countdown on its own: its final
// check failed (reason signal_lost or recovered) or the power-off action
// failed. It aborts like the engine does, with no hold-off: a power-off rule
// that still holds needs a fresh dwell before a new PoweroffStart. With no
// countdown running it does nothing.
func (e *Engine) CountdownEnded(now time.Time, reason string) []Event {
	if e.st.countdown == nil {
		return nil
	}
	return e.abort(now, reason)
}

// abort ends the running countdown and returns to pause. The power-off
// rules restart their dwell.
func (e *Engine) abort(now time.Time, reason string) []Event {
	e.st.countdown = nil
	e.st.level = rankPause
	e.st.calm.reset()
	e.resetPoweroffDwells()
	return []Event{
		PoweroffAbort{At: now, Reason: reason},
		LevelChanged{
			At: now, From: config.LevelPoweroff, To: config.LevelPause, Direction: Recover,
		},
	}
}

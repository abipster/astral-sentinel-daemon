package policy

import (
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

// dwell tracks how long a condition has held without a break.
type dwell struct {
	since time.Time
	on    bool
}

// hold marks the condition as holding at now. The first call starts the
// dwell; later calls keep it.
func (d *dwell) hold(now time.Time) {
	if !d.on {
		d.since, d.on = now, true
	}
}

// reset ends the dwell.
func (d *dwell) reset() { *d = dwell{} }

// lasted reports whether the dwell has held for at least dur at now.
func (d dwell) lasted(now time.Time, dur time.Duration) bool {
	return d.on && now.Sub(d.since) >= dur
}

// thresholdsHold checks a rule's metric and its and conditions against the
// known readings k, ignoring at_level and the dwell. known is false when any
// of the metrics is unknown; holds is then false too.
func thresholdsHold(r config.Rule, k Readings) (holds, known bool) {
	holds, known = true, true
	for _, c := range conditions(r) {
		rd, ok := k[c.Metric]
		switch {
		case !ok:
			holds, known = false, false
		case rd.Value <= c.Above: // strictly above, and k holds finite values only
			holds = false
		}
	}
	return holds, known
}

// conditions returns a rule's main comparison followed by its and list.
func conditions(r config.Rule) []config.Condition {
	return append([]config.Condition{{Metric: r.Metric, Above: r.Above}}, r.And...)
}

// ruleHolds reports whether r holds at level rank: its thresholds hold on
// known readings and its at_level, if any, is the current level.
func ruleHolds(r config.Rule, k Readings, level int) bool {
	if r.AtLevel != "" && r.AtLevel.Rank() != level {
		return false
	}
	holds, _ := thresholdsHold(r, k)
	return holds
}

// firing is the rule picked for an escalation.
type firing struct {
	index int
	rule  config.Rule
}

// evaluateRules updates each rule's dwell for this Step and returns the
// rule with the highest target level among those that fired, or ok false
// when none fired. top is the highest target level among the rules that
// hold, fired or not, and 0 when none holds. Among rules of the same level, a hard-trip rule wins
// (its countdown is shorter), then the first in config order. Power-off
// rules cannot fire before the cancel hold-off has passed; their dwell
// still runs.
func (e *Engine) evaluateRules(now time.Time, k Readings, level int) (f firing, ok bool, top int) {
	e.st.anyHolding = false
	for i, r := range e.rules {
		d := &e.st.dwells[i]
		if !ruleHolds(r, k, level) {
			d.reset()
			continue
		}
		e.st.anyHolding = true
		top = max(top, r.Level.Rank())
		d.hold(now)
		if !d.lasted(now, r.For) {
			continue
		}
		if r.Level.Rank() == rankPoweroff && now.Before(e.st.holdoffUntil) {
			continue
		}
		if !ok || better(r, f.rule) {
			f, ok = firing{index: i, rule: r}, true
		}
	}
	return f, ok, top
}

// better reports whether fired rule a should be picked over b.
func better(a, b config.Rule) bool {
	if a.Level.Rank() != b.Level.Rank() {
		return a.Level.Rank() > b.Level.Rank()
	}
	return a.HardTrip && !b.HardTrip
}

// poweroffHolds checks the power-off rules against the known readings, the
// way a running countdown is kept: at_level and the dwell are ignored.
// holds is true when at least one power-off rule holds. anyKnown is true
// when at least one power-off rule has all its metrics known.
func (e *Engine) poweroffHolds(k Readings) (holds, anyKnown bool) {
	for _, r := range e.rules {
		if r.Level.Rank() != rankPoweroff {
			continue
		}
		h, known := thresholdsHold(r, k)
		holds = holds || h
		anyKnown = anyKnown || known
	}
	return holds, anyKnown
}

// resetPoweroffDwells restarts the dwell of every power-off rule, so a new
// countdown needs a fresh `for`.
func (e *Engine) resetPoweroffDwells() {
	for i, r := range e.rules {
		if r.Level.Rank() == rankPoweroff {
			e.st.dwells[i].reset()
		}
	}
}

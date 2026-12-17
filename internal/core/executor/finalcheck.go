package executor

import (
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// finalCheck decides, on the live readings of the final check, whether the
// power-off may go ahead. A reading is known only if it is present, finite,
// not read after now and at most maxAge old (Rule 2). The power-off goes
// ahead only if at least one power-off rule holds: all its metrics known and
// each strictly above its threshold, at_level and the dwell ignored.
//
// Otherwise reason is signal_lost when the read failed or no power-off rule
// has all its metrics known, and recovered when they are known but no rule
// holds.
func finalCheck(rules []config.Rule, live policy.Readings, readErr error, now time.Time, maxAge time.Duration) (pass bool, reason string) {
	if readErr != nil {
		return false, policy.ReasonSignalLost
	}
	k := policy.Derive(policy.Known(now, live, maxAge))
	anyKnown := false
	for _, r := range rules {
		if r.Level != config.LevelPoweroff {
			continue
		}
		holds, known := thresholdsHold(r, k)
		if holds {
			return true, ""
		}
		anyKnown = anyKnown || known
	}
	if anyKnown {
		return false, policy.ReasonRecovered
	}
	return false, policy.ReasonSignalLost
}

// thresholdsHold checks a rule's metric and its and conditions against the
// known readings k. known is false when any metric is unknown; holds is
// then false too.
func thresholdsHold(r config.Rule, k policy.Readings) (holds, known bool) {
	holds, known = true, true
	conds := append([]config.Condition{{Metric: r.Metric, Above: r.Above}}, r.And...)
	for _, c := range conds {
		rd, ok := k[c.Metric]
		switch {
		case !ok:
			holds, known = false, false
		case rd.Value <= c.Above: // strictly above; k holds finite values only
			holds = false
		}
	}
	return holds, known
}

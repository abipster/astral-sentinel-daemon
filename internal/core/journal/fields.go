package journal

import (
	"strconv"
	"strings"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// The field keys a line may carry, besides msg. The journal builds every line
// from these keys only, so a plugin block, an environment value or an error
// text cannot reach a line.
const (
	keyDirection = "direction"
	keyFrom      = "from"
	keyTo        = "to"
	keyMetric    = "metric"
	keyValue     = "value"
	keyRule      = "rule"
	keyActions   = "actions"
	keyAction    = "action"
	keyPhase     = "phase"
	keyKind      = "kind"
	keyCountdown = "countdown"
	keyHardTrip  = "hard_trip"
	keyArmed     = "armed"
	keyReason    = "reason"
	keyTrips     = "trips"
	keyWindow    = "window"
	keyCount     = "count"
)

// fieldKeys lists every key a line may carry. msg is always present and is
// not in this list.
var fieldKeys = []string{
	keyDirection, keyFrom, keyTo, keyMetric, keyValue, keyRule, keyActions,
	keyAction, keyPhase, keyKind, keyCountdown, keyHardTrip, keyArmed,
	keyReason, keyTrips, keyWindow, keyCount,
}

// noneActions is the actions value of a level change that runs no action.
const noneActions = "none"

// floatText formats a threshold or reading with at least one decimal, so
// 9 reads 9.0 as in the rule text.
func floatText(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// durText formats a duration in whole seconds when it is a whole number of
// seconds ("60s"), and in Go's form otherwise ("1.5s").
func durText(d time.Duration) string {
	if d > 0 && d%time.Second == 0 {
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
	return d.String()
}

// ruleText names the rule behind a decision: metric, threshold and dwell.
func ruleText(r policy.RuleRef) string {
	return r.Metric + ">" + floatText(r.Above) + "/" + durText(r.For)
}

// actionsText joins action type names in order, or says none.
func actionsText(names []string) string {
	if len(names) == 0 {
		return noneActions
	}
	return strings.Join(names, ",")
}

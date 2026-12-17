package dispatch

import (
	"strconv"
	"strings"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// The specific event names, set in Event.Fields["name"].
const (
	nameLevelChanged   = "level_changed"
	nameRecovered      = "recovered"
	nameLatched        = "latched"
	nameLatchCleared   = "latch_cleared"
	nameSignalLost     = "signal_lost"
	nameSignalRestored = "signal_restored"
	namePoweroffStart  = "poweroff_start"
	namePoweroffAbort  = "poweroff_abort"
	nameSourceDegraded = "source_degraded"
	nameSourceRestored = "source_restored"
	nameModeStuck      = "mode_stuck"
	nameSourceState    = "source_state_changed"
	nameModeChanged    = "mode_changed"
)

// levelOK is the name of level 0.
const levelOK = "ok"

// mapped is a plugin.Event with what the anti-spam policy needs to know.
type mapped struct {
	ev plugin.Event
	// subject is the source, metric or rule part of the dedup key.
	subject string
	// forgets lists the alert entries a recovery clears.
	forgets []forget
}

// forget names the dedup entries a recovery removes: those of name, and when
// subject is not empty only those of that subject.
type forget struct{ name, subject string }

func (m mapped) name() string { return m.ev.Fields["name"] }

// levelName returns the name of level n.
func levelName(n int) string {
	if n >= 1 && n <= len(config.LevelOrder) {
		return string(config.LevelOrder[n-1])
	}
	return levelOK
}

// mapEvent maps in onto a plugin.Event. level is the level the daemon holds
// before the event. It returns the level after the event, and false when in
// is not an event of the engine or of availability.
func mapEvent(in any, level int) (m mapped, after int, ok bool) {
	switch e := in.(type) {
	case policy.LevelChanged:
		return mapLevelChanged(e)
	case policy.Recovered:
		m = build(e.At, plugin.EventRecovery, nameRecovered, 0, "Recovered: the level is back to ok")
		return m, 0, true
	case policy.LatchCleared:
		m = build(e.At, plugin.EventRecovery, nameLatchCleared, level, "The latch was cleared")
		m.forgets = []forget{{name: nameLatched}}
		return m, level, true
	case policy.SignalRestored:
		m = build(e.At, plugin.EventRecovery, nameSignalRestored, level, "Signal restored: "+strings.Join(e.Metrics, ", "))
		m.forgets = []forget{{name: nameSignalLost}}
		return m, level, true
	case availability.SourceRestored:
		m = build(e.At, plugin.EventRecovery, nameSourceRestored, level, "Source restored: "+e.Source)
		m.ev.Fields["source"] = e.Source
		m.forgets = []forget{{name: nameSourceDegraded, subject: e.Source}}
		return m, level, true
	}
	m, ok = mapOther(in, level)
	return m, level, ok
}

// mapOther maps the events that do not change the level and clear nothing.
func mapOther(in any, level int) (m mapped, ok bool) {
	switch e := in.(type) {
	case policy.Latched:
		m = build(e.At, plugin.EventAlert, nameLatched, level, "Latched at throttle: reseat or replace the cable")
	case policy.PoweroffStart:
		m = build(e.At, plugin.EventAlert, namePoweroffStart, level, "Power-off countdown started")
		m.ev.Fields["countdown"] = e.Countdown.String()
		m.ev.Fields["hard_trip"] = strconv.FormatBool(e.HardTrip)
		m.ev.Fields["armed"] = strconv.FormatBool(e.Armed)
		m.ev.Fields["rule"] = strconv.Itoa(e.Rule.Index)
		m.subject = e.Rule.Metric
	case policy.PoweroffAbort:
		m = build(e.At, plugin.EventAlert, namePoweroffAbort, level, "Power-off countdown aborted: "+e.Reason)
		m.ev.Fields["reason"] = e.Reason
		m.subject = e.Reason
	case policy.SignalLost:
		metrics := strings.Join(e.Metrics, ",")
		m = build(e.At, plugin.EventAlert, nameSignalLost, level, "Signal lost: "+metrics)
		m.ev.Fields["metrics"] = metrics
		m.subject = metrics
	case availability.SourceDegraded:
		m = build(e.At, plugin.EventAlert, nameSourceDegraded, level, "Source degraded: "+e.Source)
		m.ev.Fields["source"] = e.Source
		m.ev.Fields["mode"] = string(e.Mode)
		m.ev.Fields["reason"] = string(e.Reason)
		m.subject = e.Source
	case availability.ModeStuck:
		m = build(e.At, plugin.EventAlert, nameModeStuck, level, "The GPU mode is stuck switching")
	case availability.SourceStateChanged:
		m = build(e.At, plugin.EventSourceState, nameSourceState, level, "Source "+e.Source+" is now "+string(e.To))
		m.ev.Fields["source"] = e.Source
		m.ev.Fields["from"] = string(e.From)
		m.ev.Fields["to"] = string(e.To)
		m.subject = e.Source
	case availability.ModeChanged:
		m = build(e.At, plugin.EventSourceState, nameModeChanged, level, "The mode changed to "+string(e.To))
		m.ev.Fields["from"] = string(e.From)
		m.ev.Fields["to"] = string(e.To)
	default:
		return mapped{}, false
	}
	return m, true
}

// mapLevelChanged maps an escalation or a recovery step.
func mapLevelChanged(e policy.LevelChanged) (mapped, int, bool) {
	kind, text := plugin.EventLevelChange, "Level raised to "
	if e.Direction == policy.Recover {
		kind, text = plugin.EventRecovery, "Level lowered to "
	}
	after := e.To.Rank()
	m := build(e.At, kind, nameLevelChanged, after, text+levelName(after))
	m.ev.Fields["from"] = fromName(e.From)
	m.ev.Fields["to"] = levelName(after)
	m.ev.Fields["direction"] = string(e.Direction)
	if e.Rule != nil {
		m.ev.Fields["rule"] = strconv.Itoa(e.Rule.Index)
	}
	if e.Metric != "" {
		m.ev.Fields["metric"] = e.Metric
		m.ev.Values = map[string]float64{e.Metric: e.Value}
		m.subject = e.Metric
	}
	return m, after, true
}

func fromName(l config.LevelName) string { return levelName(l.Rank()) }

// build makes a mapped event with its name and level set.
func build(at time.Time, kind plugin.EventKind, name string, level int, msg string) mapped {
	return mapped{ev: plugin.Event{
		At: at, Kind: kind, Level: level, LevelName: levelName(level), Message: msg,
		Fields: map[string]string{"name": name},
	}}
}

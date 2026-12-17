package uptimekuma

import (
	"context"
	"fmt"
	"strings"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// The event kinds and names this output reads. The dispatcher (AST-13) sets
// the kind to "alert" or "recovery" and the name to Fields["name"].
const (
	kindAlert plugin.EventKind = "alert"

	evLevelChanged   = "level_changed"
	evRecovered      = "recovered"
	evLatched        = "latched"
	evLatchCleared   = "latch_cleared"
	evPoweroffStart  = "poweroff_start"
	evPoweroffAbort  = "poweroff_abort"
	evSignalLost     = "signal_lost"
	evSignalRestored = "signal_restored"
	evSourceDegraded = "source_degraded"
	evSourceRestored = "source_restored"
)

// maxMsg caps every message sent to Kuma, in characters.
const maxMsg = 200

const (
	statusUp   = "up"
	statusDown = "down"
)

// Handle follows the state of the events. It never does I/O: a change of the
// down state, or an alert while down, queues one push at once. An alert that
// leaves the state up (such as poweroff_abort or mode_stuck) queues nothing,
// so Kuma never flaps on informational events.
func (o *Output) Handle(_ context.Context, ev plugin.Event) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return errClosed
	}
	before := o.down()
	o.apply(ev)
	if ev.Kind == kindAlert {
		o.lastAlert = alertText(ev)
	}
	after := o.down()
	switch {
	case after != before:
		o.queuePush(o.statePush(after))
	case ev.Kind == kindAlert && after:
		o.queuePush(push{status: statusDown, msg: o.downMsg()})
	}
	return nil
}

// apply updates the state from one event.
func (o *Output) apply(ev plugin.Event) {
	name := ev.Fields["name"]
	switch name {
	case evLevelChanged:
		o.level, o.levelName = ev.Level, ev.LevelName
	case evRecovered:
		o.level, o.levelName = ev.Level, ev.LevelName
		o.poweroff = false
	case evLatched:
		o.latched = true
	case evLatchCleared:
		o.latched = false
	case evPoweroffStart:
		o.poweroff = true
	case evPoweroffAbort:
		o.poweroff = false
	case evSignalLost:
		o.signalLost = true
	case evSignalRestored:
		o.signalLost = false
	case evSourceDegraded:
		o.degraded[ev.Fields["source"]] = true
	case evSourceRestored:
		delete(o.degraded, ev.Fields["source"])
	}
}

// down reports whether the daemon is in a state Kuma must alert on.
func (o *Output) down() bool {
	return o.level >= o.cfg.downRank || o.latched || o.poweroff || o.signalLost || len(o.degraded) > 0
}

// statePush is the push that states the given down or up state.
func (o *Output) statePush(down bool) push {
	if down {
		return push{status: statusDown, msg: o.downMsg()}
	}
	return push{status: statusUp, msg: o.upMsg()}
}

// downMsg is "<level>: <last alert>", or "<level>: down" without an alert.
func (o *Output) downMsg() string {
	detail := o.lastAlert
	if detail == "" {
		detail = "down"
	}
	return truncate(o.levelName+": "+detail, maxMsg)
}

// upMsg gives the largest pin current of the last sample, or says there is no
// pin data.
func (o *Output) upMsg() string {
	if !o.havePin {
		return "no pin data"
	}
	return fmt.Sprintf("max pin %.1f A", o.maxPin)
}

// alertText is the short text of an alert: its name, the source or countdown
// when set, and the event's message.
func alertText(ev plugin.Event) string {
	parts := []string{ev.Fields["name"]}
	for _, key := range []string{"source", "countdown"} {
		if v := ev.Fields[key]; v != "" {
			parts = append(parts, key+" "+v)
		}
	}
	if ev.Message != "" {
		parts = append(parts, ev.Message)
	}
	return truncate(strings.Join(parts, ", "), maxMsg)
}

// maxPin returns the largest gpu.pin<N>.current value, from the raw readings.
func maxPin(values map[string]float64) (float64, bool) {
	var best float64
	found := false
	for name, v := range values {
		if !isPinCurrent(name) {
			continue
		}
		if !found || v > best {
			best, found = v, true
		}
	}
	return best, found
}

// isPinCurrent reports whether name is a gpu.pin<N>.current metric.
func isPinCurrent(name string) bool {
	return strings.HasPrefix(name, "gpu.pin") && strings.HasSuffix(name, ".current")
}

// truncate keeps the first n characters of s.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
